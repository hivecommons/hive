// Spike D activity monitor renderer. This is the production dashboard's
// rendering idiom: row markup is built in a JS template string
// (stageTrackerRowHtml in static-src/js/tracker-row.js) and assigned with
// innerHTML, and behaviour hooks are data-action attributes dispatched from
// one delegated click handler. The baseline keeps that idiom on purpose —
// what Part 1's approach achieves is what A and C must beat.
(function () {
  var H = window.SPIKE_HELPERS;
  var esc = H.esc;

  function ciBadge(pr) {
    var ci = pr.ci_activity;
    if (!ci) return '';
    var status = ci.state === 'passing' ? 'ok' : ci.state === 'failing' ? 'error' : 'neutral';
    return '<span class="badge-status" data-status="' + status + '">CI ' + esc(ci.state) + '</span>';
  }

  function reviewBadge(pr) {
    var rv = pr.review_activity;
    if (!rv) return '';
    var status = rv.state === 'approved' ? 'ok' : rv.state === 'changes_requested' ? 'error' : 'neutral';
    return '<span class="badge-status" data-status="' + status + '">review ' + esc(rv.state.replace(/_/g, ' ')) + '</span>';
  }

  function decisionHtml(row, pr) {
    var d = pr ? pr.decision_needed : row.decision_needed;
    if (!d) return '';
    var number = pr ? pr.number : row.number;
    if (d.resolved) {
      return '<div class="spike-decision"><p class="spike-decision-resolved">✓ You answered: ' + esc(d.resolved) + '</p></div>';
    }
    var buttons = (d.options || []).map(function (opt) {
      return '<button type="button" class="hv-btn btn-sm ' + (opt.action === 'decide:approve' ? 'btn-primary' : 'btn-secondary') + '" data-action="decideItem" data-repo="' + esc(row.repo) + '" data-number="' + esc(number) + '" data-decision="' + esc(opt.action) + '" title="' + esc(opt.label) + ' on ' + esc(row.repo) + '#' + esc(number) + ' — mocked in this spike, nothing is sent">' + esc(opt.label) + '</button>';
    }).join('');
    return '<div class="spike-decision">'
      + '<p class="spike-decision-q">PR #' + esc(number) + ': ' + esc(d.question) + '</p>'
      + '<div class="spike-decision-actions">' + buttons
      + '<button type="button" class="hv-btn btn-ghost btn-sm" data-action="openItemDetail" data-number="' + esc(row.number) + '" title="Open the row detail sheet">Options…</button>'
      + '</div></div>';
  }

  function rowCaption(row) {
    if (row.manual_merge) return 'Unblocked for manual merge';
    var prs = row.linked_prs || [];
    if (prs.length) return prs.length + (prs.length === 1 ? ' linked PR' : ' linked PRs');
    return H.stageLabel(row.stage);
  }

  function filteredRows() {
    var state = window.SPIKE_STATE;
    var rows = state.rows;
    if (state.filter === 'waiting') return rows.filter(H.rowNeedsPerson);
    if (state.filter === 'prs') return rows.filter(function (r) { return r.kind === 'pr' || (r.linked_prs || []).length > 0; });
    if (state.filter === 'issues') return rows.filter(function (r) { return r.kind === 'issue'; });
    return rows;
  }

  function spikeRowHtml(row) {
    var decisionPr = H.rowDecisionPr(row);
    var statusChip = decisionPr || row.decision_needed
      ? '<span class="badge-status" data-status="warn">Needs decision</span>'
      : row.manual_merge
        ? '<span class="badge-status" data-status="attention">Manual merge</span>'
        : '<span class="badge-status" data-status="neutral">' + esc(H.stageLabel(row.stage)) + '</span>';
    var prBadges = (row.linked_prs || []).map(function (pr) {
      return '<span class="badge-status" data-status="' + (pr.decision_needed && !pr.decision_needed.resolved ? 'warn' : 'neutral') + '" title="PR #' + esc(pr.number) + ' · ' + esc(H.stageLabel(pr.stage)) + ' · base ' + esc(pr.base_ref) + ' · by ' + esc(pr.author) + ' (' + esc(pr.author_kind) + ')">PR #' + esc(pr.number) + ' · ' + esc(H.stageLabel(pr.stage)) + '</span>';
    }).join('');
    return '<article class="spike-row" id="spike-row-' + esc(row.repo.split('/')[1]) + '-' + esc(row.number) + '" data-number="' + esc(row.number) + '">'
      + '<div class="spike-row-head">'
      + '<span class="spike-row-id"><span class="chip-entity">' + esc(row.repo.split('/')[1] || row.repo) + '</span><span class="spike-row-num">#' + esc(row.number) + '</span></span>'
      + statusChip
      + '</div>'
      + '<h3 class="spike-row-title">' + esc(row.title) + '</h3>'
      + (prBadges ? '<div class="spike-pr-badges">' + prBadges + '</div>' : '')
      + decisionHtml(row, decisionPr)
      + '<div class="spike-row-foot">'
      + '<span class="spike-row-caption">' + esc(rowCaption(row)) + '</span>'
      + '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="openItemDetail" data-number="' + esc(row.number) + '" title="Inspect this row — linked PRs, CI and review state, decision options">Inspect</button>'
      + '</div>'
      + '</article>';
  }

  function renderActivity() {
    var state = window.SPIKE_STATE;
    var rows = filteredRows();
    var mount = document.getElementById('spike-activity-rows');
    mount.setAttribute('data-ham-density', state.density);
    mount.innerHTML = rows.map(spikeRowHtml).join('');
    var line = document.getElementById('spike-count-line');
    line.textContent = 'Showing ' + rows.length + ' of ' + state.rows.length + ' rows · fixture clock ' + window.SPIKE_ACTIVITY_FIXTURE.clock;
  }

  function renderReview() {
    var rows = H.waitingOnYouRows();
    document.getElementById('spike-review-rows').innerHTML = rows.map(spikeRowHtml).join('');
  }

  function updateWaitingCount() {
    var n = H.waitingOnYouRows().length;
    var count = document.getElementById('waiting-on-you-count');
    var chip = document.getElementById('waiting-on-you-chip');
    count.textContent = String(n);
    chip.setAttribute('data-status', n > 0 ? 'warn' : 'ok');
    chip.setAttribute('title', n === 0
      ? 'Nothing is waiting on you'
      : n + (n === 1 ? ' item is' : ' items are') + ' waiting on you: a decision asked at 085, or a PR ready for a human merge at 090');
  }

  window.SPIKE_RENDER = {
    renderActivity: renderActivity,
    renderReview: renderReview,
    updateWaitingCount: updateWaitingCount
  };
})();
