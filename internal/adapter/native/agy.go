package native

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type agyHook struct {
	ContinuationActive bool   `json:"continuationActive"`
	Name               string `json:"hookEventName"`
	Session            string `json:"conversationId"`
	RootSession        string `json:"rootConversationId"`
	Transcript         string `json:"transcriptPath"`
	Invocation         *int   `json:"invocationNum"`
	UserInput          string `json:"lastUserInput"`
	FullyIdle          bool   `json:"fullyIdle"`
	Termination        string `json:"terminationReason"`
	Error              string `json:"error"`
}

func decodeAGY(input io.Reader) (Event, error) {
	var hook agyHook
	if err := readHook(input, &hook); err != nil {
		return Event{}, err
	}
	if hook.Name == "" {
		return Event{}, errors.New("missing Antigravity hook event name")
	}
	if hook.RootSession != "" && hook.RootSession != hook.Session {
		return ignored, nil
	}
	event := Event{Session: hook.Session, ContinuationActive: hook.ContinuationActive}
	switch hook.Name {
	case "PreInvocation":
		if hook.Invocation == nil || *hook.Invocation != 0 || hook.UserInput == "" {
			return ignored, nil
		}
		event.Kind, event.Text = "start", agyUserText(hook.UserInput)
		event.Turn, _ = agyTranscript(hook)
	case "Stop":
		if !hook.FullyIdle {
			return ignored, nil
		}
		switch hook.Termination {
		case "NO_TOOL_CALL", "INJECTED_RESPONSE":
			event.Kind = "stop"
		case "USER_CANCELED", "ERROR", "MAX_INVOCATIONS", "MAX_FORCED_INVOCATIONS",
			"MAX_TOKEN_BUDGET_EXCEEDED", "TERMINAL_CUSTOM_HOOK":
			event.Kind = "interrupt"
		default:
			if hook.Error == "" {
				return ignored, nil
			}
			event.Kind = "interrupt"
		}
		event.Turn, event.Text = agyTranscript(hook)
		if event.Kind == "interrupt" || hook.Error != "" {
			event.Kind, event.Text = "interrupt", ""
		}
	default:
		return ignored, nil
	}
	return requireSession(event)
}

const maxTranscriptBytes = 4 << 20

var agySessionID = regexp.MustCompile(`^[0-9A-Za-z_-]{1,128}$`)
var agyUserEnvelope = regexp.MustCompile(`(?s)^\s*<USER_REQUEST>(.*?)</USER_REQUEST>(?:\s*(?:<ADDITIONAL_METADATA>.*?</ADDITIONAL_METADATA>|<USER_SETTINGS_CHANGE>.*?</USER_SETTINGS_CHANGE>))*\s*$`)

func agyUserText(text string) string {
	if parts := agyUserEnvelope.FindStringSubmatch(text); parts != nil {
		return strings.TrimSpace(parts[1])
	}
	return text
}

// Transcripts are optional and version-sensitive. Restrict reads to the CLI's
// expected path, require the hook prompt to match the latest explicit user
// input, and expose only visible model responses in that turn.
func agyTranscript(hook agyHook) (turn, text string) {
	if !agySessionID.MatchString(hook.Session) || hook.Transcript == "" || hook.UserInput == "" {
		return "", ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", ""
	}
	rel := filepath.Join(".gemini", "antigravity-cli", "brain", hook.Session, ".system_generated", "logs", "transcript.jsonl")
	path := hook.Transcript
	if relative, ok := strings.CutPrefix(path, "~/"); ok {
		path = filepath.Join(home, relative)
	}
	if filepath.Clean(path) != filepath.Join(home, rel) {
		return "", ""
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return "", ""
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(rel)
	if err != nil || !info.Mode().IsRegular() {
		return "", ""
	}
	file, err := root.Open(rel)
	if err != nil {
		return "", ""
	}
	defer func() { _ = file.Close() }()
	return readAGYTurn(file, info.Size(), hook.Session, agyUserText(hook.UserInput))
}

func readAGYTurn(file io.ReaderAt, size int64, session, expected string) (turn, text string) {
	offset := max(size-maxTranscriptBytes, 0)
	buf := make([]byte, size-offset)
	if _, err := file.ReadAt(buf, offset); err != nil {
		return "", ""
	}
	if offset > 0 {
		line := bytes.IndexByte(buf, '\n')
		if line < 0 {
			return "", ""
		}
		buf = buf[line+1:]
	}
	if len(buf) == 0 || buf[len(buf)-1] != '\n' {
		return "", ""
	}

	var latestPrompt string
	for line := range bytes.SplitSeq(buf[:len(buf)-1], []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var step struct {
			Type      string            `json:"type"`
			Source    string            `json:"source"`
			Content   string            `json:"content"`
			Index     *int              `json:"step_index"`
			Created   string            `json:"created_at"`
			ToolCalls []json.RawMessage `json:"tool_calls"`
		}
		if json.Unmarshal(line, &step) != nil {
			latestPrompt, turn, text = "", "", ""
			continue
		}
		switch {
		case step.Type == "USER_INPUT" && step.Source == "USER_EXPLICIT":
			latestPrompt, turn, text = agyUserText(step.Content), "", ""
			if created, err := time.Parse(time.RFC3339Nano, step.Created); err == nil && step.Index != nil && *step.Index >= 0 {
				turn = session + ":at:" + strconv.FormatInt(created.UnixNano(), 10) + ":step:" + strconv.Itoa(*step.Index)
			}
		case step.Type == "PLANNER_RESPONSE" && step.Source == "MODEL":
			text = ""
			if len(step.ToolCalls) == 0 && strings.TrimSpace(step.Content) != "" {
				text = step.Content
			}
		}
	}
	if expected != latestPrompt || latestPrompt == "" || turn == "" {
		return "", ""
	}
	return turn, text
}
