
    function stageTrackerMotion(item) {
      const mods = Array.isArray(item && item.modifiers) ? item.modifiers : [];
      if (mods.indexOf('hold') >= 0) return STAGE_TRACKER_MOTION_STATIC;
      if (mods.some(m => STAGE_TRACKER_MOTION_HUMAN_MODS.indexOf(m) >= 0)) return STAGE_TRACKER_MOTION_HUMAN;
      const n = Number(item && item.stage) || 0;
      if (n >= STAGE_TRACKER_TERMINAL) return STAGE_TRACKER_MOTION_STATIC;
      if (STAGE_TRACKER_MOTION_AUTHOR_STAGES.indexOf(n) >= 0) {
        const ak = stageTrackerActorKind(item);
        return ak === 'hive' || ak === 'clanker' ? STAGE_TRACKER_MOTION_ACTIVE : STAGE_TRACKER_MOTION_STATIC;
      }
      return STAGE_TRACKER_MOTION_BY_STAGE[n] || STAGE_TRACKER_MOTION_STATIC;
    }
    const STAGE_TRACKER_TRAIL_HOPS = 4;
    // Sentinel alert on a PR (payload sentinel_alert, from the sentinel-alert
    // label or the head's evidence bundle). The words come from the hive's
    // sentinel (possible security override, privilege escalation or codebase
    // damage), so a maintainer reads the security reason before the row's
    // "needs human".
    const STAGE_TRACKER_SENTINEL_CHIP = 'sentinel';
    const STAGE_TRACKER_SENTINEL_TIP = 'Sentinel flagged security-relevant changes';
    const STAGE_TRACKER_SENTINEL_TIP_FALLBACK = 'possible security override, privilege escalation or codebase damage — a maintainer must review before merge';
    // The one Sentinel pill. Every item surface that shows the signal draws
    // this markup in the row's badge position: one class and one word. The
    // human-gate pill keeps the reason for its verbs and hover but does not
    // repeat the word while this pill is drawn, the detail text says the
    // finding in words, and the "Let hive decide" dialog carries the
    // finding as plain text under Details. The trusted-author notice is the
    // same pill with the info tint and its own accessible name, so the tint
    // is not the only thing that tells it from a blocking alert.
    const STAGE_TRACKER_SENTINEL_PILL = 'Sentinel';
    const STAGE_TRACKER_SENTINEL_NOTICE_NAME = 'Sentinel notice';
    function stageTrackerSentinelAlertOpen(item) {
      return !!(item && item.sentinel_alert && !item.sentinel_notice);
    }
    // Pure: the pill markup from the payload's single sentinel_alert fact;
    // '' without an alert or while the pill waits at the merge queue.
    function stageTrackerSentinelPillHtml(item) {
      if (!item || !item.sentinel_alert) return '';
      if (typeof stageTrackerDeferredMods === 'function' && stageTrackerDeferredMods(item).indexOf(STAGE_TRACKER_SENTINEL_CHIP) >= 0) return '';
      const tip = typeof stageTrackerSentinelTipWithPaths === 'function' ? stageTrackerSentinelTipWithPaths(item) : (typeof stageTrackerSentinelTip === 'function' ? stageTrackerSentinelTip(item) : STAGE_TRACKER_SENTINEL_TIP);
      const attr = String(tip).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
      return '<span class="ham-badge ham-badge-sentinel' + (item.sentinel_notice ? ' ham-sentinel-notice' : '') + '" title="' + attr + '" aria-label="' + (item.sentinel_notice ? STAGE_TRACKER_SENTINEL_NOTICE_NAME : STAGE_TRACKER_SENTINEL_PILL) + '">' + STAGE_TRACKER_SENTINEL_PILL + '</span>';
    }
    // Merge-gate pills the server held back (payload deferred_modifiers:
    // sentinel, needs-human, needs-decision, a merge-time unauthorized
    // step) because the PR has not reached the gate yet: nothing a person
    // does now moves the row, so no pill is drawn and the row stays out of
    // "Needs attention"; the row tooltip alone names what waits at the gate.
    const STAGE_TRACKER_DEFERRED_NOTE = 'Pending at merge queue: ';
    function stageTrackerDeferredMods(item) {
      return Array.isArray(item && item.deferred_modifiers) ? item.deferred_modifiers : [];
    }
    const STAGE_TRACKER_SHORT_SHA = 7;
    var _stageTracker = null;
    // The item rows the last stage-tracker render drew (tracker-filter-render.js).
    var _stageTrackerRows = null;
    var _stageTrackerSig = '';
    var _stageTrackerEtag = '';
    // Last poll outcome: '' while polls succeed, else a short reason ('HTTP
    // 504', 'unreachable'). Without it a payload that was "fresh" when it
    // arrived keeps saying so while every later poll fails — the operator
    // reads "updated 8m ago · fresh" and cannot tell a quiet hive from a
    // dashboard that has lost the server (#14416).
    var _stageTrackerPollError = '';
    var _stageTrackerPollErrorSince = 0;
    // Filter / sort / paging state. Everything but the page survives a reload
    // (localStorage, like the Review window) so a maintainer's view sticks.
    const STAGE_TRACKER_FILTER_KEY = 'hive-activity-monitor-filter';
    const STAGE_TRACKER_PAGE_SIZES = [25, 50, 100];
    const STAGE_TRACKER_DEFAULT_PAGE_SIZE = 50;
    const STAGE_TRACKER_LABEL_CHIP_LIMIT = 24;
    const STAGE_TRACKER_CLOCK_MS = 10000;
    // The Since control's thresholds, in MILLISECONDS: an age is
    // nowMs − Date.parse(<basis timestamp>), and Date.now/Date.parse are both
    // ms, so one unit is used end to end. 'stale' is not here: it compares
    // against a stage's dwell_seconds and is handled separately.
    const STAGE_TRACKER_MS_PER_HOUR = 60 * 60 * 1000, STAGE_TRACKER_MS_PER_DAY = 24 * STAGE_TRACKER_MS_PER_HOUR, STAGE_TRACKER_MS_PER_WEEK = 7 * STAGE_TRACKER_MS_PER_DAY;
    // Keys with no prefix measure the ITEM's age (created_at — when it was
    // opened); `stage-` keys measure time in the CURRENT STAGE (stage_since).
    // Both are milliseconds, the unit Date.parse returns. The bare
    // '1h' / '1d' / '1w' keys are the item-age basis the Since control
    // defaults to, so a saved filter or an old `am.age=1h` link keeps its
    // meaning. 'stale' is not here: it is dwell-relative, not a fixed window.
    const STAGE_TRACKER_AGE_MS = { '1h': STAGE_TRACKER_MS_PER_HOUR, '1d': STAGE_TRACKER_MS_PER_DAY, '1w': STAGE_TRACKER_MS_PER_WEEK, 'stage-1h': STAGE_TRACKER_MS_PER_HOUR, 'stage-1d': STAGE_TRACKER_MS_PER_DAY, 'new-1h': STAGE_TRACKER_MS_PER_HOUR, 'new-1d': STAGE_TRACKER_MS_PER_DAY, 'new-1w': STAGE_TRACKER_MS_PER_WEEK };
    const STAGE_TRACKER_ATTENTION_STAGES = [45, 71, 72, 85, 90];
    // "Needs human" (one definition with Go stageTrackerNeedsHuman; the
    // payload's needs_human flag/count come from it too): a person's
    // decision or action is the ONLY thing that advances the row — 015
    // triage, 045/085 needs-decision, 090 human merge; 071/072 only when
    // the author is a human; or a needs-human / needs-decision /
    // unauthorized pill. hold is "On hold" (its own chip), never this.
    const STAGE_TRACKER_NEEDS_HUMAN_STAGES = [15, 45, 85, 90];
    const STAGE_TRACKER_NEEDS_HUMAN_AUTHOR_STAGES = [71, 72];
    const STAGE_TRACKER_NEEDS_HUMAN_MODS = ['needs-human', 'needs-decision', 'unauthorized'];
    const STAGE_TRACKER_NEEDS_HUMAN_TIP = 'Only a person can move these: triage needed, needs decision, human author must act, human merge, a needs-human / hive-bot-lacks-permission pill, or a PR held for a maintainer by a hive gate';
    const STAGE_TRACKER_ON_HOLD_TIP = 'Paused on purpose with a hold label — waiting on nobody; remove the hold to resume';
    // Label families a chip row is built from, in display order; other
    // labels follow when at least two items carry them.
    const STAGE_TRACKER_LABEL_FAMILIES = ['stage/', 'needs-', 'author/', 'role/', 'hold', 'on-hold', 'do-not-merge', 'hive-pause/'];
    const STAGE_TRACKER_SORTS = ['furthest', 'progress', 'waiting', 'newest', 'number', 'finisher', 'column'];
    // Attention tiers within a column (stageTrackerAttentionTier; same
    // values as Go): the pills that sink a row, and the direction button's
    // note that the arrow never flips the tier.
    const STAGE_TRACKER_TIER_ATTENTION = 0;
    const STAGE_TRACKER_TIER_NORMAL = 1;
    const STAGE_TRACKER_TIER_SUNK = 2;
    const STAGE_TRACKER_SUNK_MODS = ['hold', 'draft'];
    const STAGE_TRACKER_DIR_TIER_NOTE = ' · Attention-first within each column; arrow flips age order';
    const STAGE_TRACKER_PROGRESS_DIR_NOTE = ' · Flips to least progressed first; oldest first within a stage either way';
    // Repo chip + group-by-repo. The chip before an item's number names its
    // repo (short name; owner/repo in the tooltip; click = the Repo filter)
    // and is shown always / only when the payload spans several repos
    // (default) / never. Group puts rows under one collapsible header per
    // repo. Both settings and the collapsed set persist per browser.
    const STAGE_TRACKER_REPO_CHIP_KEY = 'hive.tracker.repochip';
    const STAGE_TRACKER_REPO_CHIP_MODES = [
      { id: 'always', label: 'Always' },
      { id: 'multi', label: 'Only when several repos are listed' },
      { id: 'never', label: 'Never' },
    ];
    const STAGE_TRACKER_REPO_CHIP_DEFAULT = 'multi';
    const STAGE_TRACKER_GROUP_KEY = 'hive.tracker.group';
    const STAGE_TRACKER_GROUP_COLLAPSED_KEY = 'hive.tracker.group.collapsed';
    const STAGE_TRACKER_GROUPS = ['none', 'repo', 'contributor'];
    const STAGE_TRACKER_GROUP_DEFAULT = 'none';
    const STAGE_TRACKER_GROUP_KEY_PREFIX = 'group:';
    // Palette slots --ham-repo-tint-0..N-1 in tokens.css.
    const STAGE_TRACKER_REPO_TINTS = 6;
    // Mini stage distribution on a group header: bar height steps.
    const STAGE_TRACKER_GROUP_DIST_STEPS = 4;
    var _stageTrackerGroup = STAGE_TRACKER_GROUP_DEFAULT;
    var _stageTrackerCollapsed = {};
    // Shared-PR groups (a PR closing several listed issues): the secondary
    // issues' rows collapsed under their primary, by the primary's row key.
    const STAGE_TRACKER_SHARED_COLLAPSED_KEY = 'hive.tracker.shared.collapsed';
    var _stageTrackerSharedCollapsed = {};
    function stageTrackerDefaultFilter() {
      return { kind: 'all', repo: '', q: '', stages: [], labels: [], needsHuman: false, onHold: false, starred: false, waitingOnYou: false, yourTurn: false, yourTurnKind: 'all', health: '', attentionFirst: true, age: 'any', author: 'any', filedBy: '', attention: false, acted: 'any', sort: 'furthest', col: '', dir: 'desc', size: STAGE_TRACKER_DEFAULT_PAGE_SIZE, page: 1 };
    }
    var _stageTrackerFilter = stageTrackerDefaultFilter();
    // Type-to-filter text of the "all labels" dialog (not persisted).
    var _stageTrackerLabelQuery = '';

    function stageTrackerHeadline(item) {
      if (item.superseded && item.superseded.closer_pr) return 'Superseded by #' + item.superseded.closer_pr + ' — decide';
      const n = Number(item.stage) || 0;
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      const holdLabels = stageTrackerHoldLabels(item);
      if (mods.indexOf('stalled') >= 0) return 'Stalled';
      if (mods.indexOf('regressed') >= 0 && !stageTrackerRegressionHandled(item)) return 'Sent back';
      // Advisory (hivecommons/hive#15381): the chip is the headline.
      if ((n === 0 || n === 5) && item.kind !== 'pr' && item.advisory && typeof item.advisory === 'object') return item.advisory.chip || 'Advisory · read & close';
      // One state for a row a person must move (gated by the hive and the like).
      if (typeof stageTrackerOpenNeedsHuman === 'function' && stageTrackerOpenNeedsHuman(item)) return STAGE_TRACKER_NEEDS_HUMAN_WORD + ' · ' + String(item.needs_human_why.reason || '').trim();
      // Open work reads "Open · <qualifier>" through the one shared helper.
      // A stage/005 row is no exception: held → Open · hold, blocked →
      // Open · blocked, a tracker/umbrella/filtered issue names its reason
      // there too (operator directive, 2026-12-21). A withheld issue is the
      // same kind of open work the admission ladder refused: it keeps its
      // native 010 stage label while its resolved Simple state presents in
      // Open (hivecommons/hive#29424), so the headline reads the row word
      // and never "Waiting for a worker", which would promise a claim the
      // ladder withholds. The literal branches below are fallbacks for
      // harnesses that lift this function alone.
      const withheldOpen = item.kind === 'issue' && !!item.withheld && item.simple && item.simple.stage === 'Open';
      if ((n === 0 || n === 5 || withheldOpen) && typeof stageTrackerOpenQualifier === 'function') {
        const q = stageTrackerOpenQualifier(item);
        // A stage-0 row keeps its old two qualifiers; the wider vocabulary
        // (tracker, filtered, RFC) is the excluded bucket's.
        if (q && (n === 5 || withheldOpen || q === 'hold' || q === 'blocked')) return 'Open · ' + q + (q === 'hold' && holdLabels.length ? ' (' + holdLabels.join(', ') + ')' : '');
      }
      if ((n === 0 || n === 5) && mods.indexOf('hold') >= 0) return 'Open · on hold' + (holdLabels.length ? ' (' + holdLabels.join(', ') + ')' : '');
      if ((n === 0 || n === 5) && mods.indexOf('blocked') >= 0) return 'Open · blocked';
      if (n === 0 && mods.indexOf('draft') >= 0) return 'Open · draft';
      // Guarded: test harnesses lift this function by name without the 000-new helpers.
      // An open contributor PR rides the triage word (hivecommons/hive#19843).
      const triagePR = typeof stageTrackerTriagePRSuffix === 'function' ? stageTrackerTriagePRSuffix(item) : '';
      if (n === 0 && typeof stageTrackerOpenTriageNeeded === 'function' && stageTrackerOpenTriageNeeded(item)) return 'Triage needed' + triagePR;
      if (n === 0 && typeof stageTrackerNewState === 'function' && stageTrackerNewState(item)) return 'New';
      // An issue parked on a person (045, or a pre-045 085 with no covering
      // PR) is parked itself, so no "(its PR)" suffix.
      const viaPR = item.kind === 'issue' && n >= 50 && (n !== 85 || item.via_pr) ? ' (its PR)' : '';
      switch (n) {
        case 0: return 'Open';
        case 5: return 'Open';
        case 10: return 'Waiting for a worker';
        case 15: return 'Triage needed' + triagePR;
        case 17: return 'Possibly exists · needs author';
        case 18: return 'Open for discussion';
        case 20: return 'Claimed';
        case 30: return 'PR in progress';
        case 40: return 'Covered by a PR, not yet in review';
        case 45: return 'Needs a human decision';
        case 50: return 'Waiting for review' + viaPR;
        case 60: return 'Reviewed' + viaPR;
        case 70: return 'Remediating CI or review findings' + viaPR;
        case 71: return 'Waiting on the author' + viaPR;
        case 72: return 'Back with the contributor' + viaPR;
        case 74: return 'Hive took it over' + viaPR;
        case 80: return 'Not yet admitted to auto merge' + viaPR;
        case 85: return 'Needs a human decision' + viaPR;
        case 90: return 'Ready for a human merge' + (stageTrackerHumanMergeReasonWord(item) ? ' · ' + stageTrackerHumanMergeReasonWord(item) : '') + viaPR;
        case 95: return 'Pre-merge soak' + stageTrackerSoakLeft(item) + viaPR;
        case 100: return 'Admitted — merging' + viaPR;
        case 110: return 'Merged';
        default: return item.stage_label || 'Tracking';
      }
    }

    // " — Xm left" for a 095 row whose payload carries the soak's end time
    // (soak.until, else merge_gate.soak_until). The countdown is worked out
    // here from the end time — the payload ships no seconds-left field, so
    // an unchanged board keeps its ETag and the poll answers 304
    // (hivecommons/hive#28840). nowMs is optional (the clock helpers' rule)
    // so the cue tick passes its own instead of patching Date.now.
    function stageTrackerSoakLeft(item, nowMs) {
      if (typeof nowMs !== 'number') nowMs = Date.now();
      const soak = item && item.soak, mg = item && item.merge_gate;
      const until = (soak && soak.until && Date.parse(soak.until)) || (mg && mg.soak_until && Date.parse(mg.soak_until)) || 0;
      const sec = until > 0 ? Math.floor((until - nowMs) / 1000) : 0;
      if (sec <= 0) return '';
      const min = Math.ceil(sec / 60);
      return ' — ' + (min >= 60 ? Math.floor(min / 60) + 'h' + (min % 60 ? (min % 60) + 'm' : '') : min + 'm') + ' left';
    }

    // The 095 caption exactly as the server ships it while the window runs
    // (stageTrackerSoakCaptionSoaking, stage_tracker_caption.go): without
    // its countdown, because the caption is serialized into the ETag-hashed
    // body and a now-derived word would move the ETag on every rebuild
    // (hivecommons/hive#28840). stageTrackerSoakCaptionLive appends the
    // countdown the page works out from the same end time the headline
    // uses, so the sentence reads as it always did.
    const STAGE_TRACKER_SOAK_CAPTION = 'Admitted by the automerge lane; soaking';
    // Pure: the countdown tail for an item — its own clock, else the first
    // of its linked PRs (an issue row carries no clock of its own, so its
    // covering PR's serves).
    function stageTrackerSoakTailOf(item, nowMs) {
      let left = stageTrackerSoakLeft(item, nowMs);
      if (!left && item && Array.isArray(item.linked_prs)) {
        for (const lp of item.linked_prs) { left = stageTrackerSoakLeft(lp, nowMs); if (left) break; }
      }
      return left;
    }
    // Pure: the 095 caption with its countdown restored — "Admitted by the
    // automerge lane; soaking — 12m left". Matches the row's caption, the
    // issue caption that embeds it ("Covered by PR #102 — …") and the
    // nested linked_prs copy (an issue row carries no clock of its own, so
    // its covering PR's serves); a caption that already carries a tail —
    // an older server's "soaking — 12m left" — is left alone. The base and
    // the tail are remembered on the item so the cue tick can move the
    // words again without a payload (stageTrackerSoakCaptionSync).
    function stageTrackerSoakCaptionLive(item, nowMs) {
      const cap = String((item && item.caption) || '');
      if (!cap || !cap.endsWith(STAGE_TRACKER_SOAK_CAPTION)) return cap;
      const left = stageTrackerSoakTailOf(item, nowMs);
      if (item && typeof item === 'object') { item._soakCapBase = cap; item._soakCapTail = left; }
      return left ? cap + left : cap;
    }
    // Destructive, once per payload: give every 095 caption its countdown
    // back. Runs where the payload arrives, before the note pass, so the
    // event line keeps refreshing the words in place under an unchanged
    // note_changed_at instead of opening a new note (hivecommons/hive#15729).
    function stageTrackerSoakCaptionsLive(d, nowMs) {
      if (!d || !Array.isArray(d.items)) return;
      for (const it of d.items) {
        if (!it) continue;
        if (it.caption) it.caption = stageTrackerSoakCaptionLive(it, nowMs);
        for (const lp of (Array.isArray(it.linked_prs) ? it.linked_prs : [])) if (lp && lp.caption) lp.caption = stageTrackerSoakCaptionLive(lp, nowMs);
      }
    }
    // Destructive, on the cue tick (15 s): keep the page-computed countdown
    // moving while the poll answers 304 (hivecommons/hive#28840). A 304
    // carries no body, so renderStageTracker — and with it the caption pass
    // above — never runs between payloads; this re-derives each tailed
    // caption's " — Xm left" from the same end time and swaps the words in
    // place, through the row's text nodes and its title / aria-label
    // attributes, so the row's stage word, the note line and the tucked
    // note tooltip keep ticking alongside the gate pill's own clock
    // (stageTrackerSoakTick). The payload's caption is re-tailed too, so
    // the next full render draws the same words the reader already sees.
    function stageTrackerSoakCaptionSync(el, nowMs) {
      if (!el || typeof el.querySelectorAll !== 'function' || typeof stageTrackerItemKey !== 'function') return;
      const board = typeof _stageTracker === 'object' ? _stageTracker : null;
      if (!board || !Array.isArray(board.items)) return;
      nowMs = typeof nowMs === 'number' ? nowMs : Date.now();
      // One key can name two objects — a PR that is both a top-level row
      // and an issue's nested linked_prs entry — so the map carries every
      // tailed object the key names.
      const want = {};
      const put = it => {
        if (!it || !it._soakCapBase) return;
        const k = stageTrackerItemKey(it);
        (want[k] || (want[k] = [])).push(it);
      };
      for (const it of board.items) {
        if (!it) continue;
        put(it);
        for (const lp of (Array.isArray(it.linked_prs) ? it.linked_prs : [])) put(lp);
      }
      if (!Object.keys(want).length) return;
      for (const row of Array.from(el.querySelectorAll('[data-ham-key],[data-ham-sub-key]'))) {
        const key = typeof row.getAttribute === 'function' ? (row.getAttribute('data-ham-sub-key') || row.getAttribute('data-ham-key')) : null;
        for (const it of (want[key] || [])) {
          const tail = stageTrackerSoakTailOf(it, nowMs);
          if (tail === it._soakCapTail) continue;
          stageTrackerSoakSwapText(row, it._soakCapTail, tail);
          it.caption = it._soakCapBase + tail;
          it._soakCapTail = tail;
        }
      }
    }
    // Swap one countdown tail for the next through a node's text and its
    // title / aria-label attributes — the gate pill's tip swap
    // (stageTrackerSoakTick), generalized to every surface a caption
    // reaches. The tail is plain words, never markup, so a split-and-join
    // is exact; next '' (the window ended) removes it.
    function stageTrackerSoakSwapText(node, prev, next) {
      if (!node || !prev) return;
      if (node.nodeType === 3) {
        if (node.nodeValue && node.nodeValue.indexOf(prev) >= 0) node.nodeValue = node.nodeValue.split(prev).join(next);
        return;
      }
      for (const attr of ['title', 'aria-label']) {
        const v = typeof node.getAttribute === 'function' ? node.getAttribute(attr) : null;
        if (v && typeof node.setAttribute === 'function' && v.indexOf(prev) >= 0) node.setAttribute(attr, v.split(prev).join(next));
      }
      for (const c of Array.from(node.childNodes || [])) stageTrackerSoakSwapText(c, prev, next);
    }

    /* ---- Merge gate (hivecommons/hive#15073) --------------------------------
       Pure helpers over the payload's merge_gate {state, reason,
       sweep_running, last_sweep_at, next_sweep_at, soak_until}: the
       pill word with its live detail, the
       plain-words sentence the leading glyph carries as tooltip + aria-label,
       and the glyph itself. Every row on the gate gets the glyph — a sweep
       on it now spins, a wait shows the clock — so two rows in the same
       state never differ. Countdowns tick in place (data-ham-until) from the
       cue age timer; no re-render. Run under node by
       stage_tracker_merge_gate_test.go. */
    // Pure: a stage number's merge-gate state when the payload has none.
    function stageTrackerMergeGateStateOf(item) {
      if (item && item.merge_gate && item.merge_gate.state) return String(item.merge_gate.state);
      const n = Number(item && item.stage) || 0;
      if (n === 60) return 'gate-pending';
      if (n === 80) return 'ready';
      if (n === STAGE_TRACKER_PRE_MERGE_SOAK) return 'soaking';
      if (n === 100) return 'merging';
      if (n >= STAGE_TRACKER_TERMINAL) return 'merged';
      return '';
    }
    // Pure: "42s" / "3m" / "1h05m" for a positive duration; '' otherwise.
    function stageTrackerShortLeft(ms) {
      if (!(ms > 0)) return '';
      const s = Math.ceil(ms / 1000);
      if (s < 60) return s + 's';
      const m = Math.ceil(s / 60);
      if (m < 60) return m + 'm';
      return Math.floor(m / 60) + 'h' + (m % 60 ? String(m % 60).padStart(2, '0') + 'm' : '');
    }
    // Pure: the gate's reason token in plain words — "CI running
    // (build-and-test)", "CI failed: lint"; '' for none. Pending is never
    // "red" (hivecommons/docs#512 read "CI is red (check-pending)").
    const STAGE_TRACKER_GATE_REASON_WORDS = {
      'check-pending': 'CI running', 'required-check-pending': 'CI running', 'check-failing': 'CI failed', 'required-check-failing': 'CI failed',
      'optional-check-failing': 'an optional check is red', conflicting: 'branch has conflicts', 'needs-rebase': 'needs a rebase', 'dco-missing': 'DCO sign-off missing',
    };
    // Pure: the 060 "Review passed" pill's detail from the lane's recorded
    // reason (stagelabels RouteHuman): "CI in progress" (checks pending),
    // "checks unreadable", "soak 30m remaining"; a gate token falls back to
    // its gate words; '' when there is no reason.
    function stageTrackerReviewPassedDetail(reason) {
      const raw = String(reason || '').trim();
      if (!raw) return '';
      const lower = raw.toLowerCase();
      if (/^(required-)?check-pending\b|^ci-unverified$|check\(s\) still running|^pending\b|-pending\b/.test(lower)) return 'CI in progress';
      if (/could not be read|unreadable|checks-unknown|^ci-unknown$/.test(lower)) return 'checks unreadable';
      const soak = /soak(?:ing)?\W*(?:remaining=)?(\d+(?:h\d+)?(?:m\d*)?(?:s)?)\s*(?:remaining)?/.exec(lower);
      if (soak) return 'soak ' + soak[1].replace(/(\d+m)0s$/, '$1').replace(/(\d+h)0m$/, '$1') + ' remaining';
      return stageTrackerGateReasonText(raw);
    }
    function stageTrackerGateReasonText(reason) {
      const raw = String(reason || '').trim();
      if (!raw) return '';
      const i = raw.indexOf(':');
      const slug = (i >= 0 ? raw.slice(0, i) : raw).replace(/\(.*$/, '');
      const detail = i >= 0 ? raw.slice(i + 1).replace(/\(.*$/, '') : '';
      const words = STAGE_TRACKER_GATE_REASON_WORDS[slug];
      if (!words) return raw;
      if (!detail) return words;
      return /failed$/.test(words) ? words + ': ' + detail : words + ' (' + detail + ')';
    }
    // Pure: "open PR #15090 covers it · at 060-reviewed" from an issue row's
    // lane reason ("open PR #15090 covers it (PR at 060-reviewed)"); '' for
    // any other reason. The lane reason is the issue's, never a gate token,
    // so it must not be read as one (hivecommons/hive#15084 regression).
    const STAGE_TRACKER_COVER_REASON_RE = /^open PR #(\d+) covers it(?: \(PR at ([^)]*)\))?$/i;
    // Stage → operator phrase, mirrored from stageTrackerStagePhrase
    // (stage_tracker_vocabulary.go): every string the page renders names a
    // stage by its chevron's words, never by a code ("060 reviewed").
    const STAGE_TRACKER_STAGE_PHRASE = { 10: 'actionable', 15: 'waiting for triage', 17: 'waiting for the author to confirm the gap (prior art found)', 18: 'open for discussion', 20: 'claimed', 30: 'a PR in progress', 40: 'covered by a PR', 45: 'waiting for a human decision', 50: 'in CI / review', 60: 'review passed · waiting for merge admission', 70: 'being remediated by hive', 71: 'waiting for its author', 72: 'returned to the contributor', 74: 'adopted by hive', 80: 'at the merge queue', 85: 'waiting for a human decision', 90: 'ready for human merge', 95: 'soaking before merge', 100: 'in the merge queue' };
    // Pure: a stage's name in plain words for cues and tooltips — its short
    // word when the stages table has one, else its label with the lane's
    // "stage/060-" slug prefix dropped and the slug humanised ("Reviewed").
    // Minimal local fix for "fell back to stage/060-reviewed"
    // (hivecommons/docs#512); the copy sweep retires stage slugs globally.
    function stageTrackerStageName(st) {
      if (!st) return '';
      if (st.short) return String(st.short);
      const label = String(st.label || '').trim();
      const m = /^(?:stage\/)?\d{3}-(.+)$/.exec(label);
      if (!m) return label;
      const words = m[1].replace(/[-_]+/g, ' ');
      return words.charAt(0).toUpperCase() + words.slice(1);
    }
    // Pure: a stage code as the lane spells it ("060-reviewed", "stage/060-reviewed") → its phrase; the input when unknown.
    function stageTrackerStagePhrase(code) {
      const m = /^(?:stage\/)?(\d{3})(?:[- ][a-z-]+)?$/i.exec(String(code || '').trim());
      const n = m ? Number(m[1]) : Number(code);
      return STAGE_TRACKER_STAGE_PHRASE[n] || String(code || '');
    }
    function stageTrackerCoverReasonText(item) {
      const m = STAGE_TRACKER_COVER_REASON_RE.exec(String((item && item.reason) || '').trim());
      if (!m) return '';
      return 'open PR #' + m[1] + ' covers it' + (m[2] ? ' · its PR is ' + stageTrackerStagePhrase(m[2]) : '');
    }
