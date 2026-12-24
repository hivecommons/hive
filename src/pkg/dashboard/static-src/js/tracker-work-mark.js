    /* ---- Is somebody on it? ------------------------------------------------
       The lit "PR in progress" chevron carries one small still mark, drawn
       from the server's `work` field (stage_tracker_work.go): a filled dot
       while somebody is working on the item, a struck, hollow ring when nobody
       is. The two differ in shape, and neither moves, so they do not read as
       the stripes of a decision in flight. Who, or why nobody, is the hover. */
    // Pure: the hover's one plain line. '' without the field (an older server).
    function stageTrackerWorkLine(item, nowMs) {
      const w = item && item.work;
      if (!w) return '';
      const ago = at => { const ms = Date.parse(at || ''); return ms ? stageTrackerShortAgo((Number(nowMs) || Date.now()) - ms) : ''; };
      const since = ago(w.since), push = ago(w.last_push_at), progress = ago(w.last_progress_at);
      const last = push ? ' Last push ' + push + ' ago.' : progress ? ' Last activity ' + progress + ' ago.' : '';
      const who = String(w.login || '') + (w.kind ? ' (' + w.kind + ')' : '');
      if (w.active) return 'Working on it now: ' + who + (since && since !== 'now' ? ', for ' + since : '') + '.' + last;
      const draft = (Array.isArray(item.modifiers) ? item.modifiers : []).indexOf('draft') >= 0 ? 'Draft. ' : '';
      if (w.idle !== 'no-push') return draft + 'No one is working on this.' + last;
      // A push made since the worker took it: held, but gone quiet.
      const moved = push && Date.parse(w.last_push_at) > Date.parse(w.since || '');
      return draft + 'Held by ' + who + (since ? ' for ' + since : '') + (moved ? '.' + last : ' with no push.');
    }
    // Pure: the mark, '' without the field.
    function stageTrackerWorkMarkHtml(item, nowMs) {
      const line = stageTrackerWorkLine(item, nowMs);
      if (!line) return '';
      const active = !!item.work.active;
      const shape = active ? '<circle cx="8" cy="8" r="5" fill="currentColor"/>' : '<circle cx="8" cy="8" r="5.5" stroke="currentColor" stroke-width="1.5" stroke-dasharray="2.5 2"/><path d="M4 12 12 4" stroke="currentColor" stroke-width="1.5"/>';
      return `<span class="ham-work-mark ${active ? 'ham-work-active' : 'ham-work-idle'}" role="img" title="${esc(line)}" aria-label="${esc(line)}"><svg viewBox="0 0 16 16" fill="none" aria-hidden="true">${shape}</svg></span>`;
    }
