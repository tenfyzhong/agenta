package options

import (
	"slices"
	"strings"
	"testing"
)

func TestArgsApplyNativeOptions(t *testing.T) {
	for _, tt := range []struct {
		provider, model, effort, profile string
		want                             []string
	}{
		{"codex", "gpt-6.2-sol", "high", "work", []string{"--model", "gpt-6.2-sol", "-c", `model_reasoning_effort="high"`, "--profile", "work"}},
		{"claude", "claude-sonnet", "high", "", []string{"--model", "claude-sonnet", "--effort", "high"}},
		{"agy", "gemini-4-argon", "max", "", []string{"--model", "gemini-4-argon", "--effort", "max"}},
		{"pi", "openai/gpt-6.2-sol", "off", "", []string{"--model", "openai/gpt-6.2-sol", "--thinking", "off"}},
		{"omp", "openai/gpt-6.2-sol", "auto", "work", []string{"--model", "openai/gpt-6.2-sol", "--thinking", "auto", "--profile", "work"}},
		{"agy", "", "none", "", []string{"--effort", "none"}},
		{"claude", "sonnet", "", "", []string{"--model", "sonnet"}},
		{"codex", "", "persistent", "", []string{"-c", `model_reasoning_effort="persistent"`}},
		{"agy", "gemini-4-argon", "", "", []string{"--model", "gemini-4-argon"}},
	} {
		t.Run(tt.provider+"/"+tt.effort, func(t *testing.T) {
			got, err := Args(tt.provider, tt.model, tt.effort, tt.profile)
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("Args() = %q, %v, want %q", got, err, tt.want)
			}
		})
	}
}

func TestArgsKeepNativeDefaults(t *testing.T) {
	for _, provider := range []string{"codex", "claude", "agy", "pi", "omp", "opencode"} {
		t.Run(provider, func(t *testing.T) {
			got, err := Args(provider, "", "", "")
			if err != nil || len(got) != 0 {
				t.Fatalf("Args() = %q, %v, want no arguments", got, err)
			}
		})
	}
}

func TestArgsRejectUnsupportedOrInvalidOptions(t *testing.T) {
	for _, tt := range []struct {
		provider, model, effort, profile, field string
	}{
		{"gemini", "", "", "", "agent"},
		{"codex", strings.Repeat("x", 257), "", "", "model"},
		{"codex", "", "", strings.Repeat("x", 257), "profile"},
		{"opencode", "openai/gpt-6.2-sol", "", "", "model"},
		{"opencode", "", "high", "", "effort"},
		{"opencode", "", "", "work", "profile"},
		{"claude", "", "", "work", "profile"},
		{"agy", "", "", "work", "profile"},
		{"pi", "", "", "work", "profile"},
		{"codex", "--profile", "", "", "model"},
		{"agy", "gemini\x00invalid", "", "", "model"},
		{"omp", "something\n--another-option", "", "", "model"},
		{"pi", " model-name ", "", "", "model"},
		{"codex", "", " unknown ", "", "effort"},
		{"codex", "", "bogus", "", "effort"},
		{"claude", "", "unknown", "", "effort"},
		{"agy", "", "off", "", "effort"},
		{"pi", "", "auto", "", "effort"},
		{"codex", "", "", "../work", "profile"},
		{"omp", "", "", "a/b", "profile"},
		{"codex", "", "", "--model", "profile"},
	} {
		t.Run(tt.provider+"/"+tt.field, func(t *testing.T) {
			if got, err := Args(tt.provider, tt.model, tt.effort, tt.profile); len(got) != 0 || err == nil || !strings.Contains(err.Error(), tt.field) {
				t.Fatalf("Args() = %q, %v, want %s error", got, err, tt.field)
			}
		})
	}
}

func TestOptionDiscoveryMatchesArgs(t *testing.T) {
	for _, tt := range []struct {
		provider       string
		model, profile bool
	}{
		{"codex", true, true},
		{"claude", true, false},
		{"agy", true, false},
		{"pi", true, false},
		{"omp", true, true},
		{"opencode", false, false},
		{"missing", false, false},
	} {
		t.Run(tt.provider, func(t *testing.T) {
			if SupportsModel(tt.provider) != tt.model || SupportsProfile(tt.provider) != tt.profile {
				t.Fatalf("model=%v, profile=%v, want %v, %v", SupportsModel(tt.provider), SupportsProfile(tt.provider), tt.model, tt.profile)
			}
			efforts := Efforts(tt.provider)
			if (len(efforts) != 0) != tt.model {
				t.Fatalf("Efforts() = %q", efforts)
			}
			for _, effort := range efforts {
				if _, err := Args(tt.provider, "", effort, ""); err != nil {
					t.Errorf("advertised %s effort %q is invalid: %v", tt.provider, effort, err)
				}
			}
			if len(efforts) > 0 {
				efforts[0] = "mutation"
				if Efforts(tt.provider)[0] == "mutation" {
					t.Fatal("Efforts returned mutable shared state")
				}
			}
		})
	}
}
