    function stageTrackerPRKey(repo, number) { return (repo || '') + '/pr#' + (Number(number) || 0); }
    function stageTrackerItemKey(it) { return (it.repo || '') + '/' + (it.kind || '') + '#' + (Number(it.number) || 0); }

    // Pure: PR key → merged? for one payload. Issues are not tracked. A
    // recently_merged repo given by its short name is resolved against the
    // owner/name of the items (any kind, any repo) when exactly one matches.
    function stageTrackerMergeState(d, prev) {
      const out = {};
      if (!d || typeof d !== 'object') return out;
      const byShort = {};
      // A dropped row (including one from before a reload) still teaches
      // the short repo alias used by the audit side list.
      for (const key of Object.keys(prev || {})) {
        const repo = key.slice(0, key.lastIndexOf('/pr#'));
        const slash = repo.lastIndexOf('/');
        if (slash > 0) { const short = repo.slice(slash + 1); byShort[short] = (short in byShort && byShort[short] !== repo) ? '' : repo; }
      }
      for (const it of (Array.isArray(d.items) ? d.items : [])) {
        if (!it) continue;
        // Every item of every repo (issues too) teaches the short → full
        // map, so a repo whose last open PR just merged still resolves.
        const repo = String(it.repo || '');
        const slash = repo.lastIndexOf('/');
        if (slash > 0) { const short = repo.slice(slash + 1); byShort[short] = (short in byShort && byShort[short] !== repo) ? '' : repo; }
        for (const lp of (Array.isArray(it.linked_prs) ? it.linked_prs : [])) {
          if (!lp || !Number(lp.number)) continue;
          const pr = typeof stageTrackerLinkedPRItem === 'function' ? stageTrackerLinkedPRItem(it, lp) : Object.assign({ repo: it.repo }, lp);
          const prRepo = String(pr.repo || ''), at = prRepo.lastIndexOf('/');
          if (at > 0) { const short = prRepo.slice(at + 1); byShort[short] = (short in byShort && byShort[short] !== prRepo) ? '' : prRepo; }
          if (lp.state === 'closed' && Number(lp.stage) < STAGE_TRACKER_TERMINAL) continue;
          out[stageTrackerPRKey(pr.repo, pr.number)] = (Number(pr.stage) || 0) >= STAGE_TRACKER_TERMINAL;
        }
        if (it.kind !== 'pr') continue;
        out[stageTrackerPRKey(it.repo, it.number)] = (Number(it.stage) || 0) >= STAGE_TRACKER_TERMINAL;
      }
      // The ledger's recent list (merged.recent) settles a merge the same
      // way: it records merges by anyone, not only the hive's automerge.
      const ledger = d.merged && typeof d.merged === 'object' && Array.isArray(d.merged.recent) ? d.merged.recent : [];
      for (const m of (Array.isArray(d.recently_merged) ? d.recently_merged : []).concat(ledger)) {
        if (!m || !m.repo || !m.number) continue;
        const repo = String(m.repo);
        const full = repo.indexOf('/') < 0 && byShort[repo] ? byShort[repo] : repo;
        out[stageTrackerPRKey(full, m.number)] = true;
      }
      return out;
    }

    // Pure: merged facts are irreversible; dropped open observations remain
    // comparable. A PR the snapshot dropped before the audit log
    // recorded its merge stays comparable until recently_merged settles it
    // (or, when it was closed unmerged, for the life of the tab — a few keys).
    function stageTrackerCarryOpen(prev, next) {
      const out = Object.assign({}, next || {});
      if (!prev) return out;
      for (const k of Object.keys(prev)) {
        if (prev[k] === true) out[k] = true;
        else if (prev[k] === false && !(k in out)) out[k] = false;
      }
      return out;
    }

    // Pure: PR keys open in prev and merged in next, sorted. No prev → none.
    function stageTrackerNewlyMerged(prev, next) {
      if (!prev || !next) return [];
      return Object.keys(next).filter(k => next[k] === true && prev[k] === false).sort();
    }

    // How far a merged fact may sit behind the previous observation and
    // still count as a merge this tab may celebrate: the same one-minute
    // future skew the server's ledger tolerates, so a clock a little ahead
    // never swallows a real merge.
    const STAGE_TRACKER_MERGE_EVENT_SKEW_MS = 60000;
    // When this tab last read a payload (ms); 0 before the first one, which
    // seeds the merge state silently rather than replaying history.
    var _stageTrackerMergedSeenAt = 0;
    // Pure: when the payload says a PR merged (ms), else 0. recently_merged
    // (audit + ledger, any merger) and the ledger's recent list are the only
    // facts that carry merged_at.
    function stageTrackerMergedAtOf(d, key) {
      const i = String(key || '').lastIndexOf('/pr#');
      const n = i < 0 ? 0 : Number(String(key || '').slice(i + 4)) || 0;
      const repo = String(key || '').slice(0, i).toLowerCase();
      if (!n || !repo) return 0;
      const short = repo.slice(repo.lastIndexOf('/') + 1);
      const ledger = d && d.merged && Array.isArray(d.merged.recent) ? d.merged.recent : [];
      for (const m of (d && Array.isArray(d.recently_merged) ? d.recently_merged : []).concat(ledger)) {
        if (!m || Number(m.number) !== n) continue;
        const r = String(m.repo || '').toLowerCase();
        if (r !== repo && !(r.indexOf('/') < 0 && r === short)) continue;
        const at = Date.parse(m.merged_at || '');
        if (at > 0) return at;
      }
      return 0;
    }
    // Pure: the other half of a merge event. stageTrackerNewlyMerged reads a
    // PR the tab watched at an open stage (false → true); this reads a PR
    // that merged before the tab ever listed it open — opened and merged
    // between two polls, filtered out of the items, or merged while the tab
    // was away — which enters as undefined → true. Only a fact merged at or
    // after the previous observation (less the clock skew) counts, so the
    // ledger's seed and its history backfill, whose old merges jump the
    // all-time total on a boot, never celebrate. No previous observation
    // (the page's first payload) → none: the first render seeds silently.
    function stageTrackerNewlyEnteredMerged(prev, next, d, sinceMs) {
      if (!prev || !next || !(Number(sinceMs) > 0)) return [];
      const out = [];
      for (const k of Object.keys(next)) {
        if (next[k] !== true || prev[k] === true || prev[k] === false) continue;
        const at = stageTrackerMergedAtOf(d, k);
        if (!(at > 0) || at < Number(sinceMs) - STAGE_TRACKER_MERGE_EVENT_SKEW_MS) continue;
        out.push(k);
      }
      return out.sort();
    }

    const STAGE_TRACKER_MERGE_SESSION_KEY = 'hive.tracker.merge-session.v1';
    // Shape of a stageTrackerPRKey() key as stored in the session record.
    const STAGE_TRACKER_MERGE_SESSION_PR_KEY_RE = /^.+\/pr#[1-9][0-9]*$/;
    var _stageTrackerMergeSessionLoaded = false;
    // Persist both the last observation and the delivered keys: saving only
    // delivered keys loses an open→merged transition across a reload. The
    // first visit still seeds history silently rather than replaying it.
    function stageTrackerReconcileMerges(d) {
      if (!_stageTrackerMergeSessionLoaded) {
        _stageTrackerMergeSessionLoaded = true;
        try {
          const saved = JSON.parse(sessionStorage.getItem(STAGE_TRACKER_MERGE_SESSION_KEY));
          if (saved && saved.state && typeof saved.state === 'object' && !Array.isArray(saved.state)) {
            const state = {}, delivered = {};
            for (const key of Object.keys(saved.state)) {
              if (!STAGE_TRACKER_MERGE_SESSION_PR_KEY_RE.test(key) || typeof saved.state[key] !== 'boolean') continue;
              state[key] = saved.state[key];
            }
            for (const key of Object.keys(saved.delivered || {})) {
              if (STAGE_TRACKER_MERGE_SESSION_PR_KEY_RE.test(key) && saved.delivered[key] === true) delivered[key] = true;
            }
            _stageTrackerMergeState = state;
            _stageTrackerZapped = delivered;
          }
        } catch {} // Storage disabled/corrupt: keep the in-memory path.
      }
      stageTrackerNoteMerges(d);
      try { sessionStorage.setItem(STAGE_TRACKER_MERGE_SESSION_KEY, JSON.stringify({ state: _stageTrackerMergeState, delivered: _stageTrackerZapped })); } catch {}
    }

    function stageTrackerNoteMerges(d) {
      const nowMs = Date.now();
      _stageTrackerMergingHoldMs = stageTrackerMergingHoldMsOf(d, _stageTrackerMergingHoldMs);
      const raw = stageTrackerCarryOpen(_stageTrackerMergeState, stageTrackerMergeState(d, _stageTrackerMergeState));
      // The merge gate's hold (hivecommons/hive#15245, #15808) keeps a
      // row the payload dropped mid-merge on the board at "Merging" until
      // the merged fact arrives (then the merge is fresh at once) or the
      // hold window passes.
      _stageTrackerMergingHold = stageTrackerMergingHoldNext(_stageTrackerMergingHold, d, raw, nowMs);
      const until = stageTrackerMergingHoldUntil(_stageTrackerMergingHold, nowMs);
      if (until) stageTrackerMergingHoldSchedule(until - nowMs);
      const prevItems = _stageTrackerPRItems;
      _stageTrackerPRItems = stageTrackerPRItemsOf(d);
      Object.assign(_stageTrackerPRLast, _stageTrackerPRItems);
      const next = raw;
      // One merge-event set for the toast, the bee, the count and the roll:
      // a PR the tab watched open that merged, plus a PR that entered the
      // server's merged set freshly (never seen open here). The odometer no
      // longer rolls on a bare change of the server's all-time number: a
      // ledger seed or backfill, a filtered repo, a re-sort or a re-read of
      // the same list may raise it, and none of those is a merge this tab
      // saw.
      const fresh = stageTrackerNewlyMerged(_stageTrackerMergeState, next).filter(k => !_stageTrackerZapped[k])
        .concat(stageTrackerNewlyEnteredMerged(_stageTrackerMergeState, next, d, _stageTrackerMergedSeenAt).filter(k => !_stageTrackerZapped[k]))
        .sort();
      _stageTrackerMergedSeenAt = nowMs;
      // A PR that left the board closed, not merged (recently_closed, the
      // closed twin of recently_merged): say so once, neutrally — no bee,
      // no count — instead of letting the row vanish in silence.
      const closed = stageTrackerNewlyClosed(d, _stageTrackerMergeState, next, _stageTrackerPRItems, _stageTrackerClosedNoted);
      const closedItems = closed.map(k => prevItems[k] || _stageTrackerPRLast[k]);
      // The closed key stays comparable (false), not deleted: a close the
      // server later corrects to a merge — a bot's comment on a just-merged
      // PR read as "closed" before the merge fact landed — still flips
      // false → true and celebrates (hivecommons/hive#16658).
      closed.forEach(k => { _stageTrackerClosedNoted[k] = true; delete _stageTrackerPRLast[k]; });
      // Only a close still to be explained reads the last item. Merged is
      // final and a close is noted once, so drop those rows here: kept, they
      // pile up one whole item per merge for the life of the tab (#27352).
      for (const k of Object.keys(_stageTrackerPRLast)) if (next[k] === true || _stageTrackerClosedNoted[k]) delete _stageTrackerPRLast[k];
      _stageTrackerMergeState = next;
      // A merged PR is no longer in this payload, so its last host survives.
      if (typeof stageTrackerPRHosts === 'function') Object.assign(_stageTrackerPRHost, stageTrackerPRHosts(d));
      if (typeof stageTrackerTerminalObserve === 'function') stageTrackerTerminalObserve(d, fresh, nowMs);
      // With the celebration on, each fresh merge is counted (and the zap
      // plays) when its token lands on the counter; off, both happen now.
      const celebrate = fresh.length && typeof stageTrackerCelebrateSetting === 'function' && stageTrackerCelebrateSetting();
      if (celebrate) fresh.forEach(k => { _stageTrackerCelebratePending[k] = true; });
      if (typeof stageTrackerMergedSync === 'function') stageTrackerMergedSync(d, fresh, Date.now());
      if (typeof stageTrackerQueueSync === 'function') stageTrackerQueueSync(d && d.items, Date.now(), d && d.base_preparation, d && d.merge_train_stacks);
      if (typeof stageTrackerClosedToast === 'function') closed.forEach((k, i) => stageTrackerClosedToast(k, closedItems[i]));
      if (!fresh.length) return;
      fresh.forEach(k => { _stageTrackerZapped[k] = true; });
      if (celebrate) { stageTrackerCelebrateMerges(fresh); return; }
      if (stageTrackerSoundGate()) stageTrackerPlayZap(Math.min(fresh.length, STAGE_TRACKER_SOUND_MAX_PLAYS));
    }

    /* ---- Merge gate: "Merging" bridged until the merged fact (#15245, #15808) ----
       Operator (#15245): "I have seen some items go straight to merge
       without showing in the Merge gate column as 'merging'." The sweep
       merges inside one pass, so a PR can go from 060/090/095 to merged
       between two polls. The payload's merge_gate says merging (with
       merging_since) while the merge call is in flight; when the payload
       then drops the PR before the merged fact (recently_merged / the
       ledger) has landed, the SPA keeps a hold per PR — from the moment
       it saw merging — and until the hold window has passed the row stays
       on the board at 100 "Merging" (its last item, synthesised), the
       gate saying it is waiting for GitHub to confirm.
       Operator (#15808): the hold used to be a fixed 30 s mask over the
       merged fact itself — "Merging · merge landed" sat there while the
       bee waited — and a row that vanished without the SPA seeing merged
       never celebrated. Now the hold only bridges the gap: the moment the
       merged fact is in a payload the hold drops, the merge is fresh and
       the celebration launches (bee, then the odometer on its landing,
       #15763). The window is dashboard.stage_tracker.merged_hold_s
       (payload merged_hold_ms; default 8 s, floor 3 s), a ceiling, not a
       delay. A refused merge (merge-failed) drops the hold at once. All
       pure except the schedule/release pair; run under node by
       stage_tracker_merging_hold_test.go. */
    const STAGE_TRACKER_MERGE_QUEUE = 100;
    const STAGE_TRACKER_MERGING_HOLD_DEFAULT_MS = 8000;
    const STAGE_TRACKER_MERGING_HOLD_MIN_MS = 3000;
    var _stageTrackerMergingHoldMs = STAGE_TRACKER_MERGING_HOLD_DEFAULT_MS;
    var _stageTrackerMergingHold = {};
    var _stageTrackerPRItems = {};
    // PR key → the last item seen for it (survives the payload dropping it,
    // for the closed toast's reason) until the PR is merged or noted closed.
    var _stageTrackerPRLast = {};
    var _stageTrackerClosedNoted = {};
    var _stageTrackerMergingHoldTimer = 0;
    // Pure: the hold window from a payload's merged_hold_ms (clamped to the
    // floor), else the value in force.
    function stageTrackerMergingHoldMsOf(d, cur) {
      const n = d && typeof d === 'object' ? Number(d.merged_hold_ms) : 0;
      if (!(n > 0)) return cur || STAGE_TRACKER_MERGING_HOLD_DEFAULT_MS;
      return Math.max(STAGE_TRACKER_MERGING_HOLD_MIN_MS, n);
    }
    function stageTrackerMergingHoldMs() { return _stageTrackerMergingHoldMs || STAGE_TRACKER_MERGING_HOLD_DEFAULT_MS; }
    // Pure: PR key → item for one payload (the last open item a hold
    // synthesises its row from).
    function stageTrackerPRItemsOf(d) {
      const out = {};
      for (const it of ((d && Array.isArray(d.items)) ? d.items : [])) if (it && it.kind === 'pr') out[stageTrackerPRKey(it.repo, it.number)] = it;
      return out;
    }
    // Pure: whether a hold is still inside its window at nowMs.
    function stageTrackerMergingHoldLive(hold, nowMs) { return !!hold && nowMs < hold.since + stageTrackerMergingHoldMs(); }
    // Pure: the holds after one payload. rawState is the merge-state map
    // (PR key → merged?) after it.
    //   • a PR the payload shows at merge_gate.state 'merging' opens (or
    //     keeps) a hold from merging_since (else from now, else the one it had)
    //   • a PR shown at 'merge-failed' — or open at any other state — drops
    //     its hold at once
    //   • a held PR the payload dropped keeps its hold while the window is
    //     live and the merged fact is still missing; the merged fact (or
    //     the window's end) drops it — the merge is then read as fresh
    function stageTrackerMergingHoldNext(prev, d, rawState, nowMs) {
      prev = prev || {}; rawState = rawState || {};
      const out = {};
      const items = stageTrackerPRItemsOf(d);
      for (const key of Object.keys(items)) {
        const it = items[key];
        const mg = it.merge_gate || {};
        if (mg.state === 'merging') {
          const since = (mg.merging_since && Date.parse(mg.merging_since)) || (prev[key] && prev[key].since) || nowMs;
          out[key] = { since, item: it, path: mg.merge_path || (prev[key] && prev[key].path) || '' };
        }
        // 'merge-failed' or any other open state: no hold.
      }
      for (const key of Object.keys(prev)) {
        if (out[key] || items[key] || rawState[key] === true) continue;
        if (stageTrackerMergingHoldLive(prev[key], nowMs)) out[key] = prev[key];
      }
      return out;
    }
    // Pure: the earliest ms at which a live hold ends (0 when none).
    function stageTrackerMergingHoldUntil(holds, nowMs) {
      let until = 0;
      for (const key of Object.keys(holds || {})) {
        const h = holds[key];
        if (!stageTrackerMergingHoldLive(h, nowMs)) continue;
        const end = h.since + stageTrackerMergingHoldMs();
        if (!until || end < until) until = end;
      }
      return until;
    }
    // Pure: the row a held PR shows while the payload no longer lists it —
    // its last item at 100 "Merging", the gate waiting for GitHub's word.
    function stageTrackerMergingHoldItem(hold, key) {
      const base = hold && hold.item ? hold.item : { kind: 'pr' };
      const mg = Object.assign({}, base.merge_gate || {}, { state: 'merging', merging_since: new Date(hold.since).toISOString(), held: true, sweep_running: false, next_sweep_at: '', soak_until: '' });
      if (hold.path) mg.merge_path = hold.path;
      return Object.assign({}, base, { stage: STAGE_TRACKER_MERGE_QUEUE, stage_slug: 'merge-queue', stage_label: 'stage/100-merge-queue', merge_gate: mg, caption: 'Merging — waiting for GitHub to confirm; ✓ follows', actor: 'hive', stage_actor: Object.assign({}, base.stage_actor || {}, { kind: 'hive', login: '', why: 'hive issued the merge; the row advances to ✓ once GitHub confirms' }), modifiers: (Array.isArray(base.modifiers) ? base.modifiers : []).filter(m => m !== 'stalled' && m !== 'blocked'), held_merging: true });
    }
    // Pure: the payload as rendered — its items plus a synthesised row for
    // every live hold the payload dropped; d itself when there is none.
    function stageTrackerMergingHoldView(d, holds, nowMs) {
      if (!d || !Array.isArray(d.items)) return d;
      const have = stageTrackerPRItemsOf(d);
      const extra = [];
      for (const key of Object.keys(holds || {}).sort()) {
        if (have[key] || !stageTrackerMergingHoldLive(holds[key], nowMs)) continue;
        extra.push(stageTrackerMergingHoldItem(holds[key], key));
      }
      if (!extra.length) return d;
      return Object.assign({}, d, { items: d.items.concat(extra) });
    }
    // Stateful: when the earliest live hold ends, re-read the last payload so
    // the synthesised row leaves the board.
    function stageTrackerMergingHoldSchedule(inMs) {
      if (_stageTrackerMergingHoldTimer) return;
      _stageTrackerMergingHoldTimer = setTimeout(stageTrackerMergingHoldRelease, Math.max(50, inMs + 50));
    }
    function stageTrackerMergingHoldRelease() {
      _stageTrackerMergingHoldTimer = 0;
      if (!_stageTracker || typeof _stageTracker !== 'object') return;
      stageTrackerReconcileMerges(_stageTracker);
      renderStageTracker(undefined, true);
    }

    /* ---- Closed, not merged: a neutral word on the way out (#15808) ----
       Operator: #15793 "vanished" at 11:46:54 and read as a silent merge;
       it had been closed as superseded by #15783. Items only list open
       work, so the SPA learns of a close the same way it learns of a
       merge: a side list (recently_closed) names the PRs that left closed.
       Every PR this tab saw open that the list now says closed gets one
       info toast — "#15793 closed · superseded by #15783", the reason read
       from the row's last caption — with the standard countdown; no bee,
       no odometer. */
    const STAGE_TRACKER_CLOSED_REASON_MAX = 72;
    // Pure: PR keys the tab saw open (prevState false, or carried open) that
    // d.recently_closed lists, not merged, not listed open now, not yet noted.
    function stageTrackerNewlyClosed(d, prevState, rawState, items, noted) {
      const list = d && Array.isArray(d.recently_closed) ? d.recently_closed : [];
      if (!list.length || !prevState) return [];
      const out = [];
      for (const c of list) {
        if (!c || !c.repo || !c.number) continue;
        const key = stageTrackerPRKey(c.repo, c.number);
        if (prevState[key] !== false || rawState[key] === true || (items && items[key]) || (noted && noted[key]) || out.indexOf(key) >= 0) continue;
        out.push(key);
      }
      return out.sort();
    }
    // Pure: why a closed PR left, from its last item — "superseded by
    // #15783" when the row said so, else its caption's first clause.
    function stageTrackerClosedReason(it) {
      if (!it) return 'closed without merging';
      const sup = Number(it.superseded_by) || Number(it.superseded && it.superseded.by) || 0;
      const cap = String(it.caption || '');
      const m = cap.match(/superseded by #(\d+)/i) || cap.match(/duplicate of #(\d+)/i);
      if (sup > 0) return 'superseded by #' + sup;
      if (m) return (m[0].toLowerCase().startsWith('dup') ? 'duplicate of #' : 'superseded by #') + m[1];
      let clause = cap.split(/[;—]|\. /)[0].trim();
      if (!clause) return 'closed without merging';
      if (clause.length > STAGE_TRACKER_CLOSED_REASON_MAX) clause = clause.slice(0, STAGE_TRACKER_CLOSED_REASON_MAX - 1).trimEnd() + '…';
      return clause;
    }
    // Pure: the toast's words.
    function stageTrackerClosedToastText(key, it) {
      const n = Number(String(key || '').slice(String(key || '').indexOf('/pr#') + 4)) || 0;
      return (n ? '#' + n + ' ' : '') + 'closed · ' + stageTrackerClosedReason(it);
    }
    // Stateful: one neutral toast for a PR that left the board closed.
    function stageTrackerClosedToast(key, it) {
      if (typeof showToast !== 'function') return null;
      return showToast(stageTrackerClosedToastText(key, it), 'info');
    }

    /* ---- tracker-cues: merged — pinned row, glyph flight, "Merged" chip ---
       Owner: "subtle but noticeable … a merge count that rises, and the
       celebration is something that rises out of the column and into the
       merge count"; then (hivecommons/hive#15096): "an animation that
       originates from the item's row where the check mark is and flies up
       to the top of the browser border. If the Merged pill is visible, the
       animation stops there. If not, we just see it go off the screen. It
       can be a bee or a +1." A merged PR's row does not vanish on the next
       refresh: it is pinned for STAGE_TRACKER_CELEBRATE_PIN_MS, its ✓ cell
       glows, a glyph (🐝 by default, "+1" via hive.tracker.celebrate_glyph)
       rises out of that cell for STAGE_TRACKER_CELEBRATE_FLY_MS — to the
       sticky "Merged" chip when its box is inside the viewport, otherwise
       out through the top edge — the count bumps with a soft pop (the zap
       plays on arrival when sound is on), a banner at the bottom right
       says what merged, then the row leaves by the usual exit. Several
       merges in one refresh stagger 200 ms apart and at most
       STAGE_TRACKER_CELEBRATE_MAX_FLIGHTS glyphs fly at once; the rest
       just bump the count. Reduced motion (or the preview toggle): the
       glyph fades in place, the count pops and the row glows.
       The number on the chip is the server's: /api/stage-tracker carries
       `merged` from the durable ledger (all_time, today, total_7d, recent),
       so a reload, a new tab or a roll shows the same count. A merge this
       tab just watched is added on top until the server's recent list
       carries it; while its glyph is in flight the count holds back by one
       so the landing is the moment it bumps. The shown number never goes
       down within a tab.
       Owner (2026-10-28): the flight takes 2 s (was 0.9 s) on an ease-out
       — the pin grew to 3.5 s so the row outlasts the landing — and the
       chip's numbers roll like a mileage odometer when they rise
       (stageTrackerOdometerSet): per digit, a strip of the digits it passes
       slides up for STAGE_TRACKER_ODOMETER_MS. The first draw, a fall
       (today → 0 at midnight), reduced motion and text that does not line
       up just set the value.
       Operator (2026-10-29, hivecommons/hive#15398): "the bee … is so
       small i can't see what it is" and "i dont see the mileage counter
       animation" — the roll was there but a +1 moved one 12 px digit a
       single cell, mostly inside the chip's 320 ms pop, and a reload never
       rolled. Now the rightmost wheel, and every wheel right of the first
       changed one, spins a full turn (STAGE_TRACKER_ODOMETER_TURN) before
       settling, so even a +1 is a visible roll; the day/week line uses the
       same mechanism, shorter (STAGE_TRACKER_ODOMETER_SUB_MS). The glyph is
       drawn at --cue-flight-size (two type steps up) with a theme-aware
       halo; STAGE_TRACKER_CELEBRATE_GLYPH_HALF centres it.
       Owner (2026-10-29, again): "where is my odometer look and feel?" —
       that PR sized the flying bee, not the pill's, and the roll was an
       overlay that existed for 900 ms over plain text. The counter is
       now a drum at rest, always (stageTrackerOdometerRest /
       stageTrackerOdometerDraw): a wheel per digit, the day/week line the
       same columns drawn plain; the pill's bee is --ham-merged-bee.
       Owner (2026-10-29, hivecommons/hive issue 15568): "the odometer
       should roll only after the bee animation finishes so it looks
       correlated" — the day/week line rolled on arrival, a total the
       server had already raised rolled at once, and merges over the
       flight cap bumped under other bees. Now a glyph in the air holds
       the whole drum (stageTrackerMergedInFlight); the last landing draws
       once, to the final numbers, and only then the roll (and the zap).
       Operator (2026-12-19): "i see the odometer spinning but no merge
       toast/animation or increase in merge/hr. the mechanism that spins the
       odometer looks like it is not tied with the merge toast, bee
       animation, and merge/hr counter". The drum rolled on any rise of the
       server's number (stageTrackerMergedCountDraw drew all_time + local −
       holdback on every payload), while the toast, the bee and the zap
       needed a merge event. The two came apart whenever the number rose
       without one: a ledger seed or history backfill (old merges, so the
       trailing-window velocity never moved with them), a filtered repo, or
       a PR that entered the server's recent list without this tab ever
       listing it open. Now stageTrackerNoteMerges builds one merge-event
       set — false → true from the rows, plus a fresh undefined → true from
       the server's merged list (stageTrackerNewlyEnteredMerged) — and only
       that set, or a bee's landing, may roll; every other change is set at
       rest. A page load sets the drum and celebrates nothing. */
    const STAGE_TRACKER_CELEBRATE_KEY = 'hive.tracker.celebrate';
    const STAGE_TRACKER_CELEBRATE_GLYPH_KEY = 'hive.tracker.celebrate_glyph';
    const STAGE_TRACKER_CELEBRATE_GLYPHS = { bee: '🐝', plus1: '+1' };
    const STAGE_TRACKER_CELEBRATE_GLYPH_DEFAULT = 'bee';
    const STAGE_TRACKER_CELEBRATE_PIN_MS = 3500;
    const STAGE_TRACKER_CELEBRATE_STAGGER_MS = 200;
    const STAGE_TRACKER_CELEBRATE_FLY_MS = 2000;
    const STAGE_TRACKER_ODOMETER_MS = 900;
    const STAGE_TRACKER_ODOMETER_SUB_MS = 600;
    // Cells a spinning wheel passes before it may settle: one full turn.
    const STAGE_TRACKER_ODOMETER_TURN = 10;
    // Half the glyph's box (--cue-flight-size, 2rem) in px, to centre it on the ✓ cell.
    const STAGE_TRACKER_CELEBRATE_GLYPH_HALF = 16;
    const STAGE_TRACKER_CELEBRATE_MAX_FLIGHTS = 3;
    const STAGE_TRACKER_CELEBRATE_EXIT_PAD = 40;
    const STAGE_TRACKER_MERGED_TIP_MAX = 5;
    const STAGE_TRACKER_MERGED_LIST_MAX = 20;
    const STAGE_TRACKER_MERGE_BANNER_MS = 30000;
    const STAGE_TRACKER_MERGE_BANNER_MAX = 5;
    // On a phone (the .merge-banners ≤480px layout) only this many banners
    // are visible at once; the older ones wait behind a "+N more" pill.
    const STAGE_TRACKER_MERGE_BANNER_PHONE_MAX = 3;
    const STAGE_TRACKER_MERGE_BANNER_PHONE_QUERY = '(max-width: 480px)';
    // A landscape phone (responsive.css's landscape tier) has ~390px of
    // height; one banner at a time, the rest behind the pill (#17166).
    const STAGE_TRACKER_MERGE_BANNER_LANDSCAPE_MAX = 1;
    const STAGE_TRACKER_MERGE_BANNER_LANDSCAPE_QUERY = '(max-width: 1024px) and (max-height: 500px) and (orientation: landscape) and (pointer: coarse)';
    function stageTrackerCelebrateSetting() {
      try { return localStorage.getItem(STAGE_TRACKER_CELEBRATE_KEY) !== '0'; } catch { return true; }
    }
    function stageTrackerSetCelebrate(on) {
      try { localStorage.setItem(STAGE_TRACKER_CELEBRATE_KEY, on ? '1' : '0'); } catch {}
      return !!on;
    }
    // Pure: the stored glyph id, defaulting; unknown ids fall back to the bee.
    function stageTrackerCelebrateGlyphId(raw) {
      const v = String(raw == null ? '' : raw).trim().toLowerCase();
      if (v in STAGE_TRACKER_CELEBRATE_GLYPHS) return v;
      if (v === '+1') return 'plus1';
      return STAGE_TRACKER_CELEBRATE_GLYPH_DEFAULT;
    }
    function stageTrackerCelebrateGlyph() {
      let raw = null;
      try { raw = localStorage.getItem(STAGE_TRACKER_CELEBRATE_GLYPH_KEY); } catch {}
      return STAGE_TRACKER_CELEBRATE_GLYPHS[stageTrackerCelebrateGlyphId(raw)];
    }
    function stageTrackerSetCelebrateGlyph(id) {
      const v = stageTrackerCelebrateGlyphId(id);
      try { localStorage.setItem(STAGE_TRACKER_CELEBRATE_GLYPH_KEY, v); } catch {}
      return v;
    }
    // Pure: local midnight (ms) for the given instant.
    function stageTrackerLocalMidnight(nowMs) { const d = new Date(nowMs); d.setHours(0, 0, 0, 0); return d.getTime(); }
    // Pure: a merge's identity for matching the server's list against a key
    // this tab made — the repo's short name and the number, so
    // "hive#15067" and "hivecommons/hive#15067" are one PR.
    function stageTrackerMergedIdent(repo, number) { const r = String(repo || ''); const i = r.lastIndexOf('/'); return (i >= 0 ? r.slice(i + 1) : r).toLowerCase() + '#' + (Number(number) || 0); }
    // Pure: the chip's state after one payload — { server, local }. server
    // is the payload's `merged` block (kept from before when a payload has
    // none); local maps PR key → { repo, number, at, title } for the merges
    // this tab saw land that the server's recent list does not carry yet.
    // fresh keys are added (stamped now) unless excluded (a flight still in
    // the air adds its key when it lands).
    function stageTrackerMergedNext(prev, d, fresh, nowMs, exclude) {
      prev = prev || {};
      exclude = exclude || {};
      const m = d && typeof d === 'object' && d.merged && typeof d.merged === 'object' && Number.isFinite(Number(d.merged.all_time)) ? d.merged : null;
      const server = m ? {
        today: Number(m.today) || 0, total_7d: Number(m.total_7d) || 0, total_30d: Number(m.total_30d) || 0, all_time: Number(m.all_time) || 0,
        recent: (Array.isArray(m.recent) ? m.recent : []).filter(e => e && e.repo && Number(e.number) > 0).map(e => ({ repo: String(e.repo), number: Number(e.number), title: String(e.title || ''), url: String(e.url || ''), merged_by: String(e.merged_by || ''), lane: String(e.lane || ''), issue: Number(e.issue) || 0, at: Date.parse(e.merged_at || '') || 0 })),
        tz: String(m.tz || ''), day_start: Date.parse(m.day_start || '') || 0,
        // Merge velocity: the server's one helper answer (merges per hour
        // over the trailing velocity_window_minutes). null (not 0) when the
        // payload predates the field, so the chip hides it rather than
        // drawing a fake zero; a genuine 0 renders "0.0/hr".
        velocity_per_hour: m.velocity_per_hour == null || !Number.isFinite(Number(m.velocity_per_hour)) ? null : Number(m.velocity_per_hour),
        velocity_window_minutes: Number(m.velocity_window_minutes) || 0,
        // The average beside it, and the hours it covers: 24, or fewer while
        // the ledger is younger than that. null hides it.
        average_per_hour: m.average_per_hour == null || !Number.isFinite(Number(m.average_per_hour)) ? null : Number(m.average_per_hour),
        average_hours: Number(m.average_hours) || 0,
        // Sparkline series: the server's 24 hourly buckets. null (not [])
        // when the payload predates the field, so the chip hides the
        // sparkline rather than drawing a fake empty one; a live hive's
        // quiet day carries 24 real zeros.
        velocity_series: Array.isArray(m.velocity_series) ? m.velocity_series.map(Number) : null,
      } : (prev.server || null);
      const known = {};
      for (const e of (server ? server.recent : [])) known[stageTrackerMergedIdent(e.repo, e.number)] = true;
      const local = {};
      for (const k of Object.keys(prev.local || {})) { const e = prev.local[k]; if (e && !known[stageTrackerMergedIdent(e.repo, e.number)]) local[k] = e; }
      const titles = stageTrackerPRTitles(d);
      for (const key of (Array.isArray(fresh) ? fresh : [])) {
        if (local[key] || exclude[key]) continue;
        const i = key.indexOf('/pr#');
        if (i < 0) continue;
        const repo = key.slice(0, i), number = Number(key.slice(i + 4)) || 0;
        if (known[stageTrackerMergedIdent(repo, number)]) continue;
        local[key] = { repo, number, at: nowMs, title: titles[key] || _stageTrackerPRTitle[key] || '' };
      }
      return { server, local };
    }
    // Pure: PR key → title for every PR one payload draws (own rows and
    // the linked PRs on issue rows), for the banner and the recent list.
    function stageTrackerPRTitles(d) {
      const out = {};
      for (const it of (d && Array.isArray(d.items) ? d.items : [])) {
        if (!it) continue;
        if (it.kind === 'pr' && it.title) out[stageTrackerPRKey(it.repo, it.number)] = String(it.title);
        for (const lp of (Array.isArray(it.linked_prs) ? it.linked_prs : [])) if (lp && Number(lp.number) > 0 && lp.title) out[stageTrackerPRKey(lp.repo || it.repo, lp.number)] = String(lp.title);
      }
      return out;
    }
    var _stageTrackerPRTitle = {};
    // Pure: what the chip shows for a state — the all-time number (server
    // + this tab's unlisted merges − flights still holding back), the
    // "N today · N this week" sub-text, the tooltip, and the recent list
    // (this tab's first, then the server's, newest first).
    function stageTrackerMergedText(state, nowMs, holdback) {
      state = state || {};
      const server = state.server || { today: 0, total_7d: 0, total_30d: 0, all_time: 0, recent: [], tz: '', day_start: 0 };
      const local = Object.keys(state.local || {}).map(k => state.local[k]).filter(Boolean).sort((a, b) => b.at - a.at);
      const dayStart = server.day_start || stageTrackerLocalMidnight(nowMs);
      const localToday = local.filter(e => e.at >= dayStart).length;
      const count = Math.max(0, server.all_time + local.length - (Number(holdback) || 0));
      const today = server.today + localToday;
      const week = server.total_7d + local.length;
      const sub = `${today} today · ${week} this week`;
      const recent = local.map(e => ({ repo: e.repo, number: e.number, title: e.title || '', url: '', merged_by: '', lane: '', at: e.at, live: true }))
        .concat(server.recent.map(e => Object.assign({}, e, { live: false }))).slice(0, STAGE_TRACKER_MERGED_LIST_MAX);
      const fmt = at => { const d = new Date(at); return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`; };
      const lines = recent.slice(0, STAGE_TRACKER_MERGED_TIP_MAX).map(e => `${e.repo}#${e.number}${e.title ? ' ' + e.title : ''} · ${e.at ? fmt(e.at) : ''}`.trim());
      // Velocity is the server's, never this tab's guesses: the ledger's
      // trailing-window rate, from the same `merged` block, the same poll
      // and the same ledger clock as all_time — not a second poll. It only
      // counts merges inside the trailing window, so a seed/backfill of old
      // merges never moves it; because the odometer now rolls on merge
      // events only, the two can no longer disagree about a merge. null
      // hides it (an older hive's payload); a genuine 0 shows "0.0/hr". One
      // decimal keeps a quiet hive honest without implying more precision
      // than a 60-minute window has.
      const velocity = server.velocity_per_hour == null || !Number.isFinite(Number(server.velocity_per_hour)) ? null : Math.max(0, Number(server.velocity_per_hour));
      const velocityWindow = Math.max(1, Math.floor(Number(server.velocity_window_minutes) || 60));
      const velocityText = velocity == null ? '' : velocity.toFixed(1) + '/hr';
      const velocityTip = 'Merges per hour · trailing ' + velocityWindow + ' min';
      const fullDayHours = 24;
      const averageHours = Math.floor(Number(server.average_hours) || 0);
      const average = server.average_per_hour == null || averageHours < 1 ? null : Math.max(0, server.average_per_hour);
      const averageText = average == null ? '' : average.toFixed(1) + '/hr ' + averageHours + 'h avg';
      const averageTip = average == null ? '' : 'Average merges per hour · past ' + averageHours + (averageHours === 1 ? ' hour' : ' hours')
        + (averageHours < fullDayHours ? ', all this hive has recorded so far; it becomes a ' + fullDayHours + ' hour average' : '');
      // Projections: week = velocity * 168, year = velocity * 8760.
      // Format: a measured zero is the integer "0" (0/wk, 0/yr) the way the
      // velocity keeps its "0.0/hr"; one decimal under 10, rounded integers
      // to 999, and formatNumber's thousands separators from 1000 up.
      const fmtProj = v => {
        if (v === 0) return '0';
        if (v < 10) return v.toFixed(1);
        if (v < 1000) return Math.round(v).toString();
        return formatNumber(Math.round(v));
      };
      const projectionWeekText = velocity == null ? '' : fmtProj(velocity * 168) + '/wk';
      const projectionYearText = velocity == null ? '' : fmtProj(velocity * 8760) + '/yr';
      const projectionTip = 'Projected from the trailing ' + velocityWindow + ' min merge rate';
      const projectionWeekTip = projectionWeekText ? projectionWeekText + ' · ' + projectionTip : '';
      const projectionYearTip = projectionYearText ? projectionYearText + ' · ' + projectionTip : '';
      const velocityHead = (velocity == null ? '' : `\n${velocityText} · ${velocityTip}`) + (average == null ? '' : `\n${average.toFixed(1)}/hr · ${averageTip}`);
      const head = `Merged: ${count} all time\n${sub}${server.tz ? ' (' + server.tz + ')' : ''}${velocityHead}`;
      const title = (lines.length ? head + '\n' + lines.join('\n') : head) + '\nClick for the recent list';
      return { count, today, week, sub, title, recent, allTime: server.all_time, total30d: server.total_30d + local.length, tz: server.tz, velocity, velocityText, velocityTip, velocityWindow, average, averageText, averageTip, projectionWeekText, projectionYearText, projectionWeekTip, projectionYearTip, velocitySeries: server.velocity_series || null };
    }
    // Pure: who merged, for a list line — the hive, a login, or nothing known.
    function stageTrackerMergedByText(by) {
      by = String(by || '').trim();
      if (!by) return '';
      return by === 'hive' ? 'by hive' : 'by @' + by;
    }
    // Pure: the merger as the merge toast's head names them — "🐝 hive"
    // for the hive's own merge, "@login" for anyone else, '' unknown.
    function stageTrackerMergerText(by) {
      by = String(by || '').trim();
      if (!by) return '';
      return by === 'hive' ? '🐝 hive' : '@' + by;
    }
    // Pure: who merged the PR at key, from the payload's terminal facts —
    // recently_merged (audit + ledger, any merger) and the ledger's recent
    // list — then the terminal fact this tab already holds. '' unknown.
    function stageTrackerMergedByOf(key, d) {
      const n = Number(String(key || '').slice(String(key || '').lastIndexOf('/pr#') + 4)) || 0;
      const repo = String(key || '').slice(0, String(key || '').lastIndexOf('/pr#')).toLowerCase();
      if (!n || !repo) return '';
      const short = repo.slice(repo.lastIndexOf('/') + 1);
      const ledger = d && d.merged && Array.isArray(d.merged.recent) ? d.merged.recent : [];
      for (const m of (d && Array.isArray(d.recently_merged) ? d.recently_merged : []).concat(ledger)) {
        if (!m || Number(m.number) !== n || !m.merged_by) continue;
        const r = String(m.repo || '').toLowerCase();
        if (r === repo || (r.indexOf('/') < 0 && r === short)) return String(m.merged_by).trim();
      }
      const fact = typeof _stageTrackerTerminalFacts !== 'undefined' && _stageTrackerTerminalFacts ? _stageTrackerTerminalFacts[key] : null;
      return fact && fact.merged_by ? String(fact.merged_by).trim() : '';
    }
    // Pure: the repo label on a Recent-merges row. It is the board's
    // .ham-repo-chip — same palette slot from the repo's string hash — but a
    // non-interactive label, not a filter button, so the row's only tab stop
    // stays the PR number link. The short name is the text; owner/repo rides
    // the tooltip and the accessible name.
    function stageTrackerMergedRepoPillHtml(repo) {
      const full = String(repo || '');
      if (!full) return '';
      return `<span class="ham-merged-repo ham-repo-chip ham-repo-chip-label ham-repo-tint-${stageTrackerRepoTint(full)}" title="${esc(full)}" aria-label="${esc(full)}">${esc(stageTrackerRepoShort(full))}</span>`;
    }
    // Pure: the popover's inner HTML. filter (default: the tab's
    // _stageTrackerMergedFilter, when the page has one) narrows the list to
    // GET /api/merged-prs's answer for its since / merged-by / repo.
    function stageTrackerMergedPopHtml(txt, nowMs, filter) {
      const fmtAt = at => { if (!at) return ''; const d = new Date(at); const sameDay = stageTrackerLocalMidnight(at) === stageTrackerLocalMidnight(nowMs); const hm = `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`; return sameDay ? hm : `${typeof formatDashboardDate === 'function' ? formatDashboardDate(d, { month: 'short', day: 'numeric' }) : d.toISOString().slice(5, 10)} ${hm}`; };
      const f = filter || (typeof _stageTrackerMergedFilter !== 'undefined' ? _stageTrackerMergedFilter : null);
      const active = !!(f && typeof stageTrackerMergedFilterQuery === 'function' && stageTrackerMergedFilterQuery(f));
      const list = active
        ? ((f.result && Array.isArray(f.result.entries)) ? f.result.entries : []).map(e => ({ repo: String(e.repo || ''), number: Number(e.number) || 0, title: String(e.title || ''), url: String(e.url || ''), merged_by: String(e.merged_by || ''), lane: String(e.lane || ''), author: String(e.author || ''), at: Date.parse(e.merged_at || '') || 0 }))
        : (txt.recent || []);
      const rows = list.map(e => {
        const meta = [esc(stageTrackerMergedByText(e.merged_by)), e.lane ? esc(e.lane) : '', active && e.author ? esc('PR by @' + e.author) : '', e.at ? fmtAt(e.at) : ''].filter(Boolean).join(' · ');
        // Numbers and counts go through String(): esc() drops non-strings.
        const n = esc(String(e.number || ''));
        const num = e.url ? `<a href="${esc(e.url)}" target="_blank" rel="noopener">#${n}</a>` : `#${n}`;
        // History opens the item's audit trail, ledger entry and row
        // (GET /api/audit/item, the admin MCP's item_history_read).
        const hist = e.repo && Number(e.number) > 0 ? `<button type="button" class="ham-merged-hist" data-action="openAuditItemHistory" data-arg0="${esc(String(e.repo))}" data-arg1="${n}" data-arg-types="s,j" data-stop="1" title="Everything the hive recorded about this PR">history</button>` : '';
        return `<li>${stageTrackerMergedRepoPillHtml(e.repo)}<span class="ham-merged-num" title="${esc(String(e.repo || ''))}#${n}">${num}</span><span class="ham-merged-title" title="${esc(e.title || '')}">${esc(e.title || e.repo)}</span><span class="ham-merged-meta">${meta}${hist}</span></li>`;
      }).join('');
      let head = `<div class="ham-merged-pop-head"><span>Recent merges</span><span class="ham-merged-pop-sum">${esc(String(txt.today))} today · ${esc(String(txt.week))} this week · ${esc(String(txt.total30d))} in 30 days</span></div>`;
      let body = rows ? `<ol class="ham-merged-list">${rows}</ol>` : `<div class="ham-empty">No merges recorded yet.</div>`;
      if (active) {
        const c = (f.result && f.result.counts) || {};
        const sum = f.result ? `${esc(String(f.result.matched || 0))} shown · ${esc(String(c.by_hive || 0))} by the hive · ${esc(String(c.by_human || 0))} by people in the window` : '';
        head = `<div class="ham-merged-pop-head"><span>Merges</span><span class="ham-merged-pop-sum">${sum}</span></div>`;
        if (f.loading) body = `<div class="ham-empty">Loading…</div>`;
        else if (f.error) body = `<div class="ham-empty">Could not load the merges: ${esc(String(f.error))}</div>`;
        else if (!rows) body = `<div class="ham-empty">No merges match these filters.</div>`;
      }
      if (f && typeof stageTrackerMergedFilterHtml === 'function') {
        const repos = {};
        for (const e of (txt.recent || []).concat(list)) if (e && e.repo) repos[String(e.repo)] = true;
        if (typeof _stageTrackerPRTitle !== 'undefined' && _stageTrackerPRTitle) for (const k of Object.keys(_stageTrackerPRTitle)) { const i = k.lastIndexOf('/pr#'); if (i > 0) repos[k.slice(0, i)] = true; }
        if (f.repo) repos[f.repo] = true;
        head += stageTrackerMergedFilterHtml(f, Object.keys(repos).sort());
      }
      const foot = `<div class="ham-merged-pop-foot">${esc(String(txt.count))} all time${txt.tz ? ' · days roll at midnight ' + esc(txt.tz) : ''}. Every pull request the hive tracked that reached merged — by the hive, a person or another bot.</div>`;
      return head + body + foot;
    }
    // The Merged list's filters (since / merged by / repo) and the last
    // GET /api/merged-prs answer for them. All defaults: the recent list.
    var _stageTrackerMergedFilter = { since: '', merged_by: '', repo: '', result: null, loading: false, error: '', seq: 0 };
    // Pure: the /api/merged-prs query for a filter, '' when it is the
    // default view. A merged-by or repo filter on "Recent" reads 7 days.
    function stageTrackerMergedFilterQuery(f) {
      if (!f || (!f.since && !f.merged_by && !f.repo)) return '';
      const p = new URLSearchParams();
      p.set('since', f.since || '7d');
      if (f.merged_by) p.set('merged_by', f.merged_by);
      if (f.repo) p.set('repo', f.repo);
      p.set('limit', '200');
      return p.toString();
    }
    // Pure: the filter bar under the popover's head.
    function stageTrackerMergedFilterHtml(f, repos) {
      const opts = (pairs, cur) => pairs.map(p => `<option value="${esc(p[0])}"${p[0] === cur ? ' selected' : ''}>${esc(p[1])}</option>`).join('');
      const since = [['', 'Recent'], ['24h', 'Last 24 hours'], ['7d', 'Last 7 days'], ['30d', 'Last 30 days'], ['90d', 'Last 90 days']];
      const by = [['', 'Merged by anyone'], ['hive', 'Merged by the hive'], ['human', 'Merged by people']];
      const repo = [['', 'All repos']].concat((repos || []).map(r => [String(r), String(r)]));
      return `<div class="ham-merged-filter" role="group" aria-label="Filter the merges">` +
        `<select data-ham-merged-filter="since" aria-label="Merged since" title="How far back to list merges. Recent is the newest 20; the ledger keeps 90 days.">${opts(since, f.since || '')}</select>` +
        `<select data-ham-merged-filter="merged_by" aria-label="Merged by" title="Who pressed merge: the hive itself, or any person or other bot.">${opts(by, f.merged_by || '')}</select>` +
        `<select data-ham-merged-filter="repo" aria-label="Repository" title="Only merges in this repository.">${opts(repo, f.repo || '')}</select>` +
        `</div>`;
    }
    // Stateful: read GET /api/merged-prs for the current filter and redraw.
    // A newer change wins over an answer still in flight.
    async function stageTrackerMergedFilterFetch() {
      const f = _stageTrackerMergedFilter;
      const q = stageTrackerMergedFilterQuery(f);
      const seq = ++f.seq;
      if (!q) { f.result = null; f.loading = false; f.error = ''; stageTrackerMergedPopDraw(null, Date.now()); return; }
      f.loading = true; f.error = '';
      stageTrackerMergedPopDraw(null, Date.now());
      try {
        const r = await fetch('/api/merged-prs?' + q);
        const body = await r.json().catch(() => ({}));
        if (seq !== f.seq) return;
        if (!r.ok) throw new Error(body && body.error ? body.error : 'HTTP ' + r.status);
        f.result = body;
      } catch (e) {
        if (seq !== f.seq) return;
        f.result = null;
        f.error = String((e && e.message) || e);
      }
      f.loading = false;
      stageTrackerMergedPopDraw(null, Date.now());
    }
    document.addEventListener('change', function(e) {
      const sel = e.target && typeof e.target.closest === 'function' ? e.target.closest('[data-ham-merged-filter]') : null;
      if (!sel) return;
      _stageTrackerMergedFilter[sel.getAttribute('data-ham-merged-filter')] = String(sel.value || '');
      stageTrackerMergedFilterFetch();
    });
    var _stageTrackerMerged = { server: null, local: {} };
    var _stageTrackerMergedShown = 0;
    // Merges whose glyph is still on its way: the count holds them back
    // until stageTrackerCelebrateTick lands them.
    var _stageTrackerCelebratePending = {};
    // Stateful: fold one payload into the state and redraw the chip. The
    // count only bumps (pop + zap) through stageTrackerCelebrateTick; a
    // plain reload draws the server's number without a flourish. fresh is
    // the payload's merge-event set: when it is non-empty (and the
    // celebration is off, so nothing is pending) this draw is the one that
    // may roll the drum.
    function stageTrackerMergedSync(d, fresh, nowMs) {
      Object.assign(_stageTrackerPRTitle, stageTrackerPRTitles(d));
      _stageTrackerMerged = stageTrackerMergedNext(_stageTrackerMerged, d, fresh, nowMs, _stageTrackerCelebratePending);
      stageTrackerMergedCountDraw(false, Array.isArray(fresh) && fresh.length > 0);
      // A banner that fired before the ledger's recent list landed its merge
      // heals its title line here: the toast is built once, at discovery,
      // but the title can arrive a payload later.
      if (typeof stageTrackerMergeBannerFillTitles === 'function') stageTrackerMergeBannerFillTitles();
    }
    // The node is cached on the function itself (not a module var) so a
    // lifted copy of it (tests) is self-contained; a detached chip stays
    // cached until a re-mount reattaches it.
    function stageTrackerMergedChip() {
      const have = stageTrackerMergedChip.node;
      if (have && have.isConnected !== false) return have;
      stageTrackerMergedChip.node = document.getElementById('activity-monitor-merged') || have || null;
      return stageTrackerMergedChip.node;
    }
    // Pure: how many merges the server already counts whose bump the chip
    // still owes the bee — a glyph pending or in the air — so the landing
    // is when it bumps.
    function stageTrackerMergedHoldback(state, pending) {
      const known = {};
      for (const e of ((state && state.server && state.server.recent) || [])) known[stageTrackerMergedIdent(e.repo, e.number)] = true;
      const keys = Object.assign({}, pending || {});
      let n = 0;
      for (const key of Object.keys(keys)) { const i = key.indexOf('/pr#'); if (i > 0 && known[stageTrackerMergedIdent(key.slice(0, i), key.slice(i + 4))]) n++; }
      return n;
    }
    // Pure: the odometer columns for a change of text from `from` to `to`,
    // or null when nothing should roll — the texts split into different
    // static runs ("201 today · 730 this week" keeps its words), no number
    // rose, or every rise is a fall elsewhere. A column is { text } (a
    // static run of non-digits), a wheel that sits still — { steps: ['4'] },
    // an unchanged digit or one of a number that fell or held, drawn as a
    // drum cell like the rest — or a wheel that rolls, { steps: ['9', '0']
    // } — the digits the column passes, old to new. In
    // a number that rose, the first changed wheel rolls just the digits
    // between old and new (wrapping past 9 the way a carry does); every
    // wheel to its right — and the rightmost wheel always — spins through
    // at least one full turn (STAGE_TRACKER_ODOMETER_TURN cells) before it
    // settles, so a +1 is a visible roll and a carry's zeros whirr past.
    // A number that grew a digit rolls its new leading column in from a
    // blank.
    function stageTrackerOdometerPlan(from, to) {
      const a = String(from == null ? '' : from).match(/\d+|\D+/g) || [];
      const b = String(to == null ? '' : to).match(/\d+|\D+/g) || [];
      if (!b.length || a.length !== b.length) return null;
      const cols = [];
      let rose = false;
      for (let i = 0; i < b.length; i++) {
        const num = /^\d+$/.test(b[i]);
        if (num !== /^\d+$/.test(a[i])) return null;
        if (!num) { if (a[i] !== b[i]) return null; cols.push({ text: b[i] }); continue; }
        if (Number(b[i]) <= Number(a[i]) || a[i].length > b[i].length) { for (const d of b[i]) cols.push({ steps: [d] }); continue; }
        rose = true;
        const old = a[i].padStart(b[i].length, ' ');
        const last = b[i].length - 1;
        let first = -1;
        for (let j = 0; j <= last; j++) if (old[j] !== b[i][j] && first < 0) first = j;
        for (let j = 0; j <= last; j++) {
          const o = old[j], nw = b[i][j];
          const spin = j > first || j === last;
          if (o === nw && !spin) { cols.push({ steps: [nw] }); continue; }
          const steps = [o];
          if (o === ' ') steps.push(nw);
          else { let d = Number(o); do { d = (d + 1) % 10; steps.push(String(d)); } while (d !== Number(nw) || (spin && steps.length <= STAGE_TRACKER_ODOMETER_TURN)); }
          cols.push({ steps });
        }
      }
      return rose ? cols : null;
    }
    // Pure: the columns that draw `text` at rest — every digit its own
    // { steps: [d] } wheel, every non-digit run a { text } plate — the
    // shape stageTrackerOdometerPlan returns when something rolls, so one
    // renderer draws both states.
    function stageTrackerOdometerRest(text) {
      const cols = [];
      for (const run of (String(text == null ? '' : text).match(/\d+|\D+/g) || [])) {
        if (/^\d+$/.test(run)) for (const d of run) cols.push({ steps: [d] });
        else cols.push({ text: run });
      }
      return cols;
    }
    // Stateful: write `text` into el as an odometer. The element always
    // holds one aria-hidden .ham-odo drum of columns: a .ham-odo-col wheel
    // per digit (a .ham-odo-strip of .ham-odo-d cells; one cell at rest)
    // and a .ham-odo-static plate per run of other characters, so the
    // Merged counter looks like a mileage counter at rest, not only
    // mid-roll (hivecommons/hive#15398 follow-up: the previous overlay
    // existed for 900 ms and the resting value was plain text). The value
    // is on data-odo-value (what a redraw mid-roll compares against, and
    // what the node tests read) and aria-label (what a screen reader
    // reads; the drum's cells are hidden from it). A rise (per
    // stageTrackerOdometerPlan) gives each wheel that changes the digits it
    // passes and the class ham-odo-roll; the strip slides for `ms`
    // (STAGE_TRACKER_ODOMETER_MS unless given), then settles to its final
    // cell. Instant (drawn at rest) on the first write, under reduced
    // motion, when the plan says nothing rolls, and when the caller says
    // this change is not a merge (allowRoll === false: the number is still
    // the server's, so it is set at rest rather than spun). Returns whether
    // a roll started.
    function stageTrackerOdometerSet(el, text, ms, allowRoll) {
      if (!el) return false;
      text = String(text);
      ms = Number(ms) > 0 ? Number(ms) : STAGE_TRACKER_ODOMETER_MS;
      const prev = el.getAttribute('data-odo-value');
      if (prev === text) return false;
      el.setAttribute('data-odo-value', text);
      el.setAttribute('role', 'img');
      el.setAttribute('aria-label', text);
      if (el._odoTimer) { clearTimeout(el._odoTimer); el._odoTimer = 0; }
      const plan = prev == null || allowRoll === false || stageTrackerReducedMotion() ? null : stageTrackerOdometerPlan(prev, text);
      const wrap = stageTrackerOdometerDraw(el, plan || stageTrackerOdometerRest(text));
      wrap.style.setProperty('--odo-ms', ms + 'ms');
      el.classList.remove('ham-odo-rolling');
      if (!plan) return false;
      el.classList.add('ham-odo-rolling');
      void el.offsetWidth;
      wrap.classList.add('ham-odo-run');
      el._odoTimer = setTimeout(() => {
        el._odoTimer = 0;
        el.classList.remove('ham-odo-rolling');
        stageTrackerOdometerDraw(el, stageTrackerOdometerRest(el.getAttribute('data-odo-value')));
      }, ms + 80);
      return true;
    }
    // Stateful: (re)draw el's drum from columns; returns the .ham-odo wrap.
    function stageTrackerOdometerDraw(el, cols) {
      let wrap = el._odoWrap;
      if (!wrap || wrap.parentNode !== el) {
        // The markup's placeholder text ("0") goes; the drum is the content.
        el.textContent = '';
        wrap = document.createElement('span');
        wrap.className = 'ham-odo';
        wrap.setAttribute('aria-hidden', 'true');
        el.appendChild(wrap);
        el._odoWrap = wrap;
      }
      wrap.classList.remove('ham-odo-run');
      while (wrap.children.length) wrap.children[0].remove();
      for (const c of cols) {
        const col = document.createElement('span');
        if (!c.steps) { col.className = 'ham-odo-static'; col.textContent = c.text; wrap.appendChild(col); continue; }
        col.className = c.steps.length > 1 ? 'ham-odo-col ham-odo-roll' : 'ham-odo-col';
        const strip = document.createElement('span');
        strip.className = 'ham-odo-strip';
        for (const d of c.steps) { const cell = document.createElement('span'); cell.className = 'ham-odo-d'; cell.textContent = d; strip.appendChild(cell); }
        strip.style.setProperty('--odo-shift', (-(c.steps.length - 1) * 100 / c.steps.length).toFixed(3) + '%');
        col.appendChild(strip);
        wrap.appendChild(col);
      }
      return wrap;
    }
    // Stateful: whether a celebration glyph is in the air or about to be
    // (stageTrackerCelebrateMerges staggers the launches; a merge is
    // pending from the payload that brought it). The drum and the zap
    // wait on this; the flight's own end — its animationend, or
    // stageTrackerAfter's timer at STAGE_TRACKER_CELEBRATE_FLY_MS when the
    // event never fires — is what clears it. (The merge-gate hold no
    // longer masks a known merge, #15808: the glyph is pending from the
    // payload that brings the merged fact.)
    function stageTrackerMergedInFlight() { return _stageTrackerFlights > 0 || Object.keys(_stageTrackerCelebratePending).length > 0; }
    function stageTrackerMergedCountDraw(tick, mergeEvent) {
      const chip = stageTrackerMergedChip();
      const now = Date.now();
      const txt = stageTrackerMergedText(_stageTrackerMerged, now, stageTrackerMergedHoldback(_stageTrackerMerged, _stageTrackerCelebratePending));
      // Never backwards within a tab: a server that has not caught up yet
      // (or lost a merge) does not make the number drop.
      if (txt.count > _stageTrackerMergedShown || tick) _stageTrackerMergedShown = Math.max(_stageTrackerMergedShown, txt.count);
      const shown = _stageTrackerMergedShown;
      if (!chip) return;
      const n = chip.querySelector('.ham-merged-n'), sub = chip.querySelector('.ham-merged-sub');
      // First draw of this page: set at rest, never rolled — a page load
      // discovers the whole merged history at once, and a spin there said
      // "a merge just happened" when nothing had.
      const first = !n || n.getAttribute('data-odo-value') == null;
      // A glyph in the air owns the drum (issue 15568): neither number
      // moves under a flight — not the day/week line, not a total the
      // server already raised, not a merge over the flight cap. The last
      // landing (stageTrackerCelebrateTick) draws once, to the final
      // values, so the bee lands and then the drum rolls.
      const hold = !first && stageTrackerMergedInFlight();
      // A spin means a merge: only a landing (the bee's tick) or a payload
      // that delivered a merge event may roll the drum. Any other change of
      // the displayed number — a ledger seed or history backfill (old
      // merges whose total jumps on a boot), a repo whose rows are filtered
      // out, a re-sort, pagination, or a poll that re-reads the same list —
      // is set at rest. That keeps the odometer on the toast, the bee and
      // the merges-per-hour figure, which all ride the same payload and
      // the same clock: the velocity only counts merges inside the trailing
      // window, so a backfill moves the total and never the rate, which is
      // how the two came apart.
      const roll = !!tick || mergeEvent === true;
      if (!hold) {
        stageTrackerOdometerSet(n, shown, undefined, roll && !first);
        stageTrackerOdometerSet(sub, txt.sub, STAGE_TRACKER_ODOMETER_SUB_MS, roll && !first);
      }
      const title = txt.title.replace(/^Merged: \d+ all time/, `Merged: ${shown} all time`);
      if (chip.title !== title) chip.title = title;
      // Velocity rides beside the odometers, not in them: it is a rate, not
      // a count, so it never rolls and never blocks on a flight. An older
      // hive's payload leaves velocity null and the span stays hidden; a
      // genuine zero still draws "0.0/hr" rather than blank.
      const vel = chip.querySelector('.ham-merged-vel');
      if (vel) {
        const velText = txt.velocityText ? txt.velocityText + ' now' : '';
        if (vel.textContent !== velText) vel.textContent = velText;
        if (vel.hidden !== !velText) vel.hidden = !velText;
        if (vel.title !== txt.velocityTip) vel.title = txt.velocityTip;
        const velLabel = txt.velocity == null ? '' : txt.velocityText + ' · ' + txt.velocityTip;
        if (vel.getAttribute('aria-label') !== velLabel) vel.setAttribute('aria-label', velLabel);
      }
      // The average over the past day, beside the last hour's rate.
      const avg = chip.querySelector('.ham-merged-avg');
      if (avg) {
        const avgText = txt.averageText || '';
        if (avg.textContent !== avgText) avg.textContent = avgText;
        if (avg.hidden !== !avgText) avg.hidden = !avgText;
        if (avg.title !== txt.averageTip) avg.title = txt.averageTip;
        const avgLabel = avgText ? txt.average.toFixed(1) + '/hr · ' + txt.averageTip : '';
        if (avg.getAttribute('aria-label') !== avgLabel) avg.setAttribute('aria-label', avgLabel);
      }
      // Projections: week/year extrapolations from the hourly velocity.
      // Hidden when velocity is null (older hive), shown (including 0) when velocity is present.
      const proj = chip.querySelector('.ham-merged-proj');
      if (proj) {
        const pw = txt.projectionWeekText || '';
        const py = txt.projectionYearText || '';
        const combined = pw && py ? pw + ' · ' + py : (pw || py);
        if (proj.textContent !== combined) proj.textContent = combined;
        const hasProj = !!combined;
        if (proj.hidden !== !hasProj) proj.hidden = !hasProj;
        // Tooltip and aria-label name the projection basis: the trailing
        // window the rate was measured over (velocityWindowMinutes, never
        // a hardcoded 60). The aria-label also says the word "projected"
        // up front, so a screen reader hears what the numbers are before
        // the basis that produced them.
        const projBasis = 'Projected from the trailing ' + (txt.velocityWindow || 60) + ' min merge rate';
        const projTip = hasProj ? combined + ' · ' + projBasis : '';
        if (proj.title !== projTip) proj.title = projTip;
        const projLabel = hasProj ? 'Projected merges ' + combined.replace(' · ', ' and ') + ', ' + projBasis : '';
        if (proj.getAttribute('aria-label') !== projLabel) proj.setAttribute('aria-label', projLabel);
      }
      // Sparkline: hourly merges-per-hour series over trailing 24h.
      // Only rendered when a series exists (non-null). A genuine zero velocity with
      // a series shows an empty-but-present sparkline; null velocity hides it.
      const spark = chip.querySelector('.ham-merged-spark');
      if (spark && typeof renderSparkline === 'function' && Array.isArray(txt.velocitySeries) && txt.velocitySeries.length) {
        // Use the existing sparkline vocabulary: .spark inline span, currentColor stroke.
        // The series is merges-per-hour per bucket; we render it as-is.
        // We use a minimal inline sparkline (no wrapper) to fit in the chip.
        const series = txt.velocitySeries;
        const hasData = series.some(v => v > 0);
        const color = hasData ? 'var(--accent)' : 'var(--muted)';
        const ariaDetail = hasData ? 'latest ' + (series[series.length - 1] || 0).toFixed(1) + '/hr, 24-hour trend' : 'no merges in trailing 24 hours';
        const aria = 'Merge velocity sparkline: ' + ariaDetail + ' · projected from trailing ' + (txt.velocityWindow || 60) + ' min rate';
        renderSparkline(spark, series, {
          width: 60, height: 14,
          color: color,
          wrapper: false,
          ariaLabel: aria,
          svgTitle: '24-hour merge velocity trend · ' + ariaDetail,
          strokeWidth: 1.2,
          dot: false,
        });
        if (spark.hidden !== !hasData) spark.hidden = !hasData;
      } else if (spark) {
        // No series available (older hive or no data in window): hide the sparkline.
        if (!spark.hidden) spark.hidden = true;
      }
      if (tick && !hold) {
        chip.classList.remove('cue-tick'); void chip.offsetWidth; stageTrackerTransient(chip, 'cue-tick', 320);
        const live = document.getElementById('activity-monitor-merged-live');
        if (live) live.textContent = `Merged: ${shown} all time, ${txt.sub}`;
      }
      stageTrackerMergedPopDraw(txt, now);
    }
    // Stateful: redraw the popover when it is open.
    function stageTrackerMergedPopDraw(txt, nowMs) {
      const pop = document.getElementById('activity-monitor-merged-pop');
      if (!pop) return;
      const sheet = stageTrackerPopSheet('merged');
      if (pop.hidden && !sheet) return;
      const html = stageTrackerMergedPopHtml(txt || stageTrackerMergedText(_stageTrackerMerged, nowMs || Date.now(), 0), nowMs || Date.now());
      if (sheet) { stageTrackerPopSheetDraw(sheet, html); return; }
      if (pop.innerHTML !== html) pop.innerHTML = html;
    }
    // Phones get the Merged and queue lists as a .hive-dialog.modal-sheet
    // (hiveWireDialog: Esc, ✕, backdrop) instead of the anchored popover;
    // the same tier as the CSS .modal-sheet rules.
    const STAGE_TRACKER_POP_SHEET_QUERY = '(max-width: 640px), ((pointer: coarse) and (max-width: 820px))';
    // Open sheets by kind. Draw ticks consult this map, not the DOM: no
    // document-wide query per tick, and Node harnesses whose document
    // stub lacks querySelector keep working.
    const _stageTrackerPopSheets = {};
    function stageTrackerPopSheetPhone() {
      return typeof window !== 'undefined' && typeof window.matchMedia === 'function' && !!window.matchMedia(STAGE_TRACKER_POP_SHEET_QUERY).matches;
    }
    function stageTrackerPopSheet(kind) {
      return _stageTrackerPopSheets[kind] || null;
    }
    function stageTrackerPopSheetDraw(overlay, html) {
      const body = overlay.querySelector('.ham-pop-sheet-body');
      if (body && body.innerHTML !== html) body.innerHTML = html;
    }
    function stageTrackerPopSheetOpen(kind, title, html, chip) {
      const overlay = document.createElement('div');
      overlay.className = 'hive-dialog-overlay';
      overlay.setAttribute('data-ham-pop-sheet', kind);
      hiveRememberModalOpen(overlay);
      const id = 'ham-pop-sheet-' + kind;
      overlay.innerHTML = '<div class="hive-dialog ham-pop-sheet" role="dialog" aria-modal="true" aria-labelledby="' + id + '-title">' +
        '<div id="' + id + '-title" class="hive-dialog-title">' + esc(title) + '</div>' +
        '<div class="modal-scroll ham-pop-sheet-body"></div></div>';
      document.body.appendChild(overlay);
      _stageTrackerPopSheets[kind] = overlay;
      stageTrackerPopSheetDraw(overlay, html);
      hiveWireDialog(overlay, () => {
        if (_stageTrackerPopSheets[kind] === overlay) delete _stageTrackerPopSheets[kind];
        if (!chip) return;
        chip.setAttribute('aria-expanded', 'false');
        if (chip.focus) chip.focus({ preventScroll: true });
      }, undefined, null, null, close => close());
      return overlay;
    }
    function hamMergedToggle(open) {
      const pop = document.getElementById('activity-monitor-merged-pop');
      const chip = stageTrackerMergedChip();
      if (!pop) return false;
      if (stageTrackerPopSheetPhone()) {
        const sheet = stageTrackerPopSheet('merged');
        const want = typeof open === 'boolean' ? open : !sheet;
        pop.hidden = true;
        if (want && !sheet) {
          if (chip) chip.setAttribute('aria-expanded', 'true');
          stageTrackerPopSheetOpen('merged', 'Recent merges', stageTrackerMergedPopHtml(stageTrackerMergedText(_stageTrackerMerged, Date.now(), 0), Date.now()), chip);
        } else if (!want && sheet && sheet.hiveDialogClose) sheet.hiveDialogClose();
        return want;
      }
      const want = typeof open === 'boolean' ? open : !!pop.hidden;
      pop.hidden = !want;
      if (chip) chip.setAttribute('aria-expanded', want ? 'true' : 'false');
      if (want) stageTrackerMergedPopDraw(null, Date.now());
      // A filtered list is re-read on open, so it shows merges since.
      if (want && typeof stageTrackerMergedFilterQuery === 'function' && stageTrackerMergedFilterQuery(_stageTrackerMergedFilter)) stageTrackerMergedFilterFetch();
      return want;
    }
    function hamMergedOpen() {
      hamMergedToggle(true);
      const bar = document.getElementById('activity-monitor-sticky');
      if (bar && typeof bar.scrollIntoView === 'function' && !stageTrackerRectInView(bar.getBoundingClientRect(), window.innerWidth || 0, window.innerHeight || 0)) bar.scrollIntoView({ block: 'start', behavior: stageTrackerReducedMotion() ? 'auto' : 'smooth' });
    }
    document.addEventListener('click', function(e) {
      const pop = document.getElementById('activity-monitor-merged-pop');
      if (!pop || pop.hidden) return;
      if (e.target && typeof e.target.closest === 'function' && (e.target.closest('.merge-banner') || e.target.closest('#activity-monitor-merged-pop'))) return;
      const bar = document.getElementById('activity-monitor-sticky');
      if (bar && e.target && typeof e.target.closest === 'function' && e.target.closest('#activity-monitor-sticky')) return;
      hamMergedToggle(false);
    });
    document.addEventListener('keydown', function(e) {
      if (e.key !== 'Escape') return;
      const pop = document.getElementById('activity-monitor-merged-pop');
      if (pop && !pop.hidden) { e.preventDefault(); hamMergedToggle(false); const chip = stageTrackerMergedChip(); if (chip && chip.focus) chip.focus({ preventScroll: true }); }
    });
    // The glyph has landed (or left the screen, or faded): count the PR,
    // pop the chip, zap — once the last glyph is down; a landing while
    // others still fly is folded into theirs (issue 15568).
    function stageTrackerCelebrateTick(key, preview) {
      delete _stageTrackerCelebratePending[key];
      const i = String(key).indexOf('/pr#');
      if (!preview && i > 0) {
        const repo = key.slice(0, i), number = Number(key.slice(i + 4)) || 0;
        const known = ((_stageTrackerMerged.server && _stageTrackerMerged.server.recent) || []).some(e => stageTrackerMergedIdent(e.repo, e.number) === stageTrackerMergedIdent(repo, number));
        if (!known && !_stageTrackerMerged.local[key]) _stageTrackerMerged.local[key] = { repo, number, at: Date.now(), title: _stageTrackerPRTitle[key] || '' };
      }
      stageTrackerMergedCountDraw(true);
      if (!stageTrackerMergedInFlight() && stageTrackerSoundGate()) stageTrackerPlayZap(1);
    }
    var _stageTrackerCelebrating = {};
    var _stageTrackerTerminalRows = {};
    var _stageTrackerTerminalFacts = {};
    // Keep models, not stale HTML, for the existing short terminal/pin window.
    // No queue/admission observation is required for a verified merged fact.
    function stageTrackerTerminalObserve(d, fresh, nowMs) {
      const previous = _stageTrackerTerminalRows, rows = Object.assign({}, previous);
      const current = new Set();
      for (const item of (d && Array.isArray(d.items) ? d.items : [])) if (item) {
        const key = stageTrackerItemKey(item);
        current.add(key);
        rows[key] = { item, at: nowMs, visible_prs: (item.linked_prs || []).map(lp => stageTrackerItemKey(stageTrackerLinkedPRItem(item, lp))) };
      }
      const el = document.getElementById('activity-monitor-panel');
      for (const key of fresh) {
        let rowKey = stageTrackerCelebrateRowKey(key, el) || _stageTrackerPRHost[key] || key;
        if (!rows[rowKey] && rows[key]) rowKey = key;
        if (!rows[rowKey]) continue;
        const prior = _stageTrackerCelebrating[rowKey] || {};
        _stageTrackerTerminalFacts[key] = Object.assign({}, _stageTrackerTerminalFacts[key], {
          observed_at: nowMs, until: nowMs + STAGE_TRACKER_CELEBRATE_PIN_MS,
        });
        _stageTrackerCelebrating[rowKey] = Object.assign({}, prior, {
          key, keys: Array.from(new Set((prior.keys || []).concat(key))), kind: 'merged',
          until: Math.max(Number(prior.until) || 0, nowMs + STAGE_TRACKER_CELEBRATE_PIN_MS),
        });
        stageTrackerScheduleRelease(STAGE_TRACKER_CELEBRATE_PIN_MS);
      }
      const wanted = new Set();
      const detached = [];
      for (const rowKey of Object.keys(rows)) {
        const pin = _stageTrackerCelebrating[rowKey], active = pin && pin.until > nowMs;
        const item = rows[rowKey].item, old = previous[rowKey] && previous[rowKey].item;
        if (item.kind === 'issue' && old && Array.isArray(old.linked_prs)) {
          const linked = (item.linked_prs || []).slice(), keys = new Set(linked.map(lp => stageTrackerItemKey(stageTrackerLinkedPRItem(item, lp))));
          let unresolved = 0;
          for (const lp of old.linked_prs) {
            const key = stageTrackerItemKey(stageTrackerLinkedPRItem(old, lp));
            const fact = _stageTrackerTerminalFacts[key];
            if (keys.has(key)) continue;
            if (fact && fact.until > nowMs) { linked.push(lp); keys.add(key); }
            else if (_stageTrackerMergeState[key] === false && unresolved < STAGE_TRACKER_MERGED_LIST_MAX) {
              linked.push(lp); keys.add(key); unresolved++;
            }
          }
          rows[rowKey] = Object.assign({}, rows[rowKey], { item: Object.assign({}, item, { linked_prs: linked }) });
        }
        const source = rows[rowKey].item;
        const prs = source.kind === 'pr' ? [source] : (source.linked_prs || []).map(lp => stageTrackerLinkedPRItem(source, lp));
        if (!current.has(rowKey) && !active) {
          if (!prs.some(pr => _stageTrackerMergeState[stageTrackerItemKey(pr)] === false)) { delete rows[rowKey]; continue; }
          detached.push(rowKey);
        }
      }
      // Missing-but-unsettled rows are bounded history, not visible holds.
      // Keep them available when the canonical merge ledger lags eviction.
      detached.sort((a, b) => rows[b].at - rows[a].at);
      for (const key of detached.slice(STAGE_TRACKER_MERGED_LIST_MAX)) delete rows[key];
      for (const row of Object.values(rows)) {
        if (row.item.kind === 'pr') wanted.add(stageTrackerItemKey(row.item));
        for (const lp of (row.item.linked_prs || [])) wanted.add(stageTrackerItemKey(stageTrackerLinkedPRItem(row.item, lp)));
      }
      _stageTrackerTerminalRows = rows;
      // Reuse the canonical merge observer's alias resolution, without adding
      // any item stages to this one-record observation.
      const teaching = Object.values(rows).map(row => ({ repo: row.item.repo }));
      const ledger = d && d.merged && Array.isArray(d.merged.recent) ? d.merged.recent : [];
      for (const m of (d && Array.isArray(d.recently_merged) ? d.recently_merged : []).concat(ledger)) {
        const facts = stageTrackerMergeState({ items: teaching, recently_merged: [m] }, _stageTrackerMergeState);
        for (const key of Object.keys(facts)) {
          if (!wanted.has(key)) continue;
          const prior = _stageTrackerTerminalFacts[key] || {};
          _stageTrackerTerminalFacts[key] = Object.assign({}, prior, {
            merged_by: m.merged_by || prior.merged_by || '',
            // The post-merge follow's fact for the merged pull request
            // (hivecommons/hive#28725): the followed pipeline.status that
            // lights the merged row's post-merge columns. Carried, not
            // computed — absent while the follow has read nothing.
            post_merge: m.post_merge || prior.post_merge || null,
          });
        }
      }
      for (const key of Object.keys(_stageTrackerTerminalFacts)) if (!wanted.has(key)) delete _stageTrackerTerminalFacts[key];
    }
    function stageTrackerTerminalItem(item, key) {
      const fact = _stageTrackerTerminalFacts[key] || {};
      return Object.assign({}, item, {
        stage: STAGE_TRACKER_TERMINAL, stage_slug: 'merged', state: 'closed', terminal_merge: true,
        merged_by: fact.merged_by || item.merged_by || '', modifiers: [], deferred_modifiers: [],
        post_merge: fact.post_merge || item.post_merge || null,
        caption: 'Merged', reason: '', preparation: null, merge_train: null, merge_gate: null,
        decision_needed: null, human_attention: null, decided: null, hold: null, adoption: null,
        manual_merge: false, human_merge_reason: '', human_merge_reason_text: '', human_approver: '',
        superseded: null, superseded_by: 0, adopted_by: 0,
        push: null, rework: null, presence: null, claimant: null,
        stage_actor: { kind: 'none', why: 'merged' }, sentinel_alert: false,
      });
    }
    // From here an issue's stage is its pull request's (030 PR in progress).
    const STAGE_TRACKER_PR_STAGE_MIN = 30;
    function stageTrackerTerminalView(d, nowMs) {
      if (!d || !Array.isArray(d.items)) return d;
      // Merge state is null until its first fetch lands; a row menu can be
      // opened before then, so read it as "nothing merged yet".
      const merged = _stageTrackerMergeState || {};
      const items = d.items.map(item => {
        const rowKey = stageTrackerItemKey(item), pin = _stageTrackerCelebrating[rowKey];
        const active = pin && pin.until > nowMs;
        if (item.kind === 'pr' && merged[rowKey] === true) {
          const fact = _stageTrackerTerminalFacts[rowKey];
          return (fact && fact.until > nowMs) || Number(item.stage) >= STAGE_TRACKER_TERMINAL ? stageTrackerTerminalItem(item, rowKey) : null;
        }
        if (item.kind !== 'issue') return item;
        const saved = _stageTrackerTerminalRows[rowKey];
        const source = (item.linked_prs || []).slice();
        const keys = new Set(source.map(lp => stageTrackerItemKey(stageTrackerLinkedPRItem(item, lp))));
        if (active && saved) for (const lp of (saved.item.linked_prs || [])) {
          const key = stageTrackerItemKey(stageTrackerLinkedPRItem(saved.item, lp)), fact = _stageTrackerTerminalFacts[key];
          if (fact && fact.until > nowMs && !keys.has(key)) { source.push(lp); keys.add(key); }
        }
        const linked = source.map(lp => {
          const key = stageTrackerItemKey(stageTrackerLinkedPRItem(item, lp));
          if (merged[key] !== true) return lp;
          const fact = _stageTrackerTerminalFacts[key];
          return (fact && fact.until > nowMs) || Number(lp.stage) >= STAGE_TRACKER_TERMINAL ? stageTrackerTerminalItem(lp, key) : null;
        }).filter(Boolean);
        // An older board (another pod, a restored one) still shows the issue at
        // the stage of a pull request this tab knows is merged: not a live row.
        if (source.length && !linked.length && Number(item.stage) >= STAGE_TRACKER_PR_STAGE_MIN) return null;
        return Object.assign({}, item, { linked_prs: linked });
      }).filter(Boolean);
      return Object.assign({}, d, { items });
    }
    function stageTrackerTerminalPinnedItem(rowKey, nowMs) {
      const saved = _stageTrackerTerminalRows[rowKey];
      if (!saved) return null;
      let item = saved.item;
      if (item.kind === 'issue') {
        const visible = new Set(saved.visible_prs || []);
        item = Object.assign({}, item, { linked_prs: (item.linked_prs || []).filter(lp => {
          const key = stageTrackerItemKey(stageTrackerLinkedPRItem(item, lp)), fact = _stageTrackerTerminalFacts[key];
          return visible.has(key) || (fact && fact.until > nowMs);
        }) });
      }
      return stageTrackerTerminalView({ items: [item] }, nowMs).items[0] || null;
    }
    function stageTrackerTerminalEvents(nowMs) {
      let nextUntil = Infinity;
      for (const rowKey of Object.keys(_stageTrackerCelebrating)) {
        const pin = _stageTrackerCelebrating[rowKey];
        if (pin.kind !== 'merged' || pin.until <= nowMs) continue;
        for (const key of (pin.keys || [pin.key])) {
          const fact = _stageTrackerTerminalFacts[key] || {};
          if (!fact.observed_at || fact.until <= nowMs) continue;
          nextUntil = Math.min(nextUntil, fact.until);
          const by = stageTrackerMergedByText(fact.merged_by);
          const number = Number(key.slice(key.lastIndexOf('/pr#') + 4));
          const event = { who: 'merge', at: fact.observed_at, text: 'Merged PR #' + number + (by ? ' ' + by : '') };
          _stageTrackerEvents[key] = Object.assign({}, _stageTrackerEvents[key], event);
          if (key === pin.key) _stageTrackerEvents[rowKey] = Object.assign({}, _stageTrackerEvents[rowKey], event);
        }
      }
      if (Number.isFinite(nextUntil)) stageTrackerScheduleRelease(nextUntil - nowMs);
    }
    function stageTrackerMergedPRKnown(item) {
      return !!item && item.kind === 'pr' && typeof _stageTrackerMergeState !== 'undefined' &&
        !!_stageTrackerMergeState && _stageTrackerMergeState[stageTrackerItemKey(item)] === true;
    }
    var _stageTrackerFlights = 0;
    // Pure: the PR keys a row draws, space-separated — its own key for a
    // PR row, the covering PRs for an issue row (one inline, several as
    // sub-rows). Stamped as data-ham-prs so a merged PR can be traced to
    // the row it was drawn on even when it had no sub-row of its own.
    function stageTrackerRowPRKeys(item) {
      if (!item) return '';
      if (item.kind === 'pr') return stageTrackerPRKey(item.repo, item.number);
      return (Array.isArray(item.linked_prs) ? item.linked_prs : []).filter(lp => lp && Number(lp.number) > 0 && (!Number(lp.drawn_under) || Number(lp.drawn_under) === Number(item.number))).map(lp => {
        const pr = typeof stageTrackerLinkedPRItem === 'function' ? stageTrackerLinkedPRItem(item, lp) : { repo: lp.repo || item.repo, number: lp.number };
        return stageTrackerPRKey(pr.repo, pr.number);
      }).join(' ');
    }
    // PR key → the row key it was last drawn on (from the previous payload's
    // nested_under / linked_prs), for a merge whose row left the DOM
    // between two renders.
    var _stageTrackerPRHost = {};
    function stageTrackerPRHosts(d) {
      const out = {};
      for (const it of (d && Array.isArray(d.items) ? d.items : [])) {
        if (!it) continue;
        if (it.kind === 'pr') out[stageTrackerPRKey(it.repo, it.number)] = Number(it.nested_under) > 0 ? stageTrackerItemKey({ repo: it.repo, kind: 'issue', number: it.nested_under }) : stageTrackerItemKey(it);
      }
      for (const it of (d && Array.isArray(d.items) ? d.items : [])) {
        if (!it || it.kind !== 'issue') continue;
        for (const lp of (Array.isArray(it.linked_prs) ? it.linked_prs : [])) {
          if (!lp || !Number(lp.number) || (Number(lp.drawn_under) && Number(lp.drawn_under) !== Number(it.number))) continue;
          const pr = typeof stageTrackerLinkedPRItem === 'function' ? stageTrackerLinkedPRItem(it, lp) : { repo: lp.repo || it.repo, number: lp.number };
          out[stageTrackerPRKey(pr.repo, pr.number)] = stageTrackerItemKey(it);
        }
      }
      return out;
    }
    function stageTrackerCelebrateRowKey(prKey, el) {
      if (!el || typeof el.querySelector !== 'function') return '';
      const own = el.querySelector(`[data-ham-key="${CSS.escape(prKey)}"]`);
      if (own) return prKey;
      const sub = el.querySelector(`[data-ham-sub-key="${CSS.escape(prKey)}"]`);
      const row = sub && typeof sub.closest === 'function' ? sub.closest('[data-ham-key]') : null;
      if (row && row.dataset.hamKey) return row.dataset.hamKey;
      // A single covering PR is drawn inline on its issue's row: no sub-row,
      // so find the row by the PR keys it stamps (then by the last payload).
      const host = el.querySelector(`[data-ham-prs~="${CSS.escape(prKey)}"][data-ham-key]`);
      if (host && host.dataset.hamKey) return host.dataset.hamKey;
      const k = _stageTrackerPRHost[prKey];
      return k && el.querySelector(`[data-ham-key="${CSS.escape(k)}"]`) ? k : '';
    }
    // Stateful: celebrate every freshly merged PR, staggered. A PR whose
    // row is not on the board (filtered out, other page) still bumps the
    // count and gets its banner; its row is celebrated before removal only
    // when it is drawn.
    function stageTrackerCelebrateMerges(keys) {
      const el = document.getElementById('activity-monitor-panel');
      const now = Date.now();
      keys.forEach((key, i) => {
        const rowKey = stageTrackerCelebrateRowKey(key, el);
        const startAt = now + i * STAGE_TRACKER_CELEBRATE_STAGGER_MS;
        const fact = typeof _stageTrackerTerminalFacts !== 'undefined' ? _stageTrackerTerminalFacts[key] : null;
        if (fact && fact.observed_at) fact.until = Math.max(fact.until, startAt + STAGE_TRACKER_CELEBRATE_PIN_MS);
        if (rowKey) _stageTrackerCelebrating[rowKey] = Object.assign({}, _stageTrackerCelebrating[rowKey], {
          key, kind: 'merged', until: Math.max((_stageTrackerCelebrating[rowKey] || {}).until || 0, startAt + STAGE_TRACKER_CELEBRATE_PIN_MS),
        });
        const number = Number(key.slice(key.indexOf('/pr#') + 4)) || 0;
        const banner = stageTrackerMergeBanner({ key, rowKey, number, repo: key.slice(0, key.indexOf('/pr#')), at: now });
        setTimeout(() => {
          const row = rowKey && el ? el.querySelector(`[data-ham-key="${CSS.escape(rowKey)}"]`) : null;
          if (row) celebrateRow(row, { kind: 'merged', key, number, merged_by: (fact && fact.merged_by) || stageTrackerMergedByOf(key, typeof _stageTracker !== 'undefined' ? _stageTracker : null) });
          else celebrateDetached(key, banner);
        }, i * STAGE_TRACKER_CELEBRATE_STAGGER_MS);
      });
    }
    // Pure: where a row-less glyph takes off — the banner's ✓ when it has
    // a box, else the bottom centre of the panel (or the viewport). Null
    // when nothing has a box (no layout, e.g. a hidden tab).
    function stageTrackerDetachedOrigin(bannerRect, panelRect, vw, vh) {
      const ok = r => !!r && r.width > 0 && r.height > 0;
      if (ok(bannerRect)) return bannerRect;
      if (ok(panelRect)) return { left: panelRect.left + panelRect.width / 2 - STAGE_TRACKER_CELEBRATE_GLYPH_HALF, top: Math.min(panelRect.top + panelRect.height, vh) - 2 * STAGE_TRACKER_CELEBRATE_GLYPH_HALF, width: 2 * STAGE_TRACKER_CELEBRATE_GLYPH_HALF, height: 2 * STAGE_TRACKER_CELEBRATE_GLYPH_HALF };
      if (vw > 0 && vh > 0) return { left: vw / 2 - STAGE_TRACKER_CELEBRATE_GLYPH_HALF, top: vh - 2 * STAGE_TRACKER_CELEBRATE_GLYPH_HALF, width: 2 * STAGE_TRACKER_CELEBRATE_GLYPH_HALF, height: 2 * STAGE_TRACKER_CELEBRATE_GLYPH_HALF };
      return null;
    }
    // Stateful: celebrate a merge whose row is not on the board (below the
    // fold, filtered, another page, already evicted — hivecommons/hive#15808:
    // #15707's toast showed, but no bee and no count). The glyph flies from
    // the toast's ✓ (else the panel's foot) to the chip; the count rolls
    // when it lands, exactly as for a drawn row. The toast, the bee and the
    // odometer are one pipeline: a merged fact that reaches here has all three.
    function celebrateDetached(key, banner, preview) {
      const rect = el => el && typeof el.getBoundingClientRect === 'function' ? el.getBoundingClientRect() : null;
      const ico = banner && typeof banner.querySelector === 'function' ? banner.querySelector('.merge-banner-ico') : null;
      const vw = window.innerWidth || 0, vh = window.innerHeight || 0;
      const from = stageTrackerDetachedOrigin(rect(ico) || rect(banner), rect(document.getElementById('activity-monitor-panel')), vw, vh);
      if (!from) { stageTrackerCelebrateTick(key, preview); return { flew: false, lands: false }; }
      return stageTrackerFlyGlyph(from, key, preview);
    }
    // Pure: the rows a render must keep although the payload dropped them —
    // every celebrating row still inside its pin window, as the node it
    // already has (its HTML is replayed so the reconcile keeps it).
    function stageTrackerPinnedRows(el, rows, nowMs, renderItem) {
      const keys = Object.keys(_stageTrackerCelebrating);
      if (!keys.length || !el) return rows;
      const have = {};
      for (const r of rows) have[r.key] = true;
      const out = rows.slice();
      for (const k of keys) {
        const c = _stageTrackerCelebrating[k];
        if (c.until <= nowMs) { delete _stageTrackerCelebrating[k]; continue; }
        if (have[k]) { stageTrackerScheduleRelease(c.until - nowMs); continue; }
        const item = c.kind === 'merged' && typeof renderItem === 'function' && typeof stageTrackerTerminalPinnedItem === 'function' ? stageTrackerTerminalPinnedItem(k, nowMs) : null;
        if (item) {
          out.push({ key: k, html: renderItem(item), pinned: true });
          stageTrackerScheduleRelease(c.until - nowMs);
          continue;
        }
        const node = el.querySelector(`[data-ham-key="${CSS.escape(k)}"]`);
        if (!node) { delete _stageTrackerCelebrating[k]; continue; }
        out.push({ key: k, html: stageTrackerRowSrcOf(node) || node.outerHTML, pinned: true });
        stageTrackerScheduleRelease(c.until - nowMs);
      }
      return out;
    }
    var _stageTrackerReleaseTimer = 0;
    // Once the pin window ends a render lets the row take its normal exit.
    function stageTrackerScheduleRelease(inMs) {
      if (_stageTrackerReleaseTimer) return;
      _stageTrackerReleaseTimer = setTimeout(() => { _stageTrackerReleaseTimer = 0; renderStageTracker(); }, Math.max(50, inMs + 50));
    }
    // Pure: whether a box is wholly inside the viewport.
    function stageTrackerRectInView(r, vw, vh) {
      return !!r && r.width > 0 && r.height > 0 && r.top >= 0 && r.left >= 0 && r.top + r.height <= vh && r.left + r.width <= vw;
    }
    // Pure: where the glyph flies from the ✓ cell's box — to the chip's
    // centre when the chip is inside the viewport (lands: true), else
    // straight up and out through the top edge (lands: false).
    function stageTrackerFlightTarget(from, chipRect, vw, vh) {
      const fx = from.left + from.width / 2, fy = from.top + from.height / 2;
      if (stageTrackerRectInView(chipRect, vw, vh)) {
        return { lands: true, dx: chipRect.left + chipRect.width / 2 - fx, dy: chipRect.top + chipRect.height / 2 - fy };
      }
      return { lands: false, dx: 0, dy: -(fy + STAGE_TRACKER_CELEBRATE_EXIT_PAD) };
    }
    // Reusable: celebrate one row in place. kind: 'merged' | 'closed-by-merge'.
    // Glow the ✓ cell, write the event line, fly the glyph (or fade it in
    // place under reduced motion; bump at once over the flight cap), then
    // let the row go when its pin window ends.
    function celebrateRow(rowEl, opts) {
      opts = opts || {};
      if (!rowEl || !rowEl.classList) return { flew: false };
      const kind = opts.kind === 'closed-by-merge' ? 'closed-by-merge' : 'merged';
      const key = opts.key || rowEl.dataset.hamKey || '';
      const preview = !!opts.preview;
      rowEl.classList.add('cue-merged');
      if (preview) setTimeout(() => rowEl.classList.remove('cue-merged'), STAGE_TRACKER_CELEBRATE_PIN_MS);
      else {
        const by = opts.merged_by ? (opts.merged_by === 'hive' ? 'by hive' : 'by @' + opts.merged_by) : '';
        const text = kind === 'merged' ? `merged${opts.number ? ' #' + opts.number : ''}${by ? ' · ' + by : ''}` : `closed by merge${opts.number ? ' of #' + opts.number : ''}`;
        stageTrackerNoteOwnerEvent(rowEl.dataset.hamKey, text, Date.now());
        _stageTrackerEvents[rowEl.dataset.hamKey].who = kind === 'merged' ? 'merge' : 'hive';
        stageTrackerEventLineInject(rowEl, rowEl.dataset.hamKey, text);
      }
      if (kind !== 'merged') return { flew: false };
      const cap = rowEl.querySelector('.ham-seg.cap');
      if (!cap || typeof cap.getBoundingClientRect !== 'function') return celebrateDetached(key, null, preview);
      return stageTrackerFlyGlyph(cap.getBoundingClientRect(), key, preview);
    }
    // Stateful: fly the glyph from a box to the chip (or fade it in place
    // under reduced motion; count at once over the flight cap). Landing
    // calls stageTrackerCelebrateTick, which rolls the odometer (#15763).
    function stageTrackerFlyGlyph(from, key, preview) {
      if (!from || _stageTrackerFlights >= STAGE_TRACKER_CELEBRATE_MAX_FLIGHTS || (typeof oneSectionAway === 'function' && oneSectionAway('activity-monitor-section'))) {
        stageTrackerCelebrateTick(key, preview);
        return { flew: false, lands: false };
      }
      const reduced = stageTrackerReducedMotion();
      const chip = stageTrackerMergedChip();
      const vw = window.innerWidth || 0, vh = window.innerHeight || 0;
      const to = reduced ? { lands: false, dx: 0, dy: 0 } : stageTrackerFlightTarget(from, chip && typeof chip.getBoundingClientRect === 'function' ? chip.getBoundingClientRect() : null, vw, vh);
      const glyph = document.createElement('span');
      glyph.className = 'cue-flight' + (reduced ? ' cue-flight-fade' : '');
      glyph.setAttribute('aria-hidden', 'true');
      glyph.textContent = stageTrackerCelebrateGlyph();
      glyph.style.setProperty('left', (from.left + from.width / 2 - STAGE_TRACKER_CELEBRATE_GLYPH_HALF) + 'px');
      glyph.style.setProperty('top', (from.top + from.height / 2 - STAGE_TRACKER_CELEBRATE_GLYPH_HALF) + 'px');
      glyph.style.setProperty('--cue-dx', to.dx + 'px');
      glyph.style.setProperty('--cue-dy', to.dy + 'px');
      glyph.style.setProperty('--cue-end-opacity', to.lands ? '0.25' : '1');
      glyph.style.setProperty('--cue-fly-ms', STAGE_TRACKER_CELEBRATE_FLY_MS + 'ms');
      document.body.appendChild(glyph);
      _stageTrackerFlights++;
      stageTrackerAfter(glyph, 'animationend', STAGE_TRACKER_CELEBRATE_FLY_MS, () => { glyph.remove(); _stageTrackerFlights--; stageTrackerCelebrateTick(key, preview); });
      return { flew: !reduced, lands: to.lands, faded: reduced };
    }
    // Pure: the banner's text pieces — "#15067 merged", when ("11/17 4:12 PM
    // EST" in the display timezone and clock format), the title, and "(lane)".
    // Pure: the banner's PR number as a string — the number field, else the
    // nested pr record, else the GitHub URL, else the PR key. '' when none
    // (so the head never reads a bare "#"). esc() drops non-strings, which
    // is how a numeric field once rendered as "# merged".
    function stageTrackerMergeBannerNumber(b) {
      if (!b) return '';
      const n = Number(b.number) || Number(b.pr_number) || Number(b.pr && b.pr.number) || 0;
      if (n > 0) return String(n);
      const u = String(b.url || (b.pr && b.pr.url) || '').match(/\/pull\/(\d+)/);
      if (u) return u[1];
      const k = String(b.key || '').match(/\/pr#(\d+)$/);
      return k && Number(k[1]) > 0 ? k[1] : '';
    }
    // Event identity only: never borrow the currently selected/primary repo.
    // Keep an explicit short audit repo when no canonical identity is carried.
    function stageTrackerMergeBannerRepo(b) {
      if (!b) return '';
      const repo = String(b.repo || (b.pr && b.pr.repo) || '');
      if (repo.indexOf('/') > 0) return repo;
      const key = String(b.key || '').match(/^(.+)\/pr#\d+$/);
      if (key) return key[1];
      const url = String(b.url || (b.pr && b.pr.url) || '').match(/^https:\/\/github\.com\/([^/]+\/[^/]+)\/pull\/\d+(?:[?#].*)?$/);
      return url ? url[1] : repo;
    }
    // The head names the merger whoever they are — "#16644 merged by
    // @clubanderson", "#16645 merged by 🐝 hive" — a merge by hand is
    // celebrated exactly like the hive's own (hivecommons/hive#16658).
    function stageTrackerMergeBannerText(b, nowMs) {
      // The date and time ride the head line: at the end of the title line a
      // long title's ellipsis hid them on every banner.
      const d = new Date(b.at || nowMs);
      const when = typeof formatDashboardDateTime === 'function'
        ? formatDashboardDateTime(d)
        : `${d.getMonth() + 1}/${d.getDate()} ${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`;
      const who = stageTrackerMergedByText(b.merged_by);
      const merger = stageTrackerMergerText(b.merged_by);
      const paren = [b.lane || '', who].filter(Boolean).join(', ');
      const num = stageTrackerMergeBannerNumber(b);
      const title = String(b.title || b.repo || '').trim();
      const meta = paren ? '(' + paren + ')' : '';
      return { number: num, merger, when, head: `${num ? '#' + num + ' ' : ''}merged${merger ? ' by ' + merger : ''}${b.preview ? ' (test)' : ''}`, title, meta, text: `${title}${meta ? ' ' + meta : ''} · merged ${when}`.trim() };
    }
    // Stateful: a persistent banner, bottom right, for one merge — stays
    // until dismissed or stageTrackerMergeBannerMs() (twice the info toast
    // duration, STAGE_TRACKER_MERGE_BANNER_MS at the default), stacked when
    // several, with a "show row" link while the row is on the board. The
    // auto-dismiss goes through toastCountdownBar like every other timed
    // toast, so the banner drains a .toast-bar along its bottom edge and
    // hover / focus inside it holds both timer and bar together.
    function stageTrackerMergeBanner(b) {
      if (!document.body) return null;
      let box = document.getElementById('merge-banners');
      if (!box) { box = document.createElement('div'); box.id = 'merge-banners'; box.className = 'merge-banners'; box.setAttribute('aria-live', 'polite'); document.body.appendChild(box); }
      const repo = stageTrackerMergeBannerRepo(b);
      const recent = stageTrackerMergeBannerRecent(b, repo);
      // The title is seeded from every source that can already know it: the
      // tab's PR-title map, this tab's local merge ledger, then the server's
      // recent entry. A merge discovered the instant it happened can predate
      // all of them (the PR row is already gone from the payload and the
      // ledger lists it a sweep later), so the banner also heals in place —
      // stageTrackerMergeBannerFillTitle — once a later payload carries it.
      const info = Object.assign({ title: _stageTrackerPRTitle[b.key] || ((_stageTrackerMerged.local || {})[b.key] || {}).title || '', merged_by: '', lane: '', url: '' }, recent || {}, b, { repo });
      // The ledger's merged_at is when it merged; b.at is only when this tab
      // noticed, the same instant for every merge one poll turns up.
      if (recent && recent.at > 0 && !b.preview) info.at = recent.at;
      if (!info.merged_by && !b.preview) info.merged_by = stageTrackerMergedByOf(b.key, typeof _stageTracker !== 'undefined' ? _stageTracker : null);
      const num = stageTrackerMergeBannerNumber(info);
      const repoChip = stageTrackerRepoChipHtml(repo, { repoChips: { primary: stageTrackerPrimaryRepo(), active: _stageTrackerFilter.repo } });
      // A live merge the ledger has not listed yet still links: the key carries owner/name. The
      // fallback host is the configured GitHub base (a forge repo's ledger entry carries its own
      // forge URL, so this only serves a GitHub hive's not-yet-listed live merge).
      if (!info.url && info.repo && info.repo.indexOf('/') > 0 && num && !info.preview) info.url = `${((typeof window !== 'undefined' && window._githubBaseUrl) || 'https://github.com').replace(/\/+$/, '')}/${info.repo}/pull/${num}`;
      const t = stageTrackerMergeBannerText(info, Date.now());
      const el = document.createElement('div');
      el.className = 'merge-banner';
      el.setAttribute('role', 'status');
      if (b.key) el.setAttribute('data-merge-key', b.key);
      // The title line falls back to the repo when nothing knew the title
      // yet; the flag tells the healer (below) the line is still waiting.
      el.setAttribute('data-merge-title-pending', String(info.title || '').trim() ? '0' : '1');
      if (b.rowKey) el.setAttribute('data-ham-row', b.rowKey);
      // The banner itself is the dismiss target (a tap on a phone, a click
      // anywhere on a desktop); its links carry data-stop so they still act.
      el.setAttribute('data-action', 'hamBannerDismiss'); el.setAttribute('data-arg-types', 't');
      el.innerHTML = `<span class="merge-banner-ico" aria-hidden="true">✓</span><div class="merge-banner-body"><div class="merge-banner-head">${repoChip ? repoChip + ' ' : ''}${num ? `<span class="merge-banner-num">#${esc(num)}</span> ` : ''}merged${t.merger ? ` by <span class="merge-banner-by">${esc(t.merger)}</span>` : ''}${info.preview ? ' <span class="text-muted">(test)</span>' : ''}${t.when ? ` <time class="merge-banner-when" datetime="${esc(new Date(info.at || Date.now()).toISOString())}">· ${esc(t.when)}</time>` : ''}</div><div class="merge-banner-text" title="${esc(t.text)}"><span class="merge-banner-title">${esc(t.title)}</span>${t.meta ? ` <span class="merge-banner-meta">${esc(t.meta)}</span>` : ''}</div><div class="merge-banner-links">${b.rowKey ? `<button type="button" data-action="hamBannerShowRow" data-arg0="${esc(b.rowKey)}" data-stop="1">Show row</button>` : ''}${info.url ? `<a href="${esc(info.url)}" target="_blank" rel="noopener" data-action="hamBannerOpenLink" data-stop="1">Open on ${esc(String(info.url).replace(/^https?:\/\//, '').split('/')[0])} ↗</a>` : ''}<button type="button" data-action="hamMergedOpen" data-stop="1">All merges</button></div></div><button type="button" class="merge-banner-close" data-action="hamBannerDismiss" data-arg-types="t" data-stop="1" aria-label="Dismiss">×</button>`;
      box.appendChild(el);
      while (stageTrackerMergeBannerList(box).length > STAGE_TRACKER_MERGE_BANNER_MAX) { const oldest = stageTrackerMergeBannerList(box)[0]; toastCountdownCancel(oldest); oldest.remove(); }
      stageTrackerMergeBannerLayout(box);
      toastCountdownBar(el, stageTrackerMergeBannerMs(), () => stageTrackerMergeBannerDismiss(el));
      return el;
    }
    function stageTrackerMergeBannerList(box) {
      return Array.prototype.filter.call(box.children, c => c.classList && c.classList.contains('merge-banner'));
    }
    // The hub's merged-ledger entry for one banner merge, when the list
    // already carries it. Exact repo spelling first (two repos can share a
    // short name, and a banner must never borrow another repo's metadata);
    // when nothing matches exactly, a SHORT-name match is accepted only
    // while it is unambiguous, so a ledger that records "hive" still titles
    // a banner keyed "hivecommons/hive" — the same tolerance the chip's
    // identity comparison applies, minus the collisions.
    function stageTrackerMergeBannerRecent(b, repo) {
      const num = stageTrackerMergeBannerNumber(b);
      if (!repo || !num) return null;
      const list = (_stageTrackerMerged.server && _stageTrackerMerged.server.recent) || [];
      for (const e of list) {
        if (stageTrackerMergeBannerRepo(e).toLowerCase() === repo.toLowerCase() && stageTrackerMergeBannerNumber(e) === num) return e;
      }
      const want = stageTrackerMergedIdent(repo, num);
      let candidate = null;
      for (const e of list) {
        if (stageTrackerMergeBannerNumber(e) !== num) continue;
        if (stageTrackerMergedIdent(stageTrackerMergeBannerRepo(e), num) !== want) continue;
        if (candidate) return null; // ambiguous: two repos share the short name
        candidate = e;
      }
      return candidate;
    }
    // Heal a banner whose title line is still empty: the toast is built the
    // instant a merge is discovered — from a row transition or from the
    // server list — which can be before the merged ledger's recent entry
    // lands, and the PR's own row is already gone from the payload, so no
    // source knew the title yet. Once a later payload carries it (the
    // ledger's entry, this tab's local ledger, or the PR-title map), the
    // visible title line and its hover are patched in place; the countdown
    // bar and the links are untouched.
    function stageTrackerMergeBannerFillTitle(el) {
      if (!el || typeof el.querySelector !== 'function' || typeof el.getAttribute !== 'function') return;
      const key = String(el.getAttribute('data-merge-key') || '');
      if (!key || el.getAttribute('data-merge-title-pending') !== '1') return;
      const titleEl = el.querySelector('.merge-banner-title');
      if (!titleEl) return;
      const i = key.indexOf('/pr#');
      if (i < 0) return;
      const repo = key.slice(0, i), number = Number(key.slice(i + 4)) || 0;
      const entry = stageTrackerMergeBannerRecent({ number }, repo) || (_stageTrackerMerged.local || {})[key] || null;
      const title = String((entry && entry.title) || _stageTrackerPRTitle[key] || '').trim();
      if (!title) return;
      titleEl.textContent = title;
      el.setAttribute('data-merge-title-pending', '0');
      const textEl = el.querySelector('.merge-banner-text');
      if (textEl && typeof textEl.setAttribute === 'function') {
        textEl.setAttribute('title', (title + ' ' + String(textEl.getAttribute('title') || '')).trim());
      }
    }
    function stageTrackerMergeBannerFillTitles() {
      const box = typeof document !== 'undefined' && document ? document.getElementById('merge-banners') : null;
      if (!box) return;
      stageTrackerMergeBannerList(box).forEach(stageTrackerMergeBannerFillTitle);
    }
    function stageTrackerMergeBannerMatches(query) {
      return typeof window !== 'undefined' && typeof window.matchMedia === 'function' && !!window.matchMedia(query).matches;
    }
    function stageTrackerMergeBannerIsPhone() {
      return stageTrackerMergeBannerMatches(STAGE_TRACKER_MERGE_BANNER_PHONE_QUERY);
    }
    // Pure: how many banners may show at once for the current viewport.
    function stageTrackerMergeBannerCap() {
      if (stageTrackerMergeBannerMatches(STAGE_TRACKER_MERGE_BANNER_LANDSCAPE_QUERY)) return STAGE_TRACKER_MERGE_BANNER_LANDSCAPE_MAX;
      if (stageTrackerMergeBannerIsPhone()) return STAGE_TRACKER_MERGE_BANNER_PHONE_MAX;
      return Infinity;
    }
    // Crossing the phone or landscape breakpoint (a rotation, a resized
    // window) re-lays the stack so hidden banners come back or the pill appears.
    if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
      for (const query of [STAGE_TRACKER_MERGE_BANNER_PHONE_QUERY, STAGE_TRACKER_MERGE_BANNER_LANDSCAPE_QUERY]) {
        const mq = window.matchMedia(query);
        if (mq && typeof mq.addEventListener === 'function') mq.addEventListener('change', () => stageTrackerMergeBannerLayout(document.getElementById('merge-banners')));
      }
    }
    // Pure-ish: on a phone keep the newest PHONE_MAX banners visible and hide
    // the older ones behind a "+N more" pill (which opens the Merged list);
    // elsewhere every banner shows and the pill is absent. Re-run on every
    // add and remove so the pill's count tracks the stack.
    function stageTrackerMergeBannerLayout(box) {
      if (!box) return;
      const banners = stageTrackerMergeBannerList(box);
      const cap = stageTrackerMergeBannerCap();
      const hiddenCount = Math.max(0, banners.length - cap);
      banners.forEach((el, i) => { if (i < hiddenCount) el.setAttribute('hidden', ''); else el.removeAttribute('hidden'); });
      let more = box.querySelector('.merge-banner-more');
      if (hiddenCount <= 0) { if (more) more.remove(); return; }
      if (!more) {
        more = document.createElement('button');
        more.type = 'button'; more.className = 'merge-banner-more';
        more.setAttribute('data-action', 'hamMergedOpen'); more.setAttribute('data-stop', '1');
      }
      more.textContent = `+${hiddenCount} more`;
      more.setAttribute('aria-label', `${hiddenCount} more ${hiddenCount === 1 ? 'merge' : 'merges'} — open the Merged list`);
      if (box.firstChild !== more) box.insertBefore(more, box.firstChild);
    }
    function stageTrackerMergeBannerDismiss(el) {
      if (!el || !el.parentNode) return;
      const box = el.parentNode;
      toastCountdownCancel(el);
      if (stageTrackerReducedMotion()) { el.remove(); stageTrackerMergeBannerLayout(box); return; }
      el.classList.add('merge-banner-out');
      stageTrackerAfter(el, 'animationend', 180, () => { el.remove(); stageTrackerMergeBannerLayout(box); });
    }
    // "Open on GitHub" is a plain link; the data-action only exists so the
    // click stops at the link and does not also dismiss the banner.
    function hamBannerOpenLink() { return true; }
    function hamBannerDismiss(btn) {
      const el = btn && typeof btn.closest === 'function' ? btn.closest('.merge-banner') : null;
      stageTrackerMergeBannerDismiss(el);
    }
    // "Show row": scroll the row into view and glow it again; when it has
    // already left the board, say so and offer the list instead.
    function hamBannerShowRow(rowKey) {
      const el = document.getElementById('activity-monitor-panel');
      const row = el && rowKey ? el.querySelector(`[data-ham-key="${CSS.escape(rowKey)}"]`) : null;
      if (!row) { showToast('That row has left the board — the merge is in the Merged list.', 'info'); hamMergedToggle(true); return false; }
      if (typeof row.scrollIntoView === 'function') row.scrollIntoView({ block: 'center', behavior: stageTrackerReducedMotion() ? 'auto' : 'smooth' });
      row.classList.remove('cue-merged'); void row.offsetWidth; stageTrackerTransient(row, 'cue-merged', 1600);
      return true;
    }
    // Write (or replace) the row's event line in place, so a pinned row
    // whose HTML is never re-rendered still shows what just happened.
    function stageTrackerEventLineInject(rowEl, key, text) {
      if (!rowEl || typeof rowEl.querySelector !== 'function') return;
      let line = rowEl.querySelector('.cue-event');
      const html = stageTrackerEventHtml(key, { events: _stageTrackerEvents, nowMs: Date.now() });
      if (!html) return;
      const tpl = document.createElement('template');
      tpl.innerHTML = html;
      if (line) line.replaceWith(tpl.content.firstElementChild);
      else { const anchor = rowEl.querySelector('.ham-strip-row'); if (anchor && anchor.parentNode) anchor.parentNode.insertBefore(tpl.content.firstElementChild, anchor.nextSibling); else rowEl.appendChild(tpl.content.firstElementChild); }
      stageTrackerCueAgeSync(rowEl, Date.now());
    }
    // A closed issue is not an event the tracker payload carries today
    // (items only ever list open work and the audit side list is pr_merged
    // only); when a recently_closed list lands, mark those issue keys true
    // in stageTrackerMergeState and they will zap through the same path.
