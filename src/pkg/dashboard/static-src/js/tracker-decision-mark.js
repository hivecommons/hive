    /* ---- An acted-on row keeps moving until it changes --------------------
       Owner (2026-12-23): "they must see that 'hive deciding' animation until
       the chevron moves to the next step - backwards or forwards". The
       pending entries (tracker-actions.js) end with the request or after
       STAGE_TRACKER_ACTING_MAX_MS, so a row looked idle before its decision
       showed. A mark outlives them: it records which chevron was lit at the
       click, and the row wears the action's acting caption ("Hive deciding…")
       until another one lights or the row leaves the board. A mark that runs
       out on an unchanged row stays, still, and the chevron's hover says so. */
    // The hive says a decision shows "within 30 min"; past that, stop.
    const STAGE_TRACKER_DECISION_MARK_MAX_MS = 30 * 60 * 1000;
    // sessionStorage, so a reload of this tab keeps the marks.
    const STAGE_TRACKER_DECISION_MARK_KEY = 'hive.tracker.decision-marks';
    // Row actions that change nothing on the row: this viewer's own follow,
    // and a rescan. Every other one marks its row.
    const STAGE_TRACKER_DECISION_UNMARKED = ['watch', 'unwatch', 'retry'];
    // The ones that settle a decision: every decide: verb, and the gate verbs
    // (the Simple view's Approve is one of them on a sentinel hold).
    const STAGE_TRACKER_DECISION_VERB_RE = /^(?:decide|gate):/;
    // The server's own word that a recorded decision is not taking effect.
    const STAGE_TRACKER_DECISION_ENDED_STATES = ['stuck', 'failed', 'blocked'];
    // The verdicts that leave the choice with a person: the row will not move
    // until they act.
    const STAGE_TRACKER_DECISION_OWNER_VERDICTS = ['recommend-only', 'owner-only', 'operator-action', 'refused'];
    // A ticking clock ("Soaking · 4m left") is not a new status.
    const STAGE_TRACKER_DECISION_CLOCK_RE = /\b(?:now|\d+\s*(?:min|[smhdw]))\b/g;
    // A release the ledger recorded, whose claim is back: see
    // stageTrackerDecisionQuietText.
    const STAGE_TRACKER_CLAIM_RELEASE = 'claim:release';
    const STAGE_TRACKER_CLAIM_BACK = 'Release was recorded but the claim came back.';
    // Pure: who holds the item, to tell the same claim from a new one.
    function stageTrackerDecisionHolder(item) {
      const c = item && item.claimant;
      return c ? [c.kind, c.login, c.agent, c.hive].map(v => String(v || '')).join('|') : '';
    }

    // Item key → { at, caption, raw, state, acted, decision, quiet, note, seen: { view: signature } }.
    // state is '' on a decision, which ends only when the chevron moves. An
    // action that may not move the row (a hold) also ends on new words, a new
    // label or a marker. quiet: no longer animating; note: why, when known.
    let _stageTrackerDecisionMarks = stageTrackerDecisionMarksLoad();
    function stageTrackerDecisionMarksLoad() {
      try {
        const saved = JSON.parse(sessionStorage.getItem(STAGE_TRACKER_DECISION_MARK_KEY));
        const marks = {};
        for (const [key, m] of Object.entries(saved || {})) {
          if (!m || !(Number(m.at) > 0) || !m.seen || typeof m.seen !== 'object') continue;
          marks[key] = m;
          if (!m.quiet) stageTrackerDecisionMarkTimer(m);
        }
        return marks;
      } catch { return {}; }
    }
    function stageTrackerDecisionMarksSave() {
      try { sessionStorage.setItem(STAGE_TRACKER_DECISION_MARK_KEY, JSON.stringify(_stageTrackerDecisionMarks)); } catch { /* private mode / quota */ }
    }
    // An idle board may not render again: the limit has its own timer.
    function stageTrackerDecisionMarkTimer(mark) {
      setTimeout(() => stageTrackerPendingSync(document.getElementById('activity-monitor-panel')), Math.max(0, mark.at + STAGE_TRACKER_DECISION_MARK_MAX_MS - Date.now()) + 1);
    }

    // Pure: the payload's own stage, for a row that is not drawn.
    function stageTrackerDecisionRaw(item) {
      return item ? String(Number(item.stage) || 0) : '';
    }
    // Pure: the server's newest action record behind a row (an issue's may be
    // on its one covering PR).
    function stageTrackerDecisionActed(item) {
      const linked = item && Array.isArray(item.linked_prs) ? item.linked_prs : [];
      return (item && item.last_operator_action) || (linked.length === 1 && linked[0].last_operator_action) || null;
    }
    // The two views word a chevron differently, so each has its own baseline.
    function stageTrackerDecisionView() {
      return typeof stageTrackerSimpleOn === 'function' && stageTrackerSimpleOn() ? 'simple' : 'detailed';
    }
    // What a drawn row says: the lit chevron's place in its strip and its
    // words. '' when the row has no strip.
    function stageTrackerDecisionSignature(node) {
      // An issue under its pull request (tracker-pr-group.js) has no strip: it
      // changes when its own question goes away.
      if (node.classList.contains('ham-pr-group-issue')) return node.getAttribute('data-ham-own') === null ? 'rides|' : 'asks|';
      const strip = node.querySelector(':scope > .ham-strip-row');
      if (!strip) return '';
      // A PR chevron that only waits on a running CI or Review track is
      // settled, not lit.
      const lit = strip.querySelector(':scope > .ham-strip > .ham-seg.active:not(.ham-settled-current)');
      if (!lit) return '-1|';
      const copy = lit.querySelector('.ham-chevron-copy, .ham-seg-t');
      const words = String((copy && copy.textContent) || '').replace(/\s+/g, ' ').trim();
      return Array.from(lit.parentNode.children).indexOf(lit) + '|' + words.replace(STAGE_TRACKER_DECISION_CLOCK_RE, '#');
    }
    // Drawn rows and sub-rows by item key.
    function stageTrackerDecisionNodes(el) {
      const nodes = {};
      if (!el || typeof el.querySelectorAll !== 'function') return nodes;
      for (const n of Array.from(el.querySelectorAll('[data-ham-key], [data-ham-sub-key]'))) nodes[n.getAttribute('data-ham-sub-key') || n.getAttribute('data-ham-key')] = n;
      return nodes;
    }

    // Start: called as the request is sent. true when the action's rows are
    // now marked.
    function stageTrackerDecisionMark(id, keys, caption, now) {
      if (STAGE_TRACKER_DECISION_UNMARKED.indexOf(id) >= 0) return false;
      const decision = STAGE_TRACKER_DECISION_VERB_RE.test(String(id || ''));
      const el = document.getElementById('activity-monitor-panel');
      const nodes = stageTrackerDecisionNodes(el);
      for (const key of keys) {
        const item = stageTrackerItemByKey(_stageTracker, key);
        const mark = { at: typeof now === 'number' ? now : Date.now(), raw: stageTrackerDecisionRaw(item), state: decision ? '' : stageTrackerItemState(item), decision, caption: caption || 'acting…', released: id === STAGE_TRACKER_CLAIM_RELEASE ? stageTrackerDecisionHolder(item) : '', quiet: false, note: '', acted: String((stageTrackerDecisionActed(item) || {}).at || ''), seen: {} };
        const sig = nodes[key] ? stageTrackerDecisionSignature(nodes[key]) : '';
        if (sig) mark.seen[stageTrackerDecisionView()] = sig;
        _stageTrackerDecisionMarks[key] = mark;
        stageTrackerDecisionMarkTimer(mark);
      }
      stageTrackerDecisionMarksSave();
      stageTrackerPendingSync(el);
      return true;
    }
    // Stop, and let the hover say what is owed: the hive answered that it will
    // not carry this out (a person must choose, refused, no effect).
    function stageTrackerDecisionQuiet(keys, note) {
      for (const key of keys) if (_stageTrackerDecisionMarks[key]) Object.assign(_stageTrackerDecisionMarks[key], { quiet: true, note: String(note || '') });
      stageTrackerDecisionMarksSave();
      stageTrackerPendingSync(document.getElementById('activity-monitor-panel'));
    }
    // Stop at once: the request failed.
    function stageTrackerDecisionUnmark(keys) {
      for (const key of keys) delete _stageTrackerDecisionMarks[key];
      stageTrackerDecisionMarksSave();
      stageTrackerPendingSync(document.getElementById('activity-monitor-panel'));
    }

    // Pure: what the chevron's hover says once a mark went quiet.
    function stageTrackerDecisionQuietText(mark, now, item) {
      if (mark.released && mark.released === stageTrackerDecisionHolder(item)) return STAGE_TRACKER_CLAIM_BACK;
      if (mark.note) return 'Your decision is needed: ' + mark.note;
      const ago = ' recorded ' + stageTrackerShortAgo(now - mark.at) + ' ago; the row has not ';
      return mark.decision ? 'Decision' + ago + 'moved yet' : 'Action' + ago + 'changed yet';
    }
    // Has the row changed (or left the board) since the click? Records the
    // baseline of a view (or of a row drawn for the first time) while the
    // payload still reads as it did.
    function stageTrackerDecisionChanged(key, mark, item, node) {
      if (!item) return true;
      if (mark.state && stageTrackerItemState(item) !== mark.state) return true;
      const sig = node ? stageTrackerDecisionSignature(node) : '';
      const view = stageTrackerDecisionView();
      // Off this page or filtered out, but its chevron was seen: judged when
      // it is drawn again.
      if (mark.seen[view]) {
        const part = v => (mark.decision ? v.split('|')[0] : v);
        return !!sig && part(mark.seen[view]) !== part(sig);
      }
      if (stageTrackerDecisionRaw(item) !== mark.raw) return true;
      if (sig) { mark.seen[view] = sig; stageTrackerDecisionMarksSave(); }
      return false;
    }
    // Is it time to stop moving? At the limit, or when the server says the
    // recorded decision is not taking effect or is a person's to make. null
    // while it is not, else what the person is asked ('' when unknown).
    function stageTrackerDecisionSpent(mark, item, now) {
      const acted = stageTrackerDecisionActed(item);
      if (acted && String(acted.at || '') !== mark.acted) {
        if (mark.decision && STAGE_TRACKER_DECISION_OWNER_VERDICTS.indexOf(acted.verdict) >= 0) return String(acted.human || acted.detail || '');
        if (STAGE_TRACKER_DECISION_ENDED_STATES.indexOf(acted.state) >= 0) return String(acted.human || '');
      }
      return now - mark.at > STAGE_TRACKER_DECISION_MARK_MAX_MS ? '' : null;
    }
    // The quiet line leads the lit chevron's hover (its title, and the
    // Detailed view's own tooltip); '' takes it away again.
    function stageTrackerDecisionHover(node, line) {
      const lit = node.querySelector(':scope > .ham-strip-row > .ham-strip > .ham-seg.active');
      if (!lit) return;
      const had = lit.getAttribute('data-ham-quiet');
      if (!line && had === null) return;
      if (had === null) lit.setAttribute('data-ham-quiet', lit.getAttribute('title') || '');
      const own = lit.getAttribute('data-ham-quiet');
      // The chevron's own words stay the first line.
      const [words, ...rest] = own.split('\n');
      const title = [words, line, ...rest].filter(Boolean).join('\n');
      if (title) lit.setAttribute('title', title); else lit.removeAttribute('title');
      if (!line) lit.removeAttribute('data-ham-quiet');
      const tip = lit.querySelector('.ham-chevron-tip');
      if (!tip) return;
      const old = tip.querySelector('.ham-quiet-line');
      if (old) old.remove();
      if (line) {
        const el = document.createElement('span');
        el.className = 'ham-quiet-line';
        el.appendChild(document.createTextNode(line + '\n'));
        tip.insertBefore(el, tip.querySelector('.ham-tip-rest') || tip.firstChild);
      }
    }
    // Run by stageTrackerPendingSync, so on every render: drop the marks whose
    // row changed, and quiet the spent ones. A settled action's own caption leaves with its
    // mark; it must not cover the new words.
    function stageTrackerDecisionMarkSync(el, now) {
      const at = typeof now === 'number' ? now : Date.now();
      const nodes = stageTrackerDecisionNodes(el);
      const d = _stageTracker;
      // No board yet (a reload before the first payload): nothing to compare.
      const board = !!d && d.status !== 'initializing' && Array.isArray(d.items);
      let dirty = false;
      for (const key of Object.keys(_stageTrackerDecisionMarks)) {
        const mark = _stageTrackerDecisionMarks[key];
        const item = board ? stageTrackerItemByKey(d, key) : null;
        if (board && stageTrackerDecisionChanged(key, mark, item, nodes[key])) { delete _stageTrackerDecisionMarks[key]; dirty = true; }
        else if (!mark.quiet) {
          const note = stageTrackerDecisionSpent(mark, item, at);
          if (note !== null) { Object.assign(mark, { quiet: true, note }); dirty = true; }
        }
      }
      if (dirty) stageTrackerDecisionMarksSave();
      const moving = k => k in _stageTrackerDecisionMarks && !_stageTrackerDecisionMarks[k].quiet;
      for (const p of _stageTrackerPending) if (p.marked && p.key) p.keys = p.keys.filter(k => p.marked.indexOf(k) < 0 || moving(k));
      _stageTrackerPending = _stageTrackerPending.filter(p => p.keys.length);
      for (const key of Object.keys(nodes)) {
        const mark = _stageTrackerDecisionMarks[key];
        stageTrackerDecisionHover(nodes[key], mark && mark.quiet ? stageTrackerDecisionQuietText(mark, at, stageTrackerItemByKey(d, key)) : '');
      }
    }
    // The captions of the rows that still wait, over whatever a pending entry
    // put there: "Hive deciding…" stays until the chevron moves. A closed or
    // merged row keeps its last word.
    function stageTrackerDecisionMarkCaptions(want) {
      const last = {};
      for (const p of _stageTrackerPending) if (p.terminal) for (const k of p.keys) last[k] = true;
      for (const [key, mark] of Object.entries(_stageTrackerDecisionMarks)) if (!mark.quiet && !last[key]) want[key] = mark.caption;
    }
