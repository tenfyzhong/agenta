---
name: agenta
description: Delegate tasks to agy (Antigravity), Codex, Claude Code, OpenCode, Pi, OMP, or an agent team.
---

# Agenta

Delegate only via Agenta CLI. Keep the requested agent, workspace and conversation.

- Read-only task — `agenta help delegate`
- Implementation — `agenta help plan`. Put verbatim request in `sources/`, excerpts in `sources/scoped/`, audits in `sources/reference/`. Map `checks` and collect review.
- Until LGTM — delegate with `review_loop: {"mode":"until_pass"}` and `reviewer`.
- Discuss (1v1 or multi) — `agenta help discuss`
- Parallel or dependent tasks — `agenta help team`
- Resume — `agenta help receive`
- Results — `agenta help collect`
- Managed worker — `agenta call receive` or its restricted CLI bridge

Load only the relevant topic. Follow `wake_mode` and `next` without polling. Verify results.
