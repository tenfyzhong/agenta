package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/tenfyzhong/agenta/internal/bus"
)

const helpUsage = "agenta help <topic> [--field <field>]"

func runHelp(args []string, out io.Writer) error {
	var topic, field string
	switch len(args) {
	case 1:
		topic = args[0]
	case 3:
		if args[1] != "--field" || args[2] == "" {
			return errors.New("usage: " + helpUsage)
		}
		topic, field = args[0], args[2]
	default:
		return errors.New("usage: " + helpUsage)
	}
	if topic == "" {
		return errors.New("usage: " + helpUsage)
	}
	entry, err := bus.LookupHelp(topic, field)
	if err != nil {
		return err
	}
	if field != "" {
		_, err := fmt.Fprintln(out, entry.Description)
		return err
	}

	var text strings.Builder
	fmt.Fprintln(&text, entry.Summary)
	for _, line := range entry.Guidance {
		fmt.Fprintln(&text, line)
	}
	if len(entry.Example) != 0 {
		method, params := topic, entry.Example
		var guide struct {
			Method string
			Params json.RawMessage
		}
		if json.Unmarshal(entry.Example, &guide) == nil && guide.Method != "" {
			method, params = guide.Method, guide.Params
		}
		fmt.Fprintf(&text, "\nagenta call %s '%s'\n", method, params)
	}
	if len(entry.Fields) != 0 {
		fmt.Fprintf(&text, "\nFields\n%s\n", strings.Join(entry.Fields, ", "))
		fmt.Fprintf(&text, "Inspect a field with agenta help %s --field <field>.\n", topic)
	}
	_, err = io.WriteString(out, text.String())
	return err
}

func helpWords(args []string) []string {
	switch len(args) {
	case 0:
		entry, _ := bus.Help(nil)
		return entry.Topics
	case 1, 2:
		entry, err := bus.LookupHelp(args[0], "")
		if err != nil || len(entry.Fields) == 0 {
			return nil
		}
		if len(args) == 1 {
			return []string{"--field"}
		}
		if args[1] == "--field" {
			return entry.Fields
		}
	}
	return nil
}
