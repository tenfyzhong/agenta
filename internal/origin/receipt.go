package origin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	receiptTTL   = 20 * time.Second
	maxReceipts  = 512
	maxHookBytes = 8 << 20
)

var (
	errAmbiguousReceipt = errors.New("ambiguous Antigravity conversation")
	errFullReceipts     = errors.New("Antigravity tool receipt cache is full")
	errReusedCallID     = errors.New("Antigravity tool call ID reused with different arguments")
)

// Receipt relates a native conversation to a single tool request.
type Receipt struct {
	ID     string `json:"id"`
	Digest string `json:"digest"`
}

// ReadReceipt recognizes an Agenta call from a native Antigravity PreToolUse
// hook. The desktop can omit the event name. Ignore other events and malformed
// input without exposing tool arguments.
func ReadReceipt(input io.Reader) (Receipt, error) {
	data, err := io.ReadAll(io.LimitReader(input, maxHookBytes+1))
	if err != nil {
		return Receipt{}, errors.New("read Antigravity hook input")
	}
	var event struct {
		Name       string   `json:"hookEventName"`
		ID         string   `json:"conversationId"`
		Transcript string   `json:"transcriptPath"`
		Workspaces []string `json:"workspacePaths"`
		Call       struct {
			Name string          `json:"name"`
			Args json.RawMessage `json:"args"`
		} `json:"toolCall"`
	}
	if len(data) > maxHookBytes || json.Unmarshal(data, &event) != nil ||
		(event.Name != "" && event.Name != "PreToolUse") || !nativeID.MatchString(event.ID) {
		return Receipt{}, nil
	}
	args := event.Call.Args
	switch event.Call.Name {
	case "agenta", "mcp_agenta_agenta":
	case "call_mcp_tool":
		var wrapper struct {
			Server    string          `json:"ServerName"`
			Tool      string          `json:"ToolName"`
			Arguments json.RawMessage `json:"Arguments"`
		}
		if json.Unmarshal(args, &wrapper) != nil || wrapper.Server != "agenta" || wrapper.Tool != "agenta" {
			return Receipt{}, nil
		}
		args = wrapper.Arguments
	default:
		return Receipt{}, nil
	}
	var call struct {
		Workspace string          `json:"workspace"`
		Method    string          `json:"method"`
		Params    json.RawMessage `json:"params"`
	}
	if json.Unmarshal(args, &call) != nil || call.Method == "" {
		return Receipt{}, nil
	}
	workspace := receiptWorkspace(call.Workspace)
	if workspace == "" || !validTranscript(event.ID, event.Transcript) {
		return Receipt{}, nil
	}
	match := false
	for _, path := range event.Workspaces {
		if !filepath.IsAbs(path) {
			return Receipt{}, nil
		}
		match = match || matchesPath(path, workspace)
	}
	if !match {
		return Receipt{}, nil
	}
	digest, err := receiptDigest(workspace, call.Method, call.Params)
	if err != nil {
		return Receipt{}, nil
	}
	return Receipt{ID: event.ID, Digest: digest}, nil
}

func receiptWorkspace(path string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
		return ""
	}
	return resolved
}

func validTranscript(id, path string) bool {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) || !filepath.IsAbs(path) {
		return false
	}
	brain, err := filepath.EvalSymlinks(filepath.Join(home, ".gemini", "antigravity", "brain"))
	if err != nil {
		return false
	}
	transcript, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(filepath.Join(brain, id), transcript)
	if err != nil || relative == "." || !filepath.IsLocal(relative) {
		return false
	}
	info, err := os.Stat(transcript)
	return err == nil && info.Mode().IsRegular()
}

func receiptDigest(workspace, method string, params json.RawMessage) (string, error) {
	values := make(map[string]any)
	if len(params) > 0 {
		if len(params) > maxHookBytes || !json.Valid(params) {
			return "", errors.New("invalid Agenta tool parameters")
		}
		decoder := json.NewDecoder(bytes.NewReader(params))
		decoder.UseNumber()
		if err := decoder.Decode(&values); err != nil || values == nil {
			return "", errors.New("invalid Agenta tool parameters")
		}
	}
	// json.Marshal sorts object keys at every level. Preserve numeric precision
	// so distinct integer inputs cannot match through a float64 conversion.
	data, err := json.Marshal([]any{workspace, method, values})
	if err != nil {
		return "", errors.New("encode Agenta tool parameters")
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

type pendingReceipt struct {
	Receipt
	expires time.Time
}

type receiptCallKey [sha256.Size]byte

func receiptKey(sessionID, callID string) receiptCallKey {
	if sessionID == "" || callID == "" {
		return receiptCallKey{}
	}
	data, _ := json.Marshal([2]string{sessionID, callID})
	return sha256.Sum256(data)
}

// Receipts keeps short-lived request associations. Its zero value is ready
// for use and safe for concurrent native hooks and MCP requests.
type Receipts struct {
	mu           sync.Mutex
	pending      []pendingReceipt
	consumed     map[receiptCallKey]pendingReceipt
	overflowEnds time.Time
}

// Add records validated receipt metadata.
func (r *Receipts) Add(item Receipt) error {
	return r.add(item, time.Now())
}

func (r *Receipts) add(item Receipt, now time.Time) error {
	if !nativeID.MatchString(item.ID) || len(item.Digest) != sha256.Size*2 {
		return errors.New("invalid Antigravity tool receipt")
	}
	if _, err := hex.DecodeString(item.Digest); err != nil {
		return errors.New("invalid Antigravity tool receipt")
	}
	item.Digest = strings.ToLower(item.Digest)

	r.mu.Lock()
	defer r.mu.Unlock()
	r.expire(now)
	expires := now.Add(receiptTTL)
	if now.Before(r.overflowEnds) {
		if expires.After(r.overflowEnds) {
			r.overflowEnds = expires
		}
		return errFullReceipts
	}
	for _, pending := range r.pending {
		if pending.Digest != item.Digest {
			continue
		}
		if pending.ID != item.ID {
			item.ID = ""
		}
		if pending.expires.After(expires) {
			expires = pending.expires
		}
	}
	if item.ID == "" {
		r.pending = slices.DeleteFunc(r.pending, func(entry pendingReceipt) bool { return entry.Digest == item.Digest })
	}
	if len(r.pending)+len(r.consumed) == maxReceipts {
		// If we lose a receipt, an identical request could otherwise consume a
		// known receipt from another conversation. Suspend matching until the
		// dropped associations would have expired.
		r.overflowEnds = expires
		return errFullReceipts
	}
	r.pending = append(r.pending, pendingReceipt{Receipt: item, expires: expires})
	return nil
}

// Take consumes one matching association. Ambiguous calls stay unassigned
// until all receipts for those arguments have expired.
func (r *Receipts) Take(workspace, method string, params json.RawMessage) (string, error) {
	return r.TakeCall(workspace, method, params, "", "")
}

// TakeCall also recognizes retries that carry the original trusted MCP
// session ID and call ID. An identified retry leaves new receipts available.
func (r *Receipts) TakeCall(workspace, method string, params json.RawMessage, sessionID, callID string) (string, error) {
	workspace = receiptWorkspace(workspace)
	if workspace == "" || method == "" {
		return "", nil
	}
	digest, err := receiptDigest(workspace, method, params)
	if err != nil {
		return "", err
	}
	return r.takeCall(digest, receiptKey(sessionID, callID), time.Now())
}

func (r *Receipts) takeCall(digest string, key receiptCallKey, now time.Time) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.expire(now)
	if prior, ok := r.consumed[key]; ok {
		if prior.Digest != digest {
			return "", errReusedCallID
		}
		return prior.ID, nil
	}
	if now.Before(r.overflowEnds) {
		return "", errFullReceipts
	}
	for i, pending := range r.pending {
		if pending.Digest != digest {
			continue
		}
		if pending.ID == "" {
			return "", errAmbiguousReceipt
		}
		r.pending = slices.Delete(r.pending, i, i+1)
		if key != (receiptCallKey{}) {
			if r.consumed == nil {
				r.consumed = make(map[receiptCallKey]pendingReceipt)
			}
			r.consumed[key] = pending
		}
		return pending.ID, nil
	}
	return "", nil
}

func (r *Receipts) expire(now time.Time) {
	r.pending = slices.DeleteFunc(r.pending, func(entry pendingReceipt) bool { return !now.Before(entry.expires) })
	for key, entry := range r.consumed {
		if !now.Before(entry.expires) {
			delete(r.consumed, key)
		}
	}
}
