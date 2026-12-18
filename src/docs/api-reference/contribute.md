# Dashboard REST API reference — Contribute

Part of the [Dashboard REST API reference](../api-reference.md); see that page for how auth levels and `pkg/<file>:<line>` source citations are read and checked. Edit this file for routes in this area and run `src/scripts/check-api-reference-citations.sh --fix` to resync citations.


| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/contribute` | Public | Contribute Landing | `pkg/dashboard/api_contribute.go:301` |
| `GET` | `/contribute/{tab}` | Public | Contribute Landing | `pkg/dashboard/api_contribute.go:307` |
| `GET` | `/api/contribute/ws` | Public | s.contribute Hub.Handle WS | `pkg/dashboard/api_contribute.go:315` |
| `POST` | `/api/contribute/register` | Public | Contribute Register | `pkg/dashboard/api_contribute.go:316` |
| `POST` | `/api/contribute/invite` | Public | Contribute Invite | `pkg/dashboard/api_contribute.go:322` |
| `POST` | `/api/contribute/reissue-token` | Public | Contribute Reissue Token | `pkg/dashboard/api_contribute.go:323` |
| `GET` | `/api/contribute/status` | Public | Contribute Status | `pkg/dashboard/api_contribute.go:325` |
| `GET` | `/api/v1/contributor/me/waiting` | Contributor registration token | Items waiting on the calling contributor (`hive.contributor.waiting/v1`); see [api-reference.md](../api-reference.md) ([#25003](https://github.com/hivecommons/hive/issues/25003)) | `pkg/dashboard/contribute_waiting.go` |
| `GET` | `/api/contribute/repositories` | Public | Contribution-eligible repositories for a contributor `repo_scope`: `{repositories:[{id,forge,host,full_name}],refused:[{forge,host,full_name,reason}],generated_at}`, the monitored repos minus `hub.disabled_repos`; `id` is `{forge}/{host}/{owner}/{name}` lower-cased ([#12805](https://github.com/hivecommons/hive/issues/12805)). `refused` lists each monitored repo that is not offered, with the reason `unsupported_forge` or `disabled_repo` ([#20417](https://github.com/hivecommons/hive/issues/20417)) | `pkg/dashboard/api_contribute.go:328` |
| `GET` | `/api/contribute/activity` | Public | Contribute Activity | `pkg/dashboard/api_contribute.go:332` |
| `GET` | `/api/contribute/fleet` | Public | Contribute Fleet | `pkg/dashboard/api_contribute.go:333` |
| `GET` | `/api/contribute/events` | Public | Contribute Events (SSE). Every frame carries a monotonic `seq`; a connection whose channel filled gets a `gap` frame naming how many events it missed, so a long-lived client can tell "nothing happened" from "I missed events" ([#6218](https://github.com/hivecommons/hive/issues/6218)) | `pkg/dashboard/api_contribute.go:337` |
| `GET` | `/api/contribute/queue` | Public | Contribute Queue | `pkg/dashboard/api_contribute.go:340` |
| `GET` | `/api/contribute/opportunistic` | Public | Contribute Opportunistic | `pkg/dashboard/api_contribute.go:344` |
| `GET` | `/api/contribute/limits` | Public | Contribute Limits | `pkg/dashboard/api_contribute.go:349` |
| `GET` | `/api/contribute/metrics` | Public | Contribute Metrics | `pkg/dashboard/api_contribute.go:355` |
| `GET` | `/api/contribute/me` | Public path; caller identity resolved server-side (401 anonymous; a signed-in caller with no profile on this hive gets 200 with `has_profile:false` and no counters, [#12111](https://github.com/hivecommons/hive/issues/12111)) | The caller's OWN contribution stats — issues worked (24h and all-time), completions that produced a verified PR (24h and all-time, [#7894](https://github.com/hivecommons/hive/issues/7894)), and failures. No username parameter, so it only ever answers for its caller ([#6543](https://github.com/hivecommons/hive/issues/6543)) | `pkg/dashboard/api_contribute.go:377` |
| `GET` | `/api/contribute/contributor` | Public | Contribution figures for one registered GitHub login (`?username=`), same builder as `/api/contribute/me` minus viewer-private fields (`announcement_dismissed_id`, `eligible_for_trusted`); adds `no_pr_split`. An unknown login gets 200 with `has_profile:false`; a missing username gets 400 | `pkg/dashboard/api_contribute.go:378` |
| `GET` | `/api/contribute/role-trust` | Public path; caller identity resolved server-side (an unknown identity gets 200 with `allowed:false`) | Local Clanker preflight: `{role, allowed, reason, github_username, trust_tier, is_owner}` for the caller. `allowed` is true only when the role is in `hub.clanker_agent_roles`, the identity holds an explicit grant in `hub.clanker_agent_grants`, and the tier is at or above the role floor. Anything that cannot be determined is refused with a reason. `is_owner` is always present: true only for a configured dashboard owner, and the one exemption from the self-review rule, so a merger who is not an owner answers false. | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/review-queue` | Public path; GitHub identity plus the explicit Clanker grant for the reviewer role required (401 anonymous, 403 ungranted) | The gated ranked PR review queue for a local reviewer worker. `/api/review/queue` remains a general dashboard read for any authenticated session and is not itself a Clanker credential; a Clanker runner must use this endpoint, which re-checks the explicit reviewer grant on every call. | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/role-work` | Public path; Clanker gate (`hub.clanker_agent_roles`, `hub.clanker_agent_grants` and the role's trust floor) | Items the named role's work lane offers, each with its claim state: the review queue for `reviewer`, open PRs with failing or unstable checks for `ci-maintainer` (`ci_queue`, carrying repo, number, head SHA, failing check names, run ids, a checks log link, author, labels and stage), and lane-filtered actionable issues for an issue role. `limit` defaults to 50 and caps at 200. A role with no work lane is refused 409 with the reason ([#25060](https://github.com/hivecommons/hive/issues/25060)) | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/role-work/claim` | Public path; same Clanker gate | Take or renew one lane item for the caller. 409 names the current holder and expiry when another worker holds it, and an item outside the role's lane is refused. Claims expire after `hub.clanker_lane_claim_ttl_s` seconds (default 60, floor 15) without renewal; `GET /api/contribute/role-work` reports the live value as `claim_ttl_s` | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/role-work/renew` | Public path; same Clanker gate | Extend the caller's own claim expiry; another holder's claim is refused by name | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/role-work/release` | Public path; same Clanker gate | Release the caller's claim. The result itself is recorded where the hive already records it for the role: `/api/contribute/review-verdict` for the reviewer lane, the fix pushed to the PR head for the `ci_queue` lane, the forge for an issue lane | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/review-verdict` | Server-resolved GitHub identity (dashboard session or a GitHub token validated against the API; a bare `X-Hive-User` header is never accepted) plus a grant in `review.external_verdicts` covering the login and repository | Record one outside reviewer's structured verdict for one perspective at the PR's current head. The hive applies the resident admission checks (head match, no self-review, one verdict per PR/head/perspective, `review.external_verdicts.reviewer_limit_per_hour` per reviewer per hour, default 30, and `review.external_verdicts.pr_limit_per_hour` per PR per hour, default 10; each perspective verdict costs one admission), posts a `COMMENT` review, and records through the same path a resident verdict uses. The limits are a backstop against a runaway client, not a review budget, so raise them for an owner-run Clanker fleet; a 429 `reason` names the field to raise. Refusals map to 403, 409, 422, 429 or 502 with `ok`, `status` and `reason` | `pkg/dashboard/api_external_review_verdict.go` |
| `POST` | `/api/contribute/worker-presence` | Public path; server-verified GitHub identity plus the same Clanker gate as `role-work` (`hub.clanker_agent_roles`, `hub.clanker_agent_grants` and the role's trust floor) | Announce one external worker instance for ANY configured role: `{role, instance, items:[{repo, number, kind, state}], ttl_s}`. Idempotent per `(login, role, instance)`, TTL default 120s clamped to 30-900s; an empty `items` clears active work, while an omitted `items` only refreshes the lease and leaves the work untouched. At most 16 items per announcement, each `repo` at most 140 characters. Response `{ok, display_only, login, role, instance, since, expires_at, ttl_s, items}`. DISPLAY ONLY: never a relay, claim, coverage, liveness or task lease | `pkg/dashboard/api_external_worker_presence.go` |
| `GET` | `/api/contribute/worker-presence` | Read-only, display-only; requires the same server-verified GitHub identity as the POST (401 anonymous) because the payload names worker logins and their items | `{ok, display_only, workers:[...], unregistered:[{role, grantedLogins, reason}]}`: live external presence rows and every granted Clanker role with no live relay and no fresh heartbeat. Each row is re-checked against the live role, grant and trust tier, so a revoked worker disappears before its TTL. Never authority | `pkg/dashboard/api_external_worker_presence.go` |
| `GET` | `/api/contribute/pr-read` | Public path; GitHub identity plus the explicit Clanker reviewer grant and a reviewer grant that names the repository required (401 anonymous, 429 when GitHub is rate limiting the identity check, 403 ungranted or out-of-grant repo) | One pull request as a reviewer needs it, served through the hive's own App credential: `{repo, number, title, author, body, base, base_sha, head_sha, draft, state, files[{filename, status, additions, deletions, changes, patch, patch_missing}], files_truncated, checks{state, total, passed, failed, pending, skipped, combined_state, truncated, runs}, requested_head_sha, head_mismatch, generated_at, source}`. The optional `head` is the SHA the caller was assigned; when the PR has moved past it the payload describes the current head and sets `head_mismatch`. Cached per PR for 60s and dropped by a webhook delivery for that PR. | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/run-stats/models` | Public | Per-model run evidence for the contributor wall: runs, verified-PR share, and failure rate over the selected window, plus why runs ended ([#18721](https://github.com/hivecommons/hive/issues/18721)): `abandoned`, `scenarios` (same keys as `/api/contribute/run-stats` `backends[].scenarios`, summing to `runs`) and `failure_kinds` (`environment`/`task`/`unspecified`, summing to the failed runs). `/api/contribute/run-stats` returns the same rows as `models`. Each row also carries `canonical_model`, the id the Governor's PRs-by-model card groups by (`modelfamily.Canonical`). `group=canonical` merges rows by that id: `runs`, `abandoned`, `scenarios` and `failure_kinds` summed, rates recomputed from the summed counts, `model` set to the canonical id, and `raw_models[]` listing each raw spelling with its own `runs` ([#18718](https://github.com/hivecommons/hive/issues/18718)). Without `group` the rows are unchanged apart from the added `canonical_model`. | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/wall` | Public | Contributor wall posts when the hive-wide wall switch is enabled; anonymous readers see visible posts, authors can still see their own hidden posts. | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/wall` | Signed-in contributor | Create a 500-character plain-text wall post or one-level reply, with optional `model`, `backend`, and `repo` tags. Returns 401 anonymous, 403 when disabled/revoked/muted, and 429 when rate-limited. | `pkg/dashboard/api_contribute.go` |
| `DELETE` | `/api/contribute/wall/{id}` | Post author | Author deletes their own wall post; action is audit logged. | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/wall/{id}/hide` | Owner/read-write | Hide a wall post from public readers while leaving it visible to the author; action is audit logged and pushed over `/api/contribute/events`. | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/wall/{id}/flag` | Signed-in contributor | Flag a wall post for Management review; action is audit logged. | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/triage` | Public | Contribute Triage | `pkg/dashboard/api_contribute.go:404` |
| `GET` | `/api/contribute/rework` | Public | Rework queue: open PRs at stages 070 / 071 / 072 / 074, grouped Waiting on operator / Waiting on author / Reworking / Hive fixing; public repositories only without a dashboard role ([#23601](https://github.com/hivecommons/hive/issues/23601)) | `pkg/dashboard/api_contribute.go:410` |
| `GET` | `/api/contribute/eval/tasks` | Owner/read-write | List the operator eval queue ([#22339](https://github.com/hivecommons/hive/issues/22339)) | `pkg/dashboard/api_contribute.go:413` |
| `POST` | `/api/contribute/eval/tasks` | Owner/read-write | Queue `owner/repo#N` issues as eval tasks with optional `base_sha` and `wanted_configurations` (default 2); dispatched only to opted-in, otherwise idle relays, once per run configuration, with no GitHub writes ([#22339](https://github.com/hivecommons/hive/issues/22339)) | `pkg/dashboard/api_contribute.go:414` |
| `PUT` | `/api/contribute/queue/order` | Public | Contribute Queue Order | `pkg/dashboard/api_contribute.go:418` |
| `POST` | `/api/contribute/queue/hold` | Public | Contribute Queue Hold | `pkg/dashboard/api_contribute.go:423` |
| `POST` | `/api/contribute/queue/hold/clear` | Public | Contribute Queue Hold Clear | `pkg/dashboard/api_contribute.go:427` |
| `GET` | `/api/contribute/interests` | Public | Contribute Interests | `pkg/dashboard/api_contribute.go:440` |
| `PUT` | `/api/contribute/interests` | Public | Contribute Interests | `pkg/dashboard/api_contribute.go:441` |
| `GET` | `/api/contributors` | Dashboard auth/session | Contributors List | `pkg/dashboard/api_contribute.go:449` |
| `GET` | `/api/contributors/{id}` | Dashboard auth/session | Contributor Get | `pkg/dashboard/api_contribute.go:451` |
| `POST` | `/api/contributors/{id}/wall-mute` | Owner only | Mute or unmute a contributor from posting to the contributor wall; action is audit logged. | `pkg/dashboard/api_contribute.go` |
| `PUT` | `/api/contributors/{id}/trust` | Owner only | Contributor Trust | `pkg/dashboard/api_contribute.go:453` |
| `PUT` | `/api/contributors/{id}/agent-role` | Owner only | Contributor Agent Role | `pkg/dashboard/api_contribute.go:454` |
| `PUT` | `/api/contributors/{id}/agent-role-grants` | Owner only | Contributor Agent Role Grants | `pkg/dashboard/api_contribute.go:455` |
| `POST` | `/api/contributors/{id}/revoke` | Owner only | Contributor Revoke | `pkg/dashboard/api_contribute.go:458` |
| `POST` | `/api/contributors/{id}/requeue` | Dashboard auth/session | Contributor Requeue | `pkg/dashboard/api_contribute.go:459` |
| `DELETE` | `/api/contributors/{id}` | Owner only | Contributor Delete | `pkg/dashboard/api_contribute.go:460` |
| `GET` | `/contribute/dossier/{username}` | Public | Contributor Dossier Page (HTML) | `pkg/dashboard/api_contribute.go:314` |
| `GET` | `/api/contribute/run-stats` | Public | Contribute Run Stats; its `models` array takes the same optional `group=canonical` as `/api/contribute/run-stats/models` and carries `canonical_model` on every row ([#18718](https://github.com/hivecommons/hive/issues/18718)) | `pkg/dashboard/api_contribute.go:391` |
| `GET` | `/api/contribute/runs` | Public | Contributor run history: newest-first issue and rework runs share one `days` window and `limit`. Rework rows have `kind: "fix-pr"`, `fix_prs`, and `fix_push` (`pushed`, `not_pushed`, `refused` when GitHub denied the relay's push and the run is `outcome: "blocked"`, or omitted when unknown; a `refused` row is outside the push rate, [#24966](https://github.com/hivecommons/hive/issues/24966)). Older rework was not recorded. An issue run that produced nothing carries `no_result: true` and keeps `outcome: "completed"` ([#24003](https://github.com/hivecommons/hive/issues/24003)). `pane_tail` is only available to owner/read-write viewers. | `pkg/dashboard/api_contribute.go:503` |
| `GET` | `/api/contribute/decisions` | Owner/read-write | Contribute Hub Decisions | `pkg/dashboard/api_contribute.go:513` |
| `GET` | `/api/contribute/dossier` | Public | Contribute Dossier Get | `pkg/dashboard/api_contribute.go:445` |
| `POST` | `/api/contribute/dossier` | Public | Contribute Dossier Update | `pkg/dashboard/api_contribute.go:446` |
| `GET` | `/api/leaderboard/contributor/{username}/heraldry` | Public | Contributor Heraldry | `pkg/dashboard/api_contribute.go:483` |
| `GET` | `/api/cards/player/{asset}` | Public | OpenAPI alias for a cacheable contributor social-card SVG (`asset` is `<github-login>.svg`). | `pkg/dashboard/social_cards.go:112` |
| `GET` | `/api/cards/achievement/{login}/{asset}` | Public | OpenAPI alias for a cacheable attained-achievement SVG (`asset` is `<achievement-id>.svg`). | `pkg/dashboard/social_cards.go:113` |
| `GET` | `/api/cards/leaderboard/{asset}` | Public | OpenAPI alias for a cacheable leaderboard-summary SVG (`contributors.svg`, `teams.svg`, or `swarm.svg`). | `pkg/dashboard/social_cards.go:114` |
| `GET` | `/cards/player/{asset}` | Public | Cacheable 1200×630 SVG social card for one public contributor profile. | `pkg/dashboard/social_cards.go:109` |
| `GET` | `/cards/achievement/{login}/{asset}` | Public | Cacheable SVG achievement-unlocked card for an attained Achievement System 2.0 badge. | `pkg/dashboard/social_cards.go:110` |
| `GET` | `/cards/leaderboard/{asset}` | Public | Cacheable SVG summary card for `contributors`, `teams`, or `swarm`. | `pkg/dashboard/social_cards.go:111` |
| `GET` | `/share/player/{login}` | Public | Share landing page with Open Graph/Twitter metadata for a contributor card and link to the public dossier. | `pkg/dashboard/social_cards.go:115` |
| `GET` | `/share/achievement/{login}/{achievementID}` | Public | Share landing page with metadata for an unlocked achievement card and link to the public dossier. | `pkg/dashboard/social_cards.go:116` |
| `GET` | `/share/leaderboard/{board}` | Public | Share landing page with metadata for a public leaderboard card and link to live standings. | `pkg/dashboard/social_cards.go:117` |
| `PUT` | `/api/contribute/help-links` | Owner/read-write | Contribute Help Links | `pkg/dashboard/api_contribute.go:331` |
| `GET` | `/api/contribute/operators/message` | Public path; caller identity resolved server-side (401 anonymous, 403 without a profile) | Returns only the signed-in contributor's unacknowledged operator messages; no username/body field can select another recipient ([#8461](https://github.com/hivecommons/hive/issues/8461)). | `pkg/dashboard/api_contribute.go:384` |
| `POST` | `/api/contribute/operators/message` | Owner/read-write | Sends a sanitized, length-capped one-to-one operator note to a contributor profile, persists it until acknowledgement, and pushes it to matching live relay sockets only ([#8461](https://github.com/hivecommons/hive/issues/8461)). | `pkg/dashboard/api_contribute.go:385` |
| `POST` | `/api/contribute/operators/message/ack` | Public path; caller identity resolved server-side | Acknowledges the signed-in contributor's own message, optionally recording a short sanitized reply for operators. | `pkg/dashboard/api_contribute.go:386` |

### Issue claims (hivecommons/hive#8380)

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/claims` | Dashboard auth | Every live worker claim (`{enabled, claims:[…]}`); `enabled:false` when `claims.enabled: false` | `pkg/dashboard/claims_api.go:54` |
| `GET` | `/api/claims/{owner}/{repo}/{number}` | Dashboard auth | `{held, claim}` for one issue | `pkg/dashboard/claims_api.go:55` |
| `POST` | `/api/claims/{owner}/{repo}/{number}` | Signed-in / hub-proxied / GitHub-token caller claims as a **human** under their login; a verified owner token claims as the owner | Body `{force, ttl_s, session}`. 200 with `outcome` `claimed`/`renewed`/`taken_over`; 409 with `outcome` `held` (same rank, retry with `force`) or `refused` (higher rank holds it) and a `hint` | `pkg/dashboard/claims_api.go:56` |
| `DELETE` | `/api/claims/{owner}/{repo}/{number}` | Same identity rules | Body `{force, reason}`. Releases your claim or a lower-ranked holder's; `force` with a verified owner role releases regardless of holder | `pkg/dashboard/claims_api.go:57` |

### `/api/v1` contributor subpaths

`handleAPIv1` dispatches authenticated contributor API calls below `/api/v1`.
Every request must carry a GitHub personal access token in the `Authorization`
header, using either the `Bearer <token>` scheme (hosted clients) or the
legacy `token <token>` scheme (what `gh auth token` and older hive CLIs
send). Both are accepted; the legacy scheme is retained for backward
compatibility. Credentials in the query string (`?token=`) are NOT supported
and are rejected, because query strings land in ingress and access logs. The
same rule applies to the shared dashboard owner token: send it in the
`Authorization` header, not in URLs. Dashboard terminal links use
`/api/terminal/handoff` to mint a ≤60-second single-use `code` for the browser
navigation instead of putting the owner token in the terminal URL.

Authorization: every `/api/v1` path except `/api/v1/me` additionally requires
the caller to be in the hive's authorized-users allowlist (any role), and
returns `403` otherwise — contributor, activity and knowledge data are
hive-private, not world-readable. `/api/v1/me` is exempt because it only
returns the caller's own profile. Client-supplied `X-Hive-User`, `X-Hive-Role`
and owner-verified headers are stripped at the top of the handler; identity is
always resolved server-side from the validated token.

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET`/`POST` | `/api/v1/status` | GitHub token + allowlist | Contributor status summary | `pkg/dashboard/api_contribute.go:1534` |
| `GET`/`POST` | `/api/v1/queue` | GitHub token + allowlist | Paginated ready-work listing (`?limit=<int>&offset=<int>`) over the actionable/offerable backlog | `pkg/dashboard/api_contribute.go:1530` |
| `GET`/`POST` | `/api/v1/activity` | GitHub token + allowlist | Contributor activity feed | `pkg/dashboard/api_contribute.go:1536` |
| `GET`/`POST` | `/api/v1/contributors` | GitHub token + allowlist | Contributor list | `pkg/dashboard/api_contribute.go:1538` |
| `GET`/`POST` | `/api/v1/knowledge` | GitHub token + allowlist | Knowledge export | `pkg/dashboard/api_contribute.go:1540` |
| `GET`/`POST` | `/api/v1/me` | GitHub token (self-scoped, no allowlist) | Current contributor profile | `pkg/dashboard/api_contribute.go:1542` |
| `GET` | `/api/v1/contributor/me/stats` | Contributor registration token (`Authorization: Bearer`; self-scoped, no contributor parameter) | The caller's own standing, schema `hive.contributor.stats/v1` ([#25051](https://github.com/hivecommons/hive/issues/25051), Forager H15): `contributor`, `window` (`all_time`), `tasks_completed`, `prs_opened` (completions that reported a PR), `prs_merged`, `tier` (`name`, `allows[]`, `next` with `name`, `requires[]` from the public tier rules and `progress`, or `null` past the top) and `leaderboard` (`rank`, `of`, `opted_in`, contributors only, or `null` when opted out). Cached 60 s per contributor; 401 for a missing, expired or revoked token. A hive that predates it answers 404 | `pkg/dashboard/api_contribute.go:465` |
| `POST` | `/api/v1/prs/{owner}/{repo}/{number}/queue-automerge` | GitHub token + merger/owner role (POST only; GET returns 405) | Queue PR auto-merge using the validated actor and current PR head | `pkg/dashboard/api_contribute.go` |
