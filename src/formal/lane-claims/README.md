# Formal model: the clanker lane claim store

A Spin (Promela) model of the claim store behind the role-work surface
(`GET`/`POST /api/contribute/role-work`), at the protocol level: one lane
item's claim lifecycle across the workers that may take it — claim, renewal,
release, expiry, the post-push settlement window, the fleet/instance caps,
and the durable ledger's cross-process degradation. It is the third model in
`src/formal/` (after `escalation` and `contribute-lease`) and the first on
the claim/lease machinery that decides which agent may work which item —
the subsystem #26019 names as the project's current bug epicenter.

The store this models is the post-#25961 shape: the claims, settlements and
release audit live in one small JSON ledger in the contributors data
directory (`clanker-lane-claims.json`), re-read under a cross-process flock
on every claim, renew and release, and rewritten atomically after each one
(hivecommons/hive#25906). The hive itself gives a claim up when its item is
gone (hivecommons/hive#25952, landed as #25961).

Run everything:

```console
$ bash run.sh        # requires spin + a C compiler
```

`run.sh` runs every property exhaustively and compares each verdict against
its expected result. Properties that must hold must pass; a property pinned
with a **documented counterexample** (a still-open design gap or bug) must
still *fail* — if one stops failing, the code or the model changed and a
human must re-check. Either divergence exits nonzero. CI runs this via
`.github/workflows/formal-verify.yml` (reporting-only, not a required
check). The expected verdicts below were pinned with an equivalent
exhaustive exploration of the model's transition system (the author's
environment had no Spin); the workflow's Spin runs are authoritative and
report the current state counts.

Per the formal-verification workstream's rule
([ROADMAP.md](../../../ROADMAP.md), v5): **changes to the modeled
protocol update this model in the same PR.**

## Model ↔ code mapping

| Promela | Go |
|---|---|
| `store_claim(w)` | `POST /api/contribute/role-work/claim` → `handleClankerRoleWorkClaim` (`pkg/dashboard/api_clanker_role_work.go`): the lane gate, the settle gate, then the store — the endpoint's order is kept (a closed item is `not_in_lane`, `settledFor` runs before `ClaimFleetCapped`) |
| `claim_core(w)` | `clankerLaneClaimStore.ClaimFleetCapped` (`api_clanker_role_work.go`): `held` / `renewed` / `at_cap` / `claimed`, prune-first, count-then-take under the one lock |
| `store_renew(w)` | `POST …/renew` → `handleClankerRoleWorkRenew`: when the caller's own claim is on a gone item, `releaseGoneClaimOnRenew` (`pkg/dashboard/clanker_lane_claims_gone.go`) releases it and the answer is `item_gone`; otherwise `Renew`: no settle or cap check, only the caller's own claim moves |
| `store_release(w, reason)` | `POST …/release` → `ReleaseWithOutcome`: only the caller's own claim frees the item; a release reporting a pushed head settles it (`reason == head_pushed`, or a head with a reason that is neither `no_head` nor `head_unknown`); `settleHead 0` is the settled-without-a-head-SHA case, which only the window lifts |
| `b_claim(w)` | a claim served while `lockLedgerLocked()` returned nil (`pkg/dashboard/clanker_lane_claims_ledger.go`): no refresh from the file, no persist — the claim stays process-local |
| `lane_listing()` | `handleClankerRoleWork` first runs `sweepLaneClaims`, which releases a claim whose item is gone (reason `item_gone`, never settles); then the settle read that knows the item's live head: the fix lane's `settledFor(role, repo, number, it.HeadSHA)` (`clankerFixLaneItems`); the claim endpoint's own `settledFor(..., "")` is the `currentHead 0` call shape |
| `head_moves()` | a push or a fresh CI failure mints a new head for the item |
| `item_closes()` | the item's issue closes or its PR merges and the hive reads it as gone (`laneClaimItemGone`): it leaves the lane (`claimInLane` → `not_in_lane`), and its claim is released at the holder's next renew or the next lane listing |
| `tick()` | the wall clock behind `st.now()`: TTL and settle-window deadlines |
| `holder` / `expAt` | `clankerLaneClaim.Holder` / `ExpiresAt` in the claims map — which, under the taken ledger lock, is also the durable file's content (refresh before the decision, atomic persist after it) |
| `settled` / `settleHead` / `settleUntil` | `clankerLaneSettlement` in the settled map |
| `W0` / `W1` (`alice#w0` / `alice#w1`) | `laneClaimHolder("alice", "w0"/"w1")`: a farm's workers behind one shared login |
| `W2` (`bob`) | a relay with no instance string, advertised fan-out 2 (`relayFanoutCapacity`) |
| instance limit (`lim`) | `clankerLaneCapacity`: the relay's advertised fan-out, bounded by the grant |
| `ll` / `count_login_alice` | `clankerGrantMaxRunners` + `countByLoginLocked` / `holderBelongsToLogin` |
| `TTL=2`, `SETTLE=1` | `clankerLaneClaimTTL` / `hub.clanker_lane_claim_ttl_s` and `clankerLaneSettleWindow` (15 min); one tick is 15 production minutes, anchored on the fixed settle window. The claim TTL is configurable: `hub.clanker_lane_claim_ttl_s` defaults to 60 s with a 15 s floor (`config.DefaultClankerLaneClaimTTLS`), and the 30-min `clankerLaneClaimTTL` constant is only the fallback for a store built with no config. `TTL=2` ticks (30 min) models a hive configured with `ttl_s=1800`; on the default 60 s the claim TTL is far shorter than the settle window, inverting the modelled TTL:settle ratio |
| `closed[item]` | the item leaving the lane (a closed issue or merged PR is not claimable) |
| `MAXHEAD=2`, `HORIZON=8` | finite bounds: a head is either the settlement's head or a different one; eight ticks cover claim → renew → expire → retake → release → settle → lapse → retake |

Faithfully carried quirks: a renewal is never cap-refused (it is not a new
runner); a renewal of a claim whose item is gone is refused `item_gone` and
releases the claim, while `ReleaseWithOutcome` has no lane check (a holder
may always release its own claim); the claim
endpoint's settle check passes no head, so a head that moved does not lift a
settlement there — only the window, or a listing read that saw the new head,
does; and the per-instance cap counts the exact holder while the fleet cap
counts the login (`alice` bare plus every `alice#instance`), so a farm
cannot reset its grant's `max_runners` by minting instance strings.

## Properties

| ID | Run | Expected | Assertion |
|---|---|---|---|
| P1 | `p1_single_holder` | pass | At most one live holder per item. Built with no defines, so the second process view is compiled out: `holder[i]` is one slot per item, so the single-view invariant is pinned structurally — the assertion cannot fail by representation. The cross-view case (two process views disagreeing) is exactly the `w_lock_timeout` witness below. |
| P2 | `p2_held_names_live` | pass | A `held` refusal always names a LIVE holder: the record was pruned before the decision, so a lapsed record never blocks — the #25906 lane contract that a past `claim_expires_at` is takeable. |
| P3 | `p3_fleet_cap` | pass | A worker instance holds at most its fan-out, and a login's whole fleet of instances holds at most the grant's `max_runners` (`-DCAPS`: two items, the second `alice#` worker, the settle/close events compiled out — they only ever suppress takes, so the caps are verified on a superset of the claim behavior). |
| P4 | `p4_settle_gate` | pass | An item released after a push is refused (`settling`) for as long as its settlement's window is live; a grant never happens while settled; and every refusal is justified (the window is live at the moment of refusal). |
| WL | `w_lock_timeout` | **fail** | The durable ledger's lock timeout: with the flock unavailable, process B serves claims process-locally, so two processes answer `claimed` for the same item (see below). |
| P5 | `p5_gone_not_extended` | pass | A claim on a gone item is never extended: it ends at most one claim lifetime after the item left the lane, because renew releases it (`item_gone`) and the lane listing sweeps it (hivecommons/hive#25952, fixed by #25961). |
| WC | `w_25952_close_keeps_claim` | **fail** | Pre-fix #25952 (`-DBUG_CLOSE_KEEPS`): renew had no lane check, so a renewing holder extended a claim on a closed item past any bound. |

## Design gaps found

### WL — the lock-timeout double claim (an accepted tradeoff, pinned)

The durable ledger serializes every claim, renew and release through a
cross-process flock with a bounded wait (`clankerLaneClaimLockWait`, 2s).
When the lock cannot be taken — a peer stopped while holding it, a hung NFS
lock daemon — `lockLedgerLocked` returns nil and `persistLocked` writes
NOTHING: the mutation runs on the process's in-memory state and stays
process-local. The comment's rationale is sound: persisting a stale view
would erase peers' live claims from the shared file.

The safety cost, minimized (`w_lock_timeout`, two steps at t=0):

1. W0 claims the item through process A: the lock is taken, the claim is
   refreshed from and persisted to the file. `holder = W0`, live.
2. W2 claims the same item through process B, whose lock attempt times out:
   B's view is empty, so B answers `claimed` and records W2 process-local.
3. Both workers now hold the same item; each process's endpoint keeps
   answering for its own holder. The claim TTL is the only bound.

This is a deliberate availability-over-consistency choice, not an accident,
and the model records it as such. The witness row pins it so that any future
change — refusing the claim instead of going process-local, taking the lock
authoritatively, or a longer wait — flips the row to `pass`, exits
`run.sh` nonzero, and forces a human to re-check the tradeoff consciously.

### WC: a close did not release the claim (fixed: hivecommons/hive#25952)

Before #25961 the store had no hook on item closure and `Renew` made no
lane check, so a holder that kept renewing extended a claim on a closed
item past any bound. #25961 fixed it: renew answers `item_gone` and
releases the claim, and the lane listing and the hub's cleanup tick sweep
claims whose item is gone. The default build models the fixed store, and
`p5_gone_not_extended` must pass. `-DBUG_CLOSE_KEEPS` restores the old
store, and `w_25952_close_keeps_claim` must keep failing on it (four
steps: claim, close, tick, renew).

## What is abstracted away

- **One or two items.** All one-item properties are per work item; the
  two-item build exists only for the cap invariants, which are about
  counting claims across items. `clankerLaneMaxClaims` (4096) and the
  least-recently-renewed prune ordering are unreachable at this scale.
- **One role, one canonical key.** `normalizeClankerLaneRepo` and
  `normalizeAgentRole` make two spellings share one claim; the model has
  the single canonical key. The TTL hot-reload (`ttlSource`) is collapsed
  to the constant a run is built with.
- **Op atomicity.** `st.mu` plus the ledger flock make each mutation one
  lock step; the model gives every op that atomicity (one proctype whose
  do-branches are the workers' interleaved requests). B's renew/release
  paths are symmetric to its claim and omitted — the witness needs only
  one holder per process view.
- **Release heads.** `settleHead` is only ever the item's live head or 0
  (not reported), while Go records the client-supplied `req.HeadSHA` — a
  release may report a head that differs from the item's live one. Benign
  for the pinned properties: in the model only a *subsequent* head move
  lifts a settlement at a listing read, whereas Go would also lift one
  whose recorded (mis-reported) head already differs from the live head.
- **Lapsed records.** Pruned on the tick as well as at mutation start.
  Behaviorally identical: every reader prunes before deciding, and a lapsed
  record's only remaining reader is the lane's display read (`claimRecord`,
  `claimed_by` with a past expiry), which carries no protocol behavior.
- **The gone decision.** `closed[item]` is the hive's own positive reading
  that the item is gone (`laneClaimItemGone`: an authoritative enumeration
  taken after the claim lacks the item, and `claimInLane` no longer finds
  it). Until the hive has that reading, Go still renews; the model has no
  state for a close the hive has not seen yet.
- **Dead-holder release and backoff.** The hive releases a claim whose
  holder has no live presence (`holder_not_live`) and refuses an item whose
  holders keep vanishing (`backing_off`). The release is the same state
  change as the holder's own release without a head, and the backoff only
  suppresses takes, so the pinned properties cover a superset of it.
- **Display and audit surfaces.** The release audit log
  (`clankerLaneReleaseRecord`, bounded at 256), `Releases()`,
  `settledAtHeadAnyRole`, `liveClaimForItem`, `liveReviewClaims` and the
  `refreshIfChangedLocked` stat-cache are reads with no protocol effect.
- **Not modeled, deliberately.** The fix queue's one-PR-one-fixer exclusion
  with the lane (#25978, fixed: `fixerExclusionMu` / `lockLaneFixClaim`; it
  only ever refuses a take), the `no_head`
  re-offer on an unchanged head (#25999 — the code states the item is
  offered again by design; whether that policy is right is not an
  invariant question), owner-login assignment (#25983), and the stage
  engine — which is the follow-up scope of #26019, to be modeled against
  its own state machine once the claim-store model has soaked.

## Reproducing a witness

The expected-fail rows leave a trail in the temporary `pan` directory while
the run is active. To reproduce the lock-timeout double claim manually:

```console
$ spin -a -DLOCK_TIMEOUT lane-claims.pml && gcc -O2 -DCOLLAPSE -DSAFETY -DNOCLAIM -o pan pan.c
$ ./pan -m500000
$ spin -t -p -g -DLOCK_TIMEOUT lane-claims.pml   # replay with state annotations
```

For the close witness, build with `-DMON_GONE -DBUG_CLOSE_KEEPS` instead of `-DLOCK_TIMEOUT`.
