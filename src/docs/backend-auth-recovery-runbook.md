# Agent backend-auth failure — recovery runbook

An agent whose model backend will not authenticate produces no output, so it
never shows up as a failing task — only as silence. Hive tracks this per agent
as `backend_auth` (see the
[health canary](fleet-health.md#agent-backend-auth-health-canary-6558)) and
rolls it up per hive as `auth_health`. This runbook is the response path for
those signals, including a fleet report that names the `backend-auth`
component.

## 1. Detect and size the impact

`/api/status` needs the dashboard token on a hive that has one
([`HIVE_DASHBOARD_TOKEN`](env-vars.md#generating-and-rotating-hive_dashboard_token)
or `dashboard.auth_token`); without it the request is refused.

```bash
curl -s -H "Authorization: Bearer $HIVE_DASHBOARD_TOKEN" http://<dashboard>/api/status \
  | jq '.agents[] | select(.backendAuthStatus) | {name, backendAuthStatus, backendAuthSince, backendAuthLastError, backendAuthRefreshable}'
```

Agents that are `ok` are omitted from those fields. `backendAuthRefreshable`
is present only for Claude agents: `true` means the credential on disk still
has a live access token or refresh grant (`claude.HasUsableToken`), so a CLI
restart heals it; `false` means a human must log in.

For the per-provider view, read the `providers` block (the same block the hub
heartbeat carries, see
[provider auth vs availability](fleet-health.md#provider-auth-vs-availability-12611)):

```bash
curl -s -H "Authorization: Bearer $HIVE_DASHBOARD_TOKEN" http://<dashboard>/api/status | jq '.providers'
```

`auth_state` tells you whether to log in; `availability_state` tells you
whether the provider is serving. A provider that is `needs-login` with
availability `unknown` is an auth problem; one that is `usable` but
`unavailable` or `quota-exhausted` is not, and a login will not fix it.

Then size it:

| What you see | Impact | Urgency |
|---|---|---|
| One agent, `backendAuthSince` minutes old | That lane is paused; others are unaffected | Check within the hour |
| Some agents (`auth_health: degraded`) | Reduced throughput | Same day |
| Every enabled agent (`auth_health: down`, red row on `/fleet`) | Fleet is producing nothing; the owner gets one Slack DM | Now |

A fleet report with a count of 1 and `self-recovered: no` means one agent was
failing when the report was built, not that the fleet is down. Confirm with the
command above before treating it as an outage; if every agent is `ok`, it
recovered and no action is needed.

## 2. Pick the remedy by status

| `backendAuthStatus` | First action |
|---|---|
| `unlicensed` | Check the seat at <https://github.com/settings/copilot>. If it is active, the hive is presenting a token the account no longer owns: follow the `/login` recovery in [troubleshooting.md](troubleshooting.md). |
| `token-expired` | For Claude with an operator setup token, replace it as described below; dashboard `/login` does not override it. Otherwise, if `backendAuthRefreshable` is `true` (provider `auth_state: refreshable`), restart the affected agents so Claude Code redeems the refresh grant. If not, run `/login` in any agent's Terminal with a licensed identity and wait about 30 seconds for the reconciler. |
| `revoked` | The provider rejected a stored Claude login that still looks valid on disk. Sign in to Claude again from the dashboard; a restart re-reads the same dead credential, whatever `backendAuthRefreshable` says. See [login revoked](troubleshooting.md#claude-agents-sit-at-please-run-login-although-the-credential-file-looks-valid-login-revoked). |
| `forbidden` | Cause is undetermined (bare 403). Read which credential was refused (dashboard model dropdown hover, or the `copilot model discovery rejected by upstream` log line's `credential` field) before re-logging in; an org policy denial is not fixed by a new login. |
| `unreachable` | The inference backend is down or unroutable. Check the backend's own health and network path from the pod; re-login will not help. |
| `quota` | The provider is refusing calls on quota. Wait for the window to reset, add quota, or switch the agents to another backend. Do not restart agents in a loop. |

### Replace a Claude operator token

If `HIVE_CLAUDE_OAUTH_TOKEN` or its secret file is configured
(`GET /api/claude-auth/status`, or the admin MCP `claude_auth_status` tool,
reports `mode: long-lived token`), Hive reports a 401 as `Claude token
rejected: generate a new one with claude setup-token`. The token may have
expired or been revoked. Run `claude setup-token` interactively
as the licensed operator and complete its prompts. The replacement lasts about
a year and is inference-only. Store it securely in the same Hive environment
secret or in the file named by `HIVE_CLAUDE_OAUTH_TOKEN_FILE` (default
`/secrets/claude-oauth-token`); the non-empty environment variable takes
precedence over the file. Never paste the token into a pane, log, or report.

Recreate or restart Hive to load the changed secret, then restart affected
Claude agents to give their new sessions the replacement. Follow the
verification steps below. A dashboard sign-in does not supersede the configured
operator token. See [Claude setup-token](agent-configuration.md#claude-setup-token)
for initial setup.

## 3. Verify recovery

1. Within one reconciler tick (about 30 seconds) the affected agents drop
   their `backendAuthStatus` field from `/api/status`.
2. `auth_health` returns to `ok` on `/fleet`.
3. An agent completes a turn (check its pane or the activity feed). `ok` is
   only set after a turn succeeds, so a clean status plus a completed turn is
   the evidence that matters.

If the status is still failing after two ticks, do not keep re-running
`/login`: collect `backendAuthLastError` for each agent and escalate.

## 4. What not to do

- Do not clear or hide the status to make the fleet row green. The canary
  is deliberately checked before every other verdict signal.
- Do not paste tokens into issues, fleet reports or chat. `backendAuthLastError`
  is a truncated pane line; review it before sharing.
- Do not script keepalive calls or copy credential files between agents to
  keep a provider "warm". Hive is not a credential refresh authority for any
  provider ([ADR-0024](adr/0024-provider-credential-lifecycle.md)).

After an outage lasting more than one tick, record it with the incident
write-up your team uses.
