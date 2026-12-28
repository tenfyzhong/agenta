package native

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

type Event struct {
	ContinuationActive bool
	Kind               string
	Session            string
	Turn               string
	Text               string
}

var ignored = Event{Kind: "ignore"}

const maxHookBytes = 2 << 20

// Decode normalizes a provider hook. Text is restricted to a submitted user
// prompt or visible assistant output. Unavailable native identities stay empty.
func Decode(provider string, input io.Reader) (Event, error) {
	host, err := canonical(provider)
	if err != nil {
		return Event{}, err
	}
	if host == agy {
		return decodeAGY(input)
	}
	var payload struct {
		Name    string `json:"hook_event_name"`
		Session string `json:"session_id"`
		Turn    string `json:"turn_id"`
		Prompt  string `json:"prompt"`
		Answer  string `json:"last_assistant_message"`
	}
	if err := readHook(input, &payload); err != nil {
		return Event{}, err
	}
	if payload.Name == "" {
		return Event{}, errors.New("missing native hook event name")
	}
	event := Event{Session: payload.Session, Turn: payload.Turn}
	switch payload.Name {
	case "UserPromptSubmit":
		event.Kind, event.Text = "start", payload.Prompt
	case "Stop":
		event.Kind, event.Text = "stop", payload.Answer
	case "StopFailure", "Interrupt":
		event.Kind = "interrupt"
	case "SessionEnd":
		event.Kind = "exit"
	default:
		return ignored, nil
	}
	return requireSession(event)
}

func requireSession(event Event) (Event, error) {
	if strings.TrimSpace(event.Session) == "" {
		return Event{}, errors.New("native hook has no session ID")
	}
	return event, nil
}

func readHook(input io.Reader, payload any) error {
	data, err := io.ReadAll(io.LimitReader(input, maxHookBytes+1))
	if err != nil {
		return fmt.Errorf("read native hook: %w", err)
	}
	if len(data) > maxHookBytes {
		return errors.New("native hook exceeds input size limit")
	}
	if err := json.Unmarshal(data, payload); err != nil {
		return fmt.Errorf("decode native hook: %w", err)
	}
	return nil
}
