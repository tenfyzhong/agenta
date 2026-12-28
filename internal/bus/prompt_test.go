package bus

import (
	"strings"
	"testing"
)

func TestManagedProvidersUseWorkerCLI(t *testing.T) {
	for _, provider := range []string{"agy", "antigravity", "codex", "claude", "opencode", "pi", "omp"} {
		tr := team{Members: []*member{{Provider: provider, ID: "worker"}}}
		prompt := tr.prompt(message{ID: "m1", To: "worker", Kind: "task.assign"})
		if provider == "codex" && (!strings.Contains(prompt, "Unix socket") || !strings.Contains(prompt, "request approval for the exact agenta call")) {
			t.Error("Codex assignment is missing guidance for restricted socket access")
		}
		if !strings.HasPrefix(prompt, "Agenta delivery m1.") || !strings.Contains(prompt, "agenta call receive") || strings.Contains(prompt, "Call the agenta tool") {
			t.Errorf("%s could invoke the desktop credential: %s", provider, prompt)
		}
	}
}
