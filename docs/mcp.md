# Use Agenta from a desktop agent

Agenta exposes one tool named `agenta` over Streamable HTTP. All clients use
the same local service. Start with the [configuration examples](../README.md#configure-mcp).

## Start and stop

1. Run `agenta mcp config` from your workspace. It starts the service if
   needed and prints JSON with a `url` and `token`.
2. Set the app's entire Agenta entry to the HTTP example. Send the token in
   the `Authorization: Bearer` header and reload the app's MCP settings.
3. After a reboot, run `agenta start` before connecting. This prints the
   active URL and keeps existing credentials. Use `agenta serve` to run
   the same service in the foreground.
4. Run `agenta stop` to stop the service. HTTP clients must reconnect after
   a restart. Local CLI calls may start the service again.

The default URL is `http://127.0.0.1:17872/mcp`. Keep the numeric loopback
address. Agenta validates the host and any supplied origin. To change the
port, set `AGENTA_MCP_PORT` before service startup, use the same value for
future launches and update client URLs. Use a different port for each
concurrent Agenta data directory. Port `0` selects a temporary port for tests.

## Credentials

Each `agenta mcp config` invocation issues a separate workspace credential.
Keep it in private client settings or an environment variable. Agenta stores
only its digest. Run `agenta mcp revoke` from that directory to revoke all
desktop tokens for the workspace. Further requests on existing connections
also require a valid credential. Issue fresh tokens to trusted clients after
revocation.

Anyone holding the token can act as a parent within its workspace. Thread
IDs separate conversations and do not provide access control. Only give
the token to trusted clients. Managed workers receive their own credentials.
The local control socket handles provisioning and shutdown.

## Codex App

Use the [Codex configuration example](../README.md#codex-app-or-cli) in a
trusted project's `.codex/config.toml`. Make sure the process launching
Codex provides `AGENTA_MCP_TOKEN`. A GUI app may have a different environment
from the terminal. Keep the same server name and bearer environment setting
across configuration layers. Avoid static Authorization headers, which
managed workers could inherit. Restart Codex after changing its environment.

## Antigravity App

Merge the [Antigravity configuration example](../README.md#antigravity-app-or-cli)
into the private global settings. This binds all clients using that entry
to one workspace. Keep the file readable only by its owner. Restart the
server from the MCP Servers panel. See [managed Antigravity workers](native.md#antigravity-cli)
before using the CLI as a child.

## Workspace and conversation

- Run provisioning and the service with the same [Agenta directories](usage.md#data-and-configuration). Check the resolved paths with `agenta paths`.
- The token is bound to the canonical working directory at provisioning time. Set `AGENTA_WORKSPACE` when provisioning from another directory. Changing projects in the app does not change the token's scope.
- A new desktop team starts its first worker in a dedicated Rex session. You can close the terminal where you issued the token.
- A host thread ID takes precedence. For clients without thread IDs, set `AGENTA_SESSION` during provisioning to resume a named conversation across connections. Otherwise each MCP session starts a separate team. Idle sessions expire after one hour.
- If a client reuses one connection for multiple conversations without supplying thread IDs, give each conversation its own client entry and a distinct session name.

## Call the tool

Ask the agent to use Agenta to delegate a task to a configured CLI agent. A
`delegate` call defaults to read-only. For implementation, first call
`{"method":"help","params":{"topic":"plan"}}` on the same tool.
Use `mode: "write"` with an approved `plan_ref` after
[reviewing the shared plan](plans.md). A missing plan returns
`plan_required` with instructions before any worker starts.

```json
{
  "method": "delegate",
  "params": {
    "agent": "codex",
    "task": "Locate and summarize the tests for configuration loading."
  }
}
```

Use `send` with `{to, text}` to message a worker. Use `receive` to collect replies
and `read` with `{ref}` to retrieve referenced content. Call `help` for more
operations. Omit `params` for the default `receive` or `help` call, or pass
`{wait_ms}` or `{topic}` respectively.
