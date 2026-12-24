# Formal model: the stage engine's write path

A Spin (Promela) model of the central stage engine of ADR-0025
(`src/pkg/stageengine` + `src/pkg/stagelabels`): the state machine a
Decision travels between derivation and the `stage/*` label on the item.
It is the fourth model in `src/formal/` (after `escalation`,
`contribute-lease` and `lane-claims`) and the second half of
hivecommons/hive#26019 — the claim-store half landed first as
`src/formal/lane-claims/` (#26038) and soaked; this one models the stage
engine against its own state machine, as the recorded decision on #26019
directs.

What is modeled is the protocol machinery around the write, because that
is where this subsystem's incidents live: the mode switch (shadow is a
pause), the same-head reversal guard (#16880, fixed by #16881), the
per-head transition dampener (#16974 / #16607, fixed by #16980), the
stage-label debounce (#22942, fixed by #22943), the terminal bypass
(closing is never delayed by a display-label guard), and the stage
store's cross-process merge across a hosted-spoke rolling update
(#25959, fixed by #26008). The derivers themselves are pure fact→stage
mappings pinned byte-for-byte by the Go golden corpora
(`issue_stage_goldens`, the `derive_issue_*` / `derive_pr_*` tests), so
the model's `derive()` is a reduced slice of `ClassifyStage` over a
small fact set and the world steps flip those facts between passes.

Run everything:

```console
$ bash run.sh        # requires spin + a C compiler
```

`run.sh` runs every property exhaustively and compares each verdict
against its expected result. Properties that must hold must pass; a
property pinned with a **documented counterexample** (a pre-fix witness
or an accepted tradeoff) must still *fail* — if one stops failing, the
code or the model changed and a human must re-check. Either divergence
exits nonzero. CI runs this via `.github/workflows/formal-verify.yml`
(reporting-only, not a required check). The expected verdicts below were
pinned with an equivalent exhaustive exploration of the model's
transition system and then confirmed with Spin 6.5.1 (an injected
`assert(dampN <= 4)` also holds over the `p3` state space, so the
dampener history never exceeds 4 of its 12 slots); the workflow's Spin
runs are authoritative and report the current state counts.

Per the formal-verification workstream's rule
([ROADMAP.md](../../../ROADMAP.md), v5): **changes to the modeled
protocol update this model in the same PR.**

## Model ↔ code mapping

| Promela | Go |
|---|---|
| `pass()` | `reconciler.Reconcile` (`pkg/stageengine/reconciler.go`): derive, then the guards in their order — the reversal guard, the record observe, the debounce, the write. The per-Ref lock, `ReconcileBatch`'s dedupe and the anomaly metrics are ordering/telemetry with no protocol effect on one item |
| `mode` / `mode = SHADOW` | `ModeShadow` / `SetMode` (`pkg/stageengine/mode.go`): shadow derives and counts without observing or writing — the operator's pause |
| `derive(dd, tt)` | a reduced `ClassifyStage` (`pkg/stageengine/derive_pr_classify.go`) over `ci`/`verdict`/`park`/`admitted`/`soakDone`/`merged`: merged → terminal None, park → 085, red or rejected → 070 fixing, green+approved → 080/095/100 by admission and soak, else 050 |
| `flaky` | the owning lane's `Reason` flips to a transient `base-refresh:` preparation reason with `Err` unset (`derive_pr_classify.go`: the `base-refresh:` prefix derives 050 review-pending): the derivation falls back to 050 while `stageWriteEvidence` — which blanks only `LaneFact.Reason` — sees no change. This is the evidence-invariant #16880 flap shape. Not modeled, deliberately: a `StageReasonMergeableUnknown` lane abstains (empty verdict, nothing written), and a `LaneFact.Err` flip changes the evidence (`Err` is marshaled), so it disarms `suppressStageFlap` — the #16881 guard does not cover an Err-driven flap; only the dampener (P3) bounds that one |
| `compute_evid()` | `stageWriteEvidence` (`pkg/stageengine/writer.go`): it marshals only `PRFacts` — modeled as CI, verdict, admission. The park label lives on `Facts.Park` (`facts.go`), outside `PRFacts`, so it is not evidence. Soak progress (`SoakElapsed`) and the lane's `Reason` are deliberately not evidence — clock-driven progress and a transient lane reason must not disarm the guard |
| flap check in `pass()` | `suppressStageFlap` (`writer.go`): stale memory (head moved, evidence changed, window elapsed) disarms; a terminal decision disarms; the exact reversal (`d == last.from && last.to != d`) is suppressed and the record returns to `last.to` |
| `flapArmed`…`flapAt` | `stageWriteTransition` in `reconciler.writes`, armed by `rememberStageWrite` only after a successful, non-debounced write that moved between two stages; a no-op write arms nothing |
| `FLAP = 1` | `stageFlapWindow` = 15 min (`writer.go`); one tick is 15 production minutes |
| `observe(dd)` | `Store.ObserveProgressHead` (`pkg/stagelabels/store.go`): stage None forgets the record; behind it the dampener; then the record move |
| `damp_query` | `isDampenedLocked` (`store.go`): prune the window, count the corridor's recorded moves either direction, refuse at `transitionDampenerMaxFlaps` (3); a head change wipes the history; `AuthorBlocked` (a move into 070/071/072) is never refused |
| `damp_record` | `recordDampenerTransitionLocked` (`store.go`): re-point the head and append the move — no prune and no head wipe (only the query wipes, and the query is skipped for a move into the repair rung, so a move into 070 on a new head appends to the old head's history) |
| `dd == NONE` in `observe` | `forgetStageLocked` (`store.go`): forgets the record and resets the dampener history and its head |
| `dampFrom/dampTo/dampAt` | `Store.dampener` — in-memory only: a process restart forgets it, acceptable inside the 30-minute window |
| `DWIN = 2`, `MAXFLAPS = 3` | `transitionDampenerWindow` = 30 min, `transitionDampenerMaxFlaps` = 3 (`store.go`) |
| `hold_move` | `holdStageMove` (`pkg/stageengine/debounce.go`): never held for a terminal decision, a move into 100, a move away from an approval stage (080/095/100 — `approvalStage`), or a PR with no stage label yet; the desired stage must hold for the window; a different desired stage re-arms |
| `DBW = 1` | `governor.labels.stage.debounce` (#22943), modeled at one tick; runs without `-DMON_DEBOUNCE` model the default hive where the window is 0 and no move is ever held |
| `pendArmed`/`pendStage`/`pendSince` | `pendingStageMove` in `reconciler.pendingMoves` — per item, survives a head change, forgotten by a suppressed or shadow pass |
| terminal bypass | `d.Terminal` disarms the flap guard, `stage == None` returns before the dampener, and the debounce never holds a terminal move — so `merged` lands on the first pass that sees it |
| `push()` | a fix push mints a new head: disarms the flap memory; the dampener history is wiped by the next dampener query on the new head (not by a move into the repair rung, which skips the query) |
| `xwstage` / `xobserve(p)` | the item's true stage and a pod's sweep observing it (`ObserveProgressHead` sets `LastSeen = now`) |
| `xmerge_into(p)` | `mergeFromDiskLocked` (`pkg/stagelabels/store_xprocess.go`): per key the newer observation wins; a pod that never held the key adopts the disk's copy |
| `xsave(p)` | `Store.Save` with `lockStore`'s cross-process flock taken: read-merge-replace under the lock, through `pkg/atomicfile` (unique temp name, fsync, rename, directory sync) |
| `xmerge`/`xwrite` split | `Save` when the flock cannot be taken (`storeLockWait` 2 s; flock is not dependable on NFSv3, #13046): the degraded unserialized merged write |
| `BUG_LAST_SAVE_WINS` writes | the pre-#26008 `Save`: the pod's whole in-memory map, no merge, one fixed `.tmp` path |
| `xcheck_disk` / `prevDiskSeen` | the #25959 invariant #26008 restored: the durable record's observation never goes backward — a pod's save never drops the peer's newer persisted record |
| `label` / `recStage` | the `stage/*` label on the PR (what every reader sees) and the store's `Record.Stage` — equal after every pass except while a debounce holds the label behind the record |

Faithfully carried quirks: a dampener refusal skips the write entirely
and forgets the pending debounce move, but keeps the label it found (the
record and the label only diverge while a debounce holds); a suppressed
reversal pulls the record back to the last *written* stage; a move into
the repair rung is never dampened and a move away from an approval stage
is never debounced; the dampener history is in-memory only and wiped
only when a query sees a new head, so a move into the repair rung on a
new head joins the old head's history (over-refusal only — P3 holds a
fortiori);
and the debounce's pending move is per item, so it survives a push.

## Properties

| ID | Run | Expected | Assertion |
|---|---|---|---|
| P1 | `p1_shadow_pause` | pass | A shadow pass moves neither the label nor the record, whatever the facts do (structural: the shadow branch writes nothing; the `w_13757` witness is its negative). |
| P2 | `p2_terminal_lands` | pass | A terminal decision lands on the first pass that sees the merge: label None, record gone, and it stays — no guard delays closing. |
| P3 | `p3_dampen_bound` | pass | On one unchanged head, a move out of the repair rung is recorded only while fewer than 3 corridor moves sit in the window — the 4th is refused (#16974). |
| P4 | `p4_flap_guard` | pass | A written exact reversal of the previous write, on an unchanged head and unchanged evidence, is separated by at least the flap window (#16880). |
| P5 | `p5_debounce_holds` | pass | With the debounce configured, a non-exempt move is written only after the desired stage held for the window (#22942). |
| P6 | `p6_xprocess_merge` | pass | Through a two-pod rolling update, the durable record's observation time never goes backward: a pod's save never drops the peer's newer persisted record (#25959, fixed by #26008). |
| W1 | `w_13757_shadow_writes` | **fail** | Pre-#13757, the legacy comparator let shadow write the sweep's own derivation — two steps: pause, then a shadow pass moves the label. |
| W2 | `w_16880_no_flap_guard` | **fail** | Pre-#16881, no reversal guard: five steps — write onto the ladder, flap, write, unflap, write — relabel the PR back and forth inside one window. |
| W3 | `w_16974_no_dampener` | **fail** | Pre-#16980, no dampener: nine steps (five passes around four CI flips) move the label a 4th time inside the window on one head. |
| W4 | `w_22942_no_debounce` | **fail** | Pre-#22943, no debounce: four steps — red, write to 070, green, write to 080 — write the bounce at once inside the window. |
| W5 | `w_25959_last_save_wins` | **fail** | Pre-#26008, last save wins: pod B observes later and saves, then pod A saves its older snapshot and B's newer observation is erased (five steps). |
| W6 | `w_no_lock_merge_race` | **fail** | The accepted degradation (below): with the flock unavailable, a save's merge read that lands before the peer's write is overwritten by this pod's replace (seven steps). |

Several must-hold rows (P1, P3, P4, P5) are structural pins — the
assertion cannot fail without a guard's own conditions changing, in the
way lane-claims' P1 is pinned by representation. Their value is drift
detection: any change to a guard's conditions, exemptions or ordering
that lets a suppressed move through flips the row, exits `run.sh`
nonzero, and forces a human to re-check — exactly what the paired
pre-fix witness demonstrates is possible.

## Guard compile-outs per run

Each run compiles one world and the guards that world exercises. A guard
compiled out of a run only ever suppresses label writes, so that run's
property is verified over a superset of the written moves — the same
argument `lane-claims.pml` makes for its CAPS build:

- The dampener is compiled out of every run except `p3`/`w_16974`: its
  history over many corridors would dominate the state space elsewhere,
  and a refusal only ever suppresses a write. In `p4`/`w_16880` (the
  flaky-lane world) it is also behaviorally inert: every label move there
  coincides with an evidence change the flap guard already disarms on.
- The flap guard is compiled out of `p3`/`w_16974` (inert there: opposing
  writes always carry different CI evidence) and out of `p5`/`w_22942`
  (the debounce property is about held moves, and the flap guard only
  ever suppresses writes).
- The debounce is compiled out (`DBW = 0`) of every run except
  `p5`/`w_22942`, which models a hive with
  `governor.labels.stage.debounce` set to one tick; on the default hive
  no move is ever held, which the other runs model directly.

## Design gap found

### W6 — the no-lock merge race (an accepted tradeoff, pinned)

`Save` serializes its read-merge-replace with a best-effort
cross-process flock (`storeLockWait`, 2 s). On a volume where the lock
cannot be taken — flock is not dependable on NFSv3 (#13046) — the save
degrades to the unserialized merged write, which #26008 chose over no
write at all (refusing to write would drop the outgoing pod's records
during every roll). The merge makes whole-map loss impossible, but the
read-modify-write is no longer atomic across pods, so one newer record
can still be lost (seven steps):

1. Pod A sweeps at t=0 and observes the item (seen 0).
2. Pod A starts a save; the lock is unavailable, so its merge read
   captures A's snapshot (seen 0).
3. A tick passes (t=1). Pod B sweeps and observes the item (seen 1).
4. Pod B saves — also unserialized: its merge read sees the pre-A disk,
   its replace publishes B's newer record (seen 1).
5. Pod A's replace lands and publishes its staging (seen 0): B's newer
   observation is gone from the file. The next pod to load sees the
   older record.

This is a deliberate availability-over-consistency choice on degraded
volumes, not an accident, and the model records it as such. The witness
row pins it so that any future change — taking the lock authoritatively,
retrying the merge after a lost race, a longer wait — flips the row to
`pass`, exits `run.sh` nonzero, and forces a human to re-check the
tradeoff consciously. On a volume where the flock works, `p6` verifies
the invariant holds.

## What is abstracted away

- **One PR, one canonical key.** All properties are per item; the
  Ref-keyed locks, `ReconcileBatch`'s dedupe and per-item ordering, and
  the `FactSink` submission path collapse into the one `pass()` step,
  which runs under the per-Ref lock in Go and is atomic here.
- **The derivers.** `derive_issue.go`, `derive_pr.go` and
  `derive_pr_classify.go` are pinned by the Go golden corpora; the
  model's fact set is the slice of `PRFacts` the guards actually consume.
  060-reviewed, 071/072/074 (the author-kind split of the repair rung
  and the adoption pin), 090-ready-for-human-merge and the issue ladder
  are below the guards' resolution: the flap guard compares evidence,
  the dampener counts corridor moves, and the debounce holds a desired
  stage — none distinguishes which rung above or below the repair stage
  a derivation came from.
- **Anomalies and healing.** `Expected`/`Anomaly` (the transition table)
  is consulted after derivation and never changes the Decision; the
  writer's duplicate-pill healing is display repair. Neither moves the
  label the guards decide.
- **The regression badge.** `RegressedFrom` booking and recovery
  (`IsRegression`, `ObserveProgressHead`'s booking rules) is narration
  state over the same record, pinned by the `stagelabels` store tests.
- **Sticky labels, workflow models, adoption.** `StickyLabels` (whose
  durable store got the same #26008 merge treatment — the cross-process
  protocol is the one verified in `p6`), the compiled workflow model
  (`workflowmodel`, #17620), the 074 adoption machinery and the
  native-queue handback are per-fact routing above or beside the guards.
- **The tombstone.** `dropTombstone` (a record this pod dropped is not
  resurrected by a peer's pre-forget copy) needs the forget path; the
  xprocess world keeps the item live, so its merge reduces to the
  newer-observation-wins rule. The tombstone behavior is pinned by
  `store_xprocess_test.go`.
- **The dampener across restarts.** In-memory only in Go; the model has
  one process lifetime per run.
- **Time.** One tick is 15 minutes, anchored on the flap window; the
  dampener's 30 minutes is two ticks and the debounce's configured
  window one. Dwell, stall and soak *clocks* (the sweep's stall
  handling) are not protocol state for the guards.

## Reproducing a witness

The expected-fail rows leave a trail in the temporary `pan` directory
while the run is active. To reproduce the no-lock merge race manually:

```console
$ spin -a -DXPROCESS -DNO_LOCK stage-engine.pml && gcc -O2 -DCOLLAPSE -DSAFETY -DNOCLAIM -o pan pan.c
$ ./pan -m500000
$ spin -t -p -g -DXPROCESS -DNO_LOCK stage-engine.pml   # replay with state annotations
```

For the pre-#26008 lost update, build with `-DXPROCESS -DBUG_LAST_SAVE_WINS`
instead; for the single-pod pre-fix witnesses, with the run's `-DMON_*`
plus its `-DBUG_*` flag (see run.sh).
