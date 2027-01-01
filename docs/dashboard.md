# Watch an Agenta team

In a new Rex team session, Agenta creates **Agenta Dashboard** first
and the worker tab second in a single request. Rex focuses the worker.

In an existing session, Agenta opens or reuses the team's dashboard before
starting the first worker. Existing tabs keep their positions and focus.
If the worker [shares the caller's tab](#worker-panes), that tab can
precede the dashboard.

Press `Esc` or `q` to go back one level. From the team list, either key
closes the dashboard. Press Ctrl+D or Ctrl+C to exit immediately from any
view. Workers continue running, and you can reopen the dashboard at any time.

When the last worker exits in a standard task team, Agenta briefly waits for
Rex to remove exited panes and then closes the team's automatic dashboard.
Teams that include proposal discussions (`discuss.*`) skip automatic dashboard
and session cleanup so the dashboard and team tab remain open for inspecting
conversation history and continuing follow-up rounds. The Rex desktop
app can close the selected session when its last tab exits. Background
sessions and sessions without a desktop client can stay open. After one
second, Agenta checks the session again and removes it only if no tabs or
detached blocks remain. Starting another worker cancels that check. Your
other terminals and dashboards opened by hand stay open.

Agenta reopens the team dashboard before the next worker starts. Use
`agenta dashboard --all` to browse saved results after the session closes.

## Find a team

Run these commands as the local user in a regular shell. The interactive
dashboard starts the daemon on demand, including when opening past teams.
The `status` commands report existing state and leave a stopped daemon stopped.

```sh
agenta dashboard
agenta dashboard --all
agenta status --all
agenta dashboard --team <team-id>
agenta status --team <team-id> --json
```

The default dashboard looks for one active team matching the originating Rex
pane, then the Rex session, then the workspace. It skips pane matching when
the inherited block no longer resolves to a session. It opens the team picker when
it cannot find a unique match. Teams with running, waiting, or blocked tasks
are active. In the picker, press `h` to show current and past teams, including
completed, cancelled, and failed teams. Press `h` again to show active teams.
Use `--all` to start in the history view. Use `--team` with a full team ID
to open a specific team, including one whose worker panes have closed.
Both lists update automatically as teams start, make progress and finish.
The selection stays on the same team while it matches the current filter
and search. In the picker, `l`, `o` and Enter all open the selected team.

The top line reads **Agenta / Active teams** or **Agenta / All teams**.
The column headings stay on the next line as you scroll and remain visible
when there are no active teams. **Team title** describes the work of each
team, so two teams from the same conversation can have different labels.
The root agent supplies `team_title` when it first delegates work.
Without a team title, the dashboard uses the first task's public title,
then the main conversation title. It never excerpts private instructions
or sends task data to a model.

**Main agent** identifies the client that created the team, such as Codex or
Antigravity. **Session** shows the main conversation ID. Its column expands
to fit the longest ID across both views, moving **ID** and **Progress** to
the right. If a session ID is too long for the column, select the team to
see its full session ID below the list.

Press Enter to open a team. Every team opens directly into its unified **Chat**
IM stream showing all back-and-forth communication—`delegate` prompts and
results, direct peer/root `send`/`reply` messages, `discuss.*` topics,
guidance and turns, plus live `Working…` / `Queued…` / `Awaiting Reply`
bubbles—in chronological order. Message bodies in **Chat**, **Discussion
Chatroom**, and **Markdown Preview** render formatted terminal Markdown
(headings, bold/italic/strikethrough, inline code, fenced code blocks, lists,
task checklists, blockquotes, links, horizontal rules, and aligned box-drawing
tables) as well as embedded ```` ```mermaid ```` diagrams (`flowchart`/`graph`,
`sequenceDiagram`, `stateDiagram`, `classDiagram`, and `erDiagram`, with safe
framed fallback for other diagram types). Snapshots return the latest 500
historical messages (separate from active status bubbles); scroll to the top or
press `O` to load older pages on demand without losing your viewport position,
and press `/` to search across loaded history. On wide terminals, a compact left
sidebar lists live workers and task progress alongside the IM stream. Press
`Tab` (or `Shift+Tab`) to cycle between **Chat**, **Tasks**, and **Workers**.

The header and `agenta status --team <team-id>`
label both **Team title** and **Main session title**, even when they match.
The team title follows the same fallback rules as the picker. The main
session title shows the saved conversation name or `—` if unavailable.

The header also shows the full **Team ID**, **Main agent**, **Main session ID**,
creation time and progress. The main session ID belongs to the conversation
that created the team. The workers can run in a different Rex session.

The header also shows **Finished** for past teams and when you open a team
from the history view. Timestamps in the team view include the date and
seconds. Long IDs move to a separate line when needed.

The task table shows the task, status, assigned worker and elapsed time.
The worker table shows each worker and its task, model and activity.
Column headings stay visible while you scroll. Narrow windows hide optional
columns and show one table at a time. Press Tab to cycle between Chat, Tasks
and Workers.

See [Native conversations](#native-conversations) for ID and title lookup.

The team list shows **Created** in local time, starting when the team's first
task was created. Press `h` to also see **Finished**, when all tasks finished,
failed or were cancelled. Reopening a team clears its finish time. A dash
(`—`) means the team is still active or the timestamp was never recorded.

Wide terminals show the full date and time down to the second. Smaller
windows use `MM-DD HH:MM`. Below 80 columns, the main agent and session
appear below the list for the selected team. Narrower windows hide Finished,
then Created and the team ID. Long names are shortened to keep columns aligned.
The last line always shows the shortcuts for the current view.

`agenta status` reports daemon state. For a team snapshot, use `--team`
with the full ID from `agenta status --all`. With `--json`, a single team
returns an object with `team`, `tasks`, `workers` and `events`.
`agenta status --all --json` returns an array of team summaries. Each summary
includes `team_title` for the team (or the first task's public title),
and `title`, `main_agent` and `main_session` for the main conversation.
The `session` field is the workers' Rex session, used for navigation. The
workspace directory remains available as `directory` in JSON.

## Worker panes

Rex tiles up to four panes per tab, counting the parent pane if it shares the
tab. The second pane opens to the right. The third opens below the left pane
and the fourth below the right pane. A fifth pane opens a new tab in the
background. For a follow-up after a worker exits, delegate to the same queue.

If panes close during a split, Agenta checks the layout after each rejected
target. It tries up to three distinct targets in that tab and can open a
background tab in the same session. If Rex confirms the team session has
closed, Agenta creates a replacement.
It never repeats a launch after a timeout.

Opening a worker in the same tab only changes pane focus. To switch tabs,
Agenta first uses the originating Rex client. If a window disappears while
that client is still connected, the dashboard reports the error. If Rex
confirms that the client has gone away, Agenta checks which client owns
the dashboard pane. Without an owner it can select a window automatically
only when a single connected app is attached to the team session.

## Native conversations

Agenta uses the conversation identity available to the calling CLI.
Codex can supply its thread ID, and native plugins can supply their
session ID and name. When an ID is available Agenta can look up its
saved title.

| Client | Local source for the native ID and title |
| --- | --- |
| Codex App and CLI | Codex thread ID, saved `name` in `state_5.sqlite` and rollout records |
| Antigravity App and CLI | Conversation directory, `transcript_full.jsonl` and `conversation_summaries.db` |
| Pi | Session header and `session_info` entries in the session log |
| OMP | Session header, saved title and `title_change` entries in the session log |
| OpenCode v2 | Session and tool records in `opencode.db` |
| Claude Code | Project session logs, custom titles and AI-generated titles |

When the ID is missing, Agenta can look for a successful CLI delegation
receipt in a client's saved sessions. The receipt must match the team work.
A directory or timestamp alone cannot identify a conversation. An ambiguous
match leaves the native ID unknown. The dashboard can still show a named
`AGENTA_SESSION` or originating Rex block as a fallback.

Lookup runs on dashboard and status reads. Results are cached in memory
and refreshed, so names and IDs may appear after the client saves its log.
The daemon needs read access to the local client's session data. No
conversation hook is required. Agenta never uses the first prompt as a
title. If there is no saved name, the root can provide `session_title`
on delegation. Missing fields appear as `—`. Native title changes leave
the team label and Rex session name intact.

## Navigate

Use Vim motions in the team, task and worker lists and on scrolling pages.
For example, type `5j` to move down five rows or `12G` to jump to the twelfth
row. Counts refer to the filtered list. Press Esc to cancel a pending count
or the first `g` of a command.

| Key | Action |
| --- | --- |
| `j` / `k`, down / up | Move the selection or scroll down / up (pauses live tail in Chat) |
| `J` / `K` or `]` / `[` | Jump to the next / previous message card in Chat or Discussion Chatroom |
| `Space` / `z` / Click | Collapse or expand the selected (or clicked) message card in Chat or Discussion Chatroom |
| `gg` / `G`, Home / End | Jump to the first / last row (`G` snaps back to live tail in Chat) |
| `Ctrl+F` / `Ctrl+B`, Page Down / Page Up | Move forward / backward one visible page |
| `l` or `o` | Open a team or inspect the selected task or worker |
| `h` | Go back one level inside a team. In the team list, toggle history. |
| `Tab` / `Shift+Tab` | Cycle between Chat (IM stream), Tasks and Workers |
| `Enter` | Open the selected team, open full message preview in Chat, or focus the selected worker's Rex pane in Tasks/Workers |
| `x` | Open actions for the selected message, discussion, task, or worker |
| `f` / `R` in Chat | Toggle full inline excerpts vs compact summaries (`f`), or retry failed/deferred previews (`R`) |
| `p` / `r` | Browse team documents / published results |
| `Enter` or click in the file list | Preview the selected Markdown file. Press `q` to return to the list |
| `p` in a preview | Open the previewed document or result read-only in your default editor |
| `d` | Inspect a task or worker, including reasons, plan link, timestamps and available results |
| `g` | Show task dependencies after a short pause for a possible second `g` |
| `e` | Show the latest 200 events, newest first |
| `b` | Filter tasks that need attention, including failed and held tasks |
| `/` | Filter the team list or the task and worker lists. Press Enter to keep the filter. |
| `n` / `N` | Cycle forward / backward through matches in the filtered list |
| `/` then `Esc` | Clear an applied filter |
| `a` | Choose a different team |
| `?` | Show help |
| `Esc` or `q` | Return from a detail, graph, event or help page to the team overview. From the overview, return to the team list. From the list, exit. |
| `Ctrl+D` or `Ctrl+C` | Exit immediately, including during search |

Team search matches team and conversation titles, team ID, main agent and
main session ID. It respects the history setting. Returning from a team
restores the filtered list and selection when the team still matches.
While editing a search, `Esc` clears the filter and closes the search box.
Typing in the search box inserts text, including `q` and `gg`.

Rex navigation targets the worker's current pane by ID. A worker can
already be on a later assignment. Check the task details for the current
assignment. If the pane closed or left the team session, the dashboard
stays open. Switching to a worker in another Rex tab or session requires
**Remote Control** to be enabled in Rex under **Settings > General**. Use
Rex's tab switcher to return to the dashboard.

Press `p` for Documents, including implementation plans, discussion transcripts,
task instructions, sections, drafts and historical approvals. Press `r` for Results.
Press `c` for Discussions to inspect multi-agent proposal debates, round progress,
and participant stance matrices; press Enter on a discussion to open its live
**Discussion Chatroom** timeline (with horizontal dividers between turns; press
`Space`, `z`, or click a card to fold/unfold it, `J`/`K` to jump cards, `f` to
toggle full/compact bodies, `s` for the compiled summary preview, `p` to open
the latest compiled discussion document—summary, latest round transcript, or
topic—in your editor, `r` for Results, `G` for live tail, and `R` to retry
failed or deferred previews). Long
messages in the timeline show a bounded inline excerpt; switch to `r` (Results)
to inspect any participant turn's full untruncated output, or press `q` then
`p` (Documents) to inspect full topic, steering guidance, and transcript files.
Published reports remain available after workers exit.
Use `/` to filter by title, filename, reference, batch or status. Select
a file with `j` and `k`, then press Enter or click the file to preview it.
Press `Esc` or `q` to return to the same selection.

In either preview, press `p` to open a read-only copy in your default editor
(`$VISUAL` or `$EDITOR`, falling back to your login shell's editor or a
standard terminal viewer). Clicking a `Plan` or `Assignment` link in task
or worker details opens the editor directly. The original file is never modified.

For an automatic review loop, select the write task to see the current
round, reviewer and previous verdicts with commit prefixes and report refs.
The attention filter includes paused loops. Inspect the write task with
`agenta call read` before using `resume`.

Dashboard updates carry document metadata. A preview reads and checks the
selected local file only when opened. Viewing it does not confirm a worker
read or acknowledge a result on behalf of the parent.

### Open the dashboard with a shortcut

Press your prefix followed by `a` to switch to the dashboard. If there is
no dashboard in the session, the shortcut creates and selects a new tab.
For a Ctrl+S prefix, press Ctrl+S, release, then press A without Shift.

If you use rexpack, install [rex-agenta](https://github.com/tenfyzhong/rex-agenta)
and skip the standalone script below. Loading both registers the shortcut twice.

For a standalone setup with `prefix` and `terminal_prefix` modes,
load [dashboard.lua](../examples/rex/dashboard.lua)
from your Rex `init.lua` after defining the modes. Use an absolute path to
the example or a local copy. Set the `agenta` variable in the file to the
executable's absolute path if the Rex server cannot find it.

```lua
dofile("/absolute/path/to/examples/rex/dashboard.lua")
```

Remove the `dofile` line and reload Rex to remove the standalone shortcut.
To disable automatic tabs, set [`dashboard = false`](usage.md#data-and-configuration)
in the user configuration and run `agenta stop`. The next start applies the
change.

## Read the numbers

Team and worker details show reported tokens and cost. A partial sum
includes the number of assignments with unknown values. The title identifies
an exhausted [dispatch budget](limits.md). Existing turns can finish.

**Progress** counts tasks in `done` without a hold. The denominator excludes
cancelled tasks and includes failed tasks. For example, two completed tasks,
one failed task and one cancelled task give **2/3 done**. An entirely
cancelled team shows **Cancelled**. The delegating agent can cancel a task.
Cancellation also stops unfinished children of that execution.
**Finished** records when all tasks have reached a final state, even if
some failed or were cancelled.

Adding tasks can lower the percentage. A retry reuses the task. A write
under review, waiting for integration or being rebased counts as unfinished
until integration succeeds.
If an upstream result changes, a completed task held for refresh counts as
blocked until its replacement is ready. Elapsed time runs from task start
through review and integration, including time spent waiting.

Task status comes from the scheduler. Worker activity comes from the
provider's lifecycle hooks. A worker can finish a turn while a write is
still awaiting integration. The live viewer also checks Rex program
status for online workers. A **Rex blocked** notice can mean the terminal
needs input even when the scheduler still shows a running task. Missing
terminal reports show as unknown. The dashboard follows Agenta workers,
including nested delegations. Agents started privately inside a provider
are visible through that provider's own interface.

The daemon wakes the viewer on committed changes. When idle, the team
list refreshes every two seconds to pick up native session metadata.
A single team's watch renews after 25 seconds. During a disconnect the
viewer keeps the last snapshot and reconnects automatically. Times are
Unix seconds in JSON. Zero and a dash in the UI denote unknown times,
including older records. The event history starts when the upgraded
daemon observes a change.

## Act from the Dashboard

Press `x` to open actions for the current selection. Choose an action with
`j`/`k` and Enter. For a question, reply, or discussion guidance, type the
message and press Enter to review it. Use Alt+Enter for line breaks. Review
the target and press `y` to confirm. Press Esc to close without submitting.
If the connection drops during submission, retry the confirmed request with
`y`. The same request records at most one action.

- From Chat, select a message addressed to the main agent to reply in its
  thread. This includes messages from a connected local session. Use Workers
  to ask a worker a new question. Chat shows the question's delivery or reply
  status next to its author. Teams with unread session messages or pending
  invitations appear in the active list even before their first task.
  Expired and resolved invitations remain in chat history.
- From a discussion waiting for input or stopped at its round limit or
  consensus, send guidance to continue the discussion.
- From Tasks, pause, resume or retry an eligible task, or accept a review.
  An accepted write may enter Git integration. The broker applies the same
  review and integration checks it uses for CLI calls.
- From Workers, hold or release a worker that reports to the main agent.
  Choose **Return control to Agenta** once the manual turn has ended to enable
  automatic handoffs again. Enter still opens the original terminal.

The broker checks that the confirmed target still matches the selected
version. If it changed, reopen the menu and review the new state. Each
successful action appears in the event history and the main agent's inbox.
Opening or reading the Dashboard leaves messages unread.

The private Unix socket serves the Dashboard to the trusted local account.
Worker credentials do not grant access to Dashboard operations. The
Dashboard acts with the current main agent's scope for the selected team.
Treat the view as private because it can include project paths, task titles,
messages and results.
