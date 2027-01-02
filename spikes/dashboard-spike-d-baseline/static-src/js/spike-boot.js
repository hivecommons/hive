// Spike D boot and the delegated data-action dispatcher, mirroring the
// production pattern in static-src/js/tooltips-dialogs.js: one click listener
// walks up to the nearest [data-action] element and switches on its verb.
// Every action here is a mocked state transition — nothing is fetched, sent
// or persisted outside localStorage (the theme pin).
(function () {
  var H = window.SPIKE_HELPERS;
  var esc = H.esc;
  var THEME_KEY = 'spike.d.theme';

  function setStatus(text) {
    document.getElementById('spike-status-line').textContent = text;
  }

  function navigate(sectionId) {
    var state = window.SPIKE_STATE;
    state.activeSection = sectionId;
    var sections = document.querySelectorAll('[data-dashboard-section]');
    for (var i = 0; i < sections.length; i++) {
      sections[i].hidden = sections[i].getAttribute('data-dashboard-section') !== sectionId;
    }
    var items = document.querySelectorAll('.oc-bottom-bar-item');
    for (var j = 0; j < items.length; j++) {
      var active = items[j].getAttribute('data-arg0') === sectionId;
      items[j].classList.toggle('active', active);
    }
    try { window.scrollTo({ top: 0 }); } catch (e) { window.scrollTo(0, 0); }
  }

  function sheetHtml(row) {
    var decisionPr = H.rowDecisionPr(row);
    var prs = row.linked_prs || [];
    var prLines = prs.map(function (pr) {
      return '<div class="spike-sheet-pr">'
        + '<span class="chip-entity">PR #' + esc(pr.number) + '</span>'
        + '<span class="badge-status" data-status="neutral">' + esc(H.stageLabel(pr.stage)) + '</span>'
        + (pr.ci_activity ? '<span class="badge-status" data-status="' + (pr.ci_activity.state === 'passing' ? 'ok' : pr.ci_activity.state === 'failing' ? 'error' : 'neutral') + '">CI ' + esc(pr.ci_activity.state) + '</span>' : '')
        + (pr.review_activity ? '<span class="badge-status" data-status="' + (pr.review_activity.state === 'approved' ? 'ok' : pr.review_activity.state === 'changes_requested' ? 'error' : 'neutral') + '">review ' + esc(pr.review_activity.state.replace(/_/g, ' ')) + '</span>' : '')
        + '<span class="spike-row-caption">' + esc(pr.base_ref) + ' · ' + esc(pr.author) + ' (' + esc(pr.author_kind) + ')</span>'
        + '</div>';
    }).join('');
    var decision = decisionHtmlForSheet(row, decisionPr);
    return '<div class="spike-sheet-head">'
      + '<h3 class="spike-sheet-title" id="spike-sheet-title">' + esc(row.repo) + '#' + esc(row.number) + ' — ' + esc(row.title) + '</h3>'
      + '<button type="button" class="hv-btn btn-secondary btn-sm spike-sheet-close" data-action="closeItemDetail" title="Close details" aria-label="Close details">×</button>'
      + '</div>'
      + '<p class="spike-sheet-section">' + esc(H.stageLabel(row.stage)) + (row.kind === 'issue' ? ' · issue' : ' · pull request') + ' · ' + esc(rowCaptionForSheet(row)) + '</p>'
      + (prLines || '')
      + decision;
  }

  function decisionHtmlForSheet(row, decisionPr) {
    var d = decisionPr ? decisionPr.decision_needed : row.decision_needed;
    if (!d) return '<p class="spike-sheet-section">No decision is asked on this row.</p>';
    var number = decisionPr ? decisionPr.number : row.number;
    if (d.resolved) return '<div class="spike-decision"><p class="spike-decision-resolved">✓ You answered: ' + esc(d.resolved) + '</p></div>';
    var buttons = (d.options || []).map(function (opt) {
      return '<button type="button" class="hv-btn btn-sm ' + (opt.action === 'decide:approve' ? 'btn-primary' : 'btn-secondary') + '" data-action="decideItem" data-repo="' + esc(row.repo) + '" data-number="' + esc(number) + '" data-decision="' + esc(opt.action) + '" title="' + esc(opt.label) + ' — mocked in this spike, nothing is sent">' + esc(opt.label) + '</button>';
    }).join('');
    return '<div class="spike-decision">'
      + '<p class="spike-decision-q">' + esc(d.question) + '</p>'
      + '<p class="spike-sheet-section">' + esc(d.blocker || '') + '</p>'
      + '<div class="spike-decision-actions">' + buttons + '</div></div>';
  }

  function rowCaptionForSheet(row) {
    if (row.manual_merge) return 'Unblocked for manual merge';
    var prs = row.linked_prs || [];
    return prs.length ? prs.length + (prs.length === 1 ? ' linked PR' : ' linked PRs') : 'no linked PRs';
  }

  function openDetail(number) {
    var row = H.findRow(number);
    if (!row) return;
    window.SPIKE_STATE.detailNumber = Number(number);
    var sheet = document.getElementById('spike-detail-sheet');
    sheet.innerHTML = sheetHtml(row);
    sheet.hidden = false;
    document.getElementById('spike-sheet-backdrop').hidden = false;
    var close = sheet.querySelector('.spike-sheet-close');
    if (close && close.focus) close.focus({ preventScroll: true });
  }

  function closeDetail() {
    window.SPIKE_STATE.detailNumber = null;
    document.getElementById('spike-detail-sheet').hidden = true;
    document.getElementById('spike-sheet-backdrop').hidden = true;
  }

  function decideItem(repo, number, decision) {
    var target = H.findDecisionTarget(repo, number);
    if (!target) return;
    var label = decision;
    (target.options || []).forEach(function (opt) {
      if (opt.action === decision) label = opt.label;
    });
    target.resolved = label;
    window.SPIKE_STATE.lastAction = 'Mocked decision "' + label + '" on ' + repo + '#' + number;
    window.SPIKE_RENDER.renderActivity();
    window.SPIKE_RENDER.renderReview();
    window.SPIKE_RENDER.updateWaitingCount();
    if (window.SPIKE_STATE.detailNumber !== null) {
      var row = H.findRow(window.SPIKE_STATE.detailNumber);
      if (row) {
        document.getElementById('spike-detail-sheet').innerHTML = sheetHtml(row);
      }
    }
  }

  function applyTheme(theme) {
    var light = theme === 'light';
    document.documentElement.classList.toggle('light-mode', light);
    if (light) {
      document.documentElement.setAttribute('data-theme', 'light');
    } else {
      document.documentElement.removeAttribute('data-theme');
    }
    var meta = document.getElementById('hive-theme-color');
    if (meta) meta.setAttribute('content', light ? '#f7f8fa' : '#0d1117');
  }

  function toggleTheme() {
    var light = document.documentElement.getAttribute('data-theme') === 'light';
    applyTheme(light ? 'dark' : 'light');
    try { localStorage.setItem(THEME_KEY, light ? 'dark' : 'light'); } catch (e) { /* private mode */ }
    window.SPIKE_STATE.lastAction = light ? 'Theme: dark' : 'Theme: light';
  }

  function account() {
    window.SPIKE_STATE.lastAction = 'Account menu — mocked in this spike';
  }

  function onAction(el) {
    switch (el.getAttribute('data-action')) {
      case 'spikeNavigate': navigate(el.getAttribute('data-arg0')); break;
      case 'hamFilter': setFilter(el.getAttribute('data-arg1')); break;
      case 'hamDensitySet': setDensity(el.getAttribute('data-ham-density-opt')); break;
      case 'openItemDetail': openDetail(el.getAttribute('data-number')); break;
      case 'closeItemDetail': closeDetail(); break;
      case 'decideItem': decideItem(el.getAttribute('data-repo'), el.getAttribute('data-number'), el.getAttribute('data-decision')); break;
      case 'toggleAgent': window.SPIKE_AGENT.toggleAgent(el.getAttribute('data-agent')); break;
      case 'spikeToggleTheme': toggleTheme(); break;
      case 'spikeAccount': account(); break;
      default: return false;
    }
    return true;
  }

  function setFilter(filter) {
    window.SPIKE_STATE.filter = filter || 'all';
    var chips = document.querySelectorAll('.spike-toolbar .ham-chip[data-action="hamFilter"]');
    for (var i = 0; i < chips.length; i++) {
      chips[i].setAttribute('aria-pressed', chips[i].getAttribute('data-arg1') === window.SPIKE_STATE.filter ? 'true' : 'false');
    }
    window.SPIKE_RENDER.renderActivity();
  }

  function setDensity(density) {
    window.SPIKE_STATE.density = density === 'comfortable' ? 'comfortable' : 'compact';
    var chips = document.querySelectorAll('.spike-toolbar .ham-chip[data-action="hamDensitySet"]');
    for (var i = 0; i < chips.length; i++) {
      chips[i].setAttribute('aria-pressed', chips[i].getAttribute('data-ham-density-opt') === window.SPIKE_STATE.density ? 'true' : 'false');
    }
    window.SPIKE_RENDER.renderActivity();
  }

  document.addEventListener('click', function (e) {
    var node = e.target;
    while (node && node !== document.body) {
      if (node.getAttribute && node.getAttribute('data-action')) {
        if (onAction(node)) {
          setStatus(window.SPIKE_STATE.lastAction);
          return;
        }
      }
      node = node.parentNode;
    }
  });

  document.addEventListener('keydown', function (e) {
    if (e.key === 'Escape') closeDetail();
  });

  var storedTheme = null;
  try { storedTheme = localStorage.getItem(THEME_KEY); } catch (e) { /* private mode */ }
  if (storedTheme) applyTheme(storedTheme);

  window.SPIKE_RENDER.renderActivity();
  window.SPIKE_RENDER.renderReview();
  window.SPIKE_RENDER.updateWaitingCount();
  window.SPIKE_AGENT.renderAgents();
  navigate('activity-monitor-section');
  setStatus(window.SPIKE_STATE.lastAction);
})();
