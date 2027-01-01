# Dashboard REST API reference — Auth and external accounts

Part of the [Dashboard REST API reference](../api-reference.md); see that page for how auth levels and `pkg/<file>.go` source citations (file only, never a line number) are read and checked. Edit this file for routes in this area; run `src/scripts/check-api-reference-citations.sh` to check that each cited file registers its route. A description too long for a table row goes in a `### <METHOD> <path>` section below the table, one sentence per line, linked from the Purpose cell.


| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/gh-auth` | Dashboard auth/session | GitHub Auth | `pkg/dashboard/api.go` |
| `GET` | `/api/gh-rate-limits` | Dashboard auth/session | GitHub Rate Limits: the core, GraphQL and search buckets, the API budget `mode` with its `recent` conserve and critical stretches (last 24h), `top_consumers` and the ETag cache. `projection` is the charged core burn per minute over the last 10 minutes, `agent:*` proxy calls included, with `calls_to_conserve` / `calls_to_critical`, the `conserve_at` / `critical_at` / `exhausted_at` reached before the reset or `lasts_until_reset`, and `top_burners`; `null` with `projection_reason` while there is too little history ([#23151](https://github.com/hivecommons/hive/issues/23151)). `?top=N` sets the `top_consumers` rows and `?usage=1` adds the per-caller hour; see [Burn rate and projected run-out](../operator-reference/runtime-and-quota.md#burn-rate-and-projected-run-out) | `pkg/dashboard/api.go` |
| `GET` | `/api/security-advisories` | Dashboard auth/session | Security advisory counts for the account menu: per-state totals (`open` = triage + draft, `published`, `closed`) and a per-repo breakdown, read from GitHub at most every 15 minutes. Counts only, never advisory fields; `known: false` with a `reason` when the hive cannot see every advisory ([#24076](https://github.com/hivecommons/hive/issues/24076)) | `pkg/dashboard/api.go` |
| `GET` | `/api/gh-user-auth/status` | Public | GitHub User Auth Status | `pkg/dashboard/api.go` |
| `POST` | `/api/gh-user-auth/start` | Public | GitHub User Auth Start | `pkg/dashboard/api.go` |
| `POST` | `/api/gh-user-auth/poll` | Public | GitHub User Auth Poll | `pkg/dashboard/api.go` |
| `POST` | `/api/gh-user-auth/logout` | Public | GitHub User Auth Logout | `pkg/dashboard/api.go` |
| `GET` | `/api/gh-user-auth/session` | Public | GitHub User Auth Session | `pkg/dashboard/api.go` |
| `GET` | `/api/claude-auth/status` | Dashboard auth/session | Claude Auth Status: `logged_in` and `mode` (`long-lived token` or `dashboard sign-in`), never token material. Wrapped by the admin MCP `claude_auth_status` tool | `pkg/dashboard/claude_auth.go` |
| `POST` | `/api/claude-auth/start` | Dashboard auth/session | Claude Auth Start | `pkg/dashboard/claude_auth.go` |
| `POST` | `/api/claude-auth/exchange` | Dashboard auth/session | Claude Auth Exchange | `pkg/dashboard/claude_auth.go` |
| `POST` | `/api/claude-auth/logout` | Dashboard auth/session | Claude Auth Logout | `pkg/dashboard/claude_auth.go` |
| `GET` | `/api/copilot-auth/status` | Dashboard auth/session | Copilot Auth Status | `pkg/dashboard/copilot_auth.go` |
| `POST` | `/api/copilot-auth/start` | Owner only | Copilot Auth Start | `pkg/dashboard/copilot_auth.go` |
| `POST` | `/api/copilot-auth/logout` | Owner only | Copilot Auth Logout | `pkg/dashboard/copilot_auth.go` |
| `GET` | `/api/openrouter/connect/start` | Dashboard auth/session | Open Router Start | `pkg/dashboard/openrouter.go` |
| `GET` | `/api/openrouter/qr` | Dashboard auth/session | Open Router QR | `pkg/dashboard/openrouter.go` |
| `GET` | `/api/openrouter/models` | Dashboard auth/session | Open Router Models | `pkg/dashboard/openrouter.go` |
| `GET` | `/api/openrouter/credit` | Dashboard auth/session | Open Router Credit | `pkg/dashboard/openrouter.go` |
| `GET` | `/openrouter/callback` | Public | Open Router Callback | `pkg/dashboard/openrouter.go` |
| `POST` | `/api/github-app/recheck` | Dashboard auth/session | GitHub App Recheck | `pkg/dashboard/server.go` |
| `POST` | `/api/github-app/install-clicked` | Dashboard auth/session | GitHub App Install Clicked | `pkg/dashboard/server.go` |
| `GET` | `/gh-setup` | Public | GitHub App Setup Callback | `pkg/dashboard/server.go` |
| `GET` | `/api/github-owner-identity` | Owner only | The hive owner's GitHub identity for remote repos ([#18197](https://github.com/hivecommons/hive/issues/18197)): `connected`, `login`, `scope`, `connected_at`, `usable`, `reason`, `verified_at`, `scope_required` (`public_repo`), `private_repos_supported` (false) and `file` (the token file path on the spoke). Never the token | `pkg/dashboard/api.go` |
| `POST` | `/api/github-owner-identity/start` | Owner only | Start the consent: a GitHub device flow with the spoke's `oauth_client_id` asking for `public_repo`, separate from the scope-free login flow. Returns `user_code`, `verification_uri`, `expires_in`, `interval`, `scope` and the `flow_id` the poll must present. 502 when GitHub refused the device-code request | `pkg/dashboard/api.go` |
| `POST` | `/api/github-owner-identity/poll` | Owner only | Poll the consent with `{"flow_id"}`: `status` `pending` / `slow_down` (poll again), `complete` (with `login` and the identity) or `error`. On completion the granted scope must cover `public_repo`, the token must validate and the account must be the logged-in owner's; the identity is then stored on the spoke (`/data/secrets/github-owner-token`, `HIVE_GITHUB_OWNER_TOKEN_FILE` overrides) and the reference-repo policies re-resolve. 400 without a live flow or with the wrong `flow_id`; audited as `github_owner_identity_connected` / `_rejected` | `pkg/dashboard/api.go` |
| `DELETE` | `/api/github-owner-identity` | Owner only | Disconnect: removes the token file, drops every write-tier reference repo to read-only on the next pass, returns the previous `login` and a `note` that GitHub-side revocation is done under Settings → Applications on github.com; audited as `github_owner_identity_disconnected` | `pkg/dashboard/api.go` |
| `GET` | `/api/github-token` | Owner only | PAT status for PAT-mode hives ([#19633](https://github.com/hivecommons/hive/issues/19633)): `mode` (`pat` / `app`), `rotatable`, `configured`, `fingerprint` (the sha256 prefix `/api/config/export` shows) and, when this process verified the token, `login` and `verified_at`. Never the token | `pkg/dashboard/api.go` |
| `PUT` | `/api/github-token` | Owner only | Rotate the PAT without a restart with `{"token"}`. See [details](#put-apigithub-token). | `pkg/dashboard/api.go` |

## Route details

Longer descriptions of the routes above, one sentence per line so branches that edit different sentences merge cleanly.

### PUT /api/github-token

Rotate the PAT without a restart with `{"token"}`.
Verified against `github.api_url` first (`GET /user`, read access to every `project.repos` entry, the boot scope check for the current ACMM level); a failure is 422 and nothing changes.
A verified token is saved through the normal keystore-sealed config save, adopted as a new PAT client, and running agents get fresh credentials.
Returns the GET body plus `sealed` (true when the saved token is a keystore envelope; false when it was written as plaintext, in which case the config file is kept owner-only, 0600).
Needs `Content-Type: application/json` (415 otherwise) and refuses `Sec-Fetch-Site: cross-site` (403). 409 when `github.app_id` is set (rechecked under the GitHub config lock); 500 when the config has no source path, so the token would not survive a restart.
After a rejected token, further attempts get 429 with `Retry-After` for 15 seconds (`HIVE_GITHUB_TOKEN_REJECT_COOLDOWN`, a Go duration, `0` turns it off).
Audited as `github_token_rotated` / `github_token_rejected` by fingerprint
