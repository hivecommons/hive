    /* ---- row history (HAM) ----------------------------------------------
       The row's time cell carries a small history button once anybody has
       acted on the item from the dashboard — the same operator action
       ledger the ✓ badge reads (operator_actions.go) — so the button
       appears exactly when the badge's record does. Hover, keyboard focus
       or a tap opens the list of what people did, oldest first, each line
       naming the time (local, plus how long ago), who, and what in plain
       words. The list rides the shared .config-info tooltip portal
       (tooltips-dialogs.js): it opens over the page — never resizing the
       row — and closes on Escape and on scroll. The lines are read from
       GET /api/repos/{owner}/{repo}/items/{number} (the ledger, not the
       audit log) on first open and cached per item until the payload's
       action count moves. The clock-and-arrow glyph is this button's alone
       on a row (hivecommons/hive#27659). */
    const STAGE_TRACKER_HISTORY_MAX = 10;
    const STAGE_TRACKER_HISTORY_NOTE_MAX = 90;
    const STAGE_TRACKER_HISTORY_LOADING = 'Loading the action history…';
    const STAGE_TRACKER_HISTORY_ERROR = 'Could not read the history — hover again to retry.';
    // One ledger action in plain past-tense words, never a code.
    const STAGE_TRACKER_HISTORY_WORDS = {
      approve: 'Approved', 'give-direction': 'Gave direction', 'let-hive-decide': 'Let hive decide',
      'close-superseded': 'Closed as superseded', wontfix: "Closed as won't fix", 'close-read': 'Closed as read', 'close-issue': 'Closed the issue',
      'release-filed-for-help': 'Released it to the filer', 'give-back-to-agents': 'Gave it back to agents',
      hold: 'Put on hold', release: 'Released the hold', 'accept-triage': 'Accepted triage', 'mark-needs-human': 'Marked needs-human',
      'confirm-sentinel': 'Confirmed safe', 'merge-now': 'Merged it', 'queue-merge': 'Approved and let hive merge',
      adopt: 'Adopted', 'adopt-now': 'Adopted', 're-author': 'Adopted', reroute: 'Rerouted it', 'release-queue': 'Released it to the fix queue',
      watch: 'Watched', unwatch: 'Unwatched',
    };
    // Pure: one ledger record in plain words — "Gave direction: keep the
    // tests hermetic" — the typed text cut at a word, the superseding PR
    // named, an unknown action de-slugged instead of shown as a code.
    function stageTrackerHistoryWords(rec) {
      const r = rec || {};
      const base = STAGE_TRACKER_HISTORY_WORDS[r.action] || String(r.action || 'acted').replace(/[-_]+/g, ' ');
      if (r.action === 'close-superseded' && Number(r.target) > 0) return base + ' by #' + Number(r.target);
      const note = r.action === 'give-direction' || r.action === 'let-hive-decide' ? String(r.note || r.detail || '') : String(r.note || '');
      return note ? base + ': ' + stageTrackerSimpleClip(note, STAGE_TRACKER_HISTORY_NOTE_MAX) : base;
    }
    // Pure: the button for a row's time cell ('' when the row has no
    // recorded action). It sits in the gutter the cell reserves on every
    // row (tracker.css), beside the elapsed time, so the times line up
    // whether or not a row has history. The embedded tooltip starts as the
    // loading line; the open path below fills it with the cached list
    // before the portal copies it.
    function stageTrackerHistoryBtnHtml(item) {
      const src = typeof stageTrackerActedSource === 'function' ? stageTrackerActedSource(item) : null;
      if (!src) return '';
      const n = Math.max(1, Number(src.count) || 1);
      const key = typeof stageTrackerItemKey === 'function' ? stageTrackerItemKey(src.item) : '';
      const id = 'ham-history-tip-' + key.replace(/[^A-Za-z0-9_-]/g, '-');
      const label = 'History: ' + n + ' action' + (n === 1 ? '' : 's');
      return `<button type="button" class="ham-history-btn config-info" data-action="gh3" data-stop="1" data-ham-history="${esc(key)}" data-ham-history-repo="${esc(src.item.repo || '')}" data-ham-history-number="${Number(src.item.number) || 0}" data-ham-history-count="${n}" aria-label="${esc(label)}" aria-describedby="${id}">${STAGE_TRACKER_HISTORY_ICON}<span id="${id}" class="config-tooltip ham-history-tip" role="tooltip">${esc(STAGE_TRACKER_HISTORY_LOADING)}</span></button>`;
    }
    // Pure: the tooltip's list from a cache entry — the ledger's own order
    // (oldest first), the 10 newest shown and a count of the earlier ones,
    // one line per action: <time datetime> (how long ago) @who what.
    // Logins are plain text, never links; a pending entry shows the loading
    // line, a failed one the error line.
    function stageTrackerHistoryListHtml(entry, nowMs) {
      if (!entry) return `<p class="ham-history-line">${esc(STAGE_TRACKER_HISTORY_LOADING)}</p>`;
      nowMs = Number(nowMs) || Date.now();
      if (!entry.list && entry.error) return `<p class="ham-history-line ham-history-error">${esc(entry.error)}</p>`;
      if (!entry.list) return `<p class="ham-history-line">${esc(STAGE_TRACKER_HISTORY_LOADING)}</p>`;
      const all = entry.list;
      if (!all.length) return `<p class="ham-history-line">No actions recorded.</p>`;
      const earlier = Math.max(0, all.length - STAGE_TRACKER_HISTORY_MAX);
      const shown = earlier ? all.slice(-STAGE_TRACKER_HISTORY_MAX) : all;
      const rows = shown.map(rec => {
        const atMs = Date.parse((rec && rec.at) || '');
        const when = atMs ? agentNowClockTime(atMs, nowMs) : '';
        const ago = atMs ? stageTrackerActedAgo(nowMs - atMs) : '';
        return `<li class="ham-history-item"><time datetime="${esc(atMs ? new Date(atMs).toISOString() : '')}">${esc(when)}</time>${ago ? ` <span class="ham-history-ago">(${esc(ago)})</span>` : ''} <span class="ham-history-who">${esc(rec && rec.actor ? '@' + rec.actor : 'somebody')}</span> <span class="ham-history-what">${esc(stageTrackerHistoryWords(rec))}</span></li>`;
      }).join('');
      return `<ol class="ham-history-list">${rows}</ol>` + (earlier ? `<p class="ham-history-earlier">…and ${earlier} earlier action${earlier === 1 ? '' : 's'}</p>` : '');
    }
    // The cache: one entry per item — { count, list, error } — read from the
    // item-detail endpoint on first open. An entry serves every later open
    // while the payload's action count still matches it; a count that moved
    // (a new action) refetches on the next open.
    var _stageTrackerHistory = {};
    function stageTrackerHistoryUrl(repo, number) {
      const seg = String(repo || '').split('/');
      return '/api/repos/' + encodeURIComponent(seg[0] || '') + '/' + encodeURIComponent(seg.slice(1).join('/')) + '/items/' + (Number(number) || 0);
    }
    function stageTrackerHistoryEnsure(key, repo, number, count) {
      const have = _stageTrackerHistory[key];
      if (have && have.count === count && (have.list || have.pending)) return have;
      const entry = { count: count, pending: true, list: null, error: '' };
      _stageTrackerHistory[key] = entry;
      fetch(stageTrackerHistoryUrl(repo, number), { credentials: 'same-origin', cache: 'no-store', headers: _inceptionAuthHeaders() })
        .then(r => { if (!r.ok) throw new Error('HTTP ' + r.status); return r.json(); })
        .then(d => {
          entry.list = Array.isArray(d && d.operator_actions) ? d.operator_actions : [];
          entry.pending = false;
          stageTrackerHistoryPaint(key);
        })
        .catch(() => {
          entry.pending = false;
          entry.error = STAGE_TRACKER_HISTORY_ERROR;
          stageTrackerHistoryPaint(key);
        });
      return entry;
    }
    // Repaint the item's tips in the document, and the open portal when it
    // is showing one of them, so a list that just arrived appears without a
    // second hover.
    function stageTrackerHistoryPaint(key) {
      if (typeof document === 'undefined' || !document.querySelectorAll) return;
      const html = stageTrackerHistoryListHtml(_stageTrackerHistory[key], Date.now());
      document.querySelectorAll('.ham-history-btn[data-ham-history="' + String(key).replace(/"/g, '\\"') + '"]').forEach(btn => {
        const tip = btn.querySelector('.config-tooltip');
        if (tip) tip.innerHTML = html;
      });
      const open = typeof _configTooltipTrigger !== 'undefined' ? _configTooltipTrigger : null;
      if (open && typeof open.getAttribute === 'function' && open.getAttribute('data-ham-history') === key) {
        const tip = open.querySelector('.config-tooltip');
        if (tip) tip.innerHTML = html;
        if (typeof positionConfigTooltip === 'function') positionConfigTooltip(open);
      }
    }
    // Hover, focus or tap: serve the cached list into the tip before the
    // portal copies it (the portal opens on a short delay), and start the
    // read when nothing is cached. The portal machinery opens, positions
    // and closes the tooltip; nothing here duplicates it.
    function stageTrackerHistoryOpen(btn) {
      const key = btn.getAttribute('data-ham-history') || '';
      if (!key) return;
      const entry = stageTrackerHistoryEnsure(key, btn.getAttribute('data-ham-history-repo') || '', Number(btn.getAttribute('data-ham-history-number')) || 0, Number(btn.getAttribute('data-ham-history-count')) || 1);
      const tip = btn.querySelector('.config-tooltip');
      if (tip) tip.innerHTML = stageTrackerHistoryListHtml(entry, Date.now());
      if (typeof _configTooltipTrigger !== 'undefined' && _configTooltipTrigger === btn && typeof positionConfigTooltip === 'function') positionConfigTooltip(btn);
    }
    if (typeof document !== 'undefined' && document.addEventListener) {
      const stageTrackerHistoryHover = e => {
        const btn = e.target && e.target.closest ? e.target.closest('.ham-history-btn') : null;
        if (btn) stageTrackerHistoryOpen(btn);
      };
      document.addEventListener('mouseover', stageTrackerHistoryHover);
      document.addEventListener('focusin', stageTrackerHistoryHover);
    }
