---
name: agenta
description: Coordinate native Codex, Claude Code, agy (Antigravity), OpenCode, Pi and OMP sessions.
---

# Agenta

Use Agenta CLI. Keep the requested agent, workspace and conversation.

- Read tasks — `agenta help delegate`
- Write — `agenta help plan`. Keep requests in `sources/`, excerpts in `sources/scoped/`, audits in `sources/reference/`. Map `checks` and collect review.
- Until LGTM — `review_loop: {"mode":"until_pass"}` with `reviewer` or `reviewers`.
- Existing branch — `agenta help review.start`, then `review.submit` and `review.status`.
- Discuss — `agenta help discuss`
- Dependencies — `agenta help team`
- Sessions, handoffs, questions and limits — `agenta help collaborate`
- Resume — `agenta help receive`
- Results — `agenta help collect`
- Worker — `agenta call receive` or its CLI bridge

Follow `wake_mode` and `next` without polling. Verify results.
