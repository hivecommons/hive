    /* ---- Simple view -----------------------------------------------------
       One row answers three things: which column the item is in, whether it
       needs a person's decision, and how old it is. The server settles the
       first two (item.simple, stage_tracker_consistency.go); this file draws
       them and derives nothing. Everything else the Detailed row draws
       (tracker-row-render.js) is behind the history icon at the end of the
       chevrons. */
    const STAGE_TRACKER_VIEW_KEY = 'hive.tracker.view';
    const STAGE_TRACKER_VIEW_SIMPLE = 'simple';
    const STAGE_TRACKER_VIEW_DETAILED = 'detailed';
    // The seven chevrons in order; name is the server's simple.stage.
    const STAGE_TRACKER_SIMPLE_COLUMNS = [
      { name: 'Open', icon: 0, sort: '0' },
      { name: 'Actionable', icon: 10, sort: '10' },
      { name: 'Claimed', icon: 20, sort: '20' },
      { name: 'PR in progress', icon: 30, sort: '30' },
      { name: 'CI', icon: 'ci', sort: 'ci' },
      { name: 'Review', icon: 50, sort: 'review' },
      { name: 'Merge queue', icon: 80, sort: '80' },
    ];
    const STAGE_TRACKER_SIMPLE_MERGE = 'Merge queue';
    const STAGE_TRACKER_SIMPLE_PR = 'PR in progress';
    const STAGE_TRACKER_SIMPLE_REVIEW = 'Review';
    const STAGE_TRACKER_SIMPLE_CLAIMED = 'Claimed';
    // Merge queue stages whose own name says more than the column's.
    const STAGE_TRACKER_SIMPLE_SOAK = 95;
    const STAGE_TRACKER_SIMPLE_WORDS = { 95: 'Soaking', 100: 'Merging', 110: 'Merged' };
    // The fact of a pull request that is a member of the batch a merge train
    // pull request is testing now (simpleFactTestingInBatch,
    // stage_tracker_consistency.go), and the words that outrank it.
    const STAGE_TRACKER_SIMPLE_IN_BATCH = 'testing in batch';
    // The fact of a pull request that waits for one of its base's refresh
    // slots (simpleFactTrainSlot), what the chevron says for it when the row
    // has no place in a train.
    const STAGE_TRACKER_SIMPLE_SLOT = 'waits for merge train slot';
    const STAGE_TRACKER_SIMPLE_SLOT_WORDS = 'waiting its turn';
    // Pure: where a row that waits for a refresh slot stands among the pull
    // requests waiting for one on its base, and for how long it has waited:
    // "4th for the refresh slot on v6 · waiting 23h." From the row's ticket
    // (preparation: role, position, since); '' when the row carries none.
    function stageTrackerSimpleSlotHint(subject, state, nowMs) {
      const p = subject && subject.preparation;
      const position = Number(p && p.position) || 0;
      if (!p || String(state.fact || '') !== STAGE_TRACKER_SIMPLE_SLOT || p.role !== 'waiting' || position <= 0) return '';
      const since = Date.parse(p.since || '');
      const waited = since ? stageTrackerShortAgo((Number(nowMs) || Date.now()) - since) : '';
      const base = String(subject.base_ref || '').trim();
      return stageTrackerOrdinal(position) + ' for the refresh slot' + (base ? ' on ' + base : '') + (waited && waited !== 'now' ? ' · waiting ' + waited : '') + '.';
    }
    // Pure: how many rows outside any train wait for a refresh slot on the
    // train header's repository and base, so the header's count and the rows
    // under it agree with the rows that wait beside them.
    function stageTrackerSimpleSlotWaiters(entries, trains, head) {
      return (entries || []).filter((e, i) => {
        const it = e && e.group ? e.item : e;
        if (!it || !head || trains[i]) return false;
        const state = stageTrackerSimpleState(it);
        return state.stage === STAGE_TRACKER_SIMPLE_MERGE && String(state.fact || '') === STAGE_TRACKER_SIMPLE_SLOT && String(it.repo || '') === String(head.repo || '')
          && (!it.base_ref || !head.base_ref || it.base_ref === head.base_ref);
      }).length;
    }
    const STAGE_TRACKER_SIMPLE_BATCH_OVER = ['Merging', 'Merged'];
    const STAGE_TRACKER_SIMPLE_MARKERS = { hold: 'On hold', blocked: 'Blocked' };
    const STAGE_TRACKER_SIMPLE_DECISION_WORD = 'Needs decision';
    // The longest clipped hover line. The "Why you" sentence is the server's
    // (simple.why, at most simpleWhyMax characters) and is never cut here.
    const STAGE_TRACKER_SIMPLE_WHY_MAX = 90;
    // The lead button's words. A pull request has one, whichever approval the
    // server put behind it (simple.approve): each of them ends in the merge
    // once CI is green. An issue has nothing to merge.
    const STAGE_TRACKER_SIMPLE_APPROVE_PR = 'Approve and merge';
    const STAGE_TRACKER_SIMPLE_APPROVE_ISSUE = 'Approve';
    // What the pill of a row that asks for a decision says.
    const STAGE_TRACKER_SIMPLE_ASK = 'You: decide';
    // The second button of every row that asks, and its one tooltip.
    const STAGE_TRACKER_SIMPLE_DELEGATE = 'decide:delegate';
    const STAGE_TRACKER_SIMPLE_DELEGATE_LABEL = 'Let hive decide';
    const STAGE_TRACKER_SIMPLE_DELEGATE_TIP = 'The hive shows what it would do and why, and does it only when you confirm.';
    const STAGE_TRACKER_SIMPLE_APPROVE_PR_TIP = 'Records your approval. The hive merges the pull request once its checks pass.';
    const STAGE_TRACKER_SIMPLE_APPROVE_ISSUE_TIP = 'Records your approval. The hive carries on with the issue.';
    // The icon after the chevron's words on a row that waits for a security
    // sign-off (simple.security), and what it says to a pointer or a reader.
    const STAGE_TRACKER_SIMPLE_SECURITY_ICON = 'shield-check';
    const STAGE_TRACKER_SIMPLE_SECURITY_LABEL = 'Security sign-off needed';
    const STAGE_TRACKER_SIMPLE_TRAIN_MIN = 2;
    const STAGE_TRACKER_SIMPLE_DATE_CHARS = 10;

    // ---- which view ----
    function stageTrackerSimpleOn() {
      let v = '';
      try { v = localStorage.getItem(STAGE_TRACKER_VIEW_KEY) || ''; } catch { v = ''; }
      if (v !== STAGE_TRACKER_VIEW_SIMPLE && v !== STAGE_TRACKER_VIEW_DETAILED) {
        const settings = typeof _stageTracker !== 'undefined' && _stageTracker && _stageTracker.settings;
        v = (settings && settings.view) || STAGE_TRACKER_VIEW_SIMPLE;
      }
      return v !== STAGE_TRACKER_VIEW_DETAILED;
    }
    function hamView(view) {
      const v = view === STAGE_TRACKER_VIEW_DETAILED ? STAGE_TRACKER_VIEW_DETAILED : STAGE_TRACKER_VIEW_SIMPLE;
      try { localStorage.setItem(STAGE_TRACKER_VIEW_KEY, v); } catch { /* private mode */ }
      _stageTrackerFilter.page = 1;
      if (typeof stageTrackerPageKeep === 'function') stageTrackerPageKeep(null);
      // A view change, not rows arriving and leaving: nothing flashes.
      _stageTrackerViewSig = 'view:' + v;
      renderStageTracker();
    }
    // The toggle's pressed state, and the default sort under its real name:
    // "Furthest along" orders the Simple view by age.
    function stageTrackerSimpleSyncToolbar(simple) {
      document.querySelectorAll('[data-ham-view]').forEach(b => b.setAttribute('aria-pressed', (b.getAttribute('data-ham-view') === STAGE_TRACKER_VIEW_SIMPLE) === simple ? 'true' : 'false'));
      const sort = document.getElementById('activity-monitor-sort');
      const def = sort && sort.querySelector('option[value="furthest"]');
      const want = simple ? 'Oldest first' : 'Furthest along';
      if (def && def.textContent !== want) def.textContent = want;
    }
    // Settings: the view every browser without a choice of its own opens in.
    function stageTrackerSimpleSettingsHtml(view) {
      const option = (v, label) => `<option value="${v}"${v === view ? ' selected' : ''}>${label}</option>`;
      return `<section class="overview-settings-section" id="sts-view" aria-labelledby="sts-view-title">
          <div class="overview-settings-card-title" id="sts-view-title">Rows</div>
          <p class="sts-hint">Simple shows the column an item is in, whether it needs a decision, and its age. Detailed shows everything. The Simple / Detailed buttons above the list set this browser. This setting sets the default for everyone else (dashboard.stage_tracker.view).</p>
          <div class="sts-row"><label class="overview-settings-field">Default view <select class="ham-select" id="sts-view-default" data-ux-tier="intermediate" data-change-action="stageTrackerSimpleDefaultChange" data-arg-types="v">${option(STAGE_TRACKER_VIEW_SIMPLE, 'Simple')}${option(STAGE_TRACKER_VIEW_DETAILED, 'Detailed')}</select></label></div>
        </section>`;
    }
    async function stageTrackerSimpleDefaultChange(view) {
      let saved = false;
      try {
        const r = await fetch('/api/config/dashboard', { method: 'PUT', headers: stageTrackerTimingHeaders(), body: JSON.stringify({ stage_tracker: { view } }) });
        saved = !!(r && r.ok);
      } catch { saved = false; }
      if (saved && _stageTracker) _stageTracker.settings = Object.assign({}, _stageTracker.settings, { view });
      stageTrackerRenderSettings();
      renderStageTracker();
      showToast(saved ? 'Default view saved' : 'Could not save the default view', saved ? 'success' : 'error');
      return saved;
    }

    // ---- what a row says ----
    // Pure: the item a row speaks for: an issue's covering PR (simple.pr), or
    // the item itself. rows is the payload's item list, whose PR entries carry
    // more than the issue's nested copy.
    function stageTrackerSimpleSubject(item, rows) {
      const n = Number(item.simple && item.simple.pr) || 0;
      if (item.kind !== 'issue' || !n) return item;
      const listed = (rows || []).find(x => x && x.kind === 'pr' && x.repo === item.repo && Number(x.number) === n);
      const nested = (Array.isArray(item.linked_prs) ? item.linked_prs : []).find(lp => lp && Number(lp.number) === n);
      return listed || (nested ? stageTrackerLinkedPRItem(item, nested) : item);
    }
    // Does this Simple row speak for the item with this key? Then an action on
    // the item animates the row too.
    function stageTrackerSimpleSpeaksFor(row, key) {
      return stageTrackerSimpleOn() && stageTrackerItemKey(stageTrackerSimpleSubject(row, _stageTracker && _stageTracker.items)) === key;
    }
    // Pure: the resolved state. A payload from a server without it (a cached
    // one, right after an upgrade) reads as Open and asks for nothing.
    function stageTrackerSimpleState(item) {
      return (item && item.simple) || { stage: STAGE_TRACKER_SIMPLE_COLUMNS[0].name, needs_decision: false };
    }
    // Pure: the Merge-queue chevron's words: the column, at most one short
    // fact, and a train member's place (a member keeps its seat while its CI
    // runs again). Every other stage's words come from stageTrackerSimpleLabel,
    // which calls this for that one branch.
    function stageTrackerSimpleWords(state, subject, place) {
      if (state.stage !== STAGE_TRACKER_SIMPLE_MERGE) return [state.stage, state.fact, place ? stageTrackerOrdinal(place) : ''].filter(Boolean).join(' · ');
      const left = stageTrackerSoakLeft(subject).replace(/^\W+/, '');
      // A soak that is over leaves the row its place, not a bare "Soaking".
      // A soak whose time left the hive does not know is still a soak: the
      // row says "Soaking" with no time (hivecommons/hive#28611).
      const soakOver = !left && !!(subject.merge_gate && subject.merge_gate.soak_over);
      const word = Number(subject.stage) === STAGE_TRACKER_SIMPLE_SOAK && soakOver ? '' : STAGE_TRACKER_SIMPLE_WORDS[Number(subject.stage) || 0];
      // A member of the batch a merge train pull request is testing says so,
      // until it is merging or merged (simple.fact, from items[].train_batch).
      if (state.fact === STAGE_TRACKER_SIMPLE_IN_BATCH && !STAGE_TRACKER_SIMPLE_BATCH_OVER.includes(word)) return state.stage + ' · ' + state.fact;
      const soak = word === STAGE_TRACKER_SIMPLE_WORDS[STAGE_TRACKER_TERMINAL] ? '' : left;
      // A row at the merge queue says what stands between it and its merge:
      // the soak left, its place in its train, or that it waits its turn
      // (hivecommons/hive#27656).
      const said = String(state.fact || '');
      const queued = word ? '' : place ? stageTrackerOrdinal(place) : said === STAGE_TRACKER_SIMPLE_SLOT ? STAGE_TRACKER_SIMPLE_SLOT_WORDS : '';
      const fact = soak || queued;
      return (word || state.stage) + (fact ? ' · ' + fact : '');
    }
    // ---- the lit chevron's label ----
    // The stage name and at most one short qualifier; whatever else the server
    // said about the row is a line of the hover. What a dropped fact says there:
    const STAGE_TRACKER_SIMPLE_FACT_LINES = {
      draft: 'Draft.', red: 'A check is red.', conflicts: 'The branch has conflicts.', 'fix owed': 'A fix is owed.',
      'waits for merge train slot': 'Waiting for a merge train slot.', 'decision deferred': 'The decision is deferred.',
      'testing in batch': 'A merge train pull request is testing it together with other pull requests.',
      checking: 'A fact this row relies on is past its limit; the hive is reading it again. Nothing the row shows may be current.',
    };
    const STAGE_TRACKER_SIMPLE_STILL_HELD = 'decided, still held';
    const STAGE_TRACKER_SIMPLE_PASSED = 'passed';
    // A PR parked at 085 on the filed-for-help issue its own agent filed
    // names the park on the chevron (hivecommons/hive#26992).
    const STAGE_TRACKER_SIMPLE_FILED_FOR_HELP = 'filed for help';
    const STAGE_TRACKER_SIMPLE_CHANGES = 'changes requested';
    // A pull request the hive has no move left on: the one state in which a
    // row that is not through its review asks (stageTrackerAskOnlyWhereAllowed).
    const STAGE_TRACKER_SIMPLE_STUCK = 'stuck: needs you';
    // The facts these columns say on the chevron itself. A finished review is
    // "passed" or "changes requested", whoever is asked, or "fix pushed" when
    // its reviewer is asked to look again (stage_tracker_simple_grammar.go).
    const STAGE_TRACKER_SIMPLE_SAID = {
      Review: [STAGE_TRACKER_SIMPLE_PASSED, STAGE_TRACKER_SIMPLE_CHANGES, STAGE_TRACKER_SIMPLE_FILED_FOR_HELP, 'fix pushed'],
      CI: ['re-running a check', 'held'], 'PR in progress': [STAGE_TRACKER_SIMPLE_CHANGES, STAGE_TRACKER_SIMPLE_STUCK],
    };
    const STAGE_TRACKER_SIMPLE_PR_SHORT = 'PR';
    // The lit chevron keeps its stage while the hive verifies the row
    // (hivecommons/hive#27710).
    const STAGE_TRACKER_SIMPLE_CHECKING = 'checking';
    // What the PR in progress chevron reads when nobody is on it. The stage
    // itself (simple.stage, the filters, the counts) keeps its name. Review has
    // no such word: its chevron says what the review did (a count, "passed",
    // "changes requested"), never that it waits (hivecommons/hive#27631).
    const STAGE_TRACKER_SIMPLE_WAITING = { 'PR in progress': 'PR waiting' };
    // What a waiting pull request waits for stands after "PR waiting" when the
    // server says it (hivecommons/hive#27632): simple.wait is the words (from
    // pr_wait) and simple.wait_until the time the wait ends on its own, with
    // simple.wait_overdue once that time passed. A payload without the words
    // (a hive that does not send them) keeps the two words alone.
    const STAGE_TRACKER_SIMPLE_CLOCK_DIGITS = 2;
    const STAGE_TRACKER_SIMPLE_MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
    // Pure: a time of day in the reader's zone, "16:27", with the date before
    // it when that is not today: "Dec 29 16:27". '' for no time.
    function stageTrackerSimpleClock(iso, nowMs) {
      const at = Date.parse(iso || '');
      if (!at) return '';
      const when = new Date(at), now = new Date(nowMs || Date.now());
      const two = n => String(n).padStart(STAGE_TRACKER_SIMPLE_CLOCK_DIGITS, '0');
      const time = two(when.getHours()) + ':' + two(when.getMinutes());
      const today = when.getFullYear() === now.getFullYear() && when.getMonth() === now.getMonth() && when.getDate() === now.getDate();
      return today ? time : STAGE_TRACKER_SIMPLE_MONTHS[when.getMonth()] + ' ' + when.getDate() + ' ' + time;
    }
    // Pure: the words after "PR waiting": "worker takes it at 16:27",
    // "offered to a worker", "offered to a worker, overdue since 08:25"; ''
    // when the server sent none.
    function stageTrackerSimpleWaitWords(state, nowMs) {
      const wait = String((state && state.wait) || '').trim();
      if (!wait) return '';
      const clock = stageTrackerSimpleClock(state.wait_until, nowMs);
      if (!clock) return wait;
      // A time that has passed is never drawn as if it were ahead. Where the
      // server did not flag it, the row says by how much it is overdue, so a
      // lapse on the server is seen (hivecommons/hive#27691).
      const untilMs = Date.parse(state.wait_until);
      if (!state.wait_overdue && Number.isFinite(untilMs) && Number.isFinite(nowMs) && nowMs > untilMs) {
        return wait + ', overdue by ' + Math.max(1, Math.round((nowMs - untilMs) / 60000)) + 'm';
      }
      return wait + (state.wait_overdue ? ', overdue since ' : ' at ') + clock;
    }
    // What the holder of a claimed issue has shown stands after "Claimed" when
    // the server says it (work.claim, hivecommons/hive#27658): "working ·
    // updated 4m ago" from the holder's newest comment, commit or pull request,
    // "starting" before any, "quiet for 25m" once the window passed with
    // nothing seen. '' for a payload without work.claim or with a state this
    // page does not know: the chevron then keeps the claim's age. The states
    // of a claim nobody is live on — waiting, stalled (hivecommons/hive#29473,
    // the holder's relay lost its heartbeat; the claim's own expiry takes it
    // back), releasing — are simple.claim itself and stand after the stage
    // without words from here.
    const STAGE_TRACKER_SIMPLE_CLAIM_STARTING = 'starting';
    const STAGE_TRACKER_SIMPLE_CLAIM_WORKING = 'working';
    const STAGE_TRACKER_SIMPLE_CLAIM_QUIET = 'quiet';
    // The states of simple.claim in which the worker's session is connected.
    const STAGE_TRACKER_SIMPLE_CLAIM_ON = [STAGE_TRACKER_SIMPLE_CLAIM_STARTING, STAGE_TRACKER_SIMPLE_CLAIM_QUIET];
    function stageTrackerSimpleClaimWords(item, nowMs, age) {
      const claim = item && item.work && item.work.claim;
      const state = String((claim && claim.state) || '');
      const sign = Date.parse((claim && claim.last_sign_at) || '');
      const since = sign ? stageTrackerShortAgo((Number(nowMs) || Date.now()) - sign) : '';
      if (state === STAGE_TRACKER_SIMPLE_CLAIM_STARTING) return state;
      if (state === STAGE_TRACKER_SIMPLE_CLAIM_WORKING) return state + (since ? ' · updated ' + (since === 'now' ? 'just now' : since + ' ago') : '');
      if (state === STAGE_TRACKER_SIMPLE_CLAIM_QUIET) {
        const quiet = since && since !== 'now' ? since : age && age !== 'now' ? age : '';
        return state + (quiet ? ' for ' + quiet : '');
      }
      return '';
    }
    // Pure: a fact as hover sentences: "red, decision deferred" is two.
    function stageTrackerSimpleFactLine(fact) {
      return String(fact || '').split(/, (?=decision deferred$)/).map(part => {
        const text = part.trim();
        return !text ? '' : STAGE_TRACKER_SIMPLE_FACT_LINES[text] || text.charAt(0).toUpperCase() + text.slice(1).replace(/\.$/, '') + '.';
      }).filter(Boolean).join(' ');
    }
    // Pure: { words, parked, reasons }. words is one of:
    //   Open, Actionable, Claimed, CI, Review, Merge queue: "<Stage>",
    //     "<Stage> · hold", "<Stage> · blocked"
    //   Claimed · 7m          the claim's age, where the server says no more
    //   Claimed · starting, Claimed · working · updated 4m ago,
    //   Claimed · quiet for 25m   what the holder has shown (work.claim)
    //   PR in progress        somebody is working, or the server does not say
    //   PR waiting            nobody is
    //   PR waiting · worker takes it at 16:27   nobody is, and what the row
    //                         waits for and until when (simple.wait)
    //   PR in progress · changes requested  a maintainer asked for changes
    //   PR · hold, PR · blocked
    //   CI · 13/30
    //   CI · held             GitHub holds the runs until somebody allows them
    //   CI · re-running a check  the hive re-runs a check that failed
    //   Review · 2/5          the review is running, or has got this far
    //   Review                nothing is counted yet
    //   Review · passed       every reviewer has answered and none asked for
    //                         changes, whoever the row then waits for
    //                         A security icon follows the chevron's words when
    //                         a security sign-off is owed
    //                         (stageTrackerSimpleSecurityHtml)
    //   Review · changes requested  the review asked for changes
    //   Review · fix pushed   a change request stands and the author pushed
    //   PR in progress · stuck: needs you  the hive has no move left: the one
    //                         state outside a finished review that asks
    //   Review · filed for help  its agent filed the issue for outside help
    //   Merge queue · 2nd, Soaking · 4m left, Merging, Merged
    //   Merge queue · testing in batch  a merge train pull request is testing
    //                         it together with other pull requests
    //   Merge queue · waiting its turn  every slot of the base is in
    //                         use and the row has no place in a train
    // opts: age (a claim's), claim (what its holder has shown, in place of the
    // age), slot (the hover's line for a row waiting for a refresh slot), parked ('hold' / 'blocked' from the row's marker), work ('working'
    // / 'waiting' / ''), finished (the review is), now (ms, for the day a
    // wait's time is on). parked is
    // the word the chevron ends with, '' on a row that is not parked. reasons
    // are the hover's lines for what the chevron no longer says.
    function stageTrackerSimpleLabel(state, subject, place, opts) {
      opts = opts || {};
      // In any column, the lit chevron shows only the stage and "checking"
      // while the hive verifies the row
      // (hivecommons/hive#27710).
      if (state && state.checking) {
        const why = state.why ? stageTrackerSimpleClip(state.why) : '';
        return { words: state.stage + ' · ' + STAGE_TRACKER_SIMPLE_CHECKING, parked: '', reasons: [stageTrackerSimpleFactLine(STAGE_TRACKER_SIMPLE_CHECKING), why].filter(Boolean) };
      }
      // Not read since the hive restarted: the stage it was at, and nothing
      // else. The line above the table says why, once (hivecommons/hive#27873).
      if (state && state.unread) return { words: state.stage, parked: '', reasons: state.why ? [String(state.why)] : [] };
      // A row that carries the one rule's answer is quiet: the stage, and at
      // most one word (stageTrackerQuietLabel, hivecommons/hive#27691).
      if (state && state.outcome && typeof stageTrackerQuietLabel === 'function') return stageTrackerQuietLabel(state, place, opts);
      const stage = state.stage;
      const fact = String(state.fact || '');
      const stillHeld = fact.indexOf(STAGE_TRACKER_SIMPLE_STILL_HELD) === 0;
      const parked = opts.parked || (stillHeld || fact === 'hold' ? 'hold' : fact === 'blocked' ? 'blocked' : '');
      const why = state.why ? stageTrackerSimpleClip(state.why) : '';
      const count = /^\d+\/\d+$/.test(fact) ? fact : '';
      const dropped = said => (fact && fact !== said ? [count ? stage + ' ' + count + '.' : stageTrackerSimpleFactLine(fact), why] : []).filter(Boolean);
      if (stage === STAGE_TRACKER_SIMPLE_MERGE && !parked) {
        const words = stageTrackerSimpleWords(state, subject, place);
        // A place in line says what it waits behind — the front of its
        // train — never the word "train": with trains off there is no
        // combined branch to look for (hivecommons/hive#28786).
        const behind = place > 1 && opts.behind ? [stageTrackerOrdinal(place) + ', behind #' + opts.behind + '.'] : [];
        return { words, parked: '', reasons: dropped('').concat(opts.slot ? [opts.slot] : [], behind) };
      }
      if (stage === STAGE_TRACKER_SIMPLE_COLUMNS[0].name && subject && subject.withheld &&
          typeof stageTrackerOpenWord === 'function') {
        return { words: stageTrackerOpenWord(subject), parked: '', reasons: why ? [why] : [] };
      }
      const seat = place ? [stageTrackerOrdinal(place) + ' in the merge queue' + (place > 1 && opts.behind ? ', behind #' + opts.behind : '') + '.'] : [];
      if (parked) return { words: (stage === STAGE_TRACKER_SIMPLE_PR ? STAGE_TRACKER_SIMPLE_PR_SHORT : stage) + ' · ' + parked, parked, reasons: dropped(parked).concat(seat) };
      if (state.claim) return { words: stage + ' · ' + state.claim, parked: '', reasons: dropped(state.claim).concat(!fact && state.why ? [String(state.why)] : [], seat) };
      // Why the pull request is in progress, whether or not anybody is on it.
      // A draft's checks count stands in for "draft"; the hover still says it is one.
      const checks = /^\d+\/\d+$/.test(String(state.checks || '')) ? state.checks : '';
      if (stage === STAGE_TRACKER_SIMPLE_PR && state.word && fact !== STAGE_TRACKER_SIMPLE_STUCK) return { words: stage + ' · ' + (state.word === 'draft' && checks || state.word), parked: '', reasons: (why ? [why] : []).concat(seat) };
      const waiting = opts.work === 'waiting';
      let name = stage, said = '';
      if (stage === STAGE_TRACKER_SIMPLE_CLAIMED) said = opts.claim || opts.age || '';
      else if ((STAGE_TRACKER_SIMPLE_SAID[stage] || []).indexOf(fact) >= 0) said = fact;
      else if (stage === STAGE_TRACKER_SIMPLE_PR) {
        name = waiting ? STAGE_TRACKER_SIMPLE_WAITING[stage] : stage;
        if (waiting) said = stageTrackerSimpleWaitWords(state, opts.now);
        else said = checks;
      }
      else if (stage === STAGE_TRACKER_SIMPLE_REVIEW || stage === 'CI') said = count;
      // Who holds a claim, what it last showed and when it ends, whole.
      const held = stage === STAGE_TRACKER_SIMPLE_CLAIMED && !fact && !state.needs_decision && state.why ? [String(state.why)] : [];
      return { words: name + (said ? ' · ' + said : ''), parked: '', reasons: dropped(said).concat(held, seat) };
    }
    // Pure: one plain line, cut at a word, without the login it opens with.
    function stageTrackerSimpleClip(text, max) {
      const most = max || STAGE_TRACKER_SIMPLE_WHY_MAX;
      const t = String(text || '').replace(/\s+/g, ' ').replace(/^@[\w-]+[,:]?\s+/, '').trim();
      return t.length > most ? t.slice(0, most - 1).replace(/\s+\S*$/, '') + '…' : t;
    }

    // ---- age ----
    // Pure: { ms, tip }: an issue's age runs from when it was opened, a PR's
    // from its first commit, or from when it was opened when the hive has not
    // read its commits. Never the time in the current stage.
    function stageTrackerSimpleAge(subject) {
      const first = subject.kind === 'pr' ? Date.parse(subject.first_commit_at || '') : NaN;
      const ms = first || Date.parse(subject.created_at || '') || 0;
      const what = subject.kind !== 'pr' ? 'issue opened ' : first ? 'PR first commit ' : 'PR opened ';
      return { ms, tip: ms ? what + new Date(ms).toISOString().slice(0, STAGE_TRACKER_SIMPLE_DATE_CHARS) : '' };
    }
    // Pure: oldest first; rows on hold after the rest, unknown ages last.
    function stageTrackerSimpleSort(items, rows, dir) {
      const sign = dir === 'asc' ? -1 : 1;
      const keyed = (items || []).map(item => ({
        item, held: stageTrackerSimpleState(item).marker === 'hold' ? 1 : 0,
        at: stageTrackerSimpleAge(stageTrackerSimpleSubject(item, rows)).ms || Infinity,
      }));
      return keyed.sort((a, b) => (a.held - b.held) || (a.at === b.at ? 0 : sign * (a.at < b.at ? -1 : 1)) || (a.item.number - b.item.number)).map(k => k.item);
    }

    // ---- the row ----
    var _stageTrackerSimpleExpanded = new Set();
    function hamSimpleToggle(key) {
      if (_stageTrackerSimpleExpanded.has(key)) _stageTrackerSimpleExpanded.delete(key); else _stageTrackerSimpleExpanded.add(key);
      renderStageTracker();
    }
    function stageTrackerSimpleHeaderHtml() {
      const cols = STAGE_TRACKER_SIMPLE_COLUMNS.map(c => `<li class="ham-seg" data-ham-sort-col="${c.sort}"><span class="ham-seg-t">${esc(c.name)}</span></li>`).join('');
      return `<div class="ham-cols" aria-hidden="true"><div class="ham-strip-row"><ol class="ham-strip">${cols}<li class="ham-seg cap"></li></ol><span class="ham-simple-age">age</span></div></div>`;
    }
    // Pure: a sentence with its #N and owner/repo#N as links beside the item's.
    // Hovering one shows that item's row (data-ham-peek, tracker-row-peek.js); its
    // empty title keeps the sentence's own hover text from showing over the card.
    function stageTrackerSimpleRefsHtml(text, item) {
      const base = /^(https?:\/\/[^/]+)\//.exec(String(item.url || ''));
      return esc(text).replace(/(^|[\s(])((?:[\w.-]+\/[\w.-]+)?)#(\d+)\b/g, (all, lead, repo, number) => (base
        ? `${lead}<a class="ham-ref" href="${esc(base[1] + '/' + (repo || item.repo) + '/issues/' + number)}" target="_blank" rel="noopener" data-ham-peek="${esc((repo || item.repo) + '#' + number)}" title="">${repo}#${number}</a>` : all));
    }
    // Whose answer the row waits for when it is not the reader's, else ''. A
    // reader the page cannot name on GitHub is asked: hiding the question from
    // the person it is for is worse than showing it to one more. The hive's
    // owner is always asked: the owner can act on any row, and a row parked on
    // somebody who is not watching would otherwise have nothing to press
    // (hivecommons/hive#27631).
    const STAGE_TRACKER_SIMPLE_OWNER_ROLE = 'owner';
    // Why a row names a person: the only way it ever does.
    const STAGE_TRACKER_SIMPLE_NAMED_WHY = "the review's question names them";
    function stageTrackerSimpleWaitsFor(state) {
      const who = String(state.waits_for || '');
      const me = String((typeof window !== 'undefined' && window._hiveGitHubLogin) || '');
      const owner = typeof window !== 'undefined' && window._hiveRole === STAGE_TRACKER_SIMPLE_OWNER_ROLE;
      return me && !owner && who.toLowerCase() !== me.toLowerCase() ? who : '';
    }
    // Pure: why the row waits for that person, as one sentence.
    function stageTrackerSimpleWaitsWhy(who) {
      return who ? 'Waiting for ' + who + ': ' + STAGE_TRACKER_SIMPLE_NAMED_WHY + '.' : '';
    }
    // Pure: the lead button's words for the item it acts on.
    const STAGE_TRACKER_SIMPLE_ALLOW_CI = 'decide:allow-ci';
    const STAGE_TRACKER_SIMPLE_ALLOW_CI_LABEL = 'Allow CI to run';
    const STAGE_TRACKER_SIMPLE_ALLOW_CI_TIP = 'GitHub runs the checks of this commit. Nothing is approved or merged.';
    function stageTrackerSimpleApproveWord(subject, approve) {
      if (approve === STAGE_TRACKER_SIMPLE_ALLOW_CI) return STAGE_TRACKER_SIMPLE_ALLOW_CI_LABEL;
      return subject && subject.kind === 'pr' ? STAGE_TRACKER_SIMPLE_APPROVE_PR : STAGE_TRACKER_SIMPLE_APPROVE_ISSUE;
    }
    // The security icon of a row that waits for a security sign-off, '' on
    // every other row.
    function stageTrackerSimpleSecurityHtml(state) {
      if (!state || !state.security || state.stage !== STAGE_TRACKER_SIMPLE_REVIEW || typeof stageIconHtml !== 'function') return '';
      return `<span class="ham-simple-security" title="${esc(STAGE_TRACKER_SIMPLE_SECURITY_LABEL)}">${stageIconHtml(STAGE_TRACKER_SIMPLE_SECURITY_ICON, 'ham-ico ham-simple-security-ico', STAGE_TRACKER_SIMPLE_SECURITY_LABEL)}</span>`;
    }
    // The only pill of a Simple row, and its buttons. They come and go
    // together: a decision nobody can press would say nothing, so every row
    // that needs a decision draws the pill and at least one button. The lead
    // button is drawn where approving moves the item. There is no "Send back"
    // button: "Give direction" is in the row's menu (hivecommons/hive#27631).
    // The first button is filled, the others are outlined.
    function stageTrackerSimpleMarkerHtml(subject, state) {
      const why = esc(state.why_full || state.why || '');
      // Why a row is blocked stands beside its plain marker. A row that asks
      // says it on its "Why you" line, like every other ask.
      const reason = state.blocked && state.why && !state.answer ? `<span class="ham-simple-answer">${stageTrackerSimpleRefsHtml(state.why, subject)}</span>` : '';
      if (state.marker) return `<span class="ham-badge ham-simple-marker" title="${why}">${esc(STAGE_TRACKER_SIMPLE_MARKERS[state.marker])}</span>${reason}`;
      if (!state.needs_decision && !state.rerun) return '';
      const ref = stageTrackerRefOf(subject);
      // Only a CI re-run is missing: the run on GitHub, where the reader
      // re-runs it as themselves, and "Let hive decide", which asks again.
      if (!state.needs_decision) return /^https:\/\//.test(state.rerun.url)
        ? `<a class="ham-lead-act ham-simple-act" href="${esc(state.rerun.url)}" target="_blank" rel="noopener noreferrer" aria-label="${esc(state.rerun.label + ' ' + ref)}">${esc(state.rerun.label)}</a><button type="button" class="ham-lead-act ham-simple-act ham-act-secondary" data-ham-act="${esc(STAGE_TRACKER_SIMPLE_DELEGATE)}" aria-label="${esc(STAGE_TRACKER_SIMPLE_DELEGATE_LABEL + ' ' + ref)}" title="${esc(STAGE_TRACKER_SIMPLE_DELEGATE_TIP)}">${esc(STAGE_TRACKER_SIMPLE_DELEGATE_LABEL)}</button>` : '';
      const other = stageTrackerSimpleWaitsFor(state);
      if (other) return `<span class="ham-badge ham-simple-marker" title="${why}">${esc('Waiting for ' + other)}</span>`;
      const button = ([id, label, tip], i) => `<button type="button" class="ham-lead-act ham-simple-act${i ? ' ham-act-secondary' : ''}" data-ham-act="${esc(id)}" aria-label="${esc(label + ' ' + ref)}"${tip ? ` title="${esc(tip)}"` : ''}>${esc(label)}</button>`;
      const pill = `<span class="ham-badge ham-simple-marker ham-simple-decision" title="${why}">${esc(STAGE_TRACKER_SIMPLE_ASK)}</span>`;
      // The hive answered and could not decide: its sentence, and what the
      // owner can do. "Let hive decide" would only repeat the answer.
      if (state.answer) return `${pill}<span class="ham-simple-answer" title="${esc(state.answer)}">${stageTrackerSimpleRefsHtml(stageTrackerSimpleClip(state.answer), subject)}</span>${(state.actions || []).map(a => [a.id, a.label]).map(button).join('')}`;
      const pr = subject && subject.kind === 'pr';
      const offers = [state.approve && [state.approve, stageTrackerSimpleApproveWord(subject, state.approve), state.approve === STAGE_TRACKER_SIMPLE_ALLOW_CI ? STAGE_TRACKER_SIMPLE_ALLOW_CI_TIP : pr ? STAGE_TRACKER_SIMPLE_APPROVE_PR_TIP : STAGE_TRACKER_SIMPLE_APPROVE_ISSUE_TIP],
        !state.no_delegate && [STAGE_TRACKER_SIMPLE_DELEGATE, STAGE_TRACKER_SIMPLE_DELEGATE_LABEL, STAGE_TRACKER_SIMPLE_DELEGATE_TIP]].filter(Boolean);
      return `${pill}${offers.map(button).join('')}`;
    }
    // The "Why you" line's warning yellow and its underlined links do not
    // live in tracker.css: the served shell is capped at 1 MiB by
    // TestDashboardScriptRealIndexShellBudget (#23619) and the base branch
    // had left no bytes under it, so the two declarations ride the
    // externalized main script and are mounted once here, the way skins.js
    // mounts its style element (#28604 moved the usage gauges' markup for
    // the same reason). The node harnesses run these renderers with no
    // document or a stub without a head; the guard keeps them testable.
    const STAGE_TRACKER_SIMPLE_WHY_STYLE_ID = 'ham-simple-why-style';
    function stageTrackerSimpleWhyStyles() {
      if (typeof document === 'undefined' || !document.head) return;
      let el = document.getElementById(STAGE_TRACKER_SIMPLE_WHY_STYLE_ID);
      if (!el) {
        el = document.createElement('style');
        el.id = STAGE_TRACKER_SIMPLE_WHY_STYLE_ID;
        el.textContent = '.ham-simple-why-you { color: var(--status-warn); }'
          + ' .ham-simple-why-you .ham-ref { color: inherit; text-decoration: underline; }';
        document.head.appendChild(el);
      }
    }
    // The line under the title that says why the reader is asked: the server's
    // one short sentence (simple.why), drawn as it is; the whole reason
    // (simple.why_full) is its tooltip. None where the hive's answer already
    // stands beside the pill.
    function stageTrackerSimpleWhyHtml(subject, state) {
      stageTrackerSimpleWhyStyles();
      const why = stageTrackerSimpleDecisionWhyHtml(subject, state);
      if (!state.requested_changes) return why;
      const evidence = (subject.requested_changes || []).map(p =>
        (p.done ? 'Done' : 'Outstanding') + ' · ' + p.point + ' — ' + p.evidence).join('\n');
      return why + `<p class="ham-simple-why" title="${esc(evidence)}">${esc(state.requested_changes)}</p>`;
    }
    function stageTrackerSimpleDecisionWhyHtml(subject, state) {
      // The second line is for a row that wants something from a person: one
      // of the five decisions (below), or a plain "Waiting for you". A row
      // the hive is handling has none (hivecommons/hive#27691).
      if (state.outcome && state.outcome.state === 'waiting-for-you' && state.outcome.line) return `<p class="ham-simple-why">${esc(state.outcome.line)}</p>`;
      // An Open issue nobody is asked about says what it waits for: nothing
      // else on the row does (stage_tracker_open_wait.go). A held or blocked one
      // says it beside its marker.
      if (state.stage === 'Open' && !state.needs_decision && !state.marker && !state.checking && !state.answer && state.why) return `<p class="ham-simple-why">${stageTrackerSimpleRefsHtml(state.why, subject)}</p>`;
      // A reason to act and its buttons come together or not at all.
      if (!state.needs_decision || state.marker || state.answer || !state.why) return '';
      // A row that names somebody else says why it does, then the reason.
      const other = stageTrackerSimpleWaitsFor(state);
      if (other) return `<p class="ham-simple-why" title="${esc(state.why_full || state.why)}">${esc(stageTrackerSimpleWaitsWhy(other))} ${stageTrackerSimpleRefsHtml(state.why, subject)}</p>`;
      return `<p class="ham-simple-why ham-simple-why-you" title="${esc(state.why_full || state.why)}">Why you: ${stageTrackerSimpleRefsHtml(state.why, subject)}</p>`
        + (state.facts ? `<p class="ham-simple-why">${esc(state.facts)}</p>` : '')
        // Information only: nothing to press, and no choice changes with it.
        + (subject.adjudicator_says ? `<p class="ham-simple-why">${esc(subject.adjudicator_says)}</p>` : '');
    }
    function stageTrackerSimpleStripHtml(state, words, key, open, work) {
      const lit = STAGE_TRACKER_SIMPLE_COLUMNS.findIndex(c => c.name === state.stage);
      const cells = STAGE_TRACKER_SIMPLE_COLUMNS.map((c, i) => {
        // Only the lit chevron has words, all of them (stageTrackerSimpleLabel)
        // and no icon: it is as wide as they are (.ham-simple, tracker.css),
        // so it takes no short form. The other columns are their icon.
        if (i !== lit) return `<li class="ham-seg ${i < lit ? 'done' : 'todo'}" title="${esc(c.name)}">${stageTrackerIcon(c.icon, 'ham-ico', c.name)}</li>`;
        return `<li class="ham-seg active${c.name === STAGE_TRACKER_SIMPLE_MERGE ? ' ham-simple-go' : ''}" aria-current="step" title="${stageTrackerHoverAttr(stageTrackerChevronHover(words, work.lines))}">${work.say || ''}<span class="ham-chevron-copy"><span class="ham-seg-t">${esc(words)}</span></span>${work.grace || ''}${stageTrackerSimpleSecurityHtml(state)}${work.face || ''}</li>`;
      }).join('');
      const label = open ? 'Hide details' : 'Show details';
      return `${cells}<li class="ham-seg cap todo"><button type="button" class="ham-simple-more" data-ux-tier="beginner" data-action="hamSimpleToggle" data-arg0="${esc(key)}" data-stop="1" aria-expanded="${open ? 'true' : 'false'}" aria-label="${label}" title="${label}">${typeof stageTrackerRowDetailsIconHtml === 'function' ? stageTrackerRowDetailsIconHtml(open) : stageTrackerIcon('history', 'ham-ico ham-history-ico')}</button></li>`;
    }
    // Pure: links, by number, to an issue's other open pull requests.
    function stageTrackerSimpleOtherPRs(item, subject) {
      return (Array.isArray(item.linked_prs) ? item.linked_prs : []).filter(lp => lp && Number(lp.number) !== Number(subject.number) && stageTrackerLinkedPROpen(lp, item))
        .map(lp => stageTrackerPRRef(lp.number, lp.url, lp.author_kind || '', lp.author, lp.title, lp.title || '', false));
    }
    // Line 1: the issue on the left, its PR on the right. Line 2: the title.
    function stageTrackerSimpleHeadHtml(item, subject, ctx, chips) {
      const issue = item.kind === 'issue';
      const slot = issue ? { number: item.number, url: item.url, soft: !!item.claim_reference } : stageTrackerPRIssueSlot(item);
      const base = subject.kind === 'pr' ? subject : null;
      const chip = (ctx.repoChips ? stageTrackerRepoChipHtml(item.repo, ctx) : '') + (base ? stageTrackerBasePillHtml(base.base_ref, base.number) : '');
      const icon = issue ? stageTrackerIssueLeadIcon(item) : stageTrackerIcon('issue', 'ham-kind-ico');
      // A closed issue is named in words, never as the row's own number.
      const number = slot.closed ? 0 : Number(slot.number) || 0;
      const none = slot.closed ? 'closes #' + slot.number + ', already closed' : slot.text;
      const ref = number ? `<a class="ham-ref" href="${esc(slot.url || '#')}" target="_blank" rel="noopener" aria-label="#${number} (opens GitHub in a new tab)">#${number}</a>` : `<span class="ham-title ham-no-issue-t">${esc(none || '')}</span>`;
      const refs = slot.soft ? `<span class="ham-badge ham-issue-refs-chip" title="${esc(STAGE_TRACKER_SOFT_LINK_TIP)}">refs</span>` : '';
      const lead = `<div class="ham-head-main">${icon}${chip}${ref}${refs}</div>`;
      const links = base ? [stageTrackerPRRef(base.number, base.url, base.author_kind || '', base.author, base.title, base.title || '', issue)].concat(issue ? stageTrackerSimpleOtherPRs(item, base) : []) : [];
      return stageTrackerHeadColsHtml(links, (typeof stageTrackerProvenanceIconHtml === 'function' ? stageTrackerProvenanceIconHtml(item) : '') + lead, chips, '', stageTrackerTitleHtml(item.title || ''));
    }
    // The chevrons and the age, once per row (or per pull request group).
    function stageTrackerSimpleStripRowHtml(item, subject, state, train, key, open, nowMs) {
      const age = stageTrackerSimpleAge(subject);
      const seated = train.size >= STAGE_TRACKER_SIMPLE_TRAIN_MIN || state.stage === STAGE_TRACKER_SIMPLE_MERGE;
      // A Claimed row says for how long it is held once somebody is seen
      // working on it (simple.claim). Whose face it shows, waited for or at
      // work, is the server's simple.actor, as on every other stage.
      const held = !state.claim || STAGE_TRACKER_SIMPLE_CLAIM_ON.indexOf(state.claim) >= 0;
      const claim = state.stage === STAGE_TRACKER_SIMPLE_CLAIMED && held && typeof stageTrackerClaimFacts === 'function' ? stageTrackerClaimFacts(item, nowMs) : null;
      // Is somebody on it? Asked of Claimed, PR in progress and Review, and
      // answered by the face and the hover, never by the chevron's shade. A row
      // on hold or blocked answers neither.
      const review = state.stage === STAGE_TRACKER_SIMPLE_REVIEW;
      const claimed = state.stage === STAGE_TRACKER_SIMPLE_CLAIMED;
      const worked = (review || state.stage === STAGE_TRACKER_SIMPLE_PR || (claimed && !state.claim)) && typeof stageTrackerWorkLine === 'function';
      const parkedLine = typeof stageTrackerParkedLine === 'function' ? stageTrackerParkedLine(Object.assign({}, subject, { simple: state, hold: item.hold || subject.hold })) : '';
      const answer = worked ? stageTrackerWorkAnswer(item, review) : null;
      // A train of one has no place worth a word: a row that waits for a
      // refresh slot says that instead of "1st".
      const placed = seated && (train.size >= STAGE_TRACKER_SIMPLE_TRAIN_MIN || String(state.fact || '') !== STAGE_TRACKER_SIMPLE_SLOT);
      const label = stageTrackerSimpleLabel(state, subject, placed ? train.place : 0, {
        slot: stageTrackerSimpleSlotHint(subject, state, nowMs),
        behind: train.front,
        queue: state.stage === STAGE_TRACKER_SIMPLE_MERGE ? stageTrackerSimpleWords(state, subject, train.size >= STAGE_TRACKER_SIMPLE_TRAIN_MIN ? train.place : 0) : '',
        age: claim ? claim.age : '', claim: claim ? stageTrackerSimpleClaimWords(item, nowMs, claim.age) : '', now: nowMs, parked: parkedLine ? stageTrackerParkedWord({ simple: state }) : '',
        work: answer ? stageTrackerWorkState(item, review) : '', finished: !!answer && (!!answer.finished || answer.idle === 'reviewed'),
      });
      // A checking row shows no worker face either: who is on it is one of
      // the facts being read again.
      const on = worked && !label.parked && !state.checking && !state.unread;
      const workLine = on ? stageTrackerWorkLine(item, nowMs, review) : '';
      // "Draft." already opens the work line of a draft nobody is on.
      const reasons = label.reasons.filter(line => workLine.indexOf(line) !== 0);
      const words = label.words;
      // One line for a pull request in progress: what it owes, then who has it
      // or who it is offered to, with the time the hive takes it over.
      const offer = state.word && !(answer && answer.active) ? stageTrackerSimpleWaitWords(state, nowMs) : '';
      const having = offer ? offer.charAt(0).toUpperCase() + offer.slice(1) + '.' : workLine;
      const owing = state.word && !label.parked ? [state.owed, having].filter(Boolean).join(' ') : workLine;
      // The owner-grace timer chip on the lit chevron
      // (hivecommons/hive#29462), with its sentence in the chevron's hover.
      const grace = typeof stageTrackerOwnerGraceChipHtml === 'function' ? stageTrackerOwnerGraceChipHtml(item, nowMs) : '';
      const graceLine = grace && typeof stageTrackerOwnerGraceTip === 'function' && typeof stageTrackerOwnerGraceOf === 'function' ? stageTrackerOwnerGraceTip(item, stageTrackerOwnerGraceOf(item), nowMs) : '';
      const work = { lines: [parkedLine, claim ? stageTrackerClaimLine(item, nowMs) : '', owing].concat(reasons, stageTrackerSimpleSecurityHtml(state) ? [STAGE_TRACKER_SIMPLE_SECURITY_LABEL + '.'] : [], state.needs_decision ? [stageTrackerSimpleWaitsWhy(stageTrackerSimpleWaitsFor(state))] : [], graceLine ? [graceLine] : []), parked: label.parked,
        face: (!label.parked && !state.checking ? stageTrackerChevronFaceHtml(state) : '') || (claim ? stageTrackerClaimFaceHtml(item) : '') || (on ? stageTrackerWorkFaceHtml(item, review) : ''),
        say: on ? stageTrackerWorkSayHtml(item, nowMs, review) : '', grace: grace };
      return `<div class="ham-strip-row"><ol class="ham-strip" aria-label="Pipeline progress">${stageTrackerSimpleStripHtml(state, words, key, open, work)}</ol><span class="ham-simple-age" title="${esc(age.tip)}">${typeof stageTrackerRowHistoryHtml === 'function' ? stageTrackerRowHistoryHtml(item, nowMs) : ''}${esc(age.ms ? stageTrackerShortAgo(nowMs - age.ms) : '')}${stageTrackerSimpleActiveHtml(item, nowMs)}</span></div>`;
    }
    // Pure: when the row last moved, as far as the server says: the holder's
    // last comment, commit or pull request, or the last push. 0 for unknown.
    function stageTrackerSimpleActiveAt(item) {
      const w = (item && item.work) || {};
      const at = [(w.claim || {}).last_sign_at, w.last_push_at, w.last_progress_at].map(v => Date.parse(v || '') || 0);
      return Math.max(...at);
    }
    // Under the age: how long ago anything last happened on the row. The age
    // alone says how old it is, not whether somebody is on it.
    function stageTrackerSimpleActiveHtml(item, nowMs) {
      const at = stageTrackerSimpleActiveAt(item);
      if (!at || at > nowMs) return '';
      const ago = stageTrackerShortAgo(nowMs - at);
      return `<span class="ham-last-active" title="${esc('Last activity: ' + (ago === 'now' ? 'just now' : ago + ' ago'))}">${esc(ago === 'now' ? 'active' : ago + ' ago')}</span>`;
    }
    function stageTrackerSimpleRowHtml(item, stages, ctx) {
      ctx = ctx || {};
      const nowMs = Number(ctx.nowMs) || Date.now();
      const subject = stageTrackerSimpleSubject(item, ctx.items);
      const state = stageTrackerSimpleState(item);
      const key = stageTrackerItemKey(item);
      const open = !ctx.peek && _stageTrackerSimpleExpanded.has(key);
      const notes = stageTrackerNotesButtonHtml(item, hamNotesCtx(item));
      const prKeys = stageTrackerRowPRKeys(item);
      return `<div class="ham-row ham-simple${ctx.simpleTrain || ''}" tabindex="0" data-ham-kind="${esc(item.kind)}" data-ham-repo="${esc(item.repo || '')}" data-ham-stage="${Number(item.stage) || 0}"${prKeys ? ` data-ham-prs="${esc(prKeys)}"` : ''}>
        ${stageTrackerRowToolsHtml(item)}
        <div class="ham-row-head">${stageTrackerSimpleHeadHtml(item, subject, ctx, stageTrackerSimpleMarkerHtml(state.own ? item : subject, state) + notes)}</div>
        ${stageTrackerSimpleWhyHtml(state.own ? item : subject, state)}
        ${!open && typeof stageTrackerForgeWarningsHtml === 'function' ? stageTrackerForgeWarningsHtml(item) : ''}
        ${stageTrackerSimpleStripRowHtml(item, subject, state, stageTrackerSimpleTrain(item, stages), key, open, nowMs)}
        ${open ? stageTrackerSimpleDetailHtml(item, subject, state, stages, ctx, nowMs) : stageTrackerNotesPanelHtml(item, hamNotesCtx(item))}
      </div>`;
    }
    // The Detailed row, under the reason and the time in the current stage.
    function stageTrackerSimpleDetailHtml(item, subject, state, stages, ctx, nowMs) {
      const since = Date.parse(subject.stage_since || '');
      const facts = [state.why_full || state.why, since ? 'In this stage for ' + stageTrackerShortAgo(nowMs - since) : ''].filter(Boolean).join(' · ');
      return `<div class="ham-simple-detail">${facts ? `<p class="ham-simple-facts">${esc(facts)}</p>` : ''}${stageTrackerRowHtml(item, stages, ctx)}</div>`;
    }

    // ---- merge trains ----
    // The train a row belongs to: a merge train, or the recorded base-refresh
    // group (tracker-preparation.js). size, front and place come from one list
    // of the members the train has now, so the header counts the places the
    // rows show and names the one marked 1st. place is 1-based, 0 unknown.
    // The header is keyed by the train's own repository and base: the first
    // row is often an issue, which has no base (hivecommons/hive#27841).
    function stageTrackerSimpleTrain(item, stages) {
      const rt = stageTrackerRowTrain(item);
      if (rt) return { key: stageTrackerTrainKey(item), size: Number(rt.mt.size) || 0, front: Number((rt.mt.members || [])[0] || rt.mt.front) || 0, place: Number(rt.mt.position) || 0,
        repo: item.repo, base: '', train: String(rt.mt.id || '') };
      const info = stageTrackerPreparationRowInfo(item, stages);
      if (!info) return { key: '', size: 0, front: 0, place: 0 };
      // Tickets that expired or whose PR closed are not in group.members; one
      // whose PR this payload does not carry has no row to be counted with.
      const group = _stageTrackerPreparationInline[info.groupIndex];
      const riders = group.members.filter(m => m.row);
      return { key: 'preparation:' + info.groupIndex, size: riders.length, front: Number(riders[0].ticket.number), place: riders.indexOf(info.members[0]) + 1,
        repo: group.queue.repo, base: group.queue.base_ref, train: '', next: stageTrackerTrainFrontWords(riders, 'front ') };
    }
    // Rows with one header line above each run of train members. rowOf draws
    // entry i; its third argument is the rail class for a member.
    function stageTrackerSimpleRows(entries, rowOf, stages) {
      const trains = entries.map(e => {
        const it = e && e.group ? e.item : e;
        const t = it ? stageTrackerSimpleTrain(it, stages) : null;
        return t && t.key && t.size >= STAGE_TRACKER_SIMPLE_TRAIN_MIN ? t : null;
      });
      const out = [], runs = {}, combinedShown = new Set();
      entries.forEach((e, i) => {
        const t = trains[i], prev = trains[i - 1], next = trains[i + 1];
        if (t && (!prev || prev.key !== t.key)) {
          runs[t.key] = (runs[t.key] || 0) + 1;
          // The header always names how the train merges
          // (stageTrackerMergeTrainHead, hivecommons/hive#27656).
          const it = e && e.group ? e.item : e;
          const more = stageTrackerSimpleSlotWaiters(entries, trains, { repo: it && it.repo, base_ref: t.base || it && it.base_ref });
          const rest = t.size + ' PRs' + (t.next || ' · front #' + t.front) + (more ? ' · ' + more + ' more waiting for a refresh slot' : '');
          const icon = stageTrackerTrainIconHtml('ham-train-icon');
          const pill = typeof stageTrackerMergeTrainHead === 'function'
            ? stageTrackerMergeTrainPillHtml(stageTrackerMergeTrainHead(t.repo, t.base || stageTrackerTrainBase(it, t.train), rest, t.train), icon)
            : `<span class="ham-train-chip">${icon} ${esc('Merge train · ' + rest)}</span>`;
          out.push({ key: 'simple-train:' + t.key + ':' + runs[t.key], html: `<div class="ham-train-head" role="row">${pill}</div>` });
          // The combined change request is a row of its own under the first
          // header of its base (hivecommons/hive#28786): with trains on and a
          // batch under test, the train pull request is linked where its
          // members are drawn, once per base.
          if (typeof stageTrackerCombinedRowHtml === 'function' && typeof stageTrackerMergeTrainMode === 'function') {
            const base = t.base || (it && it.base_ref) || stageTrackerTrainBase(it, t.train);
            const combinedKey = 'simple-combined:' + (t.repo || '') + '|' + base;
            if (!combinedShown.has(combinedKey)) {
              const combined = stageTrackerCombinedRowHtml(stageTrackerMergeTrainMode(t.repo, base));
              if (combined) { combinedShown.add(combinedKey); out.push({ key: combinedKey, html: combined }); }
            }
          }
        }
        out.push(rowOf(e, i, t ? ' ham-train' + (!next || next.key !== t.key ? ' ham-train-last' : '') : ''));
      });
      return out;
    }

    // ---- actions and toasts ----
    // Pure: what a Simple row's button acts on: the item the row speaks for,
    // or the issue itself when the question is its own (simple.own).
    // null when the click did not come from a row that asks for a decision,
    // so the Detailed view's own mapping stands.
    const STAGE_TRACKER_SIMPLE_VERBS = ['decide:approve', 'decide:direction', 'decide:queue-merge', 'decide:merge-now', 'decide:delegate', 'decide:allow-ci', 'gate:confirm-sentinel'];
    function stageTrackerSimpleActionItems(items, id) {
      if (STAGE_TRACKER_SIMPLE_VERBS.indexOf(id) < 0 || !items.length || !stageTrackerSimpleOn()) return null;
      const rows = _stageTracker && _stageTracker.items;
      return items.every(it => stageTrackerSimpleState(it).needs_decision) ? items.map(it => stageTrackerSimpleState(it).own ? it : stageTrackerSimpleSubject(it, rows)) : null;
    }
    const STAGE_TRACKER_SIMPLE_UNREACHABLE = 'could not reach GitHub, try again';
    const STAGE_TRACKER_SIMPLE_FAILED = 'not done, try again';
    const STAGE_TRACKER_SIMPLE_NETWORK_RE = /HTTP 5\d\d|gateway|network|failed to fetch|load failed|timed? ?out|rate limit/i;
    // What happened, by the action the server says it took.
    const STAGE_TRACKER_SIMPLE_OUTCOMES = {
      approved: 'approved', 'queued-for-merge': 'approved, merging', merged: 'merged', 'rebase-queued': 'approved, rebasing first', 'sentinel-confirmed': 'approved', 'triage-accepted': 'approved',
      adopted: 'sent back for rework', directed: 'sent back for rework', dispatched: 'sent back for rework', closed: 'closed', 'released-to-queue': 'sent back for rework', 'given-back-to-agents': 'handed to an agent', 'owner-will-do': 'waiting for you: you said you will do this',
      recommended: 'left to you', refused: 'left to you', 'no-effect': 'left to you', 'noop-already-applied': 'already done', 'decided-each': 'decided for each PR',
    };
    // The rules whose outcome is already one plain sentence (the early-stage
    // answers, pkg/delegatedecision/early_stage.go).
    const STAGE_TRACKER_SIMPLE_SENTENCE_RE = /^(owner-must-choose-|blocker-resolved$|stale-claim-released$|claim-already-done$|open-proposal-accepted$)/;
    // Pure: "crux#299: approved". A failure is a person's old change request,
    // or an error worth a retry; status codes stay behind "details".
    function stageTrackerSimpleToastLine(result, item) {
      const t = result.target || {};
      const repo = String(t.repo || item.repo || '');
      const who = Array.isArray(item.changes_requested_by) ? item.changes_requested_by.map(w => String(w).replace(/^@/, '')).filter(Boolean).join(', ') : '';
      const failed = result.action === 'error' || result.action === 'refused';
      const ref = repo.split('/').pop() + '#' + (Number(t.number) || Number(item.number) || 0) + ': ';
      if (!failed && result.outcome && STAGE_TRACKER_SIMPLE_SENTENCE_RE.test(String(result.rule || ''))) return ref + result.outcome.replace(/\.$/, '');
      const what = failed && who ? 'not approved, old change request from ' + who + ' is still open'
        : result.action === 'noop-already-applied' && result.rule && result.outcome && !/^No change/.test(result.outcome) ? stageTrackerSimpleClip(result.outcome)
        : result.action === 'error' ? (STAGE_TRACKER_SIMPLE_NETWORK_RE.test(String(result.outcome || '')) ? STAGE_TRACKER_SIMPLE_UNREACHABLE : STAGE_TRACKER_SIMPLE_FAILED)
          : STAGE_TRACKER_SIMPLE_OUTCOMES[result.action] || STAGE_TRACKER_ACTION_WORDS[result.action] || 'done';
      return ref + what;
    }
    // The toast's one line, and the element its long text goes into.
    function stageTrackerSimpleToastBody(el, line) {
      const head = document.createElement('div');
      head.className = 'ham-result-head';
      head.textContent = line;
      const more = document.createElement('details');
      more.className = 'ham-simple-toast-more';
      const summary = document.createElement('summary');
      summary.textContent = 'details';
      more.appendChild(summary);
      more.addEventListener('click', e => e.stopPropagation());
      el.appendChild(head);
      el.appendChild(more);
      return more;
    }
