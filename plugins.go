// Package agenta embeds the same plugin distribution used by native installers.
package agenta

import "embed"

//go:embed .agents/plugins/marketplace.json .claude-plugin/marketplace.json package.json
//go:embed plugins/agenta/.antigravity-plugin/plugin.json plugins/agenta/.claude-plugin/plugin.json plugins/agenta/.codex-plugin/plugin.json
//go:embed plugins/agenta/*.json plugins/agenta/*.mjs plugins/agenta/extensions plugins/agenta/hooks plugins/agenta/opencode plugins/agenta/skills plugins/agenta/workers
var PluginFiles embed.FS

//go:embed plugins/agenta/hooks/worker.sh
var WorkerHook string

//go:embed plugins/agenta/skills/agenta/SKILL.md
var Skill []byte
