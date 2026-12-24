/*
 * stage-engine.pml — protocol-level Spin model of the central stage
 * engine's write path (ADR-0025, src/pkg/stageengine +
 * src/pkg/stagelabels): the state machine a Decision travels between
 * derivation and the `stage/*` label on the item — the mode switch
 * (shadow is a pause), the same-head reversal guard (#16881), the
 * per-head transition dampener (#16980, issue #16974), the stage-label
 * debounce (#22943, issue #22942), the terminal bypass (closing is never
 * delayed by a display-label guard), and the stage store's cross-process
 * merge across a hosted-spoke rolling update (#26008, issue #25959).
 *
 * The derivers themselves (derive_issue.go / derive_pr.go /
 * derive_pr_classify.go) are pure fact→stage mappings pinned byte-for-byte
 * by the Go golden corpora (issue_stage_goldens, the derive_pr_* tests);
 * what has no model is the protocol machinery around the write, which is
 * where this subsystem's incidents live (#16607, #16880, #22942, #25959).
 * The model's derive() is a reduced slice of ClassifyStage over a small
 * fact set; the world steps flip those facts between passes.
 *
 * Time is a scaled discrete clock: one tick is 15 production minutes, so
 *   FLAP = 1 tick   (stageFlapWindow = 15 min, writer.go)
 *   DWIN  = 2 ticks (transitionDampenerWindow = 30 min, store.go)
 *   DBW   = 1 tick  (governor.labels.stage.debounce, #22943; default 0 —
 *                    runs without -DMON_DEBOUNCE model the default hive,
 *                    where no move is ever held)
 *
 * Stages (a slice of stagelabels.Table's PR ladder):
 *   RP 050 review-pending      FX 070 fixing (the repair rung)
 *   AW 080 awaiting-admission  SK 095 pre-merge-soak   MQ 100 merge-queue
 *   ND 085 needs-decision      NONE = no stage (terminal / unstaged)
 *
 * Each run compiles exactly one world (the -DMON_* / -DXPROCESS defines)
 * and with it the guards that world exercises. A guard compiled out of a
 * run only ever suppresses label writes, so the property that run pins is
 * verified over a superset of the written moves — the same argument
 * lane-claims.pml makes for its CAPS build.
 *
 * Build flags (see run.sh for the runs that use them):
 *   -DMON_SHADOW   pin "a shadow pass moves neither label nor record"
 *   -DMON_TERMINAL pin "a terminal decision lands on the first pass that
 *                     sees it — no guard delays closing"
 *   -DMON_DAMPEN   pin the dampener's per-head oscillation bound (#16974)
 *   -DMON_FLAP     pin "a written same-head reversal is window-separated"
 *   -DMON_DEBOUNCE pin "a held move is written only after its window"
 *   -DXPROCESS     the two-pod rolling-update protocol over the stage
 *                  store's file (#25959), fixed shape (#26008)
 *   -DNO_LOCK      XPROCESS with the cross-process flock unavailable
 *                  (NFSv3, #13046): each save's merge read and replace
 *                  become separately interleaved steps
 *   -DBUG_SHADOW_WRITES  the legacy comparator: shadow wrote its own
 *                        derivation (retired by #13757)
 *   -DBUG_NO_FLAP       the reconciler before #16881: no reversal guard
 *   -DBUG_NO_DAMPENER   the store before #16980: no transition dampener
 *   -DBUG_NO_DEBOUNCE   the engine before #22943: no stage-label debounce
 *   -DBUG_LAST_SAVE_WINS  the store before #26008: a save writes the
 *                         pod's whole snapshot without merging the peer's
 */

#define NONE 0
#define RP 1                  /* 050 review-pending */
#define FX 2                  /* 070 fixing (repair rung) */
#define AW 3                  /* 080 awaiting-merge-admission */
#define SK 4                  /* 095 pre-merge-soak */
#define MQ 5                  /* 100 merge-queue */
#define ND 6                  /* 085 needs-decision */

#define SHADOW 0
#define ENFORCE 1

/* CI and review verdict, the shared PR evidence (stageDetail). */
#define GREEN 0
#define RED 1
#define PENDING 0
#define APPROVED 1
#define REJECTED 2

#define FLAP 1                /* stageFlapWindow: 15 min */
#define DWIN 2                /* transitionDampenerWindow: 30 min */
#define MAXFLAPS 3            /* transitionDampenerMaxFlaps */

#ifdef MON_DEBOUNCE
#define DBW 1                 /* governor.labels.stage.debounce: one tick */
#else
#define DBW 0                 /* the default hive: no move is ever held */
#endif

/* Which guards a run carries. A guard left out only ever suppresses
 * writes, so the run's property is pinned over a superset of the write
 * behavior; each omission is justified where the run is listed in
 * README.md. */
#ifdef MON_SHADOW
#define FLAP_GUARD
#endif
#ifdef MON_TERMINAL
#define FLAP_GUARD
#endif
#ifdef MON_FLAP
#define FLAP_GUARD
#endif
#ifdef MON_DAMPEN
#define DAMP_GUARD
#endif

#ifdef XPROCESS
#define HORIZON 6
#else
#define HORIZON 8
#endif
#define MAXHEAD 2             /* two head ordinals: same / different */

byte now = 0;

/* Abstract time. No `else` here: tick() is the first statement of a
 * do-option, so an else would land on the loop-top state it shares with
 * the other options' guards — and two elses on one state are an error
 * ("inherits 2 'else' stmnts"). The negated guard is the same condition. */
inline tick() {
    if
    :: now < HORIZON -> now++
    :: now >= HORIZON -> skip
    fi
}

#ifdef XPROCESS
/* ── the rolling-update half (#25959, fixed by #26008) ──────────────────
 *
 * Two pods mount one ReadWriteMany /data during a maxSurge=1 rollout.
 * Each pod holds its own in-memory record for the one item; Save takes a
 * best-effort cross-process lock, re-reads the file and merges the peer's
 * record (the newer LastSeen wins), then replaces the file atomically.
 * The item's true stage is the world's; a pod's sweep observes it with
 * seen = the current tick. Under -DNO_LOCK the merge read and the replace
 * of one save are separate steps, so a peer's whole save can land between
 * them. Under -DBUG_LAST_SAVE_WINS the save writes the pod's snapshot
 * without any merge at all (the pre-#26008 store). The two pods are
 * interleaved through one process's do-branches; each pod's own steps
 * stay ordered (its merge precedes its replace, its sweep cannot run
 * while its save holds the store's in-process mutex). */
byte xwstage = RP;            /* the item's true stage: RP or MQ */
byte podStage[2];
byte podSeen[2];
bool podHas[2];
byte diskStage;
byte diskSeen;
bool diskHas;
bool midSave[2];              /* this pod is between its merge read and its replace */
byte mStage[2]; byte mSeen[2]; bool mHas[2];
byte prevDiskSeen = 0;        /* ghost: the newest observation the disk ever carried */

/* mergeFromDiskLocked: fold the peer's persisted record into the view
 * being saved — per key, the newer observation wins; a pod that never
 * held the key adopts whatever the disk carries (its seenSaved is zero). */
inline xmerge_into(p) {
    if
    :: diskHas && (!podHas[p] || diskSeen > podSeen[p]) ->
        mStage[p] = diskStage; mSeen[p] = diskSeen; mHas[p] = true
    /* no else: in the locked build xmerge_into is the first statement of
     * a do-option, so its guards sit on the loop-top state — the negated
     * guard below is the same condition an else would test */
    :: !diskHas || (podHas[p] && diskSeen <= podSeen[p]) ->
        mStage[p] = podStage[p]; mSeen[p] = podSeen[p]; mHas[p] = podHas[p]
    fi
}

/* The durable file must never go back to an older observation than it has
 * already carried: a pod's save never drops the peer's newer persisted
 * record (the #25959 invariant #26008 restored). */
inline xcheck_disk() {
    assert(!diskHas || diskSeen >= prevDiskSeen);
    prevDiskSeen = diskSeen
}

/* A pod's sweep: observe the item's current stage (ObserveProgressHead
 * sets LastSeen = now). Blocked while this pod's own save is mid-flight
 * (Save holds the store's in-process mutex). */
inline xobserve(p) {
    podStage[p] = xwstage; podSeen[p] = now; podHas[p] = true
}

active proctype Pods() {
    do
    :: !midSave[0] -> xobserve(0)
    :: !midSave[1] -> xobserve(1)
#ifndef BUG_LAST_SAVE_WINS
    /* the fixed store (#26008) */
    #ifndef NO_LOCK
    /* Save with the cross-process lock taken: read-merge-replace as one
     * step, serialized against the peer pod's saves. */
    :: xmerge_into(0);
       diskStage = mStage[0]; diskSeen = mSeen[0]; diskHas = mHas[0];
       mStage[0] = 0; mSeen[0] = 0; mHas[0] = 0;
       xcheck_disk()
    :: xmerge_into(1);
       diskStage = mStage[1]; diskSeen = mSeen[1]; diskHas = mHas[1];
       mStage[1] = 0; mSeen[1] = 0; mHas[1] = 0;
       xcheck_disk()
    #else
    /* The lock cannot be taken (flock is not dependable on NFSv3, #13046):
     * the save degrades to an unserialized merged write — the merge read
     * and the replace become separately interleaved steps. */
    :: !midSave[0] -> xmerge_into(0); midSave[0] = true
    :: !midSave[1] -> xmerge_into(1); midSave[1] = true
    :: midSave[0] ->
         diskStage = mStage[0]; diskSeen = mSeen[0]; diskHas = mHas[0];
         midSave[0] = false; mStage[0] = 0; mSeen[0] = 0; mHas[0] = 0;
         xcheck_disk()
    :: midSave[1] ->
         diskStage = mStage[1]; diskSeen = mSeen[1]; diskHas = mHas[1];
         midSave[1] = false; mStage[1] = 0; mSeen[1] = 0; mHas[1] = 0;
         xcheck_disk()
    #endif
#else
    /* the pre-#26008 store: no merge, the pod's whole snapshot wins */
    :: diskStage = podStage[0]; diskSeen = podSeen[0]; diskHas = podHas[0];
       xcheck_disk()
    :: diskStage = podStage[1]; diskSeen = podSeen[1]; diskHas = podHas[1];
       xcheck_disk()
#endif
    :: xwstage = RP          /* the item's true stage moves */
    :: xwstage = MQ
    :: tick()
    :: now >= HORIZON -> break
    od
}

#else
/* ── the single-pod write path ─────────────────────────────────────────── */

byte head = 1;
bool ci = GREEN;              /* the PR's CI */
byte verdict = PENDING;       /* the review swarm's verdict */
bool park = false;            /* a needs-decision / needs-human label
                               * (Facts.Park — outside PRFacts, so not
                               * flap evidence) */
bool admitted = false;        /* the automerge lane admitted the head */
bool soakDone = false;        /* the pre-merge soak window elapsed */
bool flaky = false;           /* the owning lane's Reason flips to a
                               * transient `base-refresh:` preparation
                               * reason this pass, Err unset: the
                               * derivation falls back to 050 while
                               * stageWriteEvidence, which blanks only
                               * LaneFact.Reason, sees no change (#16880).
                               * A LaneFact.Err flip is NOT modeled: Err
                               * is evidence, so it disarms the guard */
bool merged = false;          /* the PR merged: the terminal fact */

byte mode = ENFORCE;

byte label = NONE;            /* the stage/* label on the PR (the board) */
bool recHad = false;          /* the store's record */
byte recStage = NONE;

/* The reversal guard's memory (reconciler.writes): armed only by a
 * successful, non-debounced label write that moved between two stages.
 * Declared unconditionally — in the runs whose guard is compiled out it
 * is never armed, so it adds no states — so the (then dead) suppressed
 * branch below still compiles. */
bool flapArmed = false;
byte flapFrom, flapTo, flapHead, flapAt, flapEvid;

#ifdef DAMP_GUARD
/* The transition dampener's history (Store.dampener): in-memory only, per
 * head; a process restart forgets it. */
byte dampHead = 0;
byte dampN = 0;
byte dampFrom[12]; byte dampTo[12]; byte dampAt[12];
#endif

/* The debounce's pending move (reconciler.pendingMoves): per item. */
bool pendArmed = false;
byte pendStage; byte pendSince;

/* stageWriteEvidence: the PR facts the reversal guard compares — CI,
 * verdict and admission (it marshals only PRFacts). The park label lives
 * on Facts.Park, outside PRFacts, so it is not evidence either. Soak
 * progress and the lane's Reason (flaky) are deliberately NOT evidence:
 * clock-driven soak progress and a lane's transient reason must not
 * disarm the guard. */
inline compute_evid() {
    evid = ci + 2 * verdict + 12 * admitted
}

/* AuthorBlocked: a move INTO the repair rung is never dampened. */
#define REPAIR(s) (s == FX)

/* approvalStage: a move AWAY from a stage whose label says "the hive
 * approved this head" is never held (the debounce's trust boundary). */
#define APPROVAL(s) (s == AW || s == SK || s == MQ)

/* A reduced slice of ClassifyStage over the modeled facts. */
inline derive(dd, tt) {
    tt = false;
    if
    :: merged -> dd = NONE; tt = true
    :: !merged && park -> dd = ND
    :: !merged && !park && (ci == RED || verdict == REJECTED) -> dd = FX
    :: !merged && !park && ci == GREEN && verdict == APPROVED ->
        if
        :: !admitted -> dd = AW
        :: admitted && !soakDone -> dd = SK
        :: admitted && soakDone -> dd = MQ
        fi
    :: else -> dd = RP
    fi;
    if
    :: flaky && !tt && dd != NONE && dd != ND && dd != RP -> dd = RP
    :: else -> skip
    fi
}

#ifdef DAMP_GUARD
/* isDampenedLocked: prune the window, then count the recorded moves on
 * the corridor (either direction). A head change wipes the history. */
inline damp_query(from, to, refuse) {
    if
    :: dampN == 0 || dampHead != head ->
        dampHead = head; dampN = 0; refuse = false
    :: else ->
        cnt = 0; j = 0; i = 0;
        do
        :: i < dampN ->
            if
            :: now - dampAt[i] < DWIN ->
                if
                :: (dampFrom[i] == from && dampTo[i] == to) ||
                   (dampFrom[i] == to && dampTo[i] == from) -> cnt++
                :: else -> skip
                fi;
                dampFrom[j] = dampFrom[i]; dampTo[j] = dampTo[i]; dampAt[j] = dampAt[i];
                j++
            :: else -> skip
            fi;
            i++
        :: i >= dampN -> break
        od;
        dampN = j;
        refuse = (cnt >= MAXFLAPS)
    fi
}

/* recordDampenerTransition: append the move (no pruning here; the query
 * prunes). Under -DMON_DAMPEN the monitor also re-counts the corridor and
 * asserts the bound the dampener must enforce: a move OUT of the repair
 * rung is recorded only while fewer than MAXFLAPS corridor moves sit in
 * the window — the 4th must have been refused. */
inline damp_record(from, to) {
    /* recordDampenerTransitionLocked only re-points the head; it never
     * wipes the history (only isDampenedLocked does, and it is skipped for
     * a move into the repair rung) — so a move into 070 on a new head
     * appends to the old head's history, as in Go. */
    dampHead = head;
    dampFrom[dampN] = from; dampTo[dampN] = to; dampAt[dampN] = now;
    dampN++;
#ifdef MON_DAMPEN
    if
    :: !REPAIR(to) ->
        cnt = 0; i = 0;
        do
        :: i < dampN ->
            if
            :: now - dampAt[i] < DWIN &&
               ((dampFrom[i] == from && dampTo[i] == to) ||
                (dampFrom[i] == to && dampTo[i] == from)) -> cnt++
            :: else -> skip
            fi;
            i++
        :: i >= dampN -> break
        od;
        assert(cnt <= MAXFLAPS)
    :: else -> skip
    fi
#endif
}
#endif

/* ObserveProgressHead: the record move, behind the dampener. A terminal
 * decision forgets the record; a dampener refusal keeps it and skips the
 * write entirely (the pending debounce move is forgotten with it). */
inline observe(dd) {
    if
    :: dd == NONE ->
        recHad = false; recStage = NONE
#ifdef DAMP_GUARD
        ;
        /* forgetStageLocked resets the dampener and its head */
        dampN = 0; dampHead = 0
#endif
    :: else ->
#ifdef DAMP_GUARD
        sup2 = false;
#ifndef BUG_NO_DAMPENER
        if
        :: recHad && recStage != NONE && recStage != dd && !REPAIR(dd) ->
            damp_query(recStage, dd, refuse);
            if
            :: refuse -> sup2 = true
            :: else -> skip
            fi
        :: else -> skip
        fi;
#endif
        if
        :: sup2 -> pendArmed = false
        :: !sup2 ->
            if
            :: recHad && recStage != NONE && recStage != dd -> damp_record(recStage, dd)
            :: else -> skip
            fi;
            recHad = true; recStage = dd
        fi
#else
        recHad = true; recStage = dd
#endif
    fi
}

/* holdStageMove (#22943): the desired stage must hold for the window
 * before its label move is written. Never held: a terminal decision, a
 * move into the merge queue, a move away from an approval stage, a PR
 * with no stage label yet. */
inline hold_move(dd, tt, held) {
    fired = false;
#ifdef BUG_NO_DEBOUNCE
    held = false
#else
    if
    :: tt || DBW <= 0 -> pendArmed = false; held = false
    :: else ->
        if
        :: label == NONE || dd == NONE || dd == label || dd == MQ || APPROVAL(label) ->
            pendArmed = false; held = false
        :: else ->
            if
            :: pendArmed && pendStage == dd && now >= pendSince + DBW ->
                pendArmed = false; held = false; fired = true
            :: pendArmed && pendStage == dd && now < pendSince + DBW ->
                held = true
            :: else ->
                pendArmed = true; pendStage = dd; pendSince = now; held = true
            fi
        fi
    fi
#endif
}

/* One Reconcile pass (a sweep's batch entry or a FactSink submission). */
inline pass() {
    preLabel = label; preRecStage = recStage; preRecHad = recHad;
    compute_evid();
    derive(dd, tt);
    if
    :: mode == SHADOW ->
        /* shadowOnly: counted and reported, nothing observed or written */
        pendArmed = false;
#ifdef BUG_SHADOW_WRITES
        /* the legacy comparator (retired by #13757): shadow wrote the
         * sweep's own derivation anyway */
        label = dd; recHad = true; recStage = dd
#endif
#ifdef MON_SHADOW
        assert(label == preLabel && recStage == preRecStage && recHad == preRecHad)
#endif
    :: mode == ENFORCE ->
        sup = false; sup2 = false;
#ifdef FLAP_GUARD
        /* 1. suppressStageFlap: the same-head reversal guard. */
        if
        :: flapArmed ->
            if
            :: head != flapHead || evid != flapEvid || now >= flapAt + FLAP ->
                flapArmed = false                  /* stale: disarmed */
            :: tt ->
                flapArmed = false                  /* closing is never delayed */
            :: else ->
                if
                :: dd != flapFrom || flapTo == dd ->
                    skip                           /* kept, not a reversal */
                :: else ->
#ifdef BUG_NO_FLAP
                    skip                           /* pre-#16881: no guard */
#else
                    sup = true                     /* the exact reversal */
#endif
                fi
            fi
        :: !flapArmed -> skip
        fi
#endif
        if
        :: sup ->
            /* the record returns to the last written stage, keeping the
             * store and the forge on the same side; no write happens */
            recHad = true; recStage = flapTo;
            pendArmed = false
        :: !sup ->
            /* 2. ObserveProgressHead: the record move. */
            observe(dd);
            if
            :: sup2 ->
                skip                               /* dampened: no write */
            :: !sup2 ->
                /* 3. holdStageMove + the write. */
                hold_move(dd, tt, held);
                if
                :: held -> want = label            /* keepStage: the label waits */
                :: !held -> want = dd
                fi;
                if
                :: want != label ->
                    fromL = label;
                    label = want;
                    /* rememberStageWrite: armed only by a real move */
                    if
                    :: fromL == NONE || want == NONE ->
#ifdef FLAP_GUARD
                        flapArmed = false
#else
                        skip
#endif
                    :: else ->
#ifdef MON_FLAP
                        /* a written reversal of the previous write, on the
                         * same head and evidence, must be window-separated */
                        if
                        :: flapArmed && fromL == flapTo && want == flapFrom &&
                           head == flapHead && evid == flapEvid ->
                            assert(now >= flapAt + FLAP)
                        :: else -> skip
                        fi
#endif
#ifdef MON_DEBOUNCE
                        /* a non-exempt move is written only after its
                         * window held the desired stage */
                        if
                        :: want != MQ && !APPROVAL(fromL) ->
                            assert(fired)
                        :: else -> skip
                        fi
#endif
#ifdef FLAP_GUARD
                        flapArmed = true; flapFrom = fromL; flapTo = want;
                        flapHead = head; flapEvid = evid; flapAt = now
#else
                        skip
#endif
                    fi
                :: want == label -> skip           /* a no-op write arms nothing */
                fi
            fi
        fi
#ifdef MON_TERMINAL
    fi;
    /* closing is never delayed: the first pass that sees the merge has
     * already cleared the label and dropped the record */
    if
    :: merged -> assert(label == NONE && !recHad)
    :: else -> skip
    fi
#else
    fi
#endif
}

/* A fix push mints a new head for the PR. Negated guard, not else, for
 * the same loop-top reason as tick(). */
inline push() {
    if
    :: head < MAXHEAD -> head++
    :: head >= MAXHEAD -> skip
    fi
}

/* check_all: reset the scratch locals after every step so they do not
 * multiply the resting state space. */
inline check_all() {
    dd = 0; tt = 0; sup = 0; sup2 = 0; held = 0; fired = 0; want = 0;
    fromL = 0; evid = 0; cnt = 0; i = 0; j = 0; refuse = 0;
    preLabel = 0; preRecStage = 0; preRecHad = 0
}

active proctype Engine() {
    byte dd; byte tt; bool sup; bool sup2; bool held; bool fired;
    byte want; byte fromL; byte evid; byte cnt; byte i; byte j;
    bool refuse; byte preLabel; byte preRecStage; bool preRecHad;

#ifdef MON_SHADOW
    do
    :: pass(); check_all()                 /* a sweep or FactSink submission */
    :: ci = !ci                            /* CI goes green / red */
    :: mode = SHADOW                       /* SetMode: the pause */
    :: mode = ENFORCE                      /* SetMode: back to writing */
    :: tick()
    :: now >= HORIZON -> break
    od
#endif
#ifdef MON_TERMINAL
    do
    :: pass(); check_all()
    :: ci = !ci
    :: merged = true                       /* the PR merges: absorbing */
    :: tick()
    :: now >= HORIZON -> break
    od
#endif
#ifdef MON_DAMPEN
    do
    :: pass(); check_all()
    :: ci = !ci                            /* the flapping gate (#16974) */
    :: push()
    :: tick()
    :: now >= HORIZON -> break
    od
#endif
#ifdef MON_FLAP
    /* the stable facts derive 100 merge-queue (green, approved, admitted,
     * soak complete); only the lane's transient opinion moves the pass */
    verdict = APPROVED;
    admitted = true; soakDone = true;
    do
    :: pass(); check_all()
    :: flaky = !flaky                      /* the lane's reason flips on an
                                              unchanged head and evidence */
    :: tick()
    :: now >= HORIZON -> break
    od
#endif
#ifdef MON_DEBOUNCE
    verdict = APPROVED;
    do
    :: pass(); check_all()
    :: ci = !ci
    :: admitted = !admitted
    :: soakDone = true                     /* the soak window elapses */
    :: tick()
    :: now >= HORIZON -> break
    od
#endif
}
#endif /* !XPROCESS */
