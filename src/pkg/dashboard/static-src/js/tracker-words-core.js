    function stageTrackerHumanMergeReasonWord(item) {
      const code = String((item && item.human_merge_reason) || '').trim();
      if (!code) return '';
      return STAGE_TRACKER_HUMAN_MERGE_REASON_WORD[code] || code.replace(/-/g, ' ');
    }
    function stageTrackerManualMergeWord(item) {
      const approver = String((item && item.human_approver) || '').trim();
      const why = stageTrackerHumanMergeReasonWord(item);
      const code = String((item && item.human_merge_reason) || '').trim();
      const lead = code === STAGE_TRACKER_BREAKING_CHANGE_CODE ? STAGE_TRACKER_READY_FOR_HUMAN_MERGE_WORD : STAGE_TRACKER_MANUAL_MERGE_WORD;
      return lead + (why ? ' · ' + why : '') + (approver ? ' · approved by @' + approver : '');
    }
    // The plain 090 word (no manual-merge rule): the stage's short word
    // plus the reason, "Ready for human merge · untrusted author".
    function stageTrackerReadyForHumanWord(item, fallback) {
      const why = stageTrackerHumanMergeReasonWord(item);
      return why ? fallback + ' · ' + why : '';
    }
    // 085 under hive:unauthorized (payload unauthorized_step, e.g. "approve
    // workflow runs"): the hive's GitHub App lacks the permission for that
    // step, so the lit chevron names the human step owed instead of the
    // generic "Needs human decision" (hivecommons/hive#14589).
    const STAGE_TRACKER_HUMAN_GATED = 85;
    // 074 Adopted by hive: the original of a supersede-mode adoption has
    // left the merge gate (its question is answered on the superseding
    // PR), so it renders in the CI/Review column with the adoptee named —
    // never "Needs human decision" (hivecommons/hive#14975 → #14980).
    const STAGE_TRACKER_ADOPTED_BY_HIVE = 74;
    // adopted_by_state (hivecommons/hive#15052): "closed" — the copy was
    // closed unmerged and the hive is re-adopting; "closed-twice" — the
    // loop guard parked the PR for a person.
    function stageTrackerAdoptedWord(item) {
      const by = Number(item && item.adopted_by) || 0;
      if (by <= 0) return '';
      const state = String((item && item.adopted_by_state) || '');
      if (state === 'closed') return 'Adopted → #' + by + ' (closed) · recovering';
      if (state === 'closed-twice') return 'Adopted → #' + by + ' (closed twice) · needs a person';
      if (state === 'copy-failed') return 'Adopted → #' + by + ' (copy failed) · reopened, needs a person';
      // hivecommons/hive#15307: one label while the fixer works (#15416 rule).
      if (state === 'resolving-conflicts') return 'Adopting · fixer resolving conflicts';
      return 'Adopted → #' + by;
    }
    // "Waiting for @clubanderson · rerun shared ci on GitHub": the person
    // owed the step is named when the author is one (a hive / bot / clanker
    // author cannot grant the permission; a maintainer is asked instead).
    const STAGE_TRACKER_UNAUTHORIZED_WORD = 'Waiting for';
    const STAGE_TRACKER_UNAUTHORIZED_WHERE = 'on GitHub';
    function stageTrackerUnauthorizedWho(item) {
      // An issue row drawn on its one covering PR names that PR's author.
      const linked = item && item.via_pr && Array.isArray(item.linked_prs) ? item.linked_prs.filter(lp => lp && String(lp.unauthorized_step || '').trim()) : [];
      const src = linked.length === 1 ? linked[0] : item;
      const author = String((src && src.author) || '').trim().replace(/^@/, '');
      const kind = String((src && src.author_kind) || '');
      if (author && kind !== 'hive' && kind !== 'bot' && kind !== 'clanker') return '@' + author;
      return 'a maintainer';
    }
    function stageTrackerUnauthorizedWord(item) {
      const step = String((item && item.unauthorized_step) || '').trim();
      return step ? STAGE_TRACKER_UNAUTHORIZED_WORD + ' ' + stageTrackerUnauthorizedWho(item) + ' · ' + step + ' ' + STAGE_TRACKER_UNAUTHORIZED_WHERE : '';
    }
    // A PR parked at 085 because a person has to act ON THE PR (rerun CI,
    // approve workflow runs, resolve a permission, answer review findings
    // or red / running checks still open on its head) is not queued,
    // merging or merge-ready: it lights its REAL stage, CI / Review — the
    // CI track while checks run or are red / unknown, the Review track
    // while the verdict is pending — never Merge queue and never PR in
    // progress; the gate is the needs-human pill (hivecommons/hive#17327,
    // #17453). Merge queue is only for rows actually queued / merging /
    // merged, or a merge-ready PR (review approved, CI green on this head)
    // parked on a merge decision. A bare 085 with no track evidence keeps
    // the gate: the person decides there (hive#14821). Hive's own #16524
    // read "Awaiting human: rerun shared ci" under Merge queue with CI
    // unknown and review findings open; #17442 read "Needs human ·
    // decision" under PR in progress while CI ran. Mirrors
    // stageTrackerPersonActsOnPR in Go.
    function stageTrackerPersonActsOnPR(item) {
      if (!item || (item.via_pr ? 'pr' : item.kind) !== 'pr' || Number(item.stage) !== STAGE_TRACKER_HUMAN_GATED) return false;
      if (item.merge_gate && item.merge_gate.state) return false;
      if (item.merge_train && item.merge_train.state) return false;
      const onHead = a => !!a && (!a.head || !item.head || String(a.head) === String(item.head));
      const review = onHead(item.review_activity) ? item.review_activity : null;
      const ci = onHead(item.ci_activity) ? item.ci_activity : null;
      const mergeReady = !!(review && review.state === 'approved' && ci && ci.state === 'passing');
      if (String(item.unauthorized_step || '').trim()) return !mergeReady;
      return !!((review && review.state !== 'approved') || (ci && ci.state !== 'passing'));
    }
    // A parked issue with a structured blocker (item.blocker, #15099) reads
    // "Blocked · App lacks workflows permission", never "Needs human
    // decision": nobody is being asked to decide, the hive cannot act.
    const STAGE_TRACKER_BLOCKED_WORD = 'Blocked';
    function stageTrackerBlockerWord(item) {
      const b = item && item.blocker;
      const short = String((b && b.short) || '').trim();
      return short ? STAGE_TRACKER_BLOCKED_WORD + ' · ' + short : '';
    }
    // Why a person is needed, in a few words, for the row itself to say
    // (hivecommons/docs#612, rationguard#480: "it's not clear reading the
    // row why a human is needed"). The structured blocker's short text
    // first; else the server's reason key (stage_actor.human_reason, the
    // human-merge reason, the clause after "—" in stage_actor.why) through
    // a small map of known reasons; else that clause's first sentence.
    const STAGE_TRACKER_NEEDS_HUMAN_SHORT = {
      'workflow path': 'edits CI workflows',
      'hive signoff attribution': 'a commit is signed by the hive bot',
      'high-risk review': 'high-risk review',
      'optional check failing': 'optional check failing',
      'capability:workflows-permission': 'Workflow push permission blocked',
    };
    const STAGE_TRACKER_NEEDS_HUMAN_SHORT_MAX = 48;
    const STAGE_TRACKER_NEEDS_HUMAN_WORD = 'Needs human';
    function stageTrackerNeedsHumanShort(item) {
      if (!item) return '';
      const b = item.blocker;
      if (b && String(b.short || '').trim()) return String(b.short).trim();
      if (b && STAGE_TRACKER_NEEDS_HUMAN_SHORT[String(b.kind || '').trim()]) return STAGE_TRACKER_NEEDS_HUMAN_SHORT[String(b.kind || '').trim()];
      const sa = item.stage_actor || {};
      const afterDash = s => { const t = String(s || ''); const i = t.indexOf(' — '); return i >= 0 ? t.slice(i + 3) : ''; };
      const keys = [sa.human_reason, item.human_merge_reason, afterDash(sa.why), afterDash(item.caption), item.reason];
      for (const k of keys) {
        const key = String(k || '').replace(/\s+/g, ' ').trim().toLowerCase();
        if (key && STAGE_TRACKER_NEEDS_HUMAN_SHORT[key]) return STAGE_TRACKER_NEEDS_HUMAN_SHORT[key];
      }
      const clause = String(afterDash(sa.why) || sa.human_reason || '').replace(/\s+/g, ' ').trim().split(/[;.](?:\s|$)/)[0].trim();
      if (!clause) return '';
      return clause.length > STAGE_TRACKER_NEEDS_HUMAN_SHORT_MAX ? clause.slice(0, STAGE_TRACKER_NEEDS_HUMAN_SHORT_MAX - 1).replace(/\s+\S*$/, '') + '…' : clause;
    }
    // The one needs-human label: exactly "Needs human", never a second
    // variant with the reason glued on. '' when no short reason is known
    // (the plain stage word stands). The reason rides the pill's hover and
    // the row's detail line instead.
    function stageTrackerNeedsHumanWord(item) {
      return stageTrackerNeedsHumanShort(item) ? STAGE_TRACKER_NEEDS_HUMAN_WORD : '';
    }
    // A decomposed parent at 010 (server `open_children` > 0, hive#16481)
    // reads "Tracking · 3/4" (children known) or "Tracking · 1 open child",
    // never "Actionable": the scanner leaves it to its children, so the
    // row is not a stuck unclaimed issue.
    const STAGE_TRACKER_TRACKING_WORD = 'Tracking';
    function stageTrackerTrackingWord(item) {
      const open = Number(item && item.open_children) || 0;
      if (!(open > 0) || !item || item.kind !== 'issue') return '';
      const c = item.children;
      if (c && Number(c.total) > 0) return STAGE_TRACKER_TRACKING_WORD + ' · ' + (Number(c.completed) || 0) + '/' + Number(c.total);
      return STAGE_TRACKER_TRACKING_WORD + ' · ' + open + ' open child' + (open === 1 ? '' : 'ren');
    }
    // ONE word for an open row, shared by the strip and the headline:
    // "Open" or "Open · <qualifier>". A stage/005-excluded item is ordinary
    // open work that happens not to be on the ladder, so it reads through
    // the same helper as every other open row and never as "Out of the
    // pipeline" (operator directive, 2026-12-21). The qualifier is the
    // item's own exclusion reason in the board's existing vocabulary
    // (hold / blocked / umbrella / tracker / filtered / held for a person /
    // open for discussion), so the reason stays visible in the row word.
    function stageTrackerOpenQualifier(item) {
      if (!item) return '';
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      const reason = String(item.reason || '').trim();
      const lower = reason.toLowerCase();
      if (mods.indexOf('hold') >= 0 || lower.indexOf('held:') === 0) return 'hold';
      if (mods.indexOf('blocked') >= 0 || lower.indexOf('blocked') === 0) return 'blocked';
      if (item.umbrella) return 'umbrella';
      if (item.is_tracker) return 'tracker';
      if (lower.indexOf('standing meta issue') === 0) return 'tracker';
      if (lower.indexOf('decided; remaining work held for a person') === 0) return 'held for a person';
      if (lower.indexOf('open for discussion') === 0) return 'open for discussion';
      // An RFC / proposal the filter sidelined keeps the board's own word
      // for a discussion issue (stage 018's word) rather than "filtered".
      const labels = (Array.isArray(item.labels) ? item.labels : []).map(l => String(l).toLowerCase());
      if (labels.indexOf('proposal') >= 0 || labels.indexOf('kind/design') >= 0 || labels.indexOf('architecture discussion') >= 0 || /^\s*(?:\[rfc\]|rfc:)/i.test(String(item.title || ''))) return 'open for discussion';
      if (lower.indexOf('outside the pipeline:') === 0) {
        const bucket = reason.slice(reason.indexOf(':') + 1).trim().replace(/[_-]+/g, ' ');
        return bucket || 'filtered';
      }
      return '';
    }
    function stageTrackerOpenWord(item) {
      const q = typeof stageTrackerOpenQualifier === 'function' ? stageTrackerOpenQualifier(item) : '';
      return q ? 'Open · ' + q : 'Open';
    }
    // Issue-slot placeholders for a closing reference whose title the server
    // could not resolve (the issue is closed and unreadable, or of unknown state).
    const STAGE_TRACKER_CLOSED_ISSUE_TITLE = '(closed issue)';
    const STAGE_TRACKER_UNTITLED_ISSUE = '(title unavailable)';
    // linked_issues[].via values that mark a reference link (`Refs #N`, a
    // `(#N, part 1)` title, a first-paragraph mention) rather than a
    // closing one; the issue slot draws these under a "refs" chip.
    const STAGE_TRACKER_SOFT_LINK_VIAS = ['refs', 'title', 'mention'];
    const STAGE_TRACKER_SOFT_LINK_TIP = 'Referenced by the PR (Refs #N / title), not closed by it';
    // Where an issue parked on 045 (or a pre-045 085) lights: Actionable, the issue side.
    const STAGE_TRACKER_ISSUE_DECISION_COLUMN = 10;
    // 015 triage-needed: actionable but no maintainer has looked at it yet.
    // It lights the Actionable column too, with its own word; a maintainer's
    // move. The Open column is untouched by it.
    const STAGE_TRACKER_TRIAGE_NEEDED = 15;
    // 017 possible-existing: the prior-art gate parked the issue on its
    // author (hivecommons/hive#13575). Lights Actionable with its own word.
    const STAGE_TRACKER_POSSIBLY_EXISTS = 17;
    // 018 open-for-discussion: an unclaimed proposal / design issue
    // (hivecommons/hive#17150). Lights Actionable with its own word; no
    // agent work is queued on it, anyone may claim it.
    const STAGE_TRACKER_OPEN_FOR_DISCUSSION = 18;
    // Stages that share a column (or a detour word) and what the lit chevron says.
    const STAGE_TRACKER_PRE_MERGE_SOAK = 95;
    // Merge-gate pill vocabulary (hivecommons/hive#15073), one word per
    // stage sharing the Merge gate column, in pipeline order:
    //   060 Review passed        — approved, not yet admitted: the pill
    //                              carries the lane's recorded reason ("CI in
    //                              progress", "checks unreadable", "soak 30m
    //                              remaining"); drawn in CI / Review, since it
    //                              can still regress to 070
    //   080 Queued for merge     — green and approved; waiting for hive's
    //                              merge pass: "next pass in 42s"
    //   095 Soaking              — admitted; the soak window runs: "7m left"
    //   100 Merging              — admitted and soaked; the merge is being
    //                              attempted (GitHub merge queue / tide)
    //   110 Merged               — the ✓ cap
    // stageTrackerMergeGateWordHtml adds the live detail; the leading glyph
    // (stageTrackerGateCueHtml) says the same in a tooltip + aria-label.
    // STAGE_TRACKER_ACTIVE_WORD repeats the words literally (fixtures lift
    // it alone); stage_tracker_merge_gate_test.go pins the two equal.
    // One word for every "nothing left but the merge itself" state
    // (hivecommons/hive#16653): 080, a merge-train seat, a recorded
    // approval and a retryable refusal all read "Queued for merge · <why
    // not yet>" so three adjacent approved rows do not read three ways.
    // Spelled out in each table (tests lift the lines one at a time);
    // Go's stageTrackerQueuedForMergeWord is the same string.
    const STAGE_TRACKER_MERGE_GATE_WORD = { 'gate-pending': 'Review passed', ready: 'Queued for merge', soaking: 'Soaking', merging: 'Merging', merged: 'Merged', 'merge-failed': 'Merge failed' };
    // merge_gate.merge_path (the merge call's issuer) in words (#15245).
    // A merge call (or a sweep's pass on a soaked PR) older than this says
    // "waiting for GitHub…" rather than spinning without a reason (#15808).
    const STAGE_TRACKER_MERGING_SLOW_MS = 60000;
    const STAGE_TRACKER_MERGE_PATH_WORDS = { sweep: 'automerge sweep', dashboard: 'maintainer merge from the dashboard', relay: 'hive-merge relay', forge: 'forge adapter', queue: 'merge queue' };
    const STAGE_TRACKER_MERGE_FAILED_SHORT_MAX = 60;
    const STAGE_TRACKER_ACTIVE_WORD = { 15: 'Triage needed', 17: 'Possibly exists', 18: 'Open for discussion', 60: 'Review passed', 80: 'Queued for merge', 95: 'Soaking', 100: 'Merging', 45: 'Needs human decision', 85: 'Needs human decision' };
    // Whose move it is on each lit chevron: 'author' = the PR's author kind,
    // 'claimant' = the live claim holder's kind; Open and Actionable carry none.
    const STAGE_TRACKER_ACTOR = { 15: 'human', 17: 'human', 18: 'human', 20: 'claimant', 30: 'author', 40: 'author', 45: 'human', 50: 'hive', 60: 'hive', 70: 'author', 71: 'author', 72: 'author', 74: 'hive', 80: 'hive', 85: 'human', 90: 'human', 95: 'hive', 100: 'hive' };
    const STAGE_TRACKER_TERMINAL = 110;
    // Motion bucket of the lit chevron: only a step the hive is acting on
    // ('active', gentle pulse) or one waiting on a person ('needs-human',
    // slower amber→red breathe) animates; every other lit step is 'static'.
    // Open, Open · hold and Claimed never move — motion draws the eye to
    // what is running or needs a hand, not to what is merely waiting.
    //
    //   bucket       | stages / conditions (first match wins, top to bottom)
    //   -------------+------------------------------------------------------------
    //   static       | any `hold` modifier (Open · hold); 110 Merged (✓ cap)
    //   needs-human  | modifiers stalled, blocked, needs-human, needs-decision,
    //                | needs-triage
    //   active       | 030 PR in progress / 040 Covered by PR when the author is
    //                | hive or clanker (an agent is working the PR)
    //   static       | 030 / 040 with a human (or unknown) author
    //   needs-human  | 015 Triage needed, 045 Needs decision (issue), 071 Needs
    //                | author, 072 Returned to contributor, 085 Needs decision
    //                | (PR), 090 Ready for human merge
    //   active       | 050 CI / Review pending, 060 Reviewed, 070 Fixing,
    //                | 074 Adopted by hive, 080 Merge gate, 095 Pre-merge soak,
    //                | 100 Merge queue
    //   static       | 000 Open, 010 Actionable, 020 Claimed, and any stage not
    //                | listed above (default)
    const STAGE_TRACKER_MOTION_STATIC = 'static';
    const STAGE_TRACKER_MOTION_ACTIVE = 'active';
    const STAGE_TRACKER_MOTION_HUMAN = 'needs-human';
    const STAGE_TRACKER_MOTION_BY_STAGE = {
      15: STAGE_TRACKER_MOTION_HUMAN, 45: STAGE_TRACKER_MOTION_HUMAN, 71: STAGE_TRACKER_MOTION_HUMAN, 72: STAGE_TRACKER_MOTION_HUMAN, 85: STAGE_TRACKER_MOTION_HUMAN, 90: STAGE_TRACKER_MOTION_HUMAN,
      50: STAGE_TRACKER_MOTION_ACTIVE, 60: STAGE_TRACKER_MOTION_ACTIVE, 70: STAGE_TRACKER_MOTION_ACTIVE, 74: STAGE_TRACKER_MOTION_ACTIVE, 80: STAGE_TRACKER_MOTION_ACTIVE, 95: STAGE_TRACKER_MOTION_ACTIVE, 100: STAGE_TRACKER_MOTION_ACTIVE,
    };
    const STAGE_TRACKER_MOTION_AUTHOR_STAGES = [30, 40];
    const STAGE_TRACKER_MOTION_HUMAN_MODS = ['stalled', 'blocked', 'needs-human', 'needs-decision', 'needs-triage', 'unauthorized'];
    /* ---- merge train (hivecommons/hive#15117) ------------------------------
       Pure helpers; stage_tracker_merge_train_ui_test.go runs them under node.
       A PR's merge_train names its train (id, state, front, position/size,
       the PRs ahead, the overlapping files). The pill wording is the state's,
       the rows of one train are drawn contiguous in merge order under one
       header, and the tooltip lists the queue. */
    const STAGE_TRACKER_TRAIN_STATE_FRONT = 'front';
    const STAGE_TRACKER_TRAIN_STATE_QUEUED = 'queued-behind';
    const STAGE_TRACKER_TRAIN_STATE_REBASING = 'rebasing';
    const STAGE_TRACKER_TRAIN_STATE_EXHAUSTED = 'rebase-exhausted';
    // The merge-queue icon: a "merge" traffic sign (US W4-1) — an up arrow
    // with a second lane curving in from the lower right and joining the
    // shaft mid-height (14px, currentColor). The owner read the old ⛓ as a
    // scribble and the railcar that replaced it as a tram front
    // (hivecommons/hive#17459). One path for the Merge queue column header,
    // the 080 chevron, the train header chip and the queue popover, so the
    // picture means the same thing everywhere.
    const STAGE_TRACKER_TRAIN_ICON_PATH = '<path stroke-width="2" d="M6 14.5V3M3 6l3-3 3 3M13 14.5c0-3.8-3.4-4.6-7-6.5"/>';
    const STAGE_TRACKER_TRAIN_ICON_TITLE = 'Merge queue';
    // Pure: the inline-SVG merge sign with its "Merge queue" hover.
    function stageTrackerTrainIconHtml(cls, title) {
      const label = title || STAGE_TRACKER_TRAIN_ICON_TITLE;
      return `<svg class="${esc(cls || 'ham-train-icon')}" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" role="img" aria-label="${esc(label)}"><title>${esc(label)}</title>${STAGE_TRACKER_TRAIN_ICON_PATH}</svg>`;
    }
    // Pure: ordinal place words — "1st", "2nd", "3rd", "4th", "11th",
    // "21st" (the queue word: "Queued for merge · 1st of 3").
    // Every merge_train / merge_gate train state in words. A slug reaches a
    // chip only through this table (or stageTrackerTrainWord), never raw:
    // hive's own #15406 once read "front" (hivecommons/hive#15395).
    // Both queue states read "Queued for merge" — the same word as a
    // queued PR off a train (hivecommons/hive#16653); the place ("· 1st of
    // 3", "· 2nd of 3") is what tells them apart — the owner could not
    // parse "queued-behind".
    const STAGE_TRACKER_TRAIN_STATE_WORD = { front: 'Queued for merge', 'queued-behind': 'Queued for merge', rebasing: 'Rebasing', 'rebase-exhausted': 'Needs human decision', 'duplicate-of': 'Duplicate of' };
    // The plain-language merge-train state the row's stage area shows beside
    // its rail (#15117's states, carried as merge_train.state from the
    // prstage.MergeTrainState* constants). One phrase per state, so the words
    // cannot drift. Only the states of a row that RIDES a train are keyed:
    // duplicate-of, claim-conflict and admitted hold a PR OUT of the train
    // (the server nils merge_train and carries the state on merge_gate or the
    // overlap hint instead — stageTrackerApplyMergeTrain), so those rows wear
    // no rail and no state chip; the gate pill, the claim-conflict caption
    // and the overlap badge already say those states in words. The Go test
    // TestMergeTrainStatePhraseTableIsComplete walks the prstage constants
    // against both halves of that rule.
    const STAGE_TRACKER_TRAIN_STATE_PHRASE = {
      'front': 'merge train · front',
      'queued-behind': 'merge train · rebase possible',
      'rebasing': 'merge train · rebasing',
      'rebase-exhausted': 'merge train · rebase failed · needs a person',
    };
    // States a person must resolve: the chip draws in the error colour so it
    // reads as an ask, not a status.
    const STAGE_TRACKER_TRAIN_STATE_PERSON = { 'rebase-exhausted': true };
    // merge_gate.state of a PR the queue holds because another open PR
    // fixes the same issue: "duplicate-of:15402" (merge_gate.duplicate_of
    // / duplicate_issue carry the numbers).
    const STAGE_TRACKER_GATE_DUPLICATE_PREFIX = 'duplicate-of:';
    // merge_gate.state of a PR the queue holds because an open PR in
    // another lane claims the same issue and nobody has decided which
    // lands (hivecommons/hive#15810): "claim-conflict:15793".
    const STAGE_TRACKER_GATE_CLAIM_CONFLICT_PREFIX = 'claim-conflict:';
    // Pure: the other claimant of a "claim-conflict:<n>" gate state; 0 for
    // any other state.
    function stageTrackerGateClaimConflictOf(state) {
      state = String(state || '');
      return state.indexOf(STAGE_TRACKER_GATE_CLAIM_CONFLICT_PREFIX) === 0 ? Number(state.slice(STAGE_TRACKER_GATE_CLAIM_CONFLICT_PREFIX.length)) || 0 : 0;
    }
    // Pure: the PR number a "duplicate-of:<n>" gate state yields to; 0 for
    // any other state.
    function stageTrackerGateDuplicateOf(state) {
      state = String(state || '');
      return state.indexOf(STAGE_TRACKER_GATE_DUPLICATE_PREFIX) === 0 ? Number(state.slice(STAGE_TRACKER_GATE_DUPLICATE_PREFIX.length)) || 0 : 0;
    }
    // Pure: the pill word for any merge_gate.state — the gate table, then
    // the train table, then the slug spelled out ("merge-failed" → "Merge
    // failed") so an unmapped state still never shows as a slug.
    function stageTrackerMergeGateStateWord(state) {
      state = String(state || '');
      if (STAGE_TRACKER_MERGE_GATE_WORD[state]) return STAGE_TRACKER_MERGE_GATE_WORD[state];
      const dup = stageTrackerGateDuplicateOf(state);
      if (dup) return STAGE_TRACKER_TRAIN_STATE_WORD['duplicate-of'] + ' #' + dup;
      // Inline prefix read (hivecommons/hive#15810): this function is
      // lifted alone into node by the Go tests.
      if (state.indexOf('claim-conflict:') === 0) {
        const conflict = Number(state.slice('claim-conflict:'.length)) || 0;
        if (conflict) return 'Held · duplicate of #' + conflict + ' · needs decision';
      }
      if (STAGE_TRACKER_TRAIN_STATE_WORD[state]) return STAGE_TRACKER_TRAIN_STATE_WORD[state];
      const plain = state.replace(/[-_]+/g, ' ').trim();
      return plain ? plain.charAt(0).toUpperCase() + plain.slice(1) : '';
    }
    function stageTrackerTrain(item) {
      const mt = item && item.merge_train;
      return mt && typeof mt === 'object' && mt.state ? mt : null;
    }
    // Pure: why a PR at stage, with reason, is somebody's to repair right
    // now — '' when nothing is. Mirrors stageTrackerTrainUnderRepair in
    // Go (the rule that seats a PR in, or drops it from, its merge train)
    // so the chevron column and train membership read one predicate: a
    // PR being fixed (070), waiting on its author (071) or contributor
    // (072), freshly adopted (074), parked on a decision (085), or whose
    // required checks are red rides no train; all but the decision park
    // light CI / Review whatever the gate or the planner last recorded.
    const STAGE_TRACKER_REPAIR_STAGE_WHY = { 70: 'fixing', 71: 'needs-author', 72: 'returned-to-contributor', 74: 'adopted-by-hive', 85: 'needs-decision' };
    function stageTrackerUnderRepair(stage, reason) {
      const why = STAGE_TRACKER_REPAIR_STAGE_WHY[Number(stage) || 0];
      if (why) return why;
      const lower = String(reason || '').trim().toLowerCase();
      if (lower.indexOf('required-check-failing:') === 0 || lower.indexOf('check-failing:') === 0 || lower === 'ci-red') return 'checks-failing';
      return '';
    }
    // The first merge-ready stage (080 awaiting merge admission). The
    // server seats no train member below it (a PR short of the queue
    // carries an `overlap` hint instead); the provisional words below are
    // the fallback for a payload that still does, so the chevron never
    // contradicts the caption.
    const STAGE_TRACKER_MERGE_READY = 80;
    // The blocker headline for a provisional train member, by stage —
    // the same words the stage column shows (stageTrackerShort in Go), so
    // the chevron and the caption name one blocker (hive's own #15577 read
    // "Queued for merge · 1st" while its caption said "check build-and-test
    // still running"). Keys below STAGE_TRACKER_MERGE_READY only.
    // 080 flagged provisional by the server (the slot is held ahead of
    // readiness) reads the pre-admission word, never "Queued for merge ·
    // queued 1st once ready" (hivecommons/hive#16653).
    const STAGE_TRACKER_PROVISIONAL_STAGE_WORD = { 10: 'Actionable', 20: 'Claimed', 30: 'PR in progress', 40: 'Covered by PR', 45: 'Needs human decision', 50: 'CI / Review', 60: 'Review passed', 70: 'Remediating', 71: 'Needs author', 72: 'Returned to contributor', 74: 'Adopted by hive', 80: 'Review passed' };
    // Pure: true when the row's queue slot is a forecast — the server says
    // so (merge_train.provisional), or, from an older server, the row's
    // own stage is short of the merge gate.
    function stageTrackerTrainProvisional(item) {
      const mt = stageTrackerTrain(item);
      if (!mt) return false;
      if (mt.provisional === true) return true;
      if (mt.provisional === false) return false;
      const stage = Number(item.stage) || 0;
      return stage > 0 && stage < STAGE_TRACKER_MERGE_READY;
    }
    // Pure: the provisional member's headline — its stage's blocker word.
    function stageTrackerTrainProvisionalHeadline(item) {
      const stage = Number(item && item.stage) || 0;
      // Guarded: test harnesses lift this function without the active-word table.
      const active = typeof STAGE_TRACKER_ACTIVE_WORD !== 'undefined' ? STAGE_TRACKER_ACTIVE_WORD[stage] : '';
      return STAGE_TRACKER_PROVISIONAL_STAGE_WORD[stage] || active || STAGE_TRACKER_PROVISIONAL_STAGE_WORD[50];
    }
    // Pure: the trailing slot words for a provisional member — "queued 1st
    // of 2 once ready" — never the headline. trains (the count of trains
    // on the page) adds the train tag when there is more than one.
    function stageTrackerTrainProvisionalSuffix(item, trains) {
      const mt = stageTrackerTrain(item);
      if (!mt) return '';
      const pos = mt.state === STAGE_TRACKER_TRAIN_STATE_FRONT ? 1 : (stageTrackerTrainPlace(mt).pos || 2);
      return 'queued ' + stageTrackerTrainOrdinalOfN(mt, pos) + ' once ready' + stageTrackerTrainTagSuffix(mt, trains);
    }
    // Pure: "1st of 2" — the place with the queue length, so two trains on
    // one page do not read as two "1st"s with nothing to tell them apart
    // (the owner's ask: "how are there 2 'merge queued 1st'?"). The bare
    // ordinal when the length is unknown.
    function stageTrackerTrainOrdinalOfN(mt, pos) {
      pos = Number(pos) || 0;
      const len = Math.max(stageTrackerTrainPlace(mt).len, pos);
      return stageTrackerOrdinal(pos) + (len >= 2 ? ' of ' + len : '');
    }
    // Pure: the short name that tells one train from another — the
    // basename of its first overlapping file ("main.go"), else its head
    // ("#15567"); '' with neither.
    function stageTrackerTrainTag(mt) {
      if (!mt) return '';
      const files = Array.isArray(mt.overlap_files) ? mt.overlap_files.filter(Boolean) : [];
      if (files.length) return String(files[0]).split('/').pop();
      const head = stageTrackerTrainPlace(mt).head;
      return head ? '#' + head : '';
    }
    // The chevron's train tag lead: "· train main.go".
    const STAGE_TRACKER_TRAIN_TAG_LEAD = 'train ';
    // Pure: " · train main.go" when more than one train is on the page
    // (trains is that count); '' for one train or none.
    function stageTrackerTrainTagSuffix(mt, trains) {
      if (!((Number(trains) || 0) > 1)) return '';
      const tag = stageTrackerTrainTag(mt);
      return tag ? ' · ' + STAGE_TRACKER_TRAIN_TAG_LEAD + tag : '';
    }
    // Pure: the hover sentence naming the train — "Train of 2 PRs
    // overlapping main.go; merges after #15567." ("merges first" at the
    // front); '' when the tag is not shown.
    function stageTrackerTrainTagTip(mt, trains) {
      if (!mt || !stageTrackerTrainTagSuffix(mt, trains)) return '';
      const p = stageTrackerTrainPlace(mt);
      const files = Array.isArray(mt.overlap_files) ? mt.overlap_files.filter(Boolean) : [];
      const over = files.length ? ' overlapping ' + files.map(f => String(f).split('/').pop()).join(', ') : '';
      const isFront = mt.state === STAGE_TRACKER_TRAIN_STATE_FRONT || p.pos === 1;
      const order = isFront ? 'merges first' : (p.head ? 'merges after #' + p.head : 'merges in turn');
      return 'Train of ' + Math.max(p.len, p.pos || 1) + ' PRs' + over + '; ' + order + '.';
    }
    // Pure: { count, index } over the page's row items — how many distinct
    // trains are drawn, and each train key's 0-based slot in order of
    // first appearance (the rail accent cycles on it). Entries may be
    // items or the grouped view's {item} / {group} wrappers.
    function stageTrackerTrainIndex(items) {
      const index = {};
      let count = 0;
      (items || []).forEach(e => {
        const it = e && e.item ? e.item : (e && e.group ? null : e);
        const k = it ? stageTrackerTrainKey(it) : '';
        if (k && index[k] === undefined) index[k] = count++;
      });
      return { count, index };
    }
    // How many rail accents cycle before repeating (.ham-train-k0..k3).
    const STAGE_TRACKER_TRAIN_ACCENTS = 4;
    // Pure: " ham-train-k2" for a train's accent slot; '' when unknown.
    function stageTrackerTrainAccentClass(idx) {
      return typeof idx === 'number' && idx >= 0 ? ' ham-train-k' + (idx % STAGE_TRACKER_TRAIN_ACCENTS) : '';
    }
    function stageTrackerOrdinal(n) {
      n = Number(n) || 0;
      const r100 = n % 100, r10 = n % 10;
      if (r100 >= 11 && r100 <= 13) return n + 'th';
      return n + (r10 === 1 ? 'st' : r10 === 2 ? 'nd' : r10 === 3 ? 'rd' : 'th');
    }
    // Pure: the train's head number / queue length / this row's position,
    // read from the queue facts (#15395) with the older front/size as the
    // fallback.
    function stageTrackerTrainPlace(mt) {
      return { head: Number(mt.head_number || mt.front) || 0, len: Number(mt.length || mt.size) || 0, pos: Number(mt.position) || 0 };
    }
    // The stalled chip's lead — "Merge queue · stalled — …". The popover
    // and the queue header strip it down to "stalled: …".
    const STAGE_TRACKER_TRAIN_STALLED_LEAD = 'Merge queue · stalled — ';
    // Why a stalled train's head is not moving, by merge_train.head_state
    // (mergeTrainHead* in Go) — short enough for a chevron. A head on a
    // person says what the person has to do (the owner's ask: "waiting on
    // #15425 (needs maintainer merge)"), not "waiting for a maintainer".
    const STAGE_TRACKER_TRAIN_HEAD_STALL_WORD = { 'needs-human': 'needs maintainer merge', ci: 'waiting for CI', soaking: 'soak overran', ready: 'waiting for the next merge pass', merging: 'merge call in flight', fixing: 'being remediated by its author', unknown: 'head not in this view' };
    // Pure: the short reason a stalled head is stuck — the head_state
    // table, a human-decision head told apart by its reason, else the
    // head's own plain-word reason cut at its first clause.
    function stageTrackerTrainStallWhy(mt) {
      const reason = String(mt.head_reason || '').replace(/[.;].*$/, '').trim();
      const state = String(mt.head_state || '');
      if (state === 'needs-human' && /decision/i.test(reason)) return 'needs a human decision';
      return STAGE_TRACKER_TRAIN_HEAD_STALL_WORD[state] || reason;
    }
    // Pure: "Merge queue · stalled — waiting on #15425 (needs maintainer
    // merge) · 1h 20m" for a member behind a head that has sat past
    // governor.merge_train_stall_warn_s; the head's own row reads "Merge
    // queue · stalled — needs maintainer merge · 1h 20m"; '' when not
    // stalled. The server decides stalled; the words say why and how long.
    function stageTrackerTrainStalledWord(mt) {
      if (!mt || !mt.stalled) return '';
      const p = stageTrackerTrainPlace(mt);
      const why = stageTrackerTrainStallWhy(mt);
      const dur = stageTrackerShortLeft((Number(mt.stalled_s) || 0) * 1000);
      const isHead = mt.state === STAGE_TRACKER_TRAIN_STATE_FRONT || p.pos === 1;
      const what = isHead ? (why || 'the head has not moved') : 'waiting on #' + p.head + (why ? ' (' + why + ')' : '');
      return STAGE_TRACKER_TRAIN_STALLED_LEAD + what + (dur ? ' · ' + dur : '');
    }
    // The chevron word for a train member ('' for a row not in a train).
    // The queued word is the place with the queue length — "Queued for merge
    // · 2nd of 3" — so it reads the same with the merge sweep on or off
    // (#15395); never the state slug, never "front" or "queued-behind",
    // and never '' for a state this table does not know: an unmapped slug
    // reads spelled out with the row's place ("Waiting for front · 3rd").
    // trains is the count of trains on the page: past one, the word ends
    // with the train's tag ("· train main.go") so two "1st"s tell apart.
    function stageTrackerTrainWord(item, trains) {
      const mt = stageTrackerTrain(item);
      if (!mt) return '';
      // A slot held ahead of readiness reads blocker first, slot second.
      if ((mt.state === STAGE_TRACKER_TRAIN_STATE_FRONT || mt.state === STAGE_TRACKER_TRAIN_STATE_QUEUED) && stageTrackerTrainProvisional(item)) return stageTrackerTrainProvisionalHeadline(item) + ' · ' + stageTrackerTrainProvisionalSuffix(item, trains);
      const stalled = stageTrackerTrainStalledWord(mt);
      if (stalled && (mt.state === STAGE_TRACKER_TRAIN_STATE_FRONT || mt.state === STAGE_TRACKER_TRAIN_STATE_QUEUED)) return stalled;
      const p = stageTrackerTrainPlace(mt);
      const tag = stageTrackerTrainTagSuffix(mt, trains);
      switch (mt.state) {
        case STAGE_TRACKER_TRAIN_STATE_FRONT: return STAGE_TRACKER_TRAIN_STATE_WORD[mt.state] + ' · ' + stageTrackerTrainOrdinalOfN(mt, 1) + tag;
        case STAGE_TRACKER_TRAIN_STATE_QUEUED: return STAGE_TRACKER_TRAIN_STATE_WORD[mt.state] + ' · ' + stageTrackerTrainOrdinalOfN(mt, p.pos || 2) + tag;
        case STAGE_TRACKER_TRAIN_STATE_REBASING: return 'Rebasing · attempt ' + (Number(mt.attempt) || 0) + '/' + (Number(mt.max_attempts) || 0);
        case STAGE_TRACKER_TRAIN_STATE_EXHAUSTED: return 'Needs human decision · rebase failed ' + (Number(mt.attempt) === 2 ? 'twice' : (Number(mt.attempt) || 0) + ' times');
      }
      const word = STAGE_TRACKER_TRAIN_STATE_WORD[mt.state] || stageTrackerMergeGateStateWord(mt.state) || STAGE_TRACKER_TRAIN_STATE_WORD[STAGE_TRACKER_TRAIN_STATE_QUEUED];
      return p.pos > 0 ? word + ' · ' + stageTrackerOrdinal(p.pos) : word;
    }
    // Pure: the state's plain phrase ("merge train · rebase possible"), ''
    // for a row that rides no train. Reads STAGE_TRACKER_TRAIN_STATE_PHRASE
    // and nothing else, so every surface that shows the state shows one set
    // of words.
    function stageTrackerTrainStatePhrase(mt) {
      if (!mt || !mt.state) return '';
      return STAGE_TRACKER_TRAIN_STATE_PHRASE[String(mt.state)] || '';
    }
    // The row's stage-area chip: the plain state as visible text, so
    // assistive tech reads it without a tooltip (the row's queue pill and
    // strip hover already carry the train's lines — a chip adds no second
    // hover), tinted by the rail accent and, for a state a person must
    // resolve, by the error colour. '' for a row not in a train.
    function stageTrackerTrainStateChipHtml(item) {
      const mt = stageTrackerTrain(item);
      const phrase = stageTrackerTrainStatePhrase(mt);
      if (!phrase) return '';
      const person = !!STAGE_TRACKER_TRAIN_STATE_PERSON[String(mt.state)];
      return `<span class="ham-badge ham-train-state${person ? ' ham-train-state-person' : ''}" data-ham-train-state="${esc(String(mt.state))}">${esc(phrase)}</span>`;
    }
    // Pure: the member's countdown target in ms (eta_at, else now+eta_s);
    // 0 with no estimate.
    function stageTrackerTrainEtaAt(mt, nowMs) {
      if (!mt) return 0;
      const at = mt.eta_at ? Date.parse(mt.eta_at) : 0;
      if (at > 0) return at;
      const s = Number(mt.eta_s) || 0;
      return s > 0 ? nowMs + s * 1000 : 0;
    }
    // Pure: the ETA words — "ETA ~25m (2 ahead · next pass in 40s)",
    // "running late — estimated ~25m, still waiting", or '' with no
    // estimate. Always a "~": an estimate, not a promise.
    function stageTrackerTrainEtaWords(mt, nowMs) {
      const at = stageTrackerTrainEtaAt(mt, nowMs);
      if (!(at > 0)) return '';
      const left = stageTrackerShortLeft(at - nowMs);
      const basis = String(mt.eta_basis || '').trim();
      if (mt.late) return 'Running late — estimated ~' + stageTrackerShortLeft((Number(mt.eta_s) || 0) * 1000) + ', still waiting' + (basis ? ' (' + basis + ')' : '') + '.';
      return 'ETA ' + (left ? '~' + left : 'any moment now') + (basis ? ' (' + basis + ')' : '') + '.';
    }
    // Pure: the queued row's hover — "2nd of 6 in the merge queue · behind
    // #15253 (soaking, 12m left) · ETA ~25m. Hive merges one at a time, in
    // order." / "1st of 6 in the merge queue · merges next · ETA ~4m." A
    // head on a person or CI has no estimate, so the hover names what the
    // head waits on instead. Never "front" or "queued-behind".
    function stageTrackerTrainQueueTip(mt, nowMs) {
      if (!mt) return '';
      nowMs = typeof nowMs === 'number' ? nowMs : Date.now();
      const p = stageTrackerTrainPlace(mt);
      const why = String(mt.head_reason || '').trim();
      const etaWords = stageTrackerTrainEtaWords(mt, nowMs).replace(/\.$/, '');
      const stalledFor = stageTrackerShortLeft((Number(mt.stalled_s) || 0) * 1000);
      const order = ' Hive merges one at a time, in order.';
      const first = mt.state === STAGE_TRACKER_TRAIN_STATE_FRONT || (p.pos === 1 && mt.state === STAGE_TRACKER_TRAIN_STATE_QUEUED);
      if (first) {
        let tip = stageTrackerOrdinal(1) + ' of ' + Math.max(p.len, 1) + ' in the merge queue · merges next' + (why ? ' (' + why + ')' : '');
        if (mt.stalled) tip += ' · stalled: it has not moved for ' + stalledFor;
        else if (etaWords) tip += ' · ' + etaWords;
        return tip + '.' + order;
      }
      let tip = stageTrackerOrdinal(p.pos || 2) + ' of ' + Math.max(p.len, p.pos || 2) + ' in the merge queue · behind #' + p.head + (why ? ' (' + why + ')' : '');
      if (mt.stalled) tip += ' · merge queue stalled: #' + p.head + ' has not moved for ' + stalledFor + (why ? ' — ' + why : '') + '; no estimate until it moves';
      else if (etaWords) tip += ' · ' + etaWords;
      else if (why) tip += ' · no estimate until #' + p.head + ' moves';
      return tip + '.' + order;
    }
    // One sentence of merge-train mechanics for every train hover.
    const STAGE_TRACKER_TRAIN_MECHANICS = 'Each one is rebased onto the base only after the PR ahead of it merges — it cannot be rebased before that. Only green, approved PRs (merge queue, 080+) are counted; a PR still at CI / Review is not in the train.';
    // The muted hover note on a PR the server took out of its merge train
    // while it is under repair (left_train: {why, note} — fixing, needs
    // author, needs decision, red checks). The row rides no train and
    // wears no ordinal; this line is the only trace.
    const STAGE_TRACKER_LEFT_TRAIN_NOTE = 'left the merge train while being fixed; rejoins when green';
    // Pure: the left-train note for a row, '' when it rides or never rode.
    function stageTrackerLeftTrainNote(item) {
      const lt = item && item.left_train;
      if (!lt || typeof lt !== 'object' || stageTrackerTrain(item)) return '';
      return String(lt.note || STAGE_TRACKER_LEFT_TRAIN_NOTE);
    }
    /* ---- overlap hint (a PR short of the merge queue) ---------------------
       The merge train is a merge-queue concept: only PRs at 080 and
       beyond ride one. A PR still at CI / Review whose files overlap
       another open PR's carries `overlap: {behind, with, files, note}`
       instead of `merge_train` — hive's own page once drew "merge train ·
       2 PRs · 1st: #15637" under two rows that both read CI / Review, and
       later "1st: #15741" over a CI / Review row while #15748 and #15755
       sat green at 080 behind it. The lane merges ready members first,
       so the row's lead chip stays in its own column and a small
       secondary train chip says where it joins: "train · joins behind
       #15748 when green" (hover: "overlaps #15748 (hive-merge.md) —
       joins the merge train behind it when green"), or, when no member
       of the train is ready, "train · 1st once green". No rail, no
       ordinal, no header. */
    // The secondary chip's lead word.
    const STAGE_TRACKER_OVERLAP_CHIP_LEAD = 'train · ';
    // Pure: the row's overlap hint, or null when it rides a train or
    // overlaps nothing.
    function stageTrackerOverlap(item) {
      const o = item && item.overlap;
      if (!o || typeof o !== 'object' || stageTrackerTrain(item)) return null;
      const withPRs = (Array.isArray(o.with) ? o.with : []).map(Number).filter(n => n > 0);
      if (!(Number(o.behind) > 0) && !withPRs.length) return null;
      return o;
    }
    // Pure: the chip's words — "train · joins behind #15748 when green"
    // (the ready front it joins behind), else "train · 1st once green"
    // (nobody in the train is ready; this one is provisionally first).
    function stageTrackerOverlapBadgeText(item) {
      const o = stageTrackerOverlap(item);
      if (!o) return '';
      // The server may pin the words (an admitted candidate reads "joins
      // behind #N next pass" — it is green already, hive#15825).
      if (o.badge) return String(o.badge);
      if (Number(o.behind) > 0) return STAGE_TRACKER_OVERLAP_CHIP_LEAD + 'joins behind #' + Number(o.behind) + ' when green';
      return STAGE_TRACKER_OVERLAP_CHIP_LEAD + '1st once green';
    }
    // Pure: the hover sentence — the server's note, else built from the
    // parts the same way.
    function stageTrackerOverlapTip(item) {
      const o = stageTrackerOverlap(item);
      if (!o) return '';
      if (o.note) return String(o.note);
      const files = (Array.isArray(o.files) ? o.files : []).filter(Boolean);
      const paren = files.length ? ' (' + files.join(', ') + ')' : '';
      if (Number(o.behind) > 0) return 'overlaps #' + Number(o.behind) + paren + ' — joins the merge train behind it when green';
      const withPRs = (Array.isArray(o.with) ? o.with : []).map(Number).filter(n => n > 0);
      return 'overlaps ' + withPRs.map(n => '#' + n).join(', ') + paren + ' — no member of the train is merge-ready yet; provisionally 1st, merges ahead of ' + (withPRs.length > 1 ? 'them' : 'it') + ' if it is green first';
    }
    // Pure: the gray lineage pill for a PR the merge train ejected
    // (hive#15825): `left_train.badge` ("left merge train · pushed 3m
    // ago"); the hover carries the why ("left the merge train — new push,
    // CI re-running after push"). '' when the row rides a train or the
    // server sent no lineage.
    function stageTrackerLeftTrainBadgeText(item) {
      const lt = item && item.left_train;
      if (!lt || typeof lt !== 'object' || stageTrackerTrain(item)) return '';
      return String(lt.badge || '');
    }
    // Pure: the muted badge beside the row's chips; '' without a hint.
    function stageTrackerOverlapBadgeHtml(item) {
      const text = stageTrackerOverlapBadgeText(item);
      if (!text) {
        const left = stageTrackerLeftTrainBadgeText(item);
        if (!left) return '';
        const leftTip = 'Merge train: ' + stageTrackerLeftTrainNote(item);
        return `<span class="ham-badge ham-badge-overlap" title="${esc(leftTip)}" aria-label="${esc(leftTip)}">${esc(left)}</span>`;
      }
      const tip = 'Not in the merge queue yet: ' + stageTrackerOverlapTip(item);
      return `<span class="ham-badge ham-badge-overlap" title="${esc(tip)}" aria-label="${esc(tip)}">${esc(text)}</span>`;
    }

    /* ---- head overlap chip (the early comparison) -------------------------
       head_overlap is the EARLY view of the same collisions the merge train
       settles at the merge queue: every open PR whose head has been compared
       carries which other open PRs change the same code, its place in the
       train those relations form, and which merge will force it to rebase —
       before either PR reaches 080 (hivecommons/hive#26250, #26260). A PR
       that already rides a merge train, or carries the planner's overlap
       hint, has the queue's own words for the same collision, so the chip is
       for everyone else: "head train · 2nd of 3" (hover: the server's one
       line, "overlaps #12, #15; position 2 of 3 in merge train v6#12;
       merging #12 will require this PR to rebase"), or, when no relation
       groups it with another PR yet, "overlaps #12, #15". */
    // The chip's lead words, kept apart from the merge-queue train's own.
    const STAGE_TRACKER_HEAD_OVERLAP_CHIP_LEAD = 'head train · ';
    // Pure: the row's early head comparison, or null. A row riding a merge
    // train or carrying the planner's overlap hint keeps those words.
    function stageTrackerHeadOverlap(item) {
      const o = item && item.head_overlap;
      if (!o || typeof o !== 'object' || stageTrackerTrain(item) || stageTrackerOverlap(item)) return null;
      const withPRs = (Array.isArray(o.with) ? o.with : []).map(p => Number(p && p.number)).filter(n => n > 0);
      if (!withPRs.length && !o.train) return null;
      return o;
    }
    // Pure: the chip's words — "head train · 2nd of 3" (its place in the
    // early train), else "overlaps #12, #15" (related, but no relation of
    // the grouping level ties it into a train yet).
    function stageTrackerHeadOverlapBadgeText(item) {
      const o = stageTrackerHeadOverlap(item);
      if (!o) return '';
      const t = o.train;
      if (t && Number(t.size) >= 2 && Number(t.position) > 0) return STAGE_TRACKER_HEAD_OVERLAP_CHIP_LEAD + stageTrackerTrainOrdinalOfN({ size: Number(t.size) }, Number(t.position));
      const withPRs = (Array.isArray(o.with) ? o.with : []).map(p => Number(p && p.number)).filter(n => n > 0);
      return withPRs.length ? 'overlaps ' + withPRs.map(n => '#' + n).join(', ') : '';
    }
    // Pure: the hover sentence — the server's note, else built from the
    // parts the same way.
    function stageTrackerHeadOverlapTip(item) {
      const o = stageTrackerHeadOverlap(item);
      if (!o) return '';
      if (o.note) return String(o.note);
      const withPRs = (Array.isArray(o.with) ? o.with : []).map(p => Number(p && p.number)).filter(n => n > 0);
      const t = o.train;
      const parts = ['overlaps ' + withPRs.map(n => '#' + n).join(', ')];
      if (t && Number(t.size) >= 2 && Number(t.position) > 0) parts.push('position ' + Number(t.position) + ' of ' + Number(t.size) + ' in merge train ' + String(t.id || ''));
      return parts.join('; ');
    }
    // Pure: the muted badge beside the row's chips; '' without a comparison.
    function stageTrackerHeadOverlapBadgeHtml(item) {
      const text = stageTrackerHeadOverlapBadgeText(item);
      if (!text) return '';
      const tip = 'Not in the merge queue yet: ' + stageTrackerHeadOverlapTip(item);
      return `<span class="ham-badge ham-badge-overlap" title="${esc(tip)}" aria-label="${esc(tip)}">${esc(text)}</span>`;
    }
    // Tooltip lines: the queue ahead and the overlapping files — or, for a
    // PR that left its train, the one muted note — or, for a PR short of
    // the merge queue, the overlap hint.
    // header is true for the train header's own hover, which speaks for
    // the whole train rather than one member's slot.
    function stageTrackerTrainLines(item, header) {
      const mt = stageTrackerTrain(item);
      if (!mt) {
        const left = stageTrackerLeftTrainNote(item);
        if (left) return ['Merge train: ' + left];
        // Guarded: test harnesses lift this function on its own.
        const over = typeof stageTrackerOverlapTip === 'function' ? stageTrackerOverlapTip(item) : '';
        return over ? ['Not in the merge queue yet: ' + over] : [];
      }
      const ahead = Array.isArray(mt.ahead) ? mt.ahead.filter(n => Number(n) > 0) : [];
      const files = Array.isArray(mt.overlap_files) ? mt.overlap_files.filter(Boolean) : [];
      const size = Number(mt.size) || 0;
      const base = String(mt.id || '').split('#')[0] || 'the same base';
      // The mechanics the owner asked about: shared files mean a fixed
      // order, and a member can only rebase once the one ahead has merged.
      const lines = ['Merge train: ' + size + ' PRs in the merge queue to ' + base + ' touch the same files, so they merge one at a time, in order' + (mt.front ? ' (1st: #' + mt.front + ')' : '')];
      // Guarded: test harnesses lift this function without the constant.
      if (typeof STAGE_TRACKER_TRAIN_MECHANICS !== 'undefined') lines.push(STAGE_TRACKER_TRAIN_MECHANICS);
      if (header) {
        // nothing more: the header speaks for the whole train
      } else if (mt.state === STAGE_TRACKER_TRAIN_STATE_FRONT) lines.push('Position: 1st — merges next; the lane then updates or rebases the others');
      else {
        const prev = ahead.length ? ahead[ahead.length - 1] : (Number(mt.front) || 0);
        lines.push('Position: ' + stageTrackerOrdinal(mt.position) + ' of ' + size + (prev ? ' · after #' + prev + ' merges' : '') + (ahead.length > 1 ? ' · ahead: ' + ahead.map(n => '#' + n).join(', ') : ''));
      }
      if (mt.state === STAGE_TRACKER_TRAIN_STATE_REBASING) lines.push('The PR ahead merged; rebase attempt ' + (Number(mt.attempt) || 0) + ' of ' + (Number(mt.max_attempts) || 0) + ' in progress');
      if (mt.state === STAGE_TRACKER_TRAIN_STATE_EXHAUSTED) lines.push('Rebase failed ' + (Number(mt.attempt) || 0) + ' of ' + (Number(mt.max_attempts) || 0) + ' times — a maintainer rebases, then merges');
      if (files.length) lines.push('Overlapping files: ' + files.join(', '));
      return lines;
    }
    // Pure: the train a row rides — a PR's own merge_train, or, for an
    // issue row, the merge_train of its open linked PR (the PR drawn as the
    // issue's sub-row, nested_under). Returns { mt, pr } or null. The train
    // header must sit over every member that is on the page: hive's
    // v5#15425 read "3 PRs" over one row because #15529 and #15530 were
    // drawn under their issues #15493 and #15523 and the header only
    // counted PR rows.
    function stageTrackerRowTrain(item) {
      if (!item) return null;
      const own = stageTrackerTrain(item);
      if (own) return { mt: own, pr: Number(item.number) || 0 };
      if (item.kind === 'pr') return null;
      const prs = Array.isArray(item.linked_prs) ? item.linked_prs : [];
      const open = prs.filter(lp => lp && stageTrackerTrain(lp) && !lp.superseded && String(lp.state || '') !== 'closed' && (Number(lp.stage) || 0) < STAGE_TRACKER_TERMINAL && (Array.isArray(lp.modifiers) ? lp.modifiers : []).indexOf('merged') < 0);
      if (!open.length) return null;
      open.sort((a, b) => (Number(a.merge_train.position) || 0) - (Number(b.merge_train.position) || 0) || ((Number(a.number) || 0) - (Number(b.number) || 0)));
      return { mt: stageTrackerTrain(open[0]), pr: Number(open[0].number) || 0 };
    }
    function stageTrackerTrainKey(item) {
      const rt = stageTrackerRowTrain(item);
      return rt ? (item.repo || '') + '|' + (rt.mt.id || ('#' + rt.mt.front)) : '';
    }
    // Pure: the member's merge order on its row (position, then PR number).
    function stageTrackerTrainOrder(item) {
      const rt = stageTrackerRowTrain(item);
      return rt ? [Number(rt.mt.position) || 0, rt.pr] : [0, 0];
    }
    // Pure: re-orders a sorted row list so each train's members sit together
    // at the first member's slot, in merge order (front first). An issue
    // row whose nested PR is a member is a member row.
    function stageTrackerTrainContiguous(rows) {
      rows = Array.isArray(rows) ? rows : [];
      const byTrain = {};
      rows.forEach(it => { const k = stageTrackerTrainKey(it); if (k) (byTrain[k] = byTrain[k] || []).push(it); });
      const emitted = {};
      const out = [];
      rows.forEach(it => {
        const k = stageTrackerTrainKey(it);
        if (!k) { out.push(it); return; }
        if (emitted[k]) return;
        emitted[k] = true;
        byTrain[k].slice().sort((a, b) => { const x = stageTrackerTrainOrder(a), y = stageTrackerTrainOrder(b); return (x[0] - y[0]) || (x[1] - y[1]); }).forEach(m => out.push(m));
      });
      return out;
    }
    /* ---- Shared-PR groups (pure; run under node by
       stage_tracker_shared_pr_group_test.go) ------------------------------
       A PR that closes several listed issues is drawn once, under its
       primary (drawn_under); the other issues ride it from their own rows
       (stageTrackerLinkedRiding, hivecommons/hive#17324). Those rows belong
       together: #17292 (primary), #17302 (secondary) and PR #17308 are one
       flow, yet the lead sort scattered them with an unrelated row between.
       The group is one unit of the list — the secondaries sit right after
       their primary, in the lead order among themselves, and the group sorts
       by the primary — and shares ONE PR snapshot: a secondary's listing of
       the PR is replaced by the primary's own entry, so both strips light
       from the same object of the same payload tick. A secondary whose
       primary is not a row of this list (filtered out, other page) stays a
       standalone row exactly as before. */
    // Pure: the primary row a secondary follows — { key, pr } — or null.
    // Guarded: harnesses lift this file without stageTrackerLinkedRiding.
    function stageTrackerSharedPRParent(it, stages, keys) {
      if (!it || it.kind !== 'issue' || typeof stageTrackerLinkedRiding !== 'function') return null;
      const lp = stageTrackerLinkedRiding(it, stages);
      const under = Number(lp && lp.drawn_under) || 0;
      if (!under) return null;
      const key = stageTrackerItemKey({ repo: it.repo, kind: 'issue', number: under });
      return keys[key] ? { key, pr: Number(lp.number) || 0 } : null;
    }
    // Pure: the groups of a row list — { parentOf: { childKey: parentKey },
    // children: { parentKey: [childKey…] }, prs: { parentKey: { prNumber:
    // true } } } — children in list order. Only rows of the list count.
    function stageTrackerSharedPRGroups(rows, stages) {
      rows = Array.isArray(rows) ? rows.filter(Boolean) : [];
      const keys = {};
      rows.forEach(it => { if (it.kind === 'issue' && Number(it.number) > 0) keys[stageTrackerItemKey(it)] = it; });
      const out = { parentOf: {}, children: {}, prs: {} };
      rows.forEach(it => {
        const p = stageTrackerSharedPRParent(it, stages, keys);
        if (!p) return;
        const k = stageTrackerItemKey(it);
        if (k === p.key) return;
        out.parentOf[k] = p.key;
        (out.children[p.key] = out.children[p.key] || []).push(k);
        (out.prs[p.key] = out.prs[p.key] || {})[p.pr] = true;
      });
      return out;
    }
    // Pure: a secondary row rebound to its primary's listing of the shared
    // PR — the same object, drawn_under kept — so the two strips cannot
    // disagree. The row itself is copied; the payload stays the server's.
    function stageTrackerSharedPRRebind(child, parent, prNumber) {
      const own = Array.isArray(parent && parent.linked_prs) ? parent.linked_prs.find(lp => lp && Number(lp.number) === prNumber) : null;
      if (!own || !Array.isArray(child.linked_prs)) return child;
      const shared = Object.assign({}, own, { drawn_under: Number(parent.number) || 0, also_closes: null });
      return Object.assign({}, child, { linked_prs: child.linked_prs.map(lp => lp && Number(lp.number) === prNumber ? shared : lp) });
    }
    // Pure: the list with every shared-PR group contiguous — primary, then
    // its secondaries (rebound) — in the primary's place; a group whose
    // primary is folded (collapsed[parentKey]) is its primary alone.
    function stageTrackerSharedPRContiguous(rows, stages, collapsed) {
      rows = Array.isArray(rows) ? rows : [];
      const groups = stageTrackerSharedPRGroups(rows, stages);
      if (!Object.keys(groups.parentOf).length) return rows;
      const byKey = {};
      rows.forEach(it => { if (it) byKey[stageTrackerItemKey(it)] = it; });
      const emitted = {};
      const out = [];
      const emit = (it) => {
        if (!it) { out.push(it); return; }
        const k = stageTrackerItemKey(it);
        if (emitted[k]) return;
        emitted[k] = true;
        out.push(it);
        if (collapsed && collapsed[k]) { (groups.children[k] || []).forEach(ck => { emitted[ck] = true; }); return; }
        (groups.children[k] || []).forEach(ck => {
          const child = byKey[ck];
          if (!child || emitted[ck]) return;
          const pr = Number(Object.keys(groups.prs[k] || {}).find(n => Array.isArray(child.linked_prs) && child.linked_prs.some(lp => lp && Number(lp.number) === Number(n) && Number(lp.drawn_under) === Number(it.number)))) || 0;
          emit(pr ? stageTrackerSharedPRRebind(child, it, pr) : child);
        });
      };
      rows.forEach(it => { if (it && groups.parentOf[stageTrackerItemKey(it)]) return; emit(it); });
      // A secondary whose primary never emitted (a cycle) keeps its own place.
      rows.forEach(it => { if (it && !emitted[stageTrackerItemKey(it)]) emit(it); });
      return out;
    }

    // Pure: the member numbers of a train the page does not show, given the
    // train's record (ahead + size on the last member tells the whole
    // queue when the view carries it) and the numbers shown under the
    // header. shown is the PR numbers rendered in this run.
    function stageTrackerTrainMissing(mt, shown) {
      const known = {};
      (Array.isArray(mt.members) ? mt.members : []).forEach(n => { if (Number(n) > 0) known[Number(n)] = true; });
      if (Number(mt.front) > 0) known[Number(mt.front)] = true;
      (Array.isArray(mt.ahead) ? mt.ahead : []).forEach(n => { if (Number(n) > 0) known[Number(n)] = true; });
      const here = {};
      (shown || []).forEach(n => { here[Number(n)] = true; });
      return Object.keys(known).map(Number).filter(n => !here[n]).sort((a, b) => a - b);
    }
    // Pure: where a train's members are on the client, for the header's
    // missing line — listed: PR numbers in the filtered, ordered list
    // (any page); known: PR numbers in the whole payload. Built once per
    // render in tracker-filter.js from the rows the train helpers see (a
    // PR drawn under its issue counts under its own number).
    function stageTrackerTrainWhere(listed, known) {
      const nums = rows => {
        const out = {};
        (Array.isArray(rows) ? rows : []).forEach(it => {
          const rt = stageTrackerRowTrain(it && it.item ? it.item : it);
          if (rt && rt.pr > 0) out[rt.pr] = true;
          if (it && it.kind === 'pr' && Number(it.number) > 0) out[Number(it.number)] = true;
        });
        return out;
      };
      return { listed: nums(listed), known: nums(known) };
    }
    // Header line over a train's rows: "merge train · 4 PRs · 1st: #15074".
    // The count is the rows drawn under the header, never the server's
    // size alone: with shown (the PR numbers rendered in this run) a
    // train the page only partly carries says where the rest are —
    // "merge train · 1 of 3 PRs here · 1st: #15425 · on another page:
    // #15529, #15530" or "… · hidden by the filter: #15529" — so the header
    // never claims rows that are not there and never leaves the owner
    // asking what "not in this view" means. The server's size counts
    // only PRs in the merge queue (080 and beyond); a PR still at CI /
    // Review is not a member and is not mentioned here (hivecommons/hive#15653).
    // where is stageTrackerTrainWhere's answer; without it the rest read
    // "not on this page".
    function stageTrackerTrainHeaderText(mt, shown, where) {
      const size = Number(mt.size) || 0;
      const front = Number(mt.front) || 0;
      if (!Array.isArray(shown)) return 'merge train · ' + size + ' PRs · 1st: #' + front;
      const here = shown.length;
      let text = 'merge train · ' + (here < size ? here + ' of ' + size + ' PRs here' : here + (here === 1 ? ' PR' : ' PRs')) + ' · 1st: #' + front;
      if (here < size) {
        const missing = stageTrackerTrainMissing(mt, shown);
        const unnamed = size - here - missing.length;
        if (!where || !where.listed) {
          const named = missing.map(n => '#' + n);
          if (unnamed > 0) named.push(unnamed + ' more');
          text += ' · not on this page: ' + (named.length ? named.join(', ') : (size - here) + ' PRs');
          return text;
        }
        const paged = missing.filter(n => where.listed[n]);
        const filtered = missing.filter(n => !where.listed[n] && where.known && where.known[n]);
        const gone = missing.filter(n => !where.listed[n] && !(where.known && where.known[n]));
        if (paged.length) text += ' · on another page: ' + paged.map(n => '#' + n).join(', ');
        if (filtered.length) text += ' · hidden by the filter: ' + filtered.map(n => '#' + n).join(', ');
        const rest = gone.map(n => '#' + n);
        if (unnamed > 0) rest.push(unnamed + ' more');
        if (rest.length) text += ' · not in this payload: ' + rest.join(', ');
      }
      return text;
    }
    // idx is the train's accent slot on the page (stageTrackerTrainIndex);
    // the header and its rows share the rail colour it picks.
    function stageTrackerTrainHeaderHtml(item, shown, idx, where) {
      const rt = stageTrackerRowTrain(item);
      if (!rt) return '';
      const mt = rt.mt;
      const files = Array.isArray(mt.overlap_files) ? mt.overlap_files.filter(Boolean) : [];
      const tip = stageTrackerTrainLines(item.kind === 'pr' ? item : { merge_train: mt }, true).join('\n');
      const icon = stageTrackerTrainIconHtml('ham-train-icon'), text = stageTrackerTrainHeaderText(mt, shown, where);
      // The pill owns the shared-files popover where the server compared the
      // train; the row's own hover then steps aside.
      const m = typeof stageTrackerMergeTrainMode === 'function' ? stageTrackerMergeTrainMode(item.repo, stageTrackerTrainBase(item, mt.id)) : null;
      const pop = m && stageTrackerMergeTrainOverlap(m, mt.id);
      const chip = pop ? stageTrackerMergeTrainPillHtml({ key: stageTrackerMergeTrainKey(m, mt.id), text, label: [stageTrackerMergeTrainLabel(m, text, mt.id)].concat(tip.split('\n')).join(', '), spark: '', link: '' }, icon)
        : `<span class="ham-train-chip">${icon} ${esc(text)}</span>`;
      return `<div class="ham-train-head${stageTrackerTrainAccentClass(idx)}" data-ham-train="${esc(stageTrackerTrainKey(item))}" role="row"${pop ? '' : ` title="${esc(tip)}"`}>
        ${chip}${files.length ? `<span class="ham-train-files">overlapping: ${esc(files.join(', '))}</span>` : ''}
      </div>`;
    }
    // Row classes for a train member: the rail, whether it leads / ends
    // the run (prev/next are the neighbouring rows, or null), and the
    // train's accent slot (idx, from stageTrackerTrainIndex) so its rows
    // and header share one colour.
    function stageTrackerTrainRowClass(item, prev, next, idx) {
      const k = stageTrackerTrainKey(item);
      if (!k) return '';
      const rt = stageTrackerRowTrain(item);
      let cls = ' ham-train' + stageTrackerTrainAccentClass(idx);
      if (rt.mt.state === STAGE_TRACKER_TRAIN_STATE_FRONT) cls += ' ham-train-front';
      if (!next || stageTrackerTrainKey(next) !== k) cls += ' ham-train-last';
      return cls;
    }
    // Inserts a train header entry before the first row of each train run.
    // Entries are {key, html}; items are the page's row items in order. The
    // header counts the run it heads — the rows actually drawn under it.
    // where (stageTrackerTrainWhere) tells the header where the members
    // it does not draw are.
    function stageTrackerTrainRows(items, rowOf, where) {
      const out = [];
      let prevKey = '';
      const list = items || [];
      const itemOf = e => (e && e.item ? e.item : (e && e.group ? null : e));
      const trains = stageTrackerTrainIndex(list);
      list.forEach((e, i) => {
        // Entries are items, or the grouped view's {item} / {group} wrappers.
        const it = itemOf(e);
        const k = it ? stageTrackerTrainKey(it) : '';
        if (k && k !== prevKey) {
          const shown = [];
          for (let j = i; j < list.length; j++) {
            const m = itemOf(list[j]);
            if (!m || stageTrackerTrainKey(m) !== k) break;
            shown.push(stageTrackerRowTrain(m).pr);
          }
          out.push({ key: 'train:' + k, html: stageTrackerTrainHeaderHtml(it, shown, trains.index[k], where) });
        }
        prevKey = k;
        out.push(rowOf(e, i));
      });
      return out;
    }
