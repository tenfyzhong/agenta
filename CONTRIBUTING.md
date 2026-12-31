# Contributing to Agenta

## Build from source

Use Git, Go 1.25 or later and Make on macOS or Linux. Install Node.js 24,
Ruby, tar, gzip, Bash, Zsh and Fish for the full test suite. The completion
tests skip shells that are absent from `PATH`.

```sh
git clone https://github.com/tenfyzhong/agenta.git
cd agenta
make build
./bin/agenta version
```

`make build` writes `bin/agenta` and leaves your installed version alone.
Local builds report `<tag>+dev.<commit>`, for example `0.1.1+dev.04d54834bb62`.
The base is the highest stable version reachable from `HEAD`, without a
leading `v`. The suffix identifies the current commit with 12 hex digits.
Without a reachable release tag the base is `0.0.0`. A source archive
without Git metadata reports `dev`.
Use `OUTPUT` to change the destination or `VERSION` to set the version string.
Run `make help` to see the available targets.

## Try a local build with Homebrew

Run these commands from the checkout to install the local build.

```sh
brew tap tenfyzhong/tap
make update VERSION=local
brew list --versions agenta
agenta version
agenta paths
```

When switching between a local build and a release, run `agenta stop`.
The next delegation starts the daemon from the new executable.
Run `agenta install --dry-run` to preview plugin installation.

Both `make install` and `make update` default to `VERSION=local`. Homebrew
installs the built executable into the Cellar and links it under its own
prefix. The keg name uses `0.0.0-local.<digest>`. Run `agenta --version`
to see the release tag and commit used for the build.
Identical builds reuse the same keg. If another copy shadows the Homebrew
link, check `type -a agenta` before moving the older executable.

| Command | Effect |
| --- | --- |
| `make install VERSION=stable` | Install the latest release from the [tap](https://github.com/tenfyzhong/homebrew-tap) after the first formula update merges. |
| `make update VERSION=head` | Fetch and build the latest `main` branch. |
| `make switch VERSION=local` | Link an installed local build. Also accepts `stable` or `head`. |
| `make plugin` | Install the Agenta plugin from the current branch on GitHub. Push the branch first. See the [plugin guide](docs/plugins.md). |
| `make uninstall` | Uninstall through Homebrew. Agenta configuration and data remain in place. |

## Run the tests

```sh
make check
```

This target checks formatting, runs `go vet` and Go tests with the race
detector, and exercises extensions, Homebrew installation logic and release
packaging with Node.js. For a narrower check, run a package or test file
directly.

```sh
go test -race ./internal/bus
node --test internal/adapter/extensions/lifecycle_test.mjs
```

Pull requests run the same checks on Linux and macOS. The default integration
test exercises the local daemon, native worker launch, shared plan retrieval
and result delivery with isolated Rex and Codex substitutes. A separate Linux job
loads extensions in pinned Pi, OMP and OpenCode CLIs without model inference.

### Run the model-free end-to-end tests

Run `make e2e` to reproduce the required `E2E (model-free)` check on pull
requests. It builds Agenta and runs the tests without cached results. The
suite uses temporary homes and Git repositories and runs the real CLI and
daemon over a private Unix socket. Local executables stand in for Rex and
the six provider CLIs. No model requests, account credentials or agent
installations are needed.

To verify sandbox selection with an installed Codex CLI, run
`AGENTA_CODEX_INTEGRATION=1 go test ./cmd/agenta -run '^TestCodexAppServerWorker$' -count=1`.
The test uses isolated Codex settings and the app server to compare hook
hashes across install paths, verify read and write policies, and run
`agenta call receive` and `agenta call block`
under a policy that permits local socket access. It requires no model turn.

| Area | Scenarios |
| --- | --- |
| Daemon and plugins | On-demand startup, idle shutdown, restart, status, install preview, repeat installation and removal, workspace and thread isolation |
| Delegation | Codex, Claude, Antigravity, Pi, OMP and OpenCode launch, role and worker selection, overrides, nested delegation and permission limits |
| Messages | Private notes, task discussions, replies, decisions, filtered and paginated delivery, acknowledgement, request replay across restarts |
| Scheduling | Priorities, dependency cycles, queue reuse, hold and release, pause and resume, cancellation, retry after blocks, failures and worker exit |
| Plans and results | Approval, revision history, reassignment, paginated reads, stale hooks, explicit review, publishing changed inputs and refreshing dependents |
| Git | Read baselines, protected branches, worktree isolation, sign-off, parallel and nested writes, downstream synchronization, dirty targets and conflict recovery |
| Dashboard | Automatic opening, worker and team state, review progress, cancellation, history and access restrictions |

A full `TestCollaborationEndToEnd` run compares successful calls with the
public methods listed by `agenta help`. Add a scenario when introducing
a method. To reproduce one failure, select the subtest by name.

```sh
go test -count=1 -v -run '^TestCollaborationEndToEnd$/^parallelWrites$' ./cmd/agenta
```

Use the installed-tool checks below for a real Rex server and native
extension loading.

### Test against installed tools

The Rex delegation tests use an isolated server, temporary shell startup
files, and stand-ins for Codex, Antigravity and Node. Install Fish to exercise
function autoloading and wrapper precedence. Shell-specific tests skip missing shells.
The isolated tests check the live dashboard, cross-tab worker focus and
worker delivery after closing the dashboard. They also verify automatic
worker exit after a Stop hook or an explicit `complete` call. They do not
require a GUI client. Run `lua examples/rex/dashboard-test.lua` separately to test the
optional Rex shortcut.
The native tests load the installed Codex, Claude Code, OpenCode, Pi and OMP
integrations. These checks do not run model inference.

```sh
env AGENTA_REX_INTEGRATION=1 AGENTA_TEST_NATIVE=1 go test -race -count=1 ./...
env AGENTA_TEST_NATIVE=1 node --test internal/adapter/extensions/native_smoke_test.mjs
```

## Submit a change

Work on a branch from `main`. Include a regression test for behavior changes
and update the relevant [usage guide](docs/usage.md) sections. Run
`make check` and `git diff --check`, sign off commits with `git commit -s`,
and open a pull request against `main`. Describe the behavior and the checks
you ran. Mention any optional integrations you could not exercise.

## Package a release locally

```sh
make release TAG=1.2.3
```

This produces archives and checksums under `dist/` without publishing a
release. The release workflow also builds native Homebrew bottles for macOS
arm64, Linux arm64 and Linux x86-64. See [Releasing Agenta](docs/releasing.md)
for tag requirements, bottle checks, tap updates and retries.
