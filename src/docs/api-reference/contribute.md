# Dashboard REST API reference — Contribute

Part of the [Dashboard REST API reference](../api-reference.md); see that page for how auth levels and `pkg/<file>.go` source citations (file only, never a line number) are read and checked. Edit this file for routes in this area; run `src/scripts/check-api-reference-citations.sh` to check that each cited file registers its route. A description too long for a table row goes in a `### <METHOD> <path>` section below the table, one sentence per line, linked from the Purpose cell.


| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/contribute` | Public | Contribute Landing | `pkg/dashboard/api_contribute.go` |
| `GET` | `/contribute/{tab}` | Public | Contribute Landing | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/ws` | Public | s.contribute Hub.Handle WS | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/register` | Public | Contribute Register | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/invite` | Public | Contribute Invite | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/reissue-token` | Public | Contribute Reissue Token | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/status` | Public | Contribute Status | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/v1/contributor/me/waiting` | Contributor registration token | Items waiting on the calling contributor (`hive.contributor.waiting/v1`); see [api-reference.md](../api-reference.md) ([#25003](https://github.com/hivecommons/hive/issues/25003)) | `pkg/dashboard/contribute_waiting.go`, `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/repositories` | Public | Contribution-eligible repositories for a contributor `repo_scope`: `{repositories:[{id,forge,host,full_name}],refused:[{forge,host,full_name,reason}],generated_at}`, the monitored repos minus `hub.disabled_repos`; `id` is `{forge}/{host}/{owner}/{name}` lower-cased ([#12805](https://github.com/hivecommons/hive/issues/12805)). `refused` lists each monitored repo that is not offered, with the reason `unsupported_forge` or `disabled_repo` ([#20417](https://github.com/hivecommons/hive/issues/20417)) | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/activity` | Public | Contribute Activity | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/fleet` | Public | Contribute Fleet; honors `Accept-Encoding: gzip`; `Cache-Control: private`, so a shared cache never serves one viewer's role-filtered copy to another | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/relay-peers` | Public | Connected relay peers for Settings > Extensions: `{peers:[{name, capabilities}]}`, one row per connection with the contributor's public name (GitHub username, else contributor id) and declared relay capabilities — the small projection of the fleet the tab hydrates instead of the full snapshot ([#28841](https://github.com/hivecommons/hive/issues/28841)) | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/events` | Public | Contribute Events (SSE). Every frame carries a monotonic `seq`; a connection whose channel filled gets a `gap` frame naming how many events it missed, so a long-lived client can tell "nothing happened" from "I missed events" ([#6218](https://github.com/hivecommons/hive/issues/6218)) | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/queue` | Public | Contribute Queue | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/opportunistic` | Public | Contribute Opportunistic | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/limits` | Public | Contribute Limits | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/metrics` | Public | Contribute Metrics | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/me` | Public path; caller identity resolved server-side (401 anonymous; a signed-in caller with no profile on this hive gets 200 with `has_profile:false` and no counters, [#12111](https://github.com/hivecommons/hive/issues/12111)) | The caller's OWN contribution stats — issues worked (24h and all-time), completions that produced a verified PR (24h and all-time, [#7894](https://github.com/hivecommons/hive/issues/7894)), and failures. No username parameter, so it only ever answers for its caller ([#6543](https://github.com/hivecommons/hive/issues/6543)) | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/contributor` | Public | Contribution figures for one registered GitHub login (`?username=`), same builder as `/api/contribute/me` minus viewer-private fields (`announcement_dismissed_id`, `eligible_for_trusted`); adds `no_pr_split`. An unknown login gets 200 with `has_profile:false`; a missing username gets 400 | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/role-trust` | Public path; caller identity resolved server-side (an unknown identity gets 200 with `allowed:false`) | Local Clanker preflight: `{role, allowed, reason, github_username, trust_tier, is_owner}` for the caller. `allowed` is true only when the role is in `hub.clanker_agent_roles`, the identity holds an explicit grant in `hub.clanker_agent_grants`, and the tier is at or above the role floor. Anything that cannot be determined is refused with a reason. `is_owner` is always present: true only for a configured dashboard owner, and the one exemption from the self-review rule, so a merger who is not an owner answers false. | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/producer-allowed` | Public path; caller identity resolved server-side (an unknown identity gets 200 with `allowed:false`) | Producer-turn check for a one-shot Clanker producer (`bin/producer-entrypoint.sh`) See [details](#get-apicontributeproducer-allowed). | `pkg/dashboard/producer_drain.go`, `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/role-repos` | Public path; caller identity resolved server-side (an unknown identity gets 200 with `refusal:"identity_unknown"`) | The managed repositories a worker role covers ([#28769](https://github.com/hivecommons/hive/issues/28769)) See [details](#get-apicontributerole-repos). | `pkg/dashboard/api_contribute.go`, `pkg/dashboard/producer_repos.go` |
| `POST` | `/api/contribute/role-turn` | Public path; server-verified GitHub identity plus the same Clanker gate as `producer-allowed` (401 with `refusal:"identity_unknown"`, 403 with `refusal:"agent_role_not_permitted"`) | Turn report from a Clanker-run role (`bin/producer-entrypoint.sh`) See [details](#post-apicontributerole-turn). | `pkg/dashboard/role_turn_report.go`, `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/review-queue` | Public path; GitHub identity plus the explicit Clanker grant for the reviewer role required (401 anonymous, 403 ungranted) | The gated ranked PR review queue for a local reviewer worker. `/api/review/queue` remains a general dashboard read for any authenticated session and is not itself a Clanker credential; a Clanker runner must use this endpoint, which re-checks the explicit reviewer grant on every call. | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/role-work` | Public path; Clanker gate (`hub.clanker_agent_roles`, `hub.clanker_agent_grants` and the role's trust floor) | Items the named role's work lane offers, each with its claim state See [details](#get-apicontributerole-work). | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/role-work/claim` | Public path; same Clanker gate | Take or renew one lane item for the caller. See [details](#post-apicontributerole-workclaim). | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/role-work/renew` | Public path; same Clanker gate | Extend the caller's own claim expiry by `claim_ttl_s` seconds (the answer carries the live value); another holder's claim is refused by name. When the claimed item has closed or merged the answer is 409 `status:"item_gone"` and the claim is released by that answer with reason `item_gone` in the release audit ([#25952](https://github.com/hivecommons/hive/issues/25952)): the item counts as gone only when the last enumeration ran after the claim was taken, is not a restored or last-good copy for the item's repository, lists something open, does not list the item, and the role's lane no longer carries it either - an item that is still enumerated (a judged head, a pushed head still in CI), or whose lane could not be read, keeps renewing. Takes the same optional `instance` field as the claim, scoped to that worker's own claim | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/role-work/release` | Public path; same Clanker gate | Release the caller's claim; takes the same optional `instance` field as the claim, scoped to that worker's own claim. See [details](#post-apicontributerole-workrelease). | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/role-work/recommendation` | Public path; same Clanker gate, and the role must work the `adjudication_queue` lane at ACMM level 5 or above | Record the adjudicator's recommendation on an item that asks a person: `{role, instance?, repo, id, type: change\|issue, recommendation: approve\|send-back\|hold\|close\|needs-owner, reason, note?, checked?, revision}`. Nothing is written to the forge. An `approve` that the facts the hive reads itself do not support is stored as `needs-owner`, with `requested` and one entry in `refusals` per fact. 409 `not_asking` when the item asks nobody, 503 with `Retry-After` when the stage tracker cannot be read or the record cannot be saved. `GET /api/stage-tracker` shows the record as `recommendation`. See [Adjudicator recommendations](../adjudicator-recommendations.md) ([#28737](https://github.com/hivecommons/hive/issues/28737)). | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/role-work/facts` | Public path; same Clanker gate, and the role must work the `adjudication_queue` lane | What the hive reads from the forge right now about an item that asks a person (`role`, `repo`, `id`): `{facts, refusals}`, where `refusals` is what would refuse an approval. 409 `not_asking` for any other item. See [Adjudicator recommendations](../adjudicator-recommendations.md) ([#28793](https://github.com/hivecommons/hive/issues/28793)). | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/adjudicator/track-record` | Dashboard auth/session | How often people agree with the adjudicator, per day and per kind of item (`days`, 1 to 90, default 14), how many items wait for it, and the self-tuning state ([#28821](https://github.com/hivecommons/hive/issues/28821)): the top-level `tuning` object carries the effective `hub.adjudicator_self_tuning` mode and every tuned kind's threshold with the change that set it and its evidence. See [The track record](../adjudicator-recommendations.md#the-track-record) ([#28793](https://github.com/hivecommons/hive/issues/28793)). | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/review-verdict` | Server-resolved GitHub identity (dashboard session or a GitHub token validated against the API; a bare `X-Hive-User` header is never accepted) plus a grant in `review.external_verdicts` whose scopes (`owner/name`, `owner/*`, `@managed`, or `*`) cover the login and repository | Record one outside reviewer's structured verdict for one perspective at the PR's current head. See [details](#post-apicontributereview-verdict). | `pkg/dashboard/api_external_review_verdict.go`, `pkg/dashboard/api.go` |
| `GET` | `/api/contribute/review-verdict` | Server-resolved GitHub identity, the same check the POST applies (401 anonymous); read-only capability probe that reads and records nothing | `{ok, post_comment}`: the protocol options the verdict route honours. `post_comment:true` means the route accepts `post_comment:false` on the POST and posts the aggregated comment when coverage completes, so `bin/hive-review-verdict.sh --progressive` can deliver a perspective set one call at a time; a hive that does not answer it makes the client fall back to its single combined submission | `pkg/dashboard/api_external_review_verdict.go`, `pkg/dashboard/api.go` |
| `POST` | `/api/contribute/worker-presence` | Public path; server-verified GitHub identity plus the same Clanker gate as `role-work` (`hub.clanker_agent_roles`, `hub.clanker_agent_grants` and the role's trust floor) | Announce one external worker instance for ANY configured role: `{role, instance, items:[{repo, number, kind, state}], ttl_s}`. See [details](#post-apicontributeworker-presence). | `pkg/dashboard/api_external_worker_presence.go`, `pkg/dashboard/api.go` |
| `GET` | `/api/contribute/worker-presence` | Read-only, display-only; requires the same server-verified GitHub identity as the POST (401 anonymous) because the payload names worker logins and their items | `{ok, display_only, workers:[...], unregistered:[{role, grantedLogins, reason}]}`: live external presence rows and every granted Clanker role with no live relay and no fresh heartbeat. Each row is re-checked against the live role, grant and trust tier; a worker the gate refuses stays listed with `notAuthorized` and the hub's own `authorizationReason` (it never covers the role), and the unregistered list warns only for a role with runnable lane work, a configured replica floor or a `max_runners`-capped grant. Never authority | `pkg/dashboard/api_external_worker_presence.go`, `pkg/dashboard/api.go` |
| `POST` | `/api/contribute/worker-fleet-report` | Public path; server-verified GitHub identity; each reported role passes the same Clanker gate as `worker-presence` (the hive owner, or a login holding a grant for the role) | The worker autoscaler's report for the Flow panel's health line ([#28746](https://github.com/hivecommons/hive/issues/28746)): per role `wanted`, `ready` and the last hour's `evictions` (`count`, `reason`), with a `ttl_s` lifetime (default 600, clamped to 60-3600). Display only; replaces the previous report whole; rows the caller may not report are dropped and named in `dropped_roles`, and a caller who may report none is refused 403. An expired report is dropped, never quoted | `pkg/dashboard/api.go` |
| `GET` | `/api/adjudicator/standing-rules` | Owner role | The owner's standing-rules page ([#28824](https://github.com/hivecommons/hive/issues/28824)): the effective `hub.adjudicator_self_tuning` mode (`off`/`observe`/`on`, default `observe`), every rule with its state (`proposed`, `accepted`, `declined`, `removed`, `stopped`) and evidence, the `candidates` the bounds support next, `decisions_recorded`, and `store_notice` (empty unless the store file was damaged: it is then set aside as a backup and the store starts empty). The hive never adopts a rule by itself; a rule's answer is a recommendation only. | `pkg/dashboard/standing_rules.go` |
| `POST` | `/api/adjudicator/standing-rules/{id}/accept` | Owner role | Records the owner's acceptance of a proposed standing rule ([#28824](https://github.com/hivecommons/hive/issues/28824)); audited as `standing_rule_accept`. 404 for an unknown id, 409 when the rule is not proposed. | `pkg/dashboard/standing_rules.go` |
| `POST` | `/api/adjudicator/standing-rules/{id}/decline` | Owner role | Records the owner's refusal of a proposed standing rule; the kind then stays out for sixty days ([#28824](https://github.com/hivecommons/hive/issues/28824)); audited as `standing_rule_decline`. 404 for an unknown id, 409 when the rule is not proposed. | `pkg/dashboard/standing_rules.go` |
| `POST` | `/api/adjudicator/standing-rules/{id}/remove` | Owner role | Takes an accepted standing rule off with one call; the kind then stays out for sixty days ([#28824](https://github.com/hivecommons/hive/issues/28824)); audited as `standing_rule_remove`. 404 for an unknown id, 409 when the rule is not accepted. | `pkg/dashboard/standing_rules.go` |
| `POST` | `/api/contribute/clanker-grant` | Owner only (`X-Hive-Role: owner` plus the verified-owner header; 403 otherwise) | The All agents inspector's actions on a not-authorized Clanker row: `{login, role, action}` with action `authorize` (adds the role to `hub.clanker_agent_roles` when missing and the login's `hub.clanker_agent_grants` entry, validated and persisted like the governor hub settings) or `block` (removes the login's grant for the role and closes its live connections with the reason). Both take effect immediately; the response is `{ok:true, status:"updated"}` and the client re-reads the hub | `pkg/dashboard/api.go` |
| `GET` | `/api/contribute/pr-read` | Public path; GitHub identity plus the explicit Clanker reviewer grant, and a reviewer grant whose scopes (`owner/name`, `owner/*`, `@managed`, or `*`) cover the repository (401 anonymous, 429 when GitHub is rate limiting the identity check, 403 ungranted or out-of-grant repo) | One pull request as a reviewer needs it, served through the hive's own App credential. See [details](#get-apicontributepr-read). | `pkg/dashboard/api_contribute.go`, `pkg/dashboard/api.go` |
| `GET` | `/api/contribute/run-stats/models` | Public | Per-model run evidence for the contributor wall See [details](#get-apicontributerun-statsmodels). | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/wall` | Public | Contributor wall posts when the hive-wide wall switch is enabled; anonymous readers see visible posts, authors can still see their own hidden posts. | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/wall` | Signed-in contributor | Create a 500-character plain-text wall post or one-level reply, with optional `model`, `backend`, and `repo` tags. Returns 401 anonymous, 403 when disabled/revoked/muted, and 429 when rate-limited. | `pkg/dashboard/api_contribute.go` |
| `DELETE` | `/api/contribute/wall/{id}` | Post author | Author deletes their own wall post; action is audit logged. | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/wall/{id}/hide` | Owner/read-write | Hide a wall post from public readers while leaving it visible to the author; action is audit logged and pushed over `/api/contribute/events`. | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/wall/{id}/flag` | Signed-in contributor | Flag a wall post for Management review; action is audit logged. | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/triage` | Public | Contribute Triage | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/rework` | Public | Rework queue: open PRs at stages 070 / 071 / 072 / 074, grouped Waiting on operator / Waiting on author / Reworking / Hive fixing; public repositories only without a dashboard role ([#23601](https://github.com/hivecommons/hive/issues/23601)) | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/eval/tasks` | Owner/read-write | List the operator eval queue ([#22339](https://github.com/hivecommons/hive/issues/22339)) | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/eval/tasks` | Owner/read-write | Queue `owner/repo#N` issues as eval tasks with optional `base_sha` and `wanted_configurations` (default 2); dispatched only to opted-in, otherwise idle relays, once per run configuration, with no GitHub writes ([#22339](https://github.com/hivecommons/hive/issues/22339)) | `pkg/dashboard/api_contribute.go` |
| `PUT` | `/api/contribute/queue/order` | Public | Contribute Queue Order | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/queue/hold` | Public | Contribute Queue Hold | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/queue/hold/clear` | Public | Contribute Queue Hold Clear | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/interests` | Public | Contribute Interests | `pkg/dashboard/api_contribute.go` |
| `PUT` | `/api/contribute/interests` | Public | Contribute Interests | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contributors` | Dashboard auth/session | Contributors List; honors `Accept-Encoding: gzip` | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contributors/{id}` | Dashboard auth/session | Contributor Get | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contributors/{id}/wall-mute` | Owner only | Mute or unmute a contributor from posting to the contributor wall; action is audit logged. | `pkg/dashboard/api_contribute.go` |
| `PUT` | `/api/contributors/{id}/trust` | Owner only | Contributor Trust | `pkg/dashboard/api_contribute.go` |
| `PUT` | `/api/contributors/{id}/agent-role` | Owner only | Contributor Agent Role | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/mcp/join` | Public (opt-in `contribute.external_agent_join`; GitHub sign-in required; 404 when off) | Start a sponsor-authenticated external contributor agent enrollment (GitHub device flow); body `{agent}`; returns `id`, one-time `secret`, `user_code`, `verification_uri`; rate limited per source address ([docs](../contributor-mcp-join.md)) | `pkg/dashboard/contributor_mcp_join.go` |
| `POST` | `/api/contribute/mcp/join/poll` | Public (enrollment `id` + `secret`) | Advance an enrollment: `authorization_pending`/`slow_down`, `pending` owner review, then a one-time `hive_contrib_` token as `issued`; `502` on a transient GitHub outage (retry), `429` when polled too early ([docs](../contributor-mcp-join.md)) | `pkg/dashboard/contributor_mcp_join.go` |
| `GET` | `/api/contribute/mcp/whoami` | Contributor MCP bearer (`hive_contrib_`) | Identity, newcomer tier, scopes and claim cap of an issued enrollment token ([docs](../contributor-mcp-join.md)) | `pkg/dashboard/contributor_mcp_join.go` |
| `POST` | `/api/contribute/mcp/tools` | Contributor MCP bearer (`hive_contrib_`; 404 when off) | Contributor MCP: one JSON-RPC 2.0 request per POST; tools to list, claim, heartbeat, submit, release and report on Hive tasks, each checked by the trust policy before any GitHub write ([docs](../contributor-mcp.md)) | `pkg/dashboard/contributor_mcp_tools.go` |
| `GET` | `/api/contribute/mcp/tools` | Public (404 when off) | Always `405`: the contributor MCP serves no event stream | `pkg/dashboard/contributor_mcp_tools.go` |
| `GET` | `/api/contributors/mcp/join` | Owner only | List external agent enrollments with `source` address and `started_at` for sponsor-phishing review ([docs](../contributor-mcp-join.md)) | `pkg/dashboard/contributor_mcp_join.go` |
| `POST` | `/api/contributors/mcp/join/{id}/{decision}` | Owner only | Approve (`approve`) a pending enrollment or revoke (`revoke`) a pending or issued one; audited ([docs](../contributor-mcp-join.md)) | `pkg/dashboard/contributor_mcp_join.go` |
| `GET` | `/api/contributors/mcp/kill` | Owner only | List the contributor MCP kill switches that stand, most recent first ([docs](../contributor-mcp.md#stopping-an-agent)) | `pkg/dashboard/contributor_mcp_killswitch.go` |
| `POST` | `/api/contributors/mcp/kill/{decision}` | Owner only | Stop (`stop`, body `{agent, repo, reason}`) or resume (`resume`, body `{agent, repo}`) external agents per agent, repository, agent in a repository, or the whole endpoint; audited and saved across restarts ([docs](../contributor-mcp.md#stopping-an-agent)) | `pkg/dashboard/contributor_mcp_killswitch.go` |
| `PUT` | `/api/contributors/{id}/agent-role-grants` | Owner only | Contributor Agent Role Grants | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contributors/{id}/revoke` | Owner only | Contributor Revoke | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contributors/{id}/requeue` | Dashboard auth/session | Contributor Requeue | `pkg/dashboard/api_contribute.go` |
| `DELETE` | `/api/contributors/{id}` | Owner only | Contributor Delete | `pkg/dashboard/api_contribute.go` |
| `GET` | `/contribute/dossier/{username}` | Public | Contributor Dossier Page (HTML) | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/run-stats` | Public | Contribute Run Stats; its `models` array takes the same optional `group=canonical` as `/api/contribute/run-stats/models` and carries `canonical_model` on every row ([#18718](https://github.com/hivecommons/hive/issues/18718)) | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/runs` | Public | Contributor run history: newest-first issue and rework runs share one `days` window and `limit`. Rework rows have `kind: "fix-pr"`, `fix_prs`, and `fix_push` (`pushed`, `not_pushed`, `refused` when GitHub denied the relay's push and the run is `outcome: "blocked"`, or omitted when unknown; a `refused` row is outside the push rate, [#24966](https://github.com/hivecommons/hive/issues/24966)). Older rework was not recorded. An issue run that produced nothing carries `no_result: true` and keeps `outcome: "completed"` ([#24003](https://github.com/hivecommons/hive/issues/24003)). `pane_tail` is only available to owner/read-write viewers. | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/decisions` | Owner/read-write | Contribute Hub Decisions | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/dossier` | Public | Contribute Dossier Get | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/dossier` | Public | Contribute Dossier Update | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/leaderboard/contributor/{username}/heraldry` | Public | Contributor Heraldry | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/cards/player/{asset}` | Public | OpenAPI alias for a cacheable contributor social-card SVG (`asset` is `<github-login>.svg`). | `pkg/dashboard/social_cards.go` |
| `GET` | `/api/cards/achievement/{login}/{asset}` | Public | OpenAPI alias for a cacheable attained-achievement SVG (`asset` is `<achievement-id>.svg`). | `pkg/dashboard/social_cards.go` |
| `GET` | `/api/cards/leaderboard/{asset}` | Public | OpenAPI alias for a cacheable leaderboard-summary SVG (`contributors.svg`, `teams.svg`, or `swarm.svg`). | `pkg/dashboard/social_cards.go` |
| `GET` | `/cards/player/{asset}` | Public | Cacheable 1200×630 SVG social card for one public contributor profile. | `pkg/dashboard/social_cards.go` |
| `GET` | `/cards/achievement/{login}/{asset}` | Public | Cacheable SVG achievement-unlocked card for an attained Achievement System 2.0 badge. | `pkg/dashboard/social_cards.go` |
| `GET` | `/cards/leaderboard/{asset}` | Public | Cacheable SVG summary card for `contributors`, `teams`, or `swarm`. | `pkg/dashboard/social_cards.go` |
| `GET` | `/share/player/{login}` | Public | Share landing page with Open Graph/Twitter metadata for a contributor card and link to the public dossier. | `pkg/dashboard/social_cards.go` |
| `GET` | `/share/achievement/{login}/{achievementID}` | Public | Share landing page with metadata for an unlocked achievement card and link to the public dossier. | `pkg/dashboard/social_cards.go` |
| `GET` | `/share/leaderboard/{board}` | Public | Share landing page with metadata for a public leaderboard card and link to live standings. | `pkg/dashboard/social_cards.go` |
| `PUT` | `/api/contribute/help-links` | Owner/read-write | Contribute Help Links | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/operators/message` | Public path; caller identity resolved server-side (401 anonymous, 403 without a profile) | Returns only the signed-in contributor's unacknowledged operator messages; no username/body field can select another recipient ([#8461](https://github.com/hivecommons/hive/issues/8461)). | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/operators/message` | Owner/read-write | Sends a sanitized, length-capped one-to-one operator note to a contributor profile, persists it until acknowledgement, and pushes it to matching live relay sockets only ([#8461](https://github.com/hivecommons/hive/issues/8461)). | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/operators/message/ack` | Public path; caller identity resolved server-side | Acknowledges the signed-in contributor's own message, optionally recording a short sanitized reply for operators. | `pkg/dashboard/api_contribute.go` |

### Worker route failures (hivecommons/hive#25981)

`/api/contribute/worker-presence` and `/api/contribute/role-work` (with
`/claim`, `/renew` and `/release`) answer a failure as JSON with `ok: false`,
`error` and a machine-readable `reason_code`: `429 identity_rate_limited` and
`503 identity_unavailable` (both with `Retry-After` and `retry_after_s`) when
GitHub cannot confirm the caller's token right now, `500
review_state_unreadable` when the reviewer lane cannot be read, `500
internal_error` for a bug. A missing or rejected credential is still a plain
`401`. The claim's own refusals keep their claim-result shape (`status` and
`reason`, no `reason_code`): a 409 `held`/`not_in_lane` and the claim's own
429 `at_cap` are read from `status`, not the status code alone. The hive logs
each 5xx it answers on these routes once (`worker route
answered 5xx`, with route, instance, reason and duration). A `500` that is an
HTML page with no `reason_code` came from the hosted Ingress, not the hive:
see [When a worker route fails](../clanker-hive-agent-roles.md#when-a-worker-route-fails).

### Issue claims (hivecommons/hive#8380)

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/claims` | Dashboard auth | Every live worker claim (`{enabled, claims:[…]}`); `enabled:false` when `claims.enabled: false` | `pkg/dashboard/claims_api.go` |
| `GET` | `/api/claims/{owner}/{repo}/{number}` | Dashboard auth | `{held, claim}` for one issue | `pkg/dashboard/claims_api.go` |
| `POST` | `/api/claims/{owner}/{repo}/{number}` | Signed-in / hub-proxied / GitHub-token caller claims as a **human** under their login; a verified owner token claims as the owner | Body `{force, ttl_s, session}`. 200 with `outcome` `claimed`/`renewed`/`taken_over`; 409 with `outcome` `held` (same rank, retry with `force`) or `refused` (higher rank holds it) and a `hint` | `pkg/dashboard/claims_api.go` |
| `DELETE` | `/api/claims/{owner}/{repo}/{number}` | Same identity rules | Body `{force, reason}`. Releases your claim or a lower-ranked holder's; `force` with a verified owner role releases regardless of holder | `pkg/dashboard/claims_api.go` |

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
| `GET`/`POST` | `/api/v1/status` | GitHub token + allowlist | Contributor status summary | `pkg/dashboard/api_contribute.go` |
| `GET`/`POST` | `/api/v1/queue` | GitHub token + allowlist | Paginated ready-work listing (`?limit=<int>&offset=<int>`) over the actionable/offerable backlog | `pkg/dashboard/api_contribute.go` |
| `GET`/`POST` | `/api/v1/activity` | GitHub token + allowlist | Contributor activity feed | `pkg/dashboard/api_contribute.go` |
| `GET`/`POST` | `/api/v1/contributors` | GitHub token + allowlist | Contributor list | `pkg/dashboard/api_contribute.go` |
| `GET`/`POST` | `/api/v1/knowledge` | GitHub token + allowlist | Knowledge export | `pkg/dashboard/api_contribute.go` |
| `GET`/`POST` | `/api/v1/me` | GitHub token (self-scoped, no allowlist) | Current contributor profile | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/v1/contributor/me/stats` | Contributor registration token (`Authorization: Bearer`; self-scoped, no contributor parameter) | The caller's own standing, schema `hive.contributor.stats/v1` ([#25051](https://github.com/hivecommons/hive/issues/25051), Forager H15): `contributor`, `window` (`all_time`), `tasks_completed`, `prs_opened` (completions that reported a PR), `prs_merged`, `tier` (`name`, `allows[]`, `next` with `name`, `requires[]` from the public tier rules and `progress`, or `null` past the top) and `leaderboard` (`rank`, `of`, `opted_in`, contributors only, or `null` when opted out). Cached 60 s per contributor; 401 for a missing, expired or revoked token. A hive that predates it answers 404 | `pkg/dashboard/api_contribute.go` |
| `PUT` | `/api/v1/contributor/me/leaderboard-opt-out` | Contributor registration token (`Authorization: Bearer`; self-scoped, no contributor parameter) | The setter for the stats endpoint's opt-out ([#25179](https://github.com/hivecommons/hive/issues/25179), Forager H15). Body `{"opt_out": <boolean>}` (required; anything else is a 400) sets or clears the caller's `leaderboard_opt_out`; the response echoes `{"leaderboard_opt_out": <stored>}` and the caller's cached stats document is dropped so the next stats read reflects the change. 401 for a missing, expired or revoked token. A hive that predates it answers 404 | `pkg/dashboard/contribute_stats.go`, `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/v1/prs/{owner}/{repo}/{number}/queue-automerge` | GitHub token + merger/owner role (POST only; GET returns 405) | Queue PR auto-merge using the validated actor and current PR head | `pkg/dashboard/api_contribute.go` |

## Route details

Longer descriptions of the routes above, one sentence per line so branches that edit different sentences merge cleanly.

### GET /api/contribute/producer-allowed

Producer-turn check for a one-shot Clanker producer (`bin/producer-entrypoint.sh`): `?role=<role>&repos=<owner/name,...>` — `repos` names the list the run resolved, the hive's `role-repos` answer below or the run's worker-side fallback while the hive cannot be reached — answers `{role, allowed, refusal, exemption, reason, github_username, queue_effect, producer_max_issues, repo_weighting, drain, mode, cadence, next_allowed_at, turn_id, peek}`.
`producer_max_issues` is the hive's per-turn issue cap for the role (`governor.producer_max_issues` with its per-role override, [#28748](https://github.com/hivecommons/hive/issues/28748)): the worker files under the lower of it and its own `HIVE_PRODUCER_MAX_ISSUES`, and an absent field means the hive states no number.
It re-applies the `role-trust` gate (`refusal:"agent_role_not_permitted"`, or `"identity_unknown"`), then [Drain mode](../agent-configuration.md#drain-mode-producer-hold): while it is engaged and not past its deadline, a turn of a role whose queue effect is `produces` is refused with `refusal:"producer_drain"`, and a turn of a role that resolves or gates work (`dedupe`, `adjudicator`) is allowed.
The decision is the role's class, not the launcher.
A role on `governor.drain_exempt_roles` (`brainstorm` by default) is never refused: during Drain mode it answers `allowed:true` with `exemption:"drain_exempt"`.
`drain` is `{engaged, until}` and is present for an admitted caller whenever Drain mode is engaged (the operator's free-text reason is owner-only, so it is never in the block).
After Drain mode comes the [governor's cadence](../agent-configuration.md#governor-cadence-for-clanker-run-roles): `mode` is the governor mode and `cadence` is the decision for the role in it,
`{role, mode, queue_effect, enforced, cadence, source, interval_seconds, paused, due, refusal, reason, next_allowed_at, kicked_at, last_turn, last_asked_at}`,
where `source` is one of `mode_cadence`, `mode_policy`, `idle_cadence`, `idle_policy`, `agent_paused`, `on_demand` or `unset`, `last_turn` is `{turn_id, transport, by, instance, repo, started_at, finished_at, status, issues_filed, issues_verified, reported}` and `kicked_at` (RFC3339) names the manual kick that made the turn due,
when one did.
For a role whose class is on `governor.clanker_cadence_classes` (`produces` by default) the turn is refused with `refusal:"governor_cadence"` and `next_allowed_at` until the cadence has elapsed since the role's last turn, with `"governor_paused"` when the mode pauses it or its hive agent is paused by hand, and with `"governor_cadence_invalid"` for a cadence the governor cannot run;
for any other class `cadence.enforced` is false and the turn is never refused on it.
A pending dashboard kick is the exception to the cadence's own wait and the mode's pause: a kick of the role's hive agent that the manager accepted for delivery makes the role's next turn due at once, once, for up to an hour (`kicked_at` names it; Drain mode and a paused agent still win) ([#28317](https://github.com/hivecommons/hive/issues/28317)).
While a lane worker holds the role's due turn (a live claim on the cadence lane's turn item, `cadence:turn`#1) the answer is `allowed:false` with `refusal:"turn_claimed"` and a reason naming the holder, so the scheduled one-shot entry point and a lane worker of the same role cannot both run the same due turn ([#26319](https://github.com/hivecommons/hive/issues/26319)).
An allowed answer **starts the turn**: the hive records it and returns `turn_id`.
`?peek=true` computes the same answer and records nothing.
The caller must not start a turn unless `allowed` is true.


### GET /api/contribute/role-repos

The managed repositories a worker role covers ([#28769](https://github.com/hivecommons/hive/issues/28769)): `?role=<role>` answers `{role, repos, restricted, github_username, refusal, reason}` where `repos` is every repository the hive manages for the role — the role's own scope when it declares one, `project.repos` otherwise — org-qualified and in `project.repos` order, minus those a pause holds back entirely, and `restricted` names each restricted repository with its setting (`paused`, `open_prs:off`, `open_prs:workflow_only`, `auto_merge:off`, comma-joined when more than one applies; the operator's free-text pause reason is owner-only and never in the answer)
A repository whose pull-request or auto-merge setting restricts it stays in `repos` and appears in `restricted` too: `open_prs` off or workflow_only, per repo or `project.open_prs: false` hive-wide, still allows the analyse-comment-file-issues work a producer turn is for, so a write-restricting setting never silently ends producer coverage. It re-applies the `role-trust` gate (`refusal:"agent_role_not_permitted"`, or `refusal:"config_unavailable"` when the hive's own config cannot be read)
`bin/producer-entrypoint.sh` and the lane worker's produce adapter substitute this list into the producer prompt's `@@REPOS@@`/`@@REPO_OF_RUN@@` placeholders, so a worker-side `HIVE_PRODUCER_REPOS` is only the fallback while the hive cannot be reached; an empty `repos` answer is authoritative (the turn is not run), never a signal to fall back. The answer starts no turn and records nothing.

### POST /api/contribute/role-turn

Turn report from a Clanker-run role (`bin/producer-entrypoint.sh`): `{role, phase, turn_id, status, issues_filed, issues_verified, instance, repo, issues, pulls}` (the last four are optional: the worker's name and the repository the turn focuses on,
shown while it runs, and the issues and pull requests it opened as `owner/repo#number`, at most 50 of each, linked once it has finished; for a producer-class role the repository and the items also record the repository's last producer visit, the evidence behind the dashboard's producer rotation flag, hivecommons/hive#28769) with `phase` `started` or `finished` answers `{ok, recorded, role, phase, reason, turn}`.
A `started` report quoting the `turn_id` that `producer-allowed` returned confirms that turn in place (its start stays the moment it was allowed); any other id is recorded as a turn starting now.
A `finished` report closes the role's current turn with the status and issue counts (each clamped to 0-1000, status to 64 characters); when `turn_id` names an earlier turn it answers `recorded:false` and changes nothing.
The report is accounting for the [governor's cadence](../agent-configuration.md#governor-cadence-for-clanker-run-roles) and the dashboard: it never grants a turn, and the role is paced the same without it. 400 for malformed JSON or another `phase`.


### GET /api/contribute/role-work

Items the named role's work lane offers, each with its claim state: the review queue for `reviewer` (only the heads a reviewer can still claim: a head with a settled aggregate verdict for its current head is withheld with reason `review_settled`,
as is one whose configured perspectives all have a verdict on file before the aggregate is collected, while an unreviewed head or one whose aggregate is still being collected is offered;
the queue applies the webhook re-reads made since the last evaluation cycle, so a pull request that was opened, pushed to or marked ready is offered without waiting for the next full listing ([#28079](https://github.com/hivecommons/hive/issues/28079))),
open PRs with failing or unstable checks for `ci-maintainer` (the hive's own held PRs included; a held PR a person opened and a forward-merge sync branch are left off, [#29094](https://github.com/hivecommons/hive/issues/29094)) (`ci_queue`, carrying repo, number, head SHA, failing check names, run ids,
a checks log link, author, labels, stage, `held`, and the hive fixer's queue position when it has queued its own fix;
a red the hive triaged as unrepairable or already holds a pending fix on, a held person's PR and a forward-merge sync head are left off the lane and appear in neither `items` nor `withheld`; a head a CI worker reported nothing to push on is named in `withheld` until the head moves,
under `pr_no_work_needed` with the worker's reason for a release with outcome `not_writable`, `no_work_needed` or `blocked`, and under `pr_superseded` for a `superseded` report the hive recorded;
a `no_work_needed` head is also offered again when its checks end differently, a reviewer asks for changes, it conflicts with its base, or its window lapses while it still needs work ([#25979](https://github.com/hivecommons/hive/issues/25979)), so `offerable_total` counts only the offerable rows while `lane_total`, `actionable_total` and `total` include the withheld ones;
the page carries `snapshot_stale` and the snapshot timestamps when it was built from a last-good or restored snapshot), and lane-filtered actionable issues for an issue role.
An issue role's lane also carries the board's stage-070 fixing PRs (`source` `fix_review`, `fix_conflict` or `fix_ci`; the hive's own PRs are excluded — the rework path carries those, `contribute.hive_authored_rework`) and, for `scanner` only, claimed-stage issues whose claim lapsed (`source` `stale_claim`);
every board-derived row adds `priority_label`, the fixing rows add `fix_reason`, `failing_reason`, `review_summary`, `failing_checks`, `conflicting`, `from_fork` and `branch_writable` and report their withheld rows in the separate `fixing_*` vocabulary (`fixing_shared_ci_incident`,
`fixing_fork_not_pushable`, `fixing_author_engaged`, `fixing_human_author`, `fixing_already_taken`, `fixing_no_fixable_signal`, …) rather than the issue ladder's codes (a head a fixer reported nothing to push on or superseded is withheld under the fix queue's own `pr_no_work_needed`/`pr_superseded` until its head moves,
[#25979](https://github.com/hivecommons/hive/issues/25979)), while a `stale_claim` row carries `failing_reason` alone beside `priority_label` and its withheld rows keep the issue ladder's codes (an umbrella,
an owner-only issue, a tracker, a cooldown, an operator `#queue-hold` park, a remembered live-gate refusal, an in-flight hold, a person's claim (`human_claim`),
a merged or open covering pull request, issue churn, a dependency block, a workflow label, an owner-grace window or a contribute filter among them — the ladder's step-5 and filter gates,
which the takeover applies on the board row).
On the issue lane `items` is what the dispatcher would hand a connection with no narrower gates of its own: items the admission ladder withholds (a claim by another holder,
an open covering PR, a tracker, a cooldown, an operator queue hold, a repository-level refusal) move to `withheld`, each with its `reason`, the `task_unavailable.filtered` key the relay prints (`filtered`),
a `short` phrase and `detail`.
Close-terminal issue rows are filtered once more for the authenticated caller: a caller without a server-verified permission to close issues in that repository sees the row in `withheld` with reason and filtered key `close_permission`, rather than in `items`.
That makes `offerable_total` caller-specific; `lane_total`, `actionable_total` and `total` retain the lane-wide depths.
An author-owned PR returned to a contributor at `stage/072` joins the lane as `source: rework_author_owned`; it is withheld as `owner_working` while the owner's own live clanker has it and as `in_flight` while its freshly pushed head is still in CI/re-review,
its lane already holds the rework, or a hold is on it, as `no_progress` once `hub.clanker_lane_no_progress_cap` clanker turns ended on its head without a push (or one released with `reason: not_writable`;
a worker that cannot push the branch states it as the `not_writable` outcome, which withholds the head at once under `pr_no_work_needed` instead), until the head moves (under the simple workflow,
while the author's own relay is connected and the head's turns are not spent, a `not_writable` outcome takes the row from the logins that reported it only,
moving it to their `withheld` with `filtered: rework_cannot_push`, [#28233](https://github.com/hivecommons/hive/issues/28233));
Those author-owned rework rows are served by this REST lane and its claim endpoint, and, with `contribute.relay_lane_rework` on (the default), by the websocket task selector too: an idle relay that holds the role is handed a row it may fix as a `fix-pr` task once it has neither a queued fix nor an admissible issue,
under the same one-fixer rule as a lane claim, so a row is never held by a relay and a lane worker at once ([#26249](https://github.com/hivecommons/hive/issues/26249)). the dispatcher's own connection-level gates (repo scope,
push holds, an active stacking plan's hold) are not counted, so on a stacking-configured hive a stack-held item can still appear in `items`;
`offerable_total`, `actionable_total` (the board's actionable-row count, every one of which appears in `items` or `withheld`; fix-queue and author-owned rework pull requests in `items` are not board rows and are not counted in it) and `lane_total` name the depths (`total` is the raw lane).
Beside the admission ladder's own codes (a person's claim is `human_claim`, any other live hold `in_flight`; a pull request that an open stack pull request carries at its current head is also withheld as `in_flight`,
whichever source listed it, fixing rows included, rather than under a `fixing_*` code, with a `detail` naming the stack pull request, [#28122](https://github.com/hivecommons/hive/issues/28122)),
the reasons `blocked`, `needs_human`, `meta_tracker`, `partially_addressed`, `role_mismatch` and `settled_after_push` cover rows that are actionable but not offerable,
and the accounting codes `closed_row`, `unreadable_row`, `duplicate_row` and `unclassified` cover board rows that are not workable.
On the `reviewer` lane each offered row also carries `author`, and a head with a review-swarm dispatch still live under `review.pending_ttl` (`pending_since` present and `pending_expired` false on the review queue, with the assigned agent still able to work) is withheld as `in_flight` and refused `not_in_lane` by the claim; an expired retained row or one assigned to a paused, quota-exhausted or login-blocked agent does not withhold it, so `offerable_total` counts only heads a reviewer worker will take ([#25953](https://github.com/hivecommons/hive/issues/25953)).
On the `adjudication_queue` lane (`role=adjudicator`) `items` is the escalated half of the in-pod adjudicator's work (pull requests that are escalated, hive-authored and carry none of `reviewer-passed`, `reviewer-recommend-close` or `reviewer-handoff`, oldest first; its kick also hands it the items that ask a person, which only the `your_turn` source below serves) and `offerable_total` is the adjudication demand count;
the lane is dormant below the level gate and the listing is empty with the reason (see [Run an adjudicator](../clanker-hive-agent-roles.md#run-an-adjudicator)).
A worker that names the source `your_turn` in `sources` is also offered the board's rows that ask a person — issues and changes, any author — each with `item_id`, `item_type`, `revision` and `ask`, once per revision and only once its checks and review are done, withheld under `recommended_at_revision`, `checks_running`, `review_running`, `no_answer_at_revision` or `in_pod_adjudicator` (a kick handed the item to the hive's own adjudicator, which holds it for its hold window unless a kick-failover release ended it early — a lane opted into `standby.kick_failover` ends the hold for the delivery that created it once that delivery's turn is classified over);
`wait=<seconds>`, 25 at most, holds an empty listing open until an item starts asking ([#28793](https://github.com/hivecommons/hive/issues/28793), see [Adjudicator recommendations](../adjudicator-recommendations.md)).
On the `cadence` lane (a producer role with no item lane, for example `strategist` or `redteam`, and `dedupe`, which this lane holds to its own governor cadence whatever `governor.clanker_cadence_classes` lists) `items` is the role's one due turn — `source` `cadence`,
the reserved repo spelling `cadence:turn` (a colon, so no managed repository can canonicalize to it), `number` 1 — while the governor's cadence for the role allows a turn to start,
and empty while the cadence holds the role, or, for a role the governor paces with nothing (no cadence set, an on-demand hive agent, a `continuous` cadence,
a class off `governor.clanker_cadence_classes`), while the lane's own one-hour minimum since the last turn's start holds it, with `refusal:"cadence_lane_min_interval"`,
the cadence block's own refusal otherwise, and `cadence.next_allowed_at` either way;
a live claim keeps the item listed for its holder, so `offerable_total` is 0 or 1 and is the role's queue-depth signal ([#26319](https://github.com/hivecommons/hive/issues/26319)).
`limit` defaults to 50 and caps at 200 (the `withheld` page caps at 200 rows).
A role with no work lane is refused 409 with the reason ([#25060](https://github.com/hivecommons/hive/issues/25060)) The `reviewer` listing reuses the parsed verdict and dispatch files until they change on disk,
as the claim does ([#26188](https://github.com/hivecommons/hive/issues/26188)) On the issue lanes and the `reviewer` lane every row that is a priority item carries `priority: true` and `priority_reasons` (`starred`,
`end_user`, `high_priority`, `unblocks`) and is listed first, each class in its earlier order, with one ordinary row after every `hub.priority_items.ordinary_after` priority rows,
and the page is cut after that ordering.
The one exception that does not follow `hub.priority_items`: an author-owned rework row on offer past `hub.pr_wait_offer_limit` has `offer_past_limit` added to its `priority_reasons` and is listed first even with `hub.priority_items` disabled; the `ci_queue` lane stamps neither field.
The mark never moves a withheld item into `items` ([#26224](https://github.com/hivecommons/hive/issues/26224)).
While [Drain mode](../agent-configuration.md#drain-mode-producer-hold) holds the role (its queue effect is `produces` and it is not on `governor.drain_exempt_roles`) the lane is not read: the answer is a 200 with no offerable items,
`refusal:"producer_drain"`, a `reason` saying until when, and `drain` `{engaged, until}` (never the owner-only free-text reason), so a queue-depth autoscaler scales to zero ([#26131](https://github.com/hivecommons/hive/issues/26131))
On an issue lane two optional query parameters make the listing an ask in the contributor round-robin ([#26265](https://github.com/hivecommons/hive/issues/26265)): `instance` (the worker's instance, as on the claim) says an idle worker of the caller is waiting, and `sources` (comma-separated lane sources, `*` or absent for all) says what it takes;
the page then carries `rotation` (`enabled`, `turn`, `your_turn`, `waiting`, `turn_pass_after_s`, `retry_after_s`).
On the reviewer lane `instance` alone makes the listing an ask ([#26271](https://github.com/hivecommons/hive/issues/26271)): `sources` is not read, the worker waits only for heads in repositories the caller's verdict grant covers, and the page carries the same `rotation`.
Outside merge trains first ([#26263](https://github.com/hivecommons/hive/issues/26263), `auto_merge.pr_overlap.outside_trains_first`): after the priority order (an operator queue pin still leads an issue lane),
pull requests that are members of a merge train are listed behind the other items while pull requests outside trains wait in their repository, a member that is not the front and whose only problem is its base is on `withheld` with reason `merge_train_waits_for_front` unless it is a priority item or has waited past `train_member_max_wait_minutes`,
in which case it is offered without `merge_train_no_rebase`;
an offered member that is not the front and has a defect of its own carries `merge_train_no_rebase: true` and `merge_train_note`.
On the `reviewer` lane, where nothing is withheld, every offered member that is not the front carries the mark.


### POST /api/contribute/role-work/claim

Take or renew one lane item for the caller.
The optional `instance` field (1-64 characters of letters, digits, dots, underscores or dashes, anything else 400) names one worker process of the caller's login: the claim holder becomes `login#instance`,
so many workers sharing one login serialize — a second worker's claim of the same item is a 409 `held` naming the holder, never a renewal, while the owning worker's re-claim renews. 409 names the current holder and expiry when another worker holds it,
and an item outside the role's lane is refused.
A claim on a stage-070 fixing row is exclusive per pull request across every lane that offers it — the issue lanes and the CI queue alike, since both can hand out the same red 070 PR — so a claim arriving on another lane answers `held` naming the holder too.
A granted claim on an issue the hive took back from an idle draft carries `released_drafts` (their numbers) and `released_drafts_note` (how to start from them) ([#28005](https://github.com/hivecommons/hive/issues/28005)).
On the reviewer lane an item the lane withholds from the caller (a settled head, a head with a swarm review in flight, a PR out of a review stage, a head with a failed gating check, the caller's own PR, a repository outside the caller's verdict grant) is refused `not_in_lane` with `withheld_reason` naming the code its `withheld` row carries.
On an issue lane a claim on an issue is decided by the admission ladder the listing uses, run at claim time, plus up to two live forge reads: an issue the listing would withhold (a person's claim (`human_claim`),
whatever login holds the claim or opened the covering pull request, an open pull request covers it (`open_pr_claim`, `open_pr_linked`, `covering_pr_stalled`),
a tracker, a cooldown, an operator hold, a lease in flight, ...) is refused `not_in_lane` with `withheld_reason` and the `withheld` row, and an issue a relay is working from task selection is refused 409 `held` with `held_by` naming the relay;
the holder's own re-claim is never judged ([#26157](https://github.com/hivecommons/hive/issues/26157)).
With `contribute.contributor_round_robin` on, a new claim on an issue lane is refused when the item is reserved for another contributor, whose turn it is: it answers 409 `status: "withheld"` with `withheld_reason` (`contributor_turn`, or `contributor_continuity` for PR rework still kept for the contributor who opened or last worked it), `turn`, `turn_until` and a plain `reason`; a renewal is never refused this way ([#26265](https://github.com/hivecommons/hive/issues/26265)).
A new claim on the reviewer lane is refused the same way, with `contributor_turn` only: a review is never kept for the pull request's author ([#26271](https://github.com/hivecommons/hive/issues/26271)).
The first live read asks whether an open pull request already closes the issue, or a hold or a lost triage label stops it (`open_pr_linked` or `live_gate`; a failed read admits).
The second follows only when the first admits and the hive's claim ledger records an open draft or do-not-merge pull request of the same repository for the issue,
and applies the relay hand-out's unfinished-draft rule: a draft another worker is finishing, an ended hive task's unfinished draft, a contributor fork's draft the hive may still take over,
or a pull request that cannot be read is refused `not_in_lane` with `withheld_reason` `live_gate` (a repository on another forge has no draft to read).
The listing does not apply this rule and the refusal is not remembered, so a relay can still be handed the draft ([#27863](https://github.com/hivecommons/hive/issues/27863)).
A claim on a `stale_claim` row runs the same two reads and answers a plain `not_in_lane`.
A pull request on an issue role's lane whose head the lane has given up on — its clanker turns ended without a push past `hub.clanker_lane_no_progress_cap`, or a worker released it with `reason: not_writable` — is likewise refused `not_in_lane` with `withheld_reason` `no_progress` until the head moves ([#25999](https://github.com/hivecommons/hive/issues/25999)).
A pull request on an issue role's lane whose only known defect is a conflict is read on GitHub before it is handed out, and refused `not_in_lane` with `withheld_reason` `conflict_cleared` when the conflict is gone;
a failed read, or a mergeability GitHub is still computing, admits, and a row already held on that lane (a renewal included) is not re-checked ([#28105](https://github.com/hivecommons/hive/issues/28105)).
A login that released a pull request with `outcome` `not_writable` is refused that head while it is still offered to others (see the listing above): `not_in_lane` with `withheld_reason` `rework_cannot_push` ([#28233](https://github.com/hivecommons/hive/issues/28233)).
On the `ci_queue` lane a head the listing withholds because a worker reported nothing to push on it is refused `not_in_lane` with `withheld_reason` naming the code its `withheld` row carries (`pr_no_work_needed` or `pr_superseded`), until that withhold lifts;
a pull request that is not on the lane at all (its checks went green, the hive triaged the red as unrepairable, or a hive fix is pending on it) is refused `not_in_lane` with a `reason` and no `withheld_reason`. 429 `at_cap` with `running`,
`max_runners` and a reason when the caller is over capacity: the relay's advertised fan-out bounds ONE worker instance, and a grant's `max_runners` bounds the login's whole fleet of instances together.
Claims expire after `hub.clanker_lane_claim_ttl_s` seconds (default 60, floor 15) without renewal.
A claim whose holder stops renewing can also end before its TTL: once the claim's last renewal is older than the presence window and the holder has no live presence (for a `login#instance` holder, that instance's own worker-presence row or a row naming the item as being worked;
for a bare login, a relay heartbeat or any row of the login for the role), the lane listing and the cleanup tick release it with reason `holder_not_live` ([#25724](https://github.com/hivecommons/hive/issues/25724)).
Renewing is itself proof of life, so a holder that keeps renewing is never released this way, and with the default TTL (shorter than the presence window) the TTL alone ends a dead holder's claim.
A hive that restarted judges no holder absent until the process has been up for the longer of `hub.clanker_lane_holder_boot_grace_s` seconds (default 300) and a whole presence window (15 minutes at the defaults), because presence is in memory and empty after a restart while claims are read back from the ledger, and a holder that heartbeats at its normal cadence must have had time to be seen.
An item whose holders keep vanishing is backed off: from the second consecutive `holder_not_live` release its claim answers 409 `backing_off` with `not_before` and `attempts` (1 minute, doubling to a 15 minute cap; a holder's own release clears the count).
A claim is also released, with reason `item_gone`, when its item closed or merged ([#25952](https://github.com/hivecommons/hive/issues/25952)).
The claim and renew answers and `GET /api/contribute/role-work` report the live value as `claim_ttl_s`.
The registry is a durable ledger (`clanker-lane-claims.json` in the hive's contributors data directory, re-read under a file lock on every claim, renew and release), so a claim survives a hive restart and every process sharing that directory refuses the same holders;
a lane row carries `claimed_by`, `claimed_since` (when the holder took it) and `claim_expires_at` whenever a record exists — a past expiry marks a stale,
takeable record that the next claim, renew or release of any item prunes ([#25906](https://github.com/hivecommons/hive/issues/25906)) On the `reviewer` lane a claim builds only the one queue entry it asks about,
from the same inputs as the listing (the last enumeration with the webhook re-reads since, the verdict artifact, the dispatch state, the stage store), so it never waits for a rebuild of the whole review queue;
an item another worker holds is answered `held` from the claim store before the lane is read, so that answer can precede a `not_in_lane` the lane would also give.
Every claim time the hive serialises (`claimed_at`, `expires_at`, `claimed_since`, `claim_expires_at`) is UTC with a `Z` suffix ([#26188](https://github.com/hivecommons/hive/issues/26188)).
While [Drain mode](../agent-configuration.md#drain-mode-producer-hold) holds the role a new claim is refused 409 with `status:"drained"`, `refusal:"producer_drain"`, a `reason` saying until when and the `drain` block; renew and release are not refused, so a worker finishes the item it already holds ([#26131](https://github.com/hivecommons/hive/issues/26131)).
On the `cadence` lane the claim IS the turn: a successful claim starts the role's turn record (the answer carries its `turn_id`, and the cadence clock restarts exactly as an allowed `producer-allowed` answer does),
a claim while the cadence — or the lane's one-hour minimum, for a role the governor paces with nothing — holds the turn is refused 409 `not_in_lane` with that refusal's own reason,
and a presence heartbeat naming the turn item renews the holder's claim like any other ([#26319](https://github.com/hivecommons/hive/issues/26319))


### POST /api/contribute/role-work/release

Release the caller's claim; takes the same optional `instance` field as the claim, scoped to that worker's own claim.
On an issue role's lane a release that ends a turn without a pushed head (`outcome` `completed` or `failed`, or `reason` `no_head`; an `abandoned` release counts nothing) counts against the head the claim was taken at: after `hub.clanker_lane_no_progress_cap` such turns (default 2),
or one release with `reason: not_writable`, the head is withheld from the lane as `no_progress` until it moves, and the answer carries `no_progress_turns`,
`no_progress_head` and `no_progress_withheld` ([#25999](https://github.com/hivecommons/hive/issues/25999)).
The result itself is recorded where the hive already records it for the role: `/api/contribute/review-verdict` for the reviewer lane, the fix the claimant pushes to the PR head with its own login for the `ci_queue` lane, the forge for an issue lane.
On an issue lane's pull request, `outcome` `superseded` (with `superseded_by`) `no_work_needed` or `not_writable` (with `reason`) is acted on, as are `no_work_needed` and `blocked` on an issue: the hive verifies a superseded report and closes its own PR or asks the owner once, withholds that head from the fix lanes until it moves (a `not_writable` report can withhold it from its reporters only;
see the claim above; a head whose commit messages must be rewritten is withheld from everybody), and answers what it did under `no_work` (see [Clanker hive agent roles](../clanker-hive-agent-roles.md)).
A `no_work_needed` on an issue whose `reason` is the worker's own failure (claim not live, push rejected, pull request not opened) is booked as an idle turn and answered `{"outcome":"idle"}`: the issue is not withheld as done and that report does not ask the owner ([#27695](https://github.com/hivecommons/hive/issues/27695)).
On a `ci_queue` lane pull request the same outcomes are acted on, plus `blocked` (whose `reason` names the item the head waits on), and the `head_sha` the release carries keys the report on the head the worker was handed — the hive withholds that head from the lane under `pr_no_work_needed` with the worker's reason (`pr_superseded` for a recorded `superseded` report) until it moves (a `no_work_needed` head also when its checks end differently,
among the other lifts the listing row names), and answers under `no_work`;
none of these outcomes settles the item (only a `head_pushed` release does), so a report the forge check refused leaves the pull request on offer.
A `no_work_needed` on a pull request claimed for its conflict alone, once GitHub shows that conflict gone, is not recorded and asks nobody: it is answered with `"no_work": {"outcome":"no_work_needed","withheld":false,"resolution":"conflict_cleared"}` plus `head_sha`, unless another defect is known or checks on that head were cut off ([#28105](https://github.com/hivecommons/hive/issues/28105)).
A `blocked` report on an issue whose named blocker cannot be waited on — the issue itself, its own fix pull request, or a closed, missing or cyclic blocker — is not recorded as a verdict and asks nobody: it is answered with `"no_work": {"outcome":"blocked","withheld":false,"refused":true,"reason":"…"}` naming what to report instead (the top-level `outcome` still echoes `blocked`), nothing is written on the issue and no verdict withholds it, so it stays workable; the report is booked as an idle turn, so the row is not instantly re-offered to the same phrasing. A reason that also names a person's or owner's action keeps the ordinary owner-question routing instead ([#29179](https://github.com/hivecommons/hive/issues/29179)). A report whose reason names nothing the hive can check at all — no item, person, date, outside event, ask or hive step — is refused the same way and answered as an idle turn with the refusal in its note.
On the `adjudication_queue` lane an `outcome` of `repair`, `de-escalate`, `recommend-close` or `hand-off` (with `reason`, and `next_step` for a hand-off) is the adjudicator's verdict: the hive records it on the pull request before freeing the claim.
See [Run an adjudicator](../clanker-hive-agent-roles.md#run-an-adjudicator).
On the `cadence` lane the release ends the turn the claim started: the `outcome` becomes the turn's status and the optional `issues_filed` / `issues_verified` counts and `issues` (the filed issues, as `owner/repo#number`) are recorded on the turn record ([#26319](https://github.com/hivecommons/hive/issues/26319)).


### POST /api/contribute/review-verdict

Record one outside reviewer's structured verdict for one perspective at the PR's current head.
The body carries the reviewer-farm worker's optional `role` and `instance`: a STALE holder — a worker whose lane claim expired and whose item was taken over by another worker of the SAME login — is refused 409 with `status:"stale_holder"` and a `reason` naming the takeover instead of racing the new holder's turn; the check runs after the verdict grant and never names another contributor's holder.
The hive applies the resident admission checks (head match, no self-review, one verdict per PR/head/perspective, and the hourly limits: per reviewer login,
`review.external_verdicts.reviewer_limit_per_hour`, default 30, raised for a login whose `hub.clanker_agent_grants` reviewer entry sets `max_runners` to `max_runners` x perspectives x `review.external_verdicts.reviews_per_runner_per_hour`,
default 6;
per PR, the larger of `review.external_verdicts.pr_limit_per_hour`, default 10, and perspectives x `review.external_verdicts.pr_reviews_per_hour`, default 3;
each perspective verdict costs one admission and an array is admitted whole or not at all), posts a `COMMENT` review, and records through the same path a resident verdict uses.
The limits are an abuse bound sized from what the login is granted to run, not a review budget; a 429 `reason` names the settings that size the limit, and the answer carries a `Retry-After` header and the same whole seconds in `retry_after_s`, the wait after which the same payload can be redelivered.
The shipped `bin/hive-review-verdict.sh` does not act on it yet and exits non-zero on a 429.
Refusals map to 403, 409, 422, 429 or 502 with `ok`, `status` and `reason`.
The optional `post_comment` (default true) is the per-perspective delivery option: `false` records the perspective verdict exactly as a posting call does and posts nothing, so a reviewer that judges one perspective at a time advances the Activity Monitor's "Review n/5" chevrons step by step;
the submission that completes the head's coverage posts the ONE aggregated comment, with the same body and footer, and the response reports `comment_deferred` for the suppressed steps.
A suppressed submission may omit `body` but still needs a complete verdict object.
The duplicate guard, head binding and receipts are identical either way


### POST /api/contribute/worker-presence

Announce one external worker instance for ANY configured role: `{role, instance, items:[{repo, number, kind, state}], ttl_s}`.
Idempotent per `(login, role, instance)`, TTL default 120s clamped to 30-900s; an empty `items` clears active work, while an omitted `items` only refreshes the lease and leaves the work untouched.
`leaving:true` is the sign-off of a worker that is stopping: it removes that `(login, role, instance)` row at once and answers `{ok, display_only, login, role, instance, left, removed}`.
At most 16 items per announcement, each `repo` at most 140 characters; a `repo` is an owner/name repository, except the cadence lane's reserved `cadence:turn` spelling — the turn item a cadence-lane worker announces while it runs the role's turn ([#26319](https://github.com/hivecommons/hive/issues/26319)).
A caller the gate refuses gets 403 and is listed in All agents as `notAuthorized` with no items while it keeps heartbeating (only a login with a contributor profile).
Optional, display only: `phase` (the worker's word for where it is in its turn: `idle`, `claiming`, `reviewing`, `delivering`, `working` for a scanner turn), `claim_instance` (the instance the worker sends on its lane claims, so the roster pairs the row with the claim ledger exactly) and a per-item `head_sha` (hex, 7 to 64 characters); see `GET /api/clankers/roster`.
Response `{ok, display_only, login, role, instance, since, expires_at, ttl_s, items, phase, claims_renewed}`.
Display only except for role-work lane-claim liveness ([#25724](https://github.com/hivecommons/hive/issues/25724)): once a lane claim's last renewal is older than the presence window, an unexpired row keeps it in flight - the holder instance's own row, or a row of the same login and role naming the item as being worked - and without one the claim is released with reason `holder_not_live`.
A worker that keeps renewing its claim is never released this way, whether or not it heartbeats; never a relay, coverage, fix-task lease or `max_runners` count.
One further exception, which grants nothing new ([#26188](https://github.com/hivecommons/hive/issues/26188)): a heartbeat whose `items` name an item this same `login#instance` already holds a lane claim on renews that claim (the renewal the instance could ask for itself), and the response counts them in `claims_renewed`; it never takes a claim and never touches another holder's


### GET /api/contribute/run-stats/models

Per-model run evidence for the contributor wall: runs, verified-PR share, and failure rate over the selected window, plus why runs ended ([#18721](https://github.com/hivecommons/hive/issues/18721)): `abandoned`, `scenarios` (same keys as `/api/contribute/run-stats` `backends[].scenarios`, summing to `runs`) and `failure_kinds` (`environment`/`task`/`unspecified`, summing to the failed runs).
`/api/contribute/run-stats` returns the same rows as `models`.
Each row also carries `canonical_model`, the id the Governor's PRs-by-model card groups by (`modelfamily.Canonical`).
`group=canonical` merges rows by that id: `runs`, `abandoned`, `scenarios` and `failure_kinds` summed, rates recomputed from the summed counts, `model` set to the canonical id, and `raw_models[]` listing each raw spelling with its own `runs` ([#18718](https://github.com/hivecommons/hive/issues/18718)).
Without `group` the rows are unchanged apart from the added `canonical_model`.


### GET /api/contribute/pr-read

One pull request as a reviewer needs it, served through the hive's own App credential: `{repo, number, title, author, body, base, base_sha, head_sha, draft, state, files[{filename, status, additions, deletions, changes, patch, patch_missing}], files_truncated, checks{state, total, passed, failed, pending, skipped, combined_state, truncated, runs}, requested_head_sha, head_mismatch, generated_at, source}`.
The optional `head` is the SHA the caller was assigned; when the PR has moved past it the payload describes the current head and sets `head_mismatch`.
Cached per PR for 60s and dropped by a webhook delivery for that PR.
