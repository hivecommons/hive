    /* ---- Is somebody on it? ------------------------------------------------
       The lit "PR in progress" chevron and the lit "Review" chevron carry one
       small still mark each, drawn from the server's `work` field
       (stage_tracker_work.go) and its `review` (who is reviewing): a filled dot
       while somebody is on it, pause bars when nobody is. The two differ in
       shape, and neither moves, so they do not read as the stripes of a
       decision in flight. Who, or why nobody, is the hover. */
    // Pure: the hover's one plain line. review: the Review chevron's. '' without
    // the field (an older server).
    function stageTrackerWorkLine(item, nowMs, review) {
      const w = item && item.work && (review ? item.work.review : item.work);
      if (!w) return '';
      const ago = at => { const ms = Date.parse(at || ''); return ms ? stageTrackerShortAgo((Number(nowMs) || Date.now()) - ms) : ''; };
      const since = ago(w.since), push = ago(w.last_push_at), progress = ago(w.last_progress_at);
      const who = String(w.login || '') + (w.kind ? ' (' + w.kind + ')' : '');
      const lasting = since && since !== 'now' ? ', for ' + since : '';
      if (review) return w.active ? 'Reviewing it now: ' + who + lasting + '.' : stageTrackerReviewIdleLine(w, since);
      const last = push ? ' Last push ' + push + ' ago.' : progress ? ' Last activity ' + progress + ' ago.' : '';
      if (w.active) return 'Working on it now: ' + who + lasting + '.' + last;
      const draft = (Array.isArray(item.modifiers) ? item.modifiers : []).indexOf('draft') >= 0 ? 'Draft. ' : '';
      if (w.idle !== 'no-push') return draft + 'No one is working on this.' + last;
      // A push made since the worker took it: held, but gone quiet.
      const moved = push && Date.parse(w.last_push_at) > Date.parse(w.since || '');
      return draft + 'Held by ' + who + (since ? ' for ' + since : '') + (moved ? '.' + last : ' with no push.');
    }
    // Pure: why nobody is reviewing, in one line.
    function stageTrackerReviewIdleLine(w, since) {
      const nobody = 'No reviewer is on this. ';
      const checks = Array.isArray(w.checks) ? w.checks : [];
      const finished = 'Review is finished' + (Number(w.total) ? ' (' + (Number(w.done) || 0) + '/' + Number(w.total) + ')' : '') + '. ';
      switch (w.idle) {
        case 'decision': return (w.finished ? finished : nobody) + 'Waiting on your decision.';
        case 'reviewed': return (finished + (w.why ? String(w.why).replace(/\.$/, '') + '.' : '')).trim();
        case 'red-check': return 'Reviewers will not take this head: ' + (checks.length === 1 ? 'check ' + checks[0] + ' is red.' : 'checks ' + checks.join(', ') + ' are red.');
        case 'ci': return nobody + 'Reviewers start once CI reports.';
        case 'person': return nobody + 'A person must review it.';
      }
      if (w.login) return nobody + String(w.login) + ' was asked' + (since && since !== 'now' ? ' ' + since + ' ago' : '') + ' and has not started.';
      return nobody + 'Waiting for a free reviewer' + (since && since !== 'now' ? ' for ' + since : '') + '.';
    }
    // Pure: the mark, '' without the field. The dot and the bars are CSS
    // (.ham-work-mark in tracker.css), so the page gains no hand-written chart
    // markup and the colours stay design tokens.
    function stageTrackerWorkMarkHtml(item, nowMs, review) {
      const line = stageTrackerWorkLine(item, nowMs, review);
      if (!line) return '';
      const active = !!(review ? item.work.review : item.work).active;
      return `<span class="ham-work-mark ${active ? 'ham-work-active' : 'ham-work-idle'}" role="img" title="${esc(line)}" aria-label="${esc(line)}"></span>`;
    }
