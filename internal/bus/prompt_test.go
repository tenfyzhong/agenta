package bus

import (
	"strings"
	"testing"
)

func TestManagedAntigravityUsesWorkerCLI(t *testing.T) {
	for _, provider := range []string{"agy", "antigravity"} {
		tr := team{Members: []*member{{Provider: provider, ID: "worker"}}}
		prompt := tr.prompt(message{ID: "m1", To: "worker", Kind: "task.assign"})
		if !strings.HasPrefix(prompt, "Agenta delivery m1.") || !strings.Contains(prompt, "agenta call receive") || strings.Contains(prompt, "Call the agenta tool") {
			t.Errorf("%s could invoke the desktop credential: %s", provider, prompt)
		}
	}
}
