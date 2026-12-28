    const STAGE_TRACKER_ACTED_STATES = ['waiting', 'addressed', 'stuck', 'pending', 'failed', 'executing', 'blocked'];
    const STAGE_TRACKER_ACTED_FILTERS = ['any', 'awaiting', 'acted', 'stuck'];
    const STAGE_TRACKER_ACTED_STUCK_DEFAULT_S = 30 * 60;
    // Every state wears the same history mark (the clock-and-arrow the
    // column header uses): the badge is an audit affordance, never a "done"
    // tick. Colour and border carry the state; the aria-label says it in words.
    const STAGE_TRACKER_HISTORY_ICON = '<svg class="ham-ico ham-history-ico" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">' + STAGE_TRACKER_ICONS.history + '</svg>';
    const STAGE_TRACKER_ACTED_GLYPH = { waiting: STAGE_TRACKER_HISTORY_ICON, addressed: STAGE_TRACKER_HISTORY_ICON, stuck: STAGE_TRACKER_HISTORY_ICON, pending: STAGE_TRACKER_HISTORY_ICON, failed: STAGE_TRACKER_HISTORY_ICON, executing: STAGE_TRACKER_HISTORY_ICON, blocked: STAGE_TRACKER_HISTORY_ICON };

    /* ---- the history list (hivecommons/hive#27659) -----------------------
       The row's history icon (the badge below, beside the elapsed time in
       the age/since cell) hovers, focuses or taps into the shared
       .config-info tooltip portal, which lists what people did to the item
       from the dashboard: every signed-in person's actions, oldest first,
       the 10 newest shown and the earlier ones counted. The list reads the
       payload's operator_actions (the operator action ledger, capped
       server-side); starring never reaches the ledger, so it is not
       history. */
    // How many lines the hover lists (the server sends the same 10 newest).
    const STAGE_TRACKER_HISTORY_LIST_MAX = 10;
    // A typed note is cut at a word, like the Simple row's why line.
    const STAGE_TRACKER_HISTORY_NOTE_MAX = 80;
    // What the person did, in the past tense a history list reads in
    // ("Approved"), not the menu's imperative ("Approve").
    const STAGE_TRACKER_HISTORY_WORDS = {
      approve: 'Approved', 'give-direction': 'Gave direction', 'let-hive-decide': 'Let hive decide',
      'close-superseded': 'Closed as superseded', wontfix: "Closed as won't-fix", 'close-read': 'Closed as read',
      'close-issue': 'Closed the issue', hold: 'Put on hold', release: 'Released the hold',
      'accept-triage': 'Accepted triage', 'mark-needs-human': 'Marked needs-human',
      'merge-now': 'Merged it', 'queue-merge': 'Approved, queued for merge',
      adopt: 'Adopted', 'adopt-now': 'Adopted', reroute: 'Rerouted', 're-author': 'Re-authored',
      'release-queue': 'Released to the fix queue', 'release-filed-for-help': 'Released the filer to work on it',
      'give-back-to-agents': 'Gave it back to agents', 'confirm-sentinel': 'Confirmed safe',
      watch: 'Watched', unwatch: 'Stopped watching',
    };
    // Pure: the row's history events and their total count — the item's
    // own, else (an issue row drawn over its single covering PR) that PR's;
    // null when the row has none recorded.
    function stageTrackerHistoryOf(item) {
      if (!item) return null;
      const own = Array.isArray(item.operator_actions) ? item.operator_actions : [];
      if (own.length) return { events: own, count: Math.max(own.length, Number(item.operator_action_count) || 0) };
      const linked = Array.isArray(item.linked_prs) ? item.linked_prs : [];
      if (item.kind === 'issue' && linked.length === 1) {
        const lp = Array.isArray(linked[0].operator_actions) ? linked[0].operator_actions : [];
        if (lp.length) return { events: lp, count: Math.max(lp.length, Number(linked[0].operator_action_count) || 0) };
      }
      return null;
    }
    // Pure: the local clock time (14:32) a history line leads with.
    function stageTrackerHistoryClock(atMs) {
      const d = new Date(Number(atMs) || 0);
      const p = n => (n < 10 ? '0' : '') + n;
      return p(d.getHours()) + ':' + p(d.getMinutes());
    }
    // Pure: a typed note cut at a word.
    function stageTrackerHistoryClip(text) {
      const t = String(text || '').replace(/\s+/g, ' ').trim();
      return t.length > STAGE_TRACKER_HISTORY_NOTE_MAX ? t.slice(0, STAGE_TRACKER_HISTORY_NOTE_MAX - 1).replace(/\s+\S*$/, '') + '…' : t;
    }
    // Pure: one history line — when (the local time plus how long ago),
    // who (a plain login, never a link), and what in plain words. Times
    // are <time datetime> elements; a target names what it pointed at
    // ("Closed as superseded by #N"), a note is cut.
    function stageTrackerHistoryLineHtml(ev, nowMs) {
      if (!ev) return '';
      const atMs = Date.parse(ev.at || '');
      const clock = atMs ? stageTrackerHistoryClock(atMs) : '';
      const ago = atMs ? stageTrackerActedAgo((Number(nowMs) || Date.now()) - atMs) : '';
      const word = STAGE_TRACKER_HISTORY_WORDS[ev.action] || stageTrackerActedLabel(ev.action);
      const target = String(ev.target || '');
      const pointed = target ? (/^#?\d+$/.test(target) ? ' by #' + target.replace(/^#/, '') : ' to ' + target) : '';
      const note = ev.note ? ': ' + stageTrackerHistoryClip(ev.note) : '';
      const when = atMs ? `<time datetime="${esc(ev.at)}">${esc(clock)}</time>${ago ? ' (' + esc(ago) + ')' : ''} · ` : '';
      return `<span class="ham-history-line">${when}${esc(ev.actor ? '@' + ev.actor : 'someone')} · ${esc(word + pointed)}${note ? esc(note) : ''}</span>`;
    }
    // Pure: the hover's list — the heading names the count, the lines are
    // oldest first, and the actions older than the 10 shown are counted,
    // not listed. '' when the row has no history (the badge then falls
    // back to the single-action tip).
    function stageTrackerHistoryListHtml(item, nowMs) {
      const h = stageTrackerHistoryOf(item);
      if (!h) return '';
      const shown = h.events.slice(-STAGE_TRACKER_HISTORY_LIST_MAX);
      const lines = shown.map(ev => stageTrackerHistoryLineHtml(ev, nowMs)).join('');
      const earlier = Math.max(0, h.count - shown.length);
      return `<span class="ham-history-count">History: ${h.count} action${h.count === 1 ? '' : 's'}</span>${lines}` +
        (earlier > 0 ? `<span class="ham-history-earlier">+${earlier} earlier action${earlier === 1 ? '' : 's'}</span>` : '');
    }
    function stageTrackerActedLabel(action) { return STAGE_TRACKER_ACTED_LABELS[action] || String(action || '').replace(/-/g, ' '); }
    // Pure: the record a row's badge reads — the item's own, else (an issue
    // row drawn over its single covering PR) that PR's; null when none.
    function stageTrackerActedSource(item) {
      if (!item) return null;
      // A failure this client just saw outranks an older server record
      // (hivecommons/hive#15436): the badge goes red at once.
      const failed = typeof stageTrackerActionFailureOf === 'function' ? stageTrackerActionFailureOf(item) : null;
      if (failed) return { item, action: failed, count: (Number(item.operator_action_count) || 0) + 1 };
      if (item.last_operator_action) return { item, action: item.last_operator_action, count: Number(item.operator_action_count) || 1 };
      const linked = Array.isArray(item.linked_prs) ? item.linked_prs : [];
      if (item.kind === 'issue' && linked.length === 1 && linked[0].last_operator_action) {
        return { item: { repo: item.repo, number: linked[0].number, kind: 'pr', stage: linked[0].stage || 0, modifiers: linked[0].modifiers || [], reason: linked[0].reason || '', caption: linked[0].caption || '', decision_needed: linked[0].decision_needed || null, decided: linked[0].decided || null }, action: linked[0].last_operator_action, count: Number(linked[0].operator_action_count) || 1 };
      }
      return null;
    }
    // Pure: the badge state as of nowMs. The server judges `stuck` when it
    // builds the payload; a row still `waiting` ages into `stuck` here once
    // the window passes, so the badge turns amber between refreshes too.
    function stageTrackerActedState(action, nowMs) {
      if (!action) return '';
      let state = STAGE_TRACKER_ACTED_STATES.indexOf(action.state) >= 0 ? action.state : 'waiting';
      if (state === 'waiting') {
        const at = Date.parse(action.at || '');
        const windowMs = (Number(action.stuck_after_seconds) || STAGE_TRACKER_ACTED_STUCK_DEFAULT_S) * 1000;
        if (at && (Number(nowMs) || Date.now()) - at >= windowMs) state = 'stuck';
      }
      return state;
    }
    // Pure: minutes/hours/days in words for the badge tooltip.
    function stageTrackerActedAgo(ms) {
      const min = Math.max(0, Math.floor((Number(ms) || 0) / 60000));
      if (min < 1) return 'just now';
      if (min < 60) return min + ' min ago';
      const h = Math.floor(min / 60);
      if (h < 48) return h + ' h ago';
      return Math.floor(h / 24) + ' d ago';
    }
    function stageTrackerActedOutcomeWords(action) {
      switch (action.outcome) {
        case 'applied': return 'done' + (action.detail ? ' — ' + stageTrackerActedPlain(action.detail) : '');
        case 'no-op': return 'nothing changed' + (action.detail ? ': ' + stageTrackerActedPlain(action.detail) : '');
        case 'failed': return 'failed' + (action.detail ? ' — ' + stageTrackerActedPlain(action.detail) : '');
        case 'pending': return action.action === 'merge-now' ? 'rebasing, then merging…' : (action.action === 'queue-merge' ? 'queued for merge — hive merges it on its next pass once CI is green' : 'the hive is deciding…');
        case 'executing': return (action.detail ? stageTrackerActedPlain(action.detail) : 'decided — the hive is carrying it out…');
        case 'no-effect': return "hasn't taken effect" + (action.detail ? ' — ' + stageTrackerActedPlain(action.detail) : '');
        case 'blocked': return 'blocked' + (action.detail ? ' — ' + stageTrackerActedPlain(action.detail) : '');
        case 'superseded-by-state-change': return 'the item moved on by itself';
      }
      return action.outcome || '';
    }
    // Pure: the stage in plain words, never a code ("Merge gate", not 085).
    function stageTrackerActedStageName(n) {
      const num = Number(n) || 0;
      const st = ((_stageTracker && _stageTracker.stages) || []).find(s => Number(s.number) === num);
      return st && (st.short || st.label) ? (st.short || st.label) : (num ? 'stage ' + num : 'an unknown stage');
    }
    // Pure: operator-facing gloss for the slugs the hive writes into stage
    // reasons and endpoint status words. Unknown input is returned with its
    // dashes and colons spelled as words so nothing reads like a code.
    const STAGE_TRACKER_ACTED_PLAIN = {
      'contributor-lane:changes-requested': 'a reviewer requested changes; needs a new commit',
      'contributor-lane:approved': 'a reviewer approved it',
      'contributor-lane:ci-failed': 'CI failed on the latest commit',
      'needs-rebase': 'needs a rebase onto the base branch',
      'needs-human': 'waiting on a person',
      'needs-decision': 'waiting on your decision',
      unparked: 'released to the hive',
      'approval-commented': 'your approval was posted as a comment',
      closed: 'closed on GitHub',
      held: 'put on hold',
      released: 'hold released',
      'already accepted': 'it was already accepted',
      'approval-recorded': 'recorded your approval', 'rebase-kicked': 'started the rebase', rebased: 'rebased it onto the base branch', 'ci-green': 'saw CI go green', merged: 'merged it',
      'rebase-conflict': 'the rebase conflicts', 'ci-red': 'CI went red on the rebased head', 'rebase-timeout': 'the rebase did not land in time', 'head-not-pushable': 'the hive cannot push to this fork', 'foreign-head': 'the head moved after your approval, pushed by someone other than the hive',
    };
    function stageTrackerActedPlain(text) {
      const t = String(text || '').trim();
      if (!t) return '';
      if (STAGE_TRACKER_ACTED_PLAIN[t]) return STAGE_TRACKER_ACTED_PLAIN[t];
      if (/^hive decided: /.test(t)) return t.replace(/^hive decided: /, 'the hive decided: ').replace(/ \(([^)]+)\)/, (m, r) => ' (rule: ' + r.replace(/[-_:]/g, ' ') + ')');
      if (/^decided: /.test(t)) return t.replace(/^decided: /, 'the hive decided: ').replace(/ \(([^)]+)\)/, (m, r) => ' (rule: ' + r.replace(/[-_:]/g, ' ') + ')');
      if (/^[a-z0-9]+([-_:][a-z0-9]+)+$/.test(t)) return t.replace(/[-_:]/g, ' ');
      // Slugs inside a sentence ("… — contributor-lane:changes-requested blocks it").
      return t.replace(/\b[a-z0-9]+(?:[-_:][a-z0-9]+)+\b/g, m => STAGE_TRACKER_ACTED_PLAIN[m] || (/[a-z]/.test(m) ? m.replace(/[-_:]/g, ' ') : m));
    }
    // Row-menu action id each ledger action was submitted under, so the
    // option the owner just took is not offered back to them.
    const STAGE_TRACKER_ACTED_OPTION_ID = { 'let-hive-decide': 'decide:delegate', approve: 'decide:approve', 'give-direction': 'decide:direction', 'close-superseded': 'decide:close-superseded', wontfix: 'decide:close-wontfix', 'close-read': 'decide:close-read', 'close-issue': 'decide:close-issue', 'release-filed-for-help': 'decide:release-filed-for-help', 'give-back-to-agents': 'decide:give-back-to-agents', 'accept-triage': 'accept-triage', hold: 'hold', 'merge-now': 'decide:merge-now', 'queue-merge': 'decide:queue-merge', 're-author': 'decide:adopt', adopt: 'decide:adopt', 'adopt-now': 'decide:adopt-now', reroute: 'decide:reroute', 'release-queue': 'decide:release-queue' };
    // Pure: what the owner can still do when their action changed nothing
    // (no-op) or the item has not moved (stuck): the enabled options from
    // the row's decision_needed payload, minus the one just taken.
    function stageTrackerActedOptions(item, action, state) {
      if (!(action.outcome === 'no-op' || state === 'stuck' || state === 'failed' || state === 'blocked')) return '';
      const dn = item && item.decision_needed;
      const opts = dn && Array.isArray(dn.options) ? dn.options : [];
      const taken = STAGE_TRACKER_ACTED_OPTION_ID[action.action] || '';
      return opts.filter(o => o && o.enabled && o.action !== taken && o.label).map(o => o.label).join(' · ');
    }
    // Pure: the tooltip — the decision trail in plain words, in the order
    // every cue on the row uses: what it is waiting on → what you chose →
    // what the hive did next (who, when). ≤ 2 short lines per fact.
    function stageTrackerActedTip(item, nowMs) {
      const src = stageTrackerActedSource(item);
      if (!src) return '';
      const a = src.action;
      nowMs = Number(nowMs) || Date.now();
      const state = stageTrackerActedState(a, nowMs);
      const atMs = Date.parse(a.at || '') || nowMs;
      const me = !a.actor || (window._hiveUser && a.actor.toLowerCase() === String(window._hiveUser).toLowerCase());
      const who = me ? 'You' : '@' + a.actor;
      const label = stageTrackerActedLabel(a.action) + (a.target ? ' ' + a.target : '');
      const ago = stageTrackerActedAgo(nowMs - atMs);
      const stageNow = stageTrackerActedStageName(src.item.stage);
      const waitingOn = stageTrackerActedPlain(src.item.caption || src.item.reason);
      const lines = [];
      const dec = src.item.decided || (item && item.decided);
      if (dec && typeof stageTrackerDecidedLead === 'function') lines.push(stageTrackerDecidedLead(dec, a, nowMs));
      else if (state === 'addressed') lines.push('Addressed — now at ' + stageNow + '.');
      else if (state === 'stuck') lines.push('Still at ' + stageNow + ' ' + ago.replace(/ ago$/, '') + ' after you asked' + (waitingOn ? ' — hive says: ' + waitingOn : '') + '.');
      else if (state === 'pending') lines.push('At ' + stageNow + ' while the hive decides.');
      else if (state === 'failed') lines.push('Still at ' + stageNow + (a.progress ? ' — ' + stageTrackerActedPlain(a.progress) : ' — try again, or act on GitHub') + '.');
      else if (state === 'executing') lines.push('At ' + stageNow + ' — the hive is carrying it out' + (a.progress ? ': ' + stageTrackerActedPlain(a.progress) : '') + '.');
      else if (state === 'blocked') lines.push('Blocked at ' + stageNow + (a.progress ? ' — ' + stageTrackerActedPlain(a.progress) : ' — the hive lacks a permission it needs') + '.');
      else lines.push('At ' + stageNow + (waitingOn ? ' — ' + waitingOn : '') + '.');
      lines.push(who + ' chose ' + label + ' · ' + agentNowClockTime(atMs, nowMs) + ' (' + ago + ') · ' + stageTrackerActedOutcomeWords(a) + '.');
      if (a.progress && state !== 'executing' && state !== 'blocked' && state !== 'failed') lines.push('Hive now: ' + stageTrackerActedPlain(a.progress) + '.');
      if (a.human) lines.push('You can: ' + a.human);
      else if (state === 'executing') lines.push(a.action === 'release-queue' ? 'Nothing for you to do: the badge updates when the relay\'s run ends.' : 'Nothing for you to do — the badge updates when the adoption lands.');
      if (a.note) lines.push('Your note: ' + a.note);
      const options = stageTrackerActedOptions(src.item, a, state);
      if (options) lines.push('Options: ' + options + '.');
      const followed = Array.isArray(a.followed) ? a.followed : [];
      followed.slice(-3).forEach(h => {
        const hopMs = Date.parse(h.at || '') || nowMs;
        if (!(Number(h.number) > 0) && h.slug) lines.push('Then the hive ' + stageTrackerActedPlain(h.slug) + (h.reason ? ' — ' + h.reason : '') + ' · ' + stageTrackerActedAgo(nowMs - hopMs) + '.');
        else lines.push('Then the hive ' + (h.regressed ? 'sent it back to ' : 'moved it to ') + stageTrackerActedStageName(h.number) + (h.reason ? ' — ' + stageTrackerActedPlain(h.reason) : '') + ' · ' + stageTrackerActedAgo(nowMs - hopMs) + '.');
      });
      if (src.count > 1) lines.push((src.count - 1) + ' earlier action' + (src.count > 2 ? 's' : '') + ' on this item.');
      return lines.join('\n');
    }
    // Pure: the history icon button ('' when the row has no recorded
    // action) — the clock-and-arrow beside the elapsed time in the row's
    // age/since cell, the only one on the row. Hover, keyboard focus or a
    // tap opens the history list in the shared .config-info portal (over
    // the page: the row's height and the scroll never move; Escape, scroll
    // and an outside click close it), never a native title. A payload from
    // a server without the list (a cached one, right after an upgrade)
    // falls back to the single-action tip.
    function stageTrackerActedBadgeHtml(item, nowMs) {
      const src = stageTrackerActedSource(item);
      if (!src) return '';
      // While this client is still waiting on its own decision the pill's
      // "Hive deciding…" caption is the one cue (#15126); a server-side
      // pending action still wears the dotted history badge (#15200).
      if (typeof stageTrackerRowDeciding === 'function' && (stageTrackerRowDeciding(stageTrackerItemKey(src.item)) || stageTrackerRowDeciding(stageTrackerItemKey(item)))) return '';
      let state = stageTrackerActedState(src.action, nowMs);
      const dec = src.item.decided || item.decided;
      if (dec) state = dec.effect === 'timed-out' ? 'stuck' : (dec.effect === 'landed' ? 'addressed' : 'waiting');
      const id = 'ham-acted-tip-' + String((src.item.repo || '') + '-' + (Number(src.item.number) || 0)).replace(/[^A-Za-z0-9_-]/g, '-');
      // Guarded: test harnesses lift the badge helpers by name.
      const list = typeof stageTrackerHistoryListHtml === 'function' ? stageTrackerHistoryListHtml(item, nowMs) : '';
      const tip = list || esc(stageTrackerActedTip(item, nowMs)).replace(/\n/g, '<br>');
      const short = dec ? (dec.word || stageTrackerActedLabel(src.action.action)) + ' — ' + (dec.verdict || '') : stageTrackerActedLabel(src.action.action);
      const n = Math.max(1, Number(src.count) || 1);
      const label = 'History: ' + n + ' action' + (n === 1 ? '' : 's') + ' — ' + short + ' — ' + state;
      return `<button type="button" class="ham-history-btn ham-acted ham-acted-${esc(state)}${dec ? ' ham-acted-decided' : ''} config-info" data-action="gh3" data-stop="1" data-ham-acted="${esc(state)}" data-ham-acted-count="${n}" aria-label="${esc(label)}" aria-describedby="${id}">${STAGE_TRACKER_ACTED_GLYPH[state] || STAGE_TRACKER_HISTORY_ICON}<span id="${id}" class="config-tooltip ham-acted-tip" role="tooltip">${tip}</span></button>`;
    }
    // How long a row shows the one-line result of the last action taken on
    // it (hivecommons/hive#25432). After that only the history badge
    // remains. Ten minutes: well past the 15 s result toast, several
    // tracker refreshes long, and under the 30 min stuck window.
    const STAGE_TRACKER_ROW_RESULT_WINDOW_MS = 10 * 60 * 1000;
    // Pure: the one-line result under a row for the first ten minutes after
    // an action, read from the same record and state the history badge
    // uses. '' with no recorded action, outside the window, or while this
    // client still waits on its own decision (the pill caption is the cue).
    function stageTrackerRowResultHtml(item, nowMs) {
      const src = stageTrackerActedSource(item);
      if (!src) return '';
      if (typeof stageTrackerRowDeciding === 'function' && (stageTrackerRowDeciding(stageTrackerItemKey(src.item)) || stageTrackerRowDeciding(stageTrackerItemKey(item)))) return '';
      nowMs = Number(nowMs) || Date.now();
      const a = src.action;
      // The window runs from the newest fact: the click, or what the hive
      // reports happened to it later (progress_at, hivecommons/hive#26254).
      const atMs = Math.max(Date.parse(a.at || '') || 0, Date.parse(a.progress_at || '') || 0);
      if (!atMs) return '';
      let state = stageTrackerActedState(a, nowMs);
      const dec = src.item.decided || item.decided;
      if (dec) state = dec.effect === 'timed-out' ? 'stuck' : (dec.effect === 'landed' ? 'addressed' : 'waiting');
      // A release that produced nothing stays on the row until something
      // changes: it names what to press, and a line that expired left the
      // row offering the same button with no reason (hivecommons/hive#26254).
      const standing = stageTrackerRowResultStanding(a, state);
      if (!standing && nowMs - atMs >= STAGE_TRACKER_ROW_RESULT_WINDOW_MS) return '';
      const kind = (a.outcome === 'no-op' || a.outcome === 'no-effect') && state !== 'addressed' ? 'nochange' : state;
      const label = stageTrackerActedLabel(a.action).replace(/…$/, '');
      const stageNow = stageTrackerActedStageName(src.item.stage);
      const inTheWay = stageTrackerActedPlain(src.item.caption || src.item.reason);
      const words = stageTrackerActedOutcomeWords(a);
      let text;
      if (kind === 'addressed') text = '✓ ' + label + ' · done — now at ' + stageNow;
      else if (kind === 'nochange') text = label + ' changed nothing' + (inTheWay ? ' — still in the way: ' + inTheWay : '');
      else if (kind === 'stuck' && a.progress) text = label + ' · ' + stageTrackerActedPlain(a.progress) + '.' + (a.human ? ' ' + a.human : '');
      else if (kind === 'stuck') text = label + ' · still at ' + stageNow + (inTheWay ? ' — still in the way: ' + inTheWay : '');
      else if (kind === 'failed') text = label + ' failed — ' + (a.detail ? stageTrackerActedPlain(a.detail) : 'try again, or act on GitHub');
      else if (kind === 'blocked') text = label + ' blocked — ' + (a.progress ? stageTrackerActedPlain(a.progress) : 'the hive lacks a permission it needs');
      else if (kind === 'executing') text = '✓ ' + label + ' · ' + (a.progress ? stageTrackerActedPlain(a.progress) : 'the hive is carrying it out…');
      else if (kind === 'pending') text = '✓ ' + label + ' · ' + (a.outcome === 'pending' ? words : 'the hive is deciding…');
      else text = '✓ ' + label + (words ? ' · ' + words : '') + ' · waiting for the hive to pick it up' + (a.progress ? ' · hive now: ' + stageTrackerActedPlain(a.progress) : '');
      const me = !a.actor || (window._hiveUser && String(a.actor).toLowerCase() === String(window._hiveUser).toLowerCase());
      if (!me) text += ' (by @' + a.actor + ')';
      const until = standing ? '' : ` data-ham-row-result-until="${atMs + STAGE_TRACKER_ROW_RESULT_WINDOW_MS}"`;
      return `<p class="ham-row-result ham-row-result-${esc(kind)}" data-ham-row-result="${esc(kind)}"${until}>${esc(text)}</p>`;
    }
    // Pure: does this result stay on the row past the ten-minute window? Only
    // a release to the fix queue that is stuck with something for the owner
    // to press (hivecommons/hive#26254).
    function stageTrackerRowResultStanding(action, state) {
      return !!action && action.action === 'release-queue' && state === 'stuck' && !!action.progress && !!action.human;
    }
    // Drop row results whose window has passed: a quiet hive sends no new
    // payload, so the 10 s tracker clock (stageTrackerTickClock) removes
    // them. Returns how many it removed.
    function stageTrackerRowResultExpire(root, nowMs) {
      if (!root || typeof root.querySelectorAll !== 'function') return 0;
      let n = 0;
      root.querySelectorAll('.ham-row-result[data-ham-row-result-until]').forEach(el => { if (Number(el.getAttribute('data-ham-row-result-until')) <= nowMs) { el.remove(); n++; } });
      return n;
    }
    // Pure: the Decisions filter. awaiting = the row says Needs decision and
    // no earlier answer is still being carried out (one that failed, got
    // stuck or was overtaken leaves the row asking again); acted = any action
    // recorded; stuck = acted and still at the same stage past the window.
    function stageTrackerActedMatches(item, mode, nowMs) {
      if (!mode || mode === 'any') return true;
      const src = stageTrackerActedSource(item);
      const state = src ? stageTrackerActedState(src.action, nowMs) : '';
      switch (mode) {
        case 'acted': return !!src;
        case 'stuck': return state === 'stuck';
        case 'awaiting': return !!(item.simple && item.simple.needs_decision) && ['waiting', 'pending', 'executing'].indexOf(state) < 0;
      }
      return true;
    }
