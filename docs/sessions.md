# Collaborate with existing sessions

Agenta can connect already-open native agent sessions on the same machine,
including sessions using different providers, worktrees, or repositories.
Each session keeps its native CLI, conversation history, permissions, and
checkout. It exchanges the messages you choose to send.

## Find and connect sessions

Run these commands from each agent's existing session. A terminal without
a native conversation ID can supply a distinct `AGENTA_SESSION` instead.
Use the same session and workspace for subsequent calls.

```sh
agenta call session.register
agenta call session.list
```

Registration publishes the provider, label, and workspace to other local
Agenta sessions for one hour. Renew it with `session.register`, optionally
setting `listed_for_seconds` up to 86400. The listing expires even if the
native session stays open. Agenta cannot tell whether every listed provider
is ready to start a turn.

Use the peer's `session` identifier from `session.list` to send an
invitation. The peer explicitly accepts the link in its own session.

```sh
agenta call session.connect '{"to":"<peer-session>"}'
agenta call receive
agenta call session.accept '{"link":"<received-link>"}'
```

An invitation expires after 30 minutes. An accepted connection remains
available until either side closes it. Use an existing native CLI to read
or answer the message. Hosts with push support can receive a notification.
Other hosts can use the `watch_command` from the registration result or call
`receive` directly.

Run `wait` in the owning session and workspace. Listing a team does not
authorize another session to preview its inbox or suppress its notifications.
Streaming plugin watchers stay open for registered sessions even after all
tasks finish. Going offline ends an idle stream. A one-shot `wait` still
reports task completion independently of registration.

For example, ask the session in a backend repository to share the latest
published API contract while the receiving session works in a separate
frontend checkout.

```sh
agenta call session.send '{"link":"<link>","text":"Which pagination shape is published? Include the revision that defines it."}'
agenta call receive
agenta call session.send '{"link":"<link>","reply_to":"<received-message-id>","text":"Use the v2 contract at 372564e."}'
```

The recipient sees the incoming message and link. The sender can inspect the
sent message with `read` and the returned `local_ref`. Team Chat shows both
directions in the appropriate team. Use the reply target to keep related
messages in one thread. Repositories continue to use their own task, plan,
and integration lifecycles.

```sh
agenta call session.disconnect '{"link":"<link>"}'
agenta call session.register '{"offline":true}'
```

Going offline removes the listing and closes that session's open
connections. Closing withdraws unread messages but retains acknowledged
history.

## Transfer control of a team

The primary session can invite a registered session to take over a team.
This is separate from a messaging connection. The recipient accepts the
transfer from its own registered session.

```sh
agenta call team.transfer '{"to":"<successor-session>"}'
agenta call receive
agenta call team.claim '{"transfer":"<received-transfer>"}'
```

The recipient can now select the team when calling Agenta. Run these
commands from the same workspace and session where the recipient registered.
Replace the example team ID with the one returned by the claim. The selected
team's workspace remains the original checkout.

```sh
AGENTA_TEAM=g0123456789abcdef01234567 agenta call receive
AGENTA_TEAM=g0123456789abcdef01234567 agenta call read '{"ref":"team"}'
agenta wait --team g0123456789abcdef01234567
```

The old session loses its CLI control of the team when the recipient claims
it. The local user's Dashboard keeps its administrator controls.
If the former controller registers again with its own team, it receives a
fresh session ID. Earlier messages remain associated with the original team.
Existing workers, pending results, and task ownership stay with the team.
The successor's other team is still available through ordinary calls from
its own workspace with `AGENTA_TEAM` unset. To withdraw a pending transfer,
run `team.transfer` with `cancel` set to the transfer ID. Issuing a new
invitation revokes the previous invitation for that team.

The local Agenta daemon runs under one trusted OS account. Session messaging shares the text you send. Native conversations, plans,
files, Git branches, and approval controls remain scoped to their respective
sessions.
