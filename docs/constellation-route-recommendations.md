# Route recommendations: which spoke should take a repo

Slice 5 of the constellation follow-ups ([#26148](https://github.com/hivecommons/hive/issues/26148), design in [RFC #5691](rfc-5691-constellation.md)). It builds on the earlier slices: [spoke charters](rfc-5691-constellation.md), fleet provider headroom, [GitHub App budget](constellation-github-app-budget.md), and phase 1's repo-claim overlap detection.

When a new repo should join the fleet, `POST /api/route` (hub admin) ranks the spokes that could take it and says why. It does not assign anything.

```sh
curl -s -X POST https://<hub>/api/route \
  -H 'Content-Type: application/json' \
  -d '{"github_host":"github.com","org":"tuna","repo":"image-builder","description":"bootable OS images"}'
```

`repo` may be a bare name with `org`, an `owner/repo` path, or a URL. `description` is an optional hint (for example the repo's GitHub description) that is matched against charters.

## What the answer means

- `recommended`: one spoke clearly fits best. `recommended` names it. A spoke needs a positive fit (charter or org coverage) and a strictly higher score than the runner-up.
- `unassigned`: no spoke fits well enough. Either nothing in any charter or org coverage matches, two spokes tie, or no spoke on that GitHub host has sent a heartbeat in the last 30 minutes. An operator chooses.
- `refused`: another spoke already claims the repo, and the request did not set `"allow_shared": true`. `claimed_by` names the claimers. An overlap the operator chooses is a warning plus allowlist case (phase 1). An overlap the router would choose on its own is a refusal. With `allow_shared`, the spokes that already manage the repo are left out of the ranking, and the reason says the assignment is shared.

Every candidate carries `reasons[]`, one per signal, each with its `effect` on the score:

| Signal | Effect |
|---|---|
| `charter` | +2 per charter term that also appears in the repo's owner, name or description (at most two terms) |
| `org_coverage` | +3 when the spoke already manages a repo in the target org, or is configured for it |
| `repo_overlap` | 0. Says whether the repo is unclaimed or shared |
| `headroom` | +1 when a provider pool the spoke uses has headroom, −1 when its readings are degraded, −3 when every pool is exhausted |
| `app_budget` | −1 under pressure, −3 when the GitHub App installation is exhausted |
| `freshness` | A spoke whose last heartbeat is over 30 minutes old is listed with `eligible: false` and is never recommended |

Capacity signals weigh less than fit signals on purpose. Headroom and App budget change every hour, but a repo assignment lasts. A spoke that fits a repo but is busy right now is still the better home. Spokes on another GitHub host and unclaimed pool slots are not candidates.

## Rules

- **Recommendation-only.** The router reads a registry snapshot and never writes spoke config. A spoke's repo list is its own config. A write from the hub would create a split brain, and the next spoke deploy would settle it the wrong way without telling anyone. To act on a recommendation, add the repo to that spoke's `repos` in its own config.
- **No write mode yet.** Any later write mode needs an explicit opt-in on each spoke, so that the spoke delegates and the hub does not assert. It should not be built until charters, headroom and App budget have been in use for a while.
- **Admin-gated.** The candidates carry the same headroom and App-budget states as `GET /api/saas/admin/fleet-headroom` and `GET /api/saas/admin/fleet-app-budget`.
