# GitHub App installation budget across spokes

Slice 3 of the constellation follow-ups ([#26148](https://github.com/hivecommons/hive/issues/26148), design in [RFC #5691](rfc-5691-constellation.md)).

A spoke that authenticates as a GitHub App installation spends that installation's hourly core budget (15,000 requests/hour on github.com). Where several spokes share one installation — deliberately, or because a cluster's standing App identity was delivered to every hive — they spend that budget **together**, with no coordination between them.

## Recommendation: one installation per spoke

Give each spoke its own GitHub App installation unless you have a concrete reason not to. Separate installations give strict isolation with no protocol, no shared state and no correctness argument: one spoke's bringup or burst cannot starve another's reads, and a spike in budget use is attributable to the one spoke that caused it. Sharing a provider credential directory across spokes ([constellation-shared-credentials.md](constellation-shared-credentials.md)) is a supported pattern for **provider** quota; it does not require sharing the GitHub App installation too — they are independent credentials.

## If installations are shared

The hub renders budget pressure keyed by App/installation ID, from readings the spokes already have:

- Each spoke reports its installation's rate-limit remaining and reset on every heartbeat (`github_app_budget`). Only a spoke whose live GitHub client authenticates as the App installation reports: a PAT-authed hive reports nothing, because its core bucket is the user account's, not an installation's. The reading is the passive snapshot the spoke's REST transport keeps from response headers — reporting it spends no API call, and the hub never mints an installation token or calls GitHub itself.
- `GET /api/saas/admin/fleet-app-budget` (hub admin) aggregates the readings per installation: the worst state across its spokes (`ok`, `pressure`, `exhausted`, `stale`, `unknown` — below a fifth of the hourly limit reads as `pressure`), the minimum remaining across fresh readings, and the reset time. A reading older than 30 minutes reads as `stale`: it is still a measurement, but nobody has confirmed it since.
- Each `/api/saas/my-hives` row the caller owns carries its spoke's reading as `githubAppBudget`, and the row's diagnosis block shows it when there is pressure. These readings are owner/admin-only and never ride the public registry.

**Stagger bringup.** The observed failure was bringup, not steady state: a new spoke walking its whole repo list at once against a shared installation's budget failed all 18 repos with `403 API rate limit exceeded`. A spoke's **first** enumeration pass is therefore staggered — a jittered gap between repos, only when the repo list is long enough to be a burst — so a new spoke trickles its initial walk instead of spending the budget other spokes still need. Steady state needs no stagger: ETags, the slow-start transport and the API budget reserve already pace it.

Cooperative budget negotiation between spokes (sharing the budget beyond display and stagger) is deliberately deferred until steady-state evidence shows display and stagger are insufficient. What would reopen it: a live fleet sharing one App installation recording, past bringup, sustained `403 API rate limit exceeded` failures of repo work while the hub's budget-pressure reading for that installation sits at or near zero across reset windows, with stagger and jitter enabled. Record such evidence on the hosted-fleet validation tracker ([#28063](https://github.com/hivecommons/hive/issues/28063)); that evidence reopens the extension as a new RFC slice.

## Rules

- **The hub never holds GitHub App credential material for this.** It aggregates reported numbers only; the private key stays spoke-side (the hub's key-delivery lane is a separate, existing mechanism).
- **Readings are observational.** Budget pressure is displayed to operators; nothing automatically pauses a spoke or sheds work fleet-wide. A stale hub must leave the fleet less informed, not down.
