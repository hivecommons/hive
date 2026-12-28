    /* ---- Row history ------------------------------------------------------
       The history icon beside a row's age: what people did to the item from
       the dashboard, oldest first, each with when and who. The server settles
       the list (item.action_history, stage_tracker_action_history.go: an
       issue row's list already holds its pull requests' actions); this file
       draws it and derives nothing. A row nobody acted on gets no icon. The
       list opens in the shared tooltip portal (tooltips-dialogs.js): on hover,
       on keyboard focus and on a tap, over the page and never in the row, and
       it closes on Escape, on scroll and on a click elsewhere. */
    // Lines drawn at most; the server sends no more than its own cap, so this
    // only guards against a longer list from another build.
    const STAGE_TRACKER_ROW_HISTORY_MAX = 10;
    // Characters of typed text (a direction, a reason) on one line.
    const STAGE_TRACKER_ROW_HISTORY_NOTE_MAX = 80;
    const STAGE_TRACKER_ROW_HISTORY_MS_PER_MINUTE = 60 * 1000;
    const STAGE_TRACKER_ROW_HISTORY_MINUTES_PER_HOUR = 60;
    const STAGE_TRACKER_ROW_HISTORY_HOURS_PER_DAY = 24;
    // Hours shown as hours before the line switches to days.
    const STAGE_TRACKER_ROW_HISTORY_HOURS_MAX = 48;
    const STAGE_TRACKER_ROW_HISTORY_ICON_PATH = '<path d="M2 8a6 6 0 1 0 6-6 6.5 6.5 0 0 0-4.5 1.83L2 5.33"/><path d="M2 2v3.33h3.33"/><path d="M8 4.67V8l2.67 1.33"/>';
    // The Simple row's "show details" control wears a plain chevron, so the
    // clock-and-arrow means history in one place only.
    const STAGE_TRACKER_ROW_DETAILS_ICON_PATHS = { closed: '<path d="M4 6l4 4 4-4"/>', open: '<path d="M4 10l4-4 4 4"/>' };
    function stageTrackerRowHistorySvg(cls, body) {
      return `<svg class="${cls}" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${body}</svg>`;
    }
    function stageTrackerRowDetailsIconHtml(open) {
      return stageTrackerRowHistorySvg('ham-ico ham-details-ico', open ? STAGE_TRACKER_ROW_DETAILS_ICON_PATHS.open : STAGE_TRACKER_ROW_DETAILS_ICON_PATHS.closed);
    }
    // Pure: the row's history. entries are the lines to draw, oldest first;
    // earlier counts older ones not drawn; total is both.
    function stageTrackerRowHistory(item) {
      const list = (item && Array.isArray(item.action_history) ? item.action_history : [])
        .map((e, i) => ({ e, i, ms: Date.parse((e && e.at) || '') }))
        .filter(x => x.e && x.e.action && Number.isFinite(x.ms));
      // The server sends them in order; sorting here keeps the promise if it
      // ever does not. Equal times keep the order they arrived in.
      list.sort((a, b) => (a.ms - b.ms) || (a.i - b.i));
      const cut = Math.max(0, list.length - STAGE_TRACKER_ROW_HISTORY_MAX);
      const earlier = Math.max(0, Number(item && item.action_history_earlier) || 0) + cut;
      const entries = list.slice(cut).map(x => x.e);
      return { entries, earlier, total: entries.length + earlier };
    }
    // Pure: "just now", "12 min ago", "3 h ago", "4 d ago".
    function stageTrackerRowHistoryAgo(ms) {
      const min = Math.max(0, Math.floor((Number(ms) || 0) / STAGE_TRACKER_ROW_HISTORY_MS_PER_MINUTE));
      if (min < 1) return 'just now';
      const hours = Math.floor(min / STAGE_TRACKER_ROW_HISTORY_MINUTES_PER_HOUR);
      if (hours < 1) return min + ' min ago';
      if (hours < STAGE_TRACKER_ROW_HISTORY_HOURS_MAX) return hours + ' h ago';
      return Math.floor(hours / STAGE_TRACKER_ROW_HISTORY_HOURS_PER_DAY) + ' d ago';
    }
    // The time in the viewer's own zone, with the date when it is not today.
    function stageTrackerRowHistoryClock(ms, nowMs) {
      if (typeof agentNowClockTime === 'function') return agentNowClockTime(ms, nowMs);
      return new Date(ms).toLocaleString();
    }
    function stageTrackerRowHistoryClip(text) {
      const chars = Array.from(String(text || '').replace(/\s+/g, ' ').trim());
      return chars.length <= STAGE_TRACKER_ROW_HISTORY_NOTE_MAX ? chars.join('') : chars.slice(0, STAGE_TRACKER_ROW_HISTORY_NOTE_MAX - 1).join('').trimEnd() + '…';
    }
    // Pure: one line: when, who, what. A login is plain text, never a mention.
    function stageTrackerRowHistoryLineHtml(entry, nowMs) {
      const ms = Date.parse(entry.at);
      const who = String(entry.by || '').replace(/^@+/, '');
      const note = stageTrackerRowHistoryClip(entry.note);
      const what = String(entry.action) + (Number(entry.on) > 0 ? ' on #' + Number(entry.on) : '') + (note ? ': ' + note : '');
      return `<span class="ham-row-history-line" role="listitem"><time class="ham-row-history-at" datetime="${esc(new Date(ms).toISOString())}">${esc(stageTrackerRowHistoryClock(ms, nowMs))}</time> <span class="ham-row-history-ago">(${esc(stageTrackerRowHistoryAgo(nowMs - ms))})</span> <span class="ham-row-history-by">${esc(who || 'someone')}</span> <span class="ham-row-history-what">${esc(what)}</span></span>`;
    }
    function stageTrackerRowHistoryLabel(total) {
      return 'History: ' + total + ' action' + (total === 1 ? '' : 's');
    }
    // Pure: the icon and its list; '' when nobody acted on the row.
    function stageTrackerRowHistoryHtml(item, nowMs) {
      const h = stageTrackerRowHistory(item);
      if (!h.entries.length) return '';
      nowMs = Number(nowMs) || Date.now();
      const earlier = h.earlier ? `<span class="ham-row-history-earlier" role="listitem">${h.earlier} earlier action${h.earlier === 1 ? '' : 's'} not listed</span>` : '';
      const lines = h.entries.map(e => stageTrackerRowHistoryLineHtml(e, nowMs)).join('');
      // title="" keeps the age cell's own hover text from showing under the list.
      return `<button type="button" class="ham-row-history config-tip-host" title="" data-action="hamRowHistoryToggle" data-arg-types="t" data-stop="1" data-ham-row-history="${h.total}" aria-label="${esc(stageTrackerRowHistoryLabel(h.total))}">${stageTrackerRowHistorySvg('ham-ico ham-history-ico', STAGE_TRACKER_ROW_HISTORY_ICON_PATH)}<span class="config-tooltip ham-row-history-tip" role="tooltip"><span class="ham-row-history-head">${esc(stageTrackerRowHistoryLabel(h.total))}</span><span class="ham-row-history-list" role="list">${earlier}${lines}</span></span></button>`;
    }
    // The Detailed row's since cell: the elapsed time with the history icon
    // before it. stageTrackerSinceHtml (tracker-row-layout.js) stays the bare
    // time, because other callers read the text out of it.
    function stageTrackerSinceCellHtml(item, nowMs) {
      const since = stageTrackerSinceHtml(item, nowMs);
      const history = stageTrackerRowHistoryHtml(item, nowMs);
      return history ? since.replace(/^(<span class="ham-since[^"]*">)/, '$1' + history.replace(/\$/g, '$$$$')) : since;
    }
    // A tap or click: open the list, or close it when this icon has it open.
    // Hover and keyboard focus are the shared portal's own.
    function hamRowHistoryToggle(el) {
      if (!el || typeof positionConfigTooltip !== 'function') return;
      if (typeof configTooltipIsOpen === 'function' && configTooltipIsOpen() && typeof configTooltipOwns === 'function' && configTooltipOwns(el) && el.getAttribute('data-ham-row-history-open') === '1') {
        el.removeAttribute('data-ham-row-history-open');
        hideConfigTooltip();
        return;
      }
      el.setAttribute('data-ham-row-history-open', '1');
      positionConfigTooltip(el);
    }
