package origin

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const receiptThread = "00000000-0000-4000-8000-000000000001"
const otherReceiptThread = "00000000-0000-4000-8000-000000000002"

func receiptFixture(t *testing.T) (string, map[string]any) {
	t.Helper()
	userDir := t.TempDir()
	t.Setenv("HOME", userDir)
	workspace := t.TempDir()
	transcript := filepath.Join(userDir, ".gemini", "antigravity", "brain", receiptThread, ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return workspace, map[string]any{
		"conversationId": receiptThread,
		"workspacePaths": []string{workspace},
		"transcriptPath": transcript,
		"toolCall": map[string]any{
			"name": "call_mcp_tool",
			"args": map[string]any{
				"ServerName": "agenta",
				"ToolName":   "agenta",
				"Arguments": map[string]any{
					"workspace": workspace,
					"method":    "delegate",
					"params":    json.RawMessage(`{"task":"placeholder","options":{"z":2,"a":1},"priority":9007199254740993}`),
				},
			},
		},
	}
}

func readReceiptFixture(t *testing.T, payload map[string]any) Receipt {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ReadReceipt(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestReceiptMatchesNativeAgentaCall(t *testing.T) {
	workspace, event := receiptFixture(t)
	item := readReceiptFixture(t, event)
	if item.ID != receiptThread || len(item.Digest) != 64 {
		t.Fatalf("unexpected receipt %+v", item)
	}
	var receipts Receipts
	if err := receipts.Add(item); err != nil {
		t.Fatal(err)
	}
	if got, err := receipts.Take(workspace, "delegate", json.RawMessage(`{"priority":9007199254740992,"options":{"a":1,"z":2},"task":"placeholder"}`)); err != nil || got != "" {
		t.Fatalf("matched a different numeric value: %q, %v", got, err)
	}
	params := json.RawMessage(` {"priority":9007199254740993,"options":{"a":1,"z":2},"task":"placeholder"} `)
	if got, err := receipts.Take(workspace, "send", params); err != nil || got != "" {
		t.Fatalf("matched a different method: %q, %v", got, err)
	}
	if got, err := receipts.Take(t.TempDir(), "delegate", params); err != nil || got != "" {
		t.Fatalf("matched a different workspace: %q, %v", got, err)
	}
	if got, err := receipts.Take(workspace, "delegate", params); err != nil || got != receiptThread {
		t.Fatalf("matched %q, %v", got, err)
	}
	if got, err := receipts.Take(workspace, "delegate", params); err != nil || got != "" {
		t.Fatalf("reused a receipt: %q, %v", got, err)
	}
}

func TestReceiptDirectToolAndDefaultParams(t *testing.T) {
	workspace, event := receiptFixture(t)
	event["hookEventName"] = "PreToolUse"
	event["toolCall"] = map[string]any{
		"name": "agenta",
		"args": map[string]any{"workspace": workspace, "method": "read"},
	}
	item := readReceiptFixture(t, event)
	event["toolCall"].(map[string]any)["name"] = "mcp_agenta_agenta"
	if prefixed := readReceiptFixture(t, event); prefixed != item {
		t.Fatal("prefixed Agenta tool rejected", prefixed)
	}
	if item.ID != receiptThread {
		t.Fatalf("direct receipt = %+v", item)
	}
	var receipts Receipts
	if err := receipts.Add(item); err != nil {
		t.Fatal(err)
	}
	if got, err := receipts.Take(workspace, "read", json.RawMessage(`{}`)); err != nil || got != receiptThread {
		t.Fatalf("omitted params matched %q, %v", got, err)
	}
}

func TestReceiptRejectsUnrelatedOrUnreliableHooks(t *testing.T) {
	wrapper := func(e map[string]any) map[string]any {
		return e["toolCall"].(map[string]any)["args"].(map[string]any)
	}
	for _, test := range []struct {
		name   string
		change func(t *testing.T, event map[string]any)
	}{
		{"PostToolUse", func(t *testing.T, e map[string]any) { e["hookEventName"] = "PostToolUse" }},
		{"wrong server", func(t *testing.T, e map[string]any) { wrapper(e)["ServerName"] = "different" }},
		{"wrong tool", func(t *testing.T, e map[string]any) { wrapper(e)["ToolName"] = "different" }},
		{"wrong workspace", func(t *testing.T, e map[string]any) { e["workspacePaths"] = []string{t.TempDir()} }},
		{"relative workspace", func(t *testing.T, e map[string]any) {
			wrapper(e)["Arguments"].(map[string]any)["workspace"] = "."
		}},
		{"different conversation", func(t *testing.T, e map[string]any) { e["conversationId"] = otherReceiptThread }},
		{"symlink escape", func(t *testing.T, e map[string]any) {
			external := filepath.Join(t.TempDir(), "transcript.jsonl")
			if err := os.WriteFile(external, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(filepath.Dir(e["transcriptPath"].(string)), "link.jsonl")
			if err := os.Symlink(external, link); err != nil {
				t.Fatal(err)
			}
			e["transcriptPath"] = link
		}},
		{"invalid params", func(t *testing.T, e map[string]any) {
			wrapper(e)["Arguments"].(map[string]any)["params"] = []string{"unexpected"}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, event := receiptFixture(t)
			test.change(t, event)
			if got := readReceiptFixture(t, event); got != (Receipt{}) {
				t.Fatalf("unexpected receipt %+v", got)
			}
		})
	}
	if got, err := ReadReceipt(strings.NewReader(`{"malformed":`)); err != nil || got != (Receipt{}) {
		t.Fatalf("malformed receipt = %+v, %v", got, err)
	}
}

func TestReceiptExpiresAndKeepsAmbiguousMatchesUnassigned(t *testing.T) {
	workspace, event := receiptFixture(t)
	first := readReceiptFixture(t, event)
	second := Receipt{ID: otherReceiptThread, Digest: first.Digest}
	var receipts Receipts
	instant := time.Now()
	if err := receipts.add(first, instant.Add(-receiptTTL)); err != nil {
		t.Fatal(err)
	}
	if got, err := receipts.takeCall(first.Digest, receiptCallKey{}, instant); err != nil || got != "" {
		t.Fatalf("expired receipt = %q, %v", got, err)
	}
	if err := receipts.add(first, instant); err != nil {
		t.Fatal(err)
	}
	if err := receipts.add(second, instant.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got, err := receipts.Take(workspace, "delegate", json.RawMessage(`{"task":"placeholder","options":{"z":2,"a":1},"priority":9007199254740993}`)); !errors.Is(err, errAmbiguousReceipt) || got != "" {
		t.Fatalf("ambiguous match = %q, %v", got, err)
	}
	if got, err := receipts.takeCall(first.Digest, receiptKey("session", "call"), instant.Add(receiptTTL)); !errors.Is(err, errAmbiguousReceipt) || got != "" {
		t.Fatalf("ambiguity when oldest expires = %q, %v", got, err)
	}
}

func TestConcurrentReceiptsOfSameConversationStayIndependent(t *testing.T) {
	workspace, event := receiptFixture(t)
	item := readReceiptFixture(t, event)
	var receipts Receipts
	for _, invalid := range []Receipt{{}, {ID: "../outside", Digest: item.Digest}, {ID: receiptThread, Digest: "not-a-digest"}} {
		if err := receipts.Add(invalid); err == nil {
			t.Fatal("accepted invalid receipt metadata")
		}
	}
	const copies = 16
	var workers sync.WaitGroup
	for range copies {
		workers.Go(func() {
			if err := receipts.Add(item); err != nil {
				t.Error(err)
			}
		})
	}
	workers.Wait()
	params := json.RawMessage(`{"task":"placeholder","options":{"z":2,"a":1},"priority":9007199254740993}`)
	for range copies {
		workers.Go(func() {
			if got, err := receipts.Take(workspace, "delegate", params); err != nil || got != receiptThread {
				t.Errorf("concurrent match = %q, %v", got, err)
			}
		})
	}
	workers.Wait()
	if got, err := receipts.Take(workspace, "delegate", params); err != nil || got != "" {
		t.Fatalf("extra receipt matched %q, %v", got, err)
	}
}

func TestFullReceiptCacheFailsClosedUntilExpiration(t *testing.T) {
	instant := time.Now()
	item := Receipt{ID: receiptThread, Digest: strings.Repeat("a", 64)}
	var receipts Receipts
	for range maxReceipts {
		if err := receipts.add(item, instant); err != nil {
			t.Fatal(err)
		}
	}
	key := receiptKey("session", "call")
	if got, err := receipts.takeCall(item.Digest, key, instant); err != nil || got != receiptThread {
		t.Fatalf("match at capacity = %q, %v", got, err)
	}
	additional := Receipt{ID: otherReceiptThread, Digest: strings.Repeat("b", 64)}
	if err := receipts.add(additional, instant); !errors.Is(err, errFullReceipts) {
		t.Fatalf("record after reaching capacity returned %v", err)
	}
	if got, err := receipts.takeCall(item.Digest, receiptCallKey{}, instant); !errors.Is(err, errFullReceipts) || got != "" {
		t.Fatalf("match after overflow = %q, %v", got, err)
	}
	if got, err := receipts.takeCall(item.Digest, receiptCallKey{}, instant.Add(receiptTTL)); err != nil || got != "" {
		t.Fatalf("match after expiration = %q, %v", got, err)
	}
}

func TestReceiptRetryExpiresWithTheOriginalReceipt(t *testing.T) {
	instant := time.Now()
	item := Receipt{ID: receiptThread, Digest: strings.Repeat("a", 64)}
	var receipts Receipts
	if err := receipts.add(item, instant); err != nil {
		t.Fatal(err)
	}
	key := receiptKey("session", "call")
	for _, elapsed := range []time.Duration{0, receiptTTL - time.Second} {
		if got, err := receipts.takeCall(item.Digest, key, instant.Add(elapsed)); err != nil || got != receiptThread {
			t.Fatalf("match after %v = %q, %v", elapsed, got, err)
		}
	}
	if got, err := receipts.takeCall(item.Digest, key, instant.Add(receiptTTL)); err != nil || got != "" {
		t.Fatalf("retry after expiration = %q, %v", got, err)
	}
}

func TestReceiptRetryRequiresTheSameSessionCallAndArguments(t *testing.T) {
	workspace, event := receiptFixture(t)
	item := readReceiptFixture(t, event)
	var receipts Receipts
	if err := receipts.Add(item); err != nil {
		t.Fatal(err)
	}
	params := json.RawMessage(`{"task":"placeholder","options":{"z":2,"a":1},"priority":9007199254740993}`)
	for _, test := range []struct {
		sessionID, callID, want string
	}{
		{"session", "call", receiptThread},
		{"session", "call", receiptThread},
		{"session", "different-call", ""},
		{"another-session", "call", ""},
		{"", "call", ""},
		{"session", "", ""},
		{"", "", ""},
	} {
		got, err := receipts.TakeCall(workspace, "delegate", params, test.sessionID, test.callID)
		if err != nil || got != test.want {
			t.Fatalf("take (%q, %q) = %q, %v, want %q", test.sessionID, test.callID, got, err, test.want)
		}
	}
	if got, err := receipts.TakeCall(workspace, "read", params, "session", "call"); !errors.Is(err, errReusedCallID) || got != "" {
		t.Fatalf("same call ID with different input = %q, %v", got, err)
	}
}

func TestReceiptRetryDoesNotConsumeAnotherConversation(t *testing.T) {
	workspace, event := receiptFixture(t)
	item := readReceiptFixture(t, event)
	params := json.RawMessage(`{"task":"placeholder","options":{"z":2,"a":1},"priority":9007199254740993}`)
	var receipts Receipts
	if err := receipts.Add(item); err != nil {
		t.Fatal(err)
	}
	if got, err := receipts.TakeCall(workspace, "delegate", params, "first-session", "call"); err != nil || got != receiptThread {
		t.Fatalf("first attempt = %q, %v", got, err)
	}
	item.ID = otherReceiptThread
	if err := receipts.Add(item); err != nil {
		t.Fatal(err)
	}
	if got, err := receipts.TakeCall(workspace, "delegate", params, "first-session", "call"); err != nil || got != receiptThread {
		t.Fatalf("retry = %q, %v", got, err)
	}
	if got, err := receipts.TakeCall(workspace, "delegate", params, "second-session", "call"); err != nil || got != otherReceiptThread {
		t.Fatalf("independent call = %q, %v", got, err)
	}
}

func TestReceiptWithoutBothIDsStaysSingleUse(t *testing.T) {
	workspace, event := receiptFixture(t)
	var receipts Receipts
	params := json.RawMessage(`{"task":"placeholder","options":{"z":2,"a":1},"priority":9007199254740993}`)
	for _, ids := range [][2]string{{"session", ""}, {"", "call"}, {"", ""}} {
		if err := receipts.Add(readReceiptFixture(t, event)); err != nil {
			t.Fatal(err)
		}
		if got, err := receipts.TakeCall(workspace, "delegate", params, ids[0], ids[1]); err != nil || got != receiptThread {
			t.Fatalf("first attempt = %q, %v, IDs %q", got, err, ids)
		}
		if got, err := receipts.TakeCall(workspace, "delegate", params, ids[0], ids[1]); err != nil || got != "" {
			t.Fatalf("uncorrelated retry = %q, %v, IDs %q", got, err, ids)
		}
	}
}
