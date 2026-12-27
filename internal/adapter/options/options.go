// Package options maps worker settings to the managed interactive CLIs.
package options

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type capabilities struct {
	model, profile bool
	effortFlag     string
	efforts        []string
}

var agents = map[string]capabilities{
	"codex": {
		model: true, profile: true, effortFlag: "-c",
		efforts: []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent"},
	},
	"claude": {
		model: true, effortFlag: "--effort",
		efforts: []string{"low", "medium", "high", "xhigh", "max", "ultracode"},
	},
	"agy": {
		model: true, effortFlag: "--effort",
		efforts: []string{"none", "low", "medium", "high", "xhigh", "max"},
	},
	"pi": {
		model: true, effortFlag: "--thinking",
		efforts: []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"},
	},
	"omp": {
		model: true, profile: true, effortFlag: "--thinking",
		efforts: []string{"off", "minimal", "low", "medium", "high", "xhigh", "max", "persistent", "auto"},
	},
	// The standalone full-screen TUI has no model or variant launch option.
	"opencode": {efforts: []string{}},
}

var profileName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// SupportsModel reports whether Agenta can pass a model to an interactive worker.
func SupportsModel(provider string) bool { return agents[provider].model }

// SupportsProfile reports whether the worker can use a named native profile.
func SupportsProfile(provider string) bool { return agents[provider].profile }

// Efforts returns the effort values the adapter accepts. Availability within
// that set can vary by CLI version and selected model.
func Efforts(provider string) []string { return slices.Clone(agents[provider].efforts) }

// Args returns worker options to insert after the executable and before the
// existing managed arguments. Empty fields let the CLI use its native defaults.
func Args(provider, model, effort, profile string) ([]string, error) {
	options, ok := agents[provider]
	if !ok {
		return nil, fmt.Errorf("unknown worker agent %q", provider)
	}

	var args []string
	if model != "" {
		if !options.model {
			return nil, fmt.Errorf("worker agent %q does not support a model override", provider)
		}
		if len(model) > 256 || !utf8.ValidString(model) || strings.HasPrefix(model, "-") || strings.ContainsFunc(model, modelSeparator) {
			return nil, fmt.Errorf("invalid model for worker agent %q: use up to 256 bytes without whitespace or a leading dash", provider)
		}
		args = append(args, "--model", model)
	}
	if effort != "" {
		if options.effortFlag == "" {
			return nil, fmt.Errorf("worker agent %q does not support an effort override", provider)
		}
		if !slices.Contains(options.efforts, effort) {
			return nil, fmt.Errorf("invalid effort %q for worker agent %q: choose %s", effort, provider, strings.Join(options.efforts, ", "))
		}
		value := effort
		if options.effortFlag == "-c" {
			value = "model_reasoning_effort=" + strconv.Quote(effort)
		}
		args = append(args, options.effortFlag, value)
	}
	if profile != "" {
		if !options.profile {
			return nil, fmt.Errorf("worker agent %q does not support a named profile", provider)
		}
		if len(profile) > 256 || !profileName.MatchString(profile) {
			return nil, fmt.Errorf("invalid profile for worker agent %q: use up to 256 letters, digits, underscores, dots or hyphens, starting with a letter, digit or underscore", provider)
		}
		args = append(args, "--profile", profile)
	}
	return args, nil
}

func modelSeparator(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r)
}
