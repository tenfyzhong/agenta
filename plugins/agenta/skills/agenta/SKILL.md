---
name: agenta
description: Delegate tasks to agy (Antigravity), Codex, Claude Code, OpenCode, Pi, OMP, or an agent team.
---

# Agenta

Use Agenta CLI for delegation. Preserve the requested agent, workspace and conversation. Do not launch delegated agents directly.

- Read-only task — `agenta help delegate`
- Implementation — `agenta help plan`. Keep the verbatim request in `sources/`, task excerpts in `sources/scoped/` and full audits in `sources/reference/`. Map requirements to task `checks` and collect the independent review.
- Parallel or dependent tasks — `agenta help team`
- Resume or inspect work — `agenta help receive`
- Gather results — `agenta help collect`
- Managed worker — `agenta call receive` or its restricted CLI bridge

Load only the current topic and follow the returned `wake_mode` and `next` instructions without polling loops. Verify results before reporting completion.
