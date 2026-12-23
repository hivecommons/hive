/*
 * lane-claims.pml — protocol-level Spin model of the clanker lane claim
 * store: the claim / renew / release / expiry / settlement protocol behind
 * GET+POST /api/contribute/role-work (pkg/dashboard/api_clanker_role_work.go)
 * and its durable ledger (pkg/dashboard/clanker_lane_claims_ledger.go,
 * hivecommons/hive#25906, landed as #25914).
 *
 * One lane item's claim lifecycle is modeled across the workers that may
 * take it: claim (with the per-instance fan-out and the per-login fleet
 * cap), renewal, release with and without a pushed head, claim expiry (the
 * TTL that bounds a dead holder), the post-push settlement window, the lane
 * listing's head-aware settle read, item closure, and — under
 * -DLOCK_TIMEOUT — the two-process degradation when the ledger's
 * cross-process flock cannot be taken.
 *
 * Time is a scaled discrete clock: one tick is 15 production minutes, so
 *   SETTLE = 1 tick   (clankerLaneSettleWindow = 15 min, the tick's anchor)
 *   TTL    = 2 ticks  (a hive configured with hub.clanker_lane_claim_ttl_s = 1800;
 *                      the key defaults to 60 s with a 15 s floor, and the 30 min
 *                      clankerLaneClaimTTL constant is only the no-config fallback)
 *
 * Workers (holders are composed server-side as login or login#instance):
 *   W0 = "alice#w0" — a farm worker of login alice
 *   W1 = "alice#w1" — a SECOND worker of the same login (fleet-cap rung;
 *                     compiled under -DCAPS, which is also the two-item build)
 *   W2 = "bob"      — a relay of another login, advertised fan-out 2
 * Grants: alice's login has max_runners 1; bob's sets no cap. Every worker
 * instance is separately bounded by its own fan-out (W0/W1: 1, W2: 2).
 *
 * Build flags (see run.sh for the runs that use them):
 *   -DCAPS        two items and W1: the fleet/instance cap run
 *   -DMON_HELD    pin "a held refusal always names a LIVE holder"
 *   -DMON_CAP     pin the per-instance and per-login cap invariants
 *   -DMON_SETTLE  pin the settlement gate on claims
 *   -DMON_GONE    pin "a claim on a gone item is never extended" (#25952)
 *   -DBUG_CLOSE_KEEPS  the store before #25961: renew has no lane check (witness)
 *   -DLOCK_TIMEOUT process B serves claims without the ledger lock (witness)
 */

#define W0 0                  /* alice#w0 */
#define W1 1                  /* alice#w1 */
#define W2 2                  /* bob */
#define NONE 255

#define TTL 2                 /* claim lifetime, ticks */
#define SETTLE 1              /* settle window, ticks */
#define HORIZON 8             /* finite exploration bound */
#define MAXHEAD 2             /* two head ordinals: same / different */

#define ALICE_LOGIN_LIMIT 1   /* the grant's max_runners for alice's login */
#define BOB_LOGIN_LIMIT 0     /* bob's grant sets no login cap */

#ifdef CAPS
#define ITEMS 2
#else
#define ITEMS 1
#endif

/* Release reasons, the relay's own words about how a turn ended:
 *   R_NOT_SETTLED — "no_head" / "head_unknown" / a note without a head:
 *                   recorded only; the item is offered again at once
 *   R_HEAD_PUSHED — "head_pushed": settles the item; the pushed head may or
 *                   may not have been reported (settleHead 0 = not reported)
 *   R_OTHER_HEAD  — a free-form reason that arrived WITH a head: settles */
#define R_NOT_SETTLED 0
#define R_HEAD_PUSHED 1
#define R_OTHER_HEAD 2

byte now = 0;

/* The claim record per item: the store's claims map, which under the taken
 * ledger lock is also the durable file's content (refresh from the file
 * before the decision, atomic persist after it — one lock step here,
 * st.mu + the flock there). holder NONE means no record. A record in the
 * map is always LIVE (expAt > now): every mutation prunes first, and the
 * tick prunes too (a lapsed record differs from no record only for the
 * lane's display read, which carries no protocol behavior). */
byte holder[ITEMS];
byte expAt[ITEMS];

/* The post-push settlement record (the settled map). settleHead 0 is a
 * settlement whose release reported no head SHA: only the window lifts it. */
bool settled[ITEMS];
byte settleHead[ITEMS];
byte settleUntil[ITEMS];

/* The item's own state: its current head ordinal, and whether it left the
 * lane (its issue closed or its PR merged). */
byte head[ITEMS];
bool closed[ITEMS];

#ifdef MON_GONE
/* Ghost: the tick at which the item left the lane. */
byte closedAt[ITEMS];
#endif

#ifdef LOCK_TIMEOUT
/* Process B's in-memory claims map while the ledger lock is unavailable (a
 * peer holds it past clankerLaneClaimLockWait, or the lock file sits on a
 * hung mount): lockLedgerLocked returns nil, so B neither refreshes from
 * the file nor persists — the claim stays process-local, and the claim TTL
 * is the only bound on the resulting double holder. Process A's view
 * (holder[]) stays file-backed. */
byte bHolder[ITEMS];
byte bExp[ITEMS];
#endif

/* ── helpers ───────────────────────────────────────────────────────────── */

/* pick_item selects the item the next op addresses (the claim key's
 * repo#number half; the role+repo normalization that makes two spellings
 * share one claim is abstracted into the single canonical key). */
inline pick_item() {
    item = 0;
#ifdef CAPS
    if
    :: item = 1
    :: skip
    fi
#endif
}

/* pruneLocked: a lapsed record never blocks. Runs at the start of every
 * mutation, and (as an abstraction) on the tick. */
inline prune_claims() {
    if
    :: holder[0] != NONE && now >= expAt[0] -> holder[0] = NONE
    :: else -> skip
    fi;
#ifdef CAPS
    if
    :: holder[1] != NONE && now >= expAt[1] -> holder[1] = NONE
    :: else -> skip
    fi
#endif
}

inline prune_settled() {
    if
    :: settled[0] && now >= settleUntil[0] -> settled[0] = false
    :: else -> skip
    fi;
#ifdef CAPS
    if
    :: settled[1] && now >= settleUntil[1] -> settled[1] = false
    :: else -> skip
    fi
#endif
}

/* settledFor: the settle read. currentHead 0 models the "" the claim
 * endpoint passes (no head known: silence is not evidence of new work, so
 * only the window lifts the settlement there); the lane listing passes the
 * item's live head, and a moved head clears the settlement at that read. */
inline settled_for(i, currentHead, ret) {
    if
    :: !settled[i] -> ret = false
    :: else ->
        if
        :: now >= settleUntil[i] -> settled[i] = false; ret = false
        :: settleHead[i] != 0 && currentHead != 0 && settleHead[i] != currentHead ->
            settled[i] = false; ret = false
        :: else -> ret = true
        fi
    fi
}

/* countByHolderLocked: the caller's own live claims for the role. */
inline count_holder(w, n) {
    n = 0;
    if
    :: holder[0] == w -> n++
    :: else -> skip
    fi;
#ifdef CAPS
    if
    :: holder[1] == w -> n++
    :: else -> skip
    fi
#endif
}

/* countByLoginLocked + holderBelongsToLogin: the live claims every worker
 * instance of the login holds together — a farm cannot reset the count by
 * minting instance strings. Only alice's login carries a limit, so only her
 * fleet is counted. */
inline count_login_alice(n) {
    n = 0;
    if
    :: holder[0] == W0 || holder[0] == W1 -> n++
    :: else -> skip
    fi;
#ifdef CAPS
    if
    :: holder[1] == W0 || holder[1] == W1 -> n++
    :: else -> skip
    fi
#endif
}

/* ── the store's mutations ─────────────────────────────────────────────── */

/* ClaimFleetCapped's decision, after pruneLocked, under the one lock. */
inline claim_core(w) {
    if
    :: holder[item] != NONE && holder[item] != w ->
        /* "held": the refusal names the blocking holder. */
#ifdef MON_HELD
        /* The refusal must name a LIVE holder: the record was pruned above,
         * so a lapsed record never blocks — the #25906 lane contract that a
         * past claim_expires_at is takeable. */
        assert(now < expAt[item]);
#endif
        skip
    :: holder[item] == w ->
        /* A renewal of the caller's own item is never cap-refused: it is
         * not a new runner. */
        expAt[item] = now + TTL
    :: holder[item] == NONE ->
        /* The per-instance fan-out (clankerLaneCapacity: the relay's
         * advertised parallel_sessions, bounded by the grant). */
        if
        :: w == W2 -> lim = 2
        :: w != W2 -> lim = 1
        fi;
        count_holder(w, cnt);
        if
        :: cnt >= lim -> skip                /* at_cap: this worker instance */
        :: cnt < lim ->
            /* The login-wide grant bound (max_runners), counting every
             * instance of the login together. */
            if
            :: w == W2 -> ll = BOB_LOGIN_LIMIT
            :: w != W2 -> ll = ALICE_LOGIN_LIMIT
            fi;
            count_login_alice(fleet);
            if
            :: ll > 0 && fleet >= ll -> skip /* at_cap: the login's fleet */
            :: else ->
                holder[item] = w;
                expAt[item] = now + TTL
            fi
        fi
    fi
}

/* POST role-work/claim for w, through process A (the ledger lock is taken:
 * the decision sees the durable file and the take is persisted). The
 * endpoint's order is kept: a closed item is not in the lane, the settle
 * gate runs before the store, then ClaimFleetCapped. */
inline store_claim(w) {
    prune_claims();
    if
    :: closed[item] -> skip                  /* not_in_lane */
    :: !closed[item] ->
        settled_for(item, 0, ret);
        if
        :: ret ->
#ifdef MON_SETTLE
            /* The "settling" refusal is justified only while the
             * settlement's window is still live. */
            assert(now < settleUntil[item]);
#endif
            skip                             /* status "settling": no grant */
        :: else ->
#ifdef MON_SETTLE
            /* No grant while a settlement is live for this item. */
            assert(!settled[item]);
#endif
            claim_core(w)
        fi
    fi
}

/* POST role-work/renew: no settle or cap check. Only the caller's own
 * claim moves; a claim held by someone else is not renewed. A claim is a
 * lease on OPEN work: when the item is gone the renewal is refused
 * (item_gone) and the claim is released, not extended
 * (releaseGoneClaimOnRenew, hivecommons/hive#25952). -DBUG_CLOSE_KEEPS is
 * the store before #25961: no lane check at all. */
inline store_renew(w) {
    prune_claims();
    if
    :: holder[item] == NONE -> skip          /* not_held */
    :: holder[item] != NONE && holder[item] != w -> skip  /* held: unmoved */
    :: else ->
#ifdef BUG_CLOSE_KEEPS
        expAt[item] = now + TTL
#else
        if
        :: closed[item] -> holder[item] = NONE   /* item_gone: released */
        :: else -> expAt[item] = now + TTL
        fi
#endif
    fi
}

/* POST role-work/release: only the caller's own claim frees the item. A
 * release that reports a pushed head ALSO settles it (until the head moves
 * or the window lapses); anything else is recorded only and the item is
 * offered again at once — never held. */
inline store_release(w, reason) {
    prune_claims();
    if
    :: holder[item] == NONE -> skip          /* not_held */
    :: holder[item] != w -> skip             /* held: only own releases */
    :: else ->
        holder[item] = NONE;
        if
        :: reason == R_HEAD_PUSHED ->
            settled[item] = true;
            if
            :: settleHead[item] = head[item]  /* the head the turn pushed */
            :: settleHead[item] = 0           /* head_sha not reported */
            fi;
            settleUntil[item] = now + SETTLE
        :: reason == R_OTHER_HEAD ->
            settled[item] = true;
            settleHead[item] = head[item];
            settleUntil[item] = now + SETTLE
        :: else -> skip                      /* R_NOT_SETTLED: no settlement */
        fi
    fi
}

#ifdef LOCK_TIMEOUT
/* W2's claim served by process B while the ledger lock is unavailable.
 * pruneLocked still runs, on B's own view; the cap counts would be B's own
 * view's too (bob's grant sets none). B serves bob here; the witness needs
 * one holder per process view. */
inline b_claim(w) {
    if
    :: bHolder[item] != NONE && now >= bExp[item] -> bHolder[item] = NONE
    :: else -> skip
    fi;
    if
    :: bHolder[item] != NONE && bHolder[item] != w -> skip  /* held, per B's view */
    :: bHolder[item] == w -> bExp[item] = now + TTL         /* renewal */
    :: bHolder[item] == NONE ->
        bHolder[item] = w;
        bExp[item] = now + TTL
    fi
}
#endif

/* ── the item's world ──────────────────────────────────────────────────── */

/* GET role-work, the lane page: the settle read that knows the item's live
 * head (the fix lane passes it.HeadSHA; the issue lane passes no head and
 * so keeps the settlement — both are modeled by the two call shapes). */
inline lane_listing() {
#ifndef BUG_CLOSE_KEEPS
    /* sweepLaneClaims: a claim whose item is gone is released with
     * reason item_gone, which never settles the item. */
    if
    :: closed[item] && holder[item] != NONE -> holder[item] = NONE
    :: else -> skip
    fi;
#endif
    settled_for(item, head[item], ret)
}

/* A push or a fresh CI failure mints a new head for the item. */
inline head_moves() {
    if
    :: head[item] < MAXHEAD -> head[item]++
    :: else -> skip
    fi
}

/* The item's issue closes or its PR merges: it leaves the lane. The claim
 * is released at the holder's next renew (item_gone) or at the next lane
 * listing (sweepLaneClaims), hivecommons/hive#25952. */
inline item_closes() {
#ifdef MON_GONE
    if
    :: !closed[item] -> closedAt[item] = now
    :: else -> skip
    fi;
#endif
    closed[item] = true
}

/* Abstract time. Lapsed records and lapsed settlements are pruned with the
 * tick rather than at the next mutation — behaviorally identical, since
 * every reader prunes before deciding. */
inline tick() {
    if
    :: now < HORIZON ->
        now++;
        prune_claims();
        prune_settled();
#ifdef LOCK_TIMEOUT
        /* B's view keeps the same record-liveness invariant (its lapsed
         * records are invisible to every decision B makes). */
        if
        :: bHolder[0] != NONE && now >= bExp[0] -> bHolder[0] = NONE
        :: else -> skip
        fi
#endif
    :: else -> skip
    fi
}

/* ── the checked invariants ────────────────────────────────────────────── */

/* At most one LIVE holder per item — across every process view, which is
 * what a worker experiences as "the item is mine". */
inline assert_single_live_holder(i) {
    cnt = 0;
    if
    :: holder[i] != NONE -> cnt++
    :: else -> skip
    fi;
#ifdef LOCK_TIMEOUT
    if
    :: bHolder[i] != NONE -> cnt++
    :: else -> skip
    fi;
#endif
    assert(cnt <= 1)
}

/* The cap invariants: a worker instance holds at most its fan-out, and a
 * login's whole fleet of instances holds at most the grant's max_runners —
 * minting instance strings cannot reset the count. */
inline cap_assertions() {
    count_holder(W0, cnt);
    assert(cnt <= 1);
#ifdef CAPS
    count_holder(W1, cnt);
    assert(cnt <= 1);
#endif
    count_holder(W2, cnt);
    assert(cnt <= 2);
    count_login_alice(fleet);
    assert(fleet <= ALICE_LOGIN_LIMIT)
}

#ifdef MON_GONE
/* A claim on a gone item is never extended: it ends at most one claim
 * lifetime after the item left the lane (hivecommons/hive#25952). */
inline gone_assertion() {
    if
    :: closed[0] && holder[0] != NONE -> assert(expAt[0] <= closedAt[0] + TTL)
    :: else -> skip
    fi
}
#endif

/* check_all runs after every step, then clears the scratch locals so they
 * do not multiply the resting state space. */
inline check_all() {
    assert_single_live_holder(0);
#ifdef CAPS
    assert_single_live_holder(1);
#endif
#ifdef MON_CAP
    cap_assertions();
#endif
#ifdef MON_GONE
    gone_assertion();
#endif
    item = 0; cnt = 0; lim = 0; ll = 0; fleet = 0; ret = 0
}

/* ── the protocol ──────────────────────────────────────────────────────── */

active proctype Protocol() {
    byte item; byte cnt; byte lim; byte ll; byte fleet; byte ret;

    /* Initial state: no claims, no settlements, every item on its first
     * head, nothing closed, time 0. */
    holder[0] = NONE;
#ifdef CAPS
    holder[1] = NONE;
#endif
#ifdef LOCK_TIMEOUT
    bHolder[0] = NONE;
#endif
    head[0] = 1;
#ifdef CAPS
    head[1] = 1;
#endif

    do
    /* claim, through process A (the ledger lock is taken) */
    :: pick_item(); store_claim(W0); check_all()
    :: pick_item(); store_claim(W2); check_all()
#ifdef CAPS
    :: pick_item(); store_claim(W1); check_all()
#endif
    /* renew: only the caller's own claim moves */
    :: pick_item(); store_renew(W0); check_all()
    :: pick_item(); store_renew(W2); check_all()
#ifdef CAPS
    :: pick_item(); store_renew(W1); check_all()
#endif
    /* release: with and without a pushed head. The settling releases (and
     * the settle/close events below) are compiled out of the CAPS run: the
     * cap invariants are about claim counting, which settlements and
     * closures only ever suppress, so removing them verifies the caps on a
     * superset of the claim behavior. */
    :: pick_item(); store_release(W0, R_NOT_SETTLED); check_all()
    :: pick_item(); store_release(W2, R_NOT_SETTLED); check_all()
#ifdef CAPS
    :: pick_item(); store_release(W1, R_NOT_SETTLED); check_all()
#endif
#ifndef CAPS
    :: pick_item(); store_release(W0, R_HEAD_PUSHED); check_all()
    :: pick_item(); store_release(W0, R_OTHER_HEAD); check_all()
    :: pick_item(); store_release(W2, R_HEAD_PUSHED); check_all()
    :: pick_item(); store_release(W2, R_OTHER_HEAD); check_all()
#endif
#ifdef LOCK_TIMEOUT
    /* claim through process B while the ledger lock is unavailable */
    :: pick_item(); b_claim(W2); check_all()
#endif
#ifndef CAPS
    /* the lane page: the head-aware settle read */
    :: pick_item(); lane_listing(); check_all()
    /* a push or fresh CI failure mints a new head */
    :: pick_item(); head_moves(); check_all()
    /* the item's issue closes / its PR merges */
    :: pick_item(); item_closes(); check_all()
#endif
    /* abstract time */
    :: tick(); check_all()
    :: now >= HORIZON -> break
    od
}
