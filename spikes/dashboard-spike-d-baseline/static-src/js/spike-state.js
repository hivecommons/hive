// Spike D state: the shared activity fixture plus one agent, held in plain
// module-level objects the renderers read — the same imperative shape as the
// production dashboard's window-level state. Decisions and pause/resume are
// mocked here and never sent anywhere.
(function () {
  var STAGE_LABELS = {
    0: 'On hold',
    15: 'Triage',
    20: 'Actionable',
    40: 'PR in progress',
    50: 'CI',
    60: 'Review',
    70: 'Rework',
    71: 'Author wait',
    72: 'Fixer wait',
    74: 'Prep unverified',
    80: 'Merge gate',
    85: 'Needs decision',
    90: 'Manual merge'
  };

  // Decision options reuse the production gate verbs from
  // static-src/js/tracker-human-gate.js (decide:approve, gate:request-changes,
  // decide:delegate), so the mocked actions have the same shape the real
  // tracker dispatches.
  var DECISION_OPTIONS = [
    { action: 'decide:approve', label: 'Approve' },
    { action: 'gate:request-changes', label: 'Request changes' },
    { action: 'decide:delegate', label: 'Let hive decide' }
  ];

  function clone(v) {
    return JSON.parse(JSON.stringify(v));
  }

  function initialRows() {
    var rows = clone(window.SPIKE_ACTIVITY_FIXTURE.rows);
    rows.forEach(function (row) {
      if (row.decision_needed && !row.decision_needed.options) {
        row.decision_needed.options = DECISION_OPTIONS;
      }
      (row.linked_prs || []).forEach(function (pr) {
        if (pr.decision_needed && !pr.decision_needed.options) {
          pr.decision_needed.options = DECISION_OPTIONS;
        }
      });
    });
    return rows;
  }

  function initialAgent() {
    return {
      name: 'scanner',
      displayName: 'scanner',
      emoji: '🔭',
      paused: false,
      enabled: true,
      sandboxed: true,
      state: 'running',
      busy: 'idle',
      cli: 'claude',
      model: 'claude-sonnet-5',
      interval: '5m',
      nextKick: 'in 3m',
      restarts: 0,
      lastAction: 'Triaged #16420 (lane split mismatch)',
      lastActionAt: '2m ago'
    };
  }

  window.SPIKE_STATE = {
    stageLabels: STAGE_LABELS,
    rows: initialRows(),
    agent: initialAgent(),
    filter: 'all',
    density: 'compact',
    activeSection: 'activity-monitor-section',
    detailNumber: null,
    lastAction: 'Fixture loaded (offline mock, no live API calls)'
  };

  function rowKey(row) {
    return row.repo + '#' + row.number;
  }

  function rowDecisionPr(row) {
    var prs = row.linked_prs || [];
    for (var i = 0; i < prs.length; i++) {
      if (prs[i].decision_needed && !prs[i].decision_needed.resolved) return prs[i];
    }
    return null;
  }

  function rowNeedsPerson(row) {
    if (row.manual_merge) return true;
    if (row.decision_needed && !row.decision_needed.resolved) return true;
    return !!rowDecisionPr(row);
  }

  function waitingOnYouRows() {
    return window.SPIKE_STATE.rows.filter(rowNeedsPerson);
  }

  function findRow(number) {
    var rows = window.SPIKE_STATE.rows;
    for (var i = 0; i < rows.length; i++) {
      if (rows[i].number === Number(number)) return rows[i];
    }
    return null;
  }

  function findDecisionTarget(repo, number) {
    var rows = window.SPIKE_STATE.rows;
    for (var i = 0; i < rows.length; i++) {
      var row = rows[i];
      if (row.repo === repo && row.decision_needed && !row.decision_needed.resolved) return row.decision_needed;
      var prs = row.linked_prs || [];
      for (var j = 0; j < prs.length; j++) {
        if (row.repo === repo && prs[j].number === Number(number) && prs[j].decision_needed && !prs[j].decision_needed.resolved) {
          return prs[j].decision_needed;
        }
      }
    }
    return null;
  }

  function esc(s) {
    return String(s == null ? '' : s)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function stageLabel(stage) {
    return STAGE_LABELS[stage] || ('Stage ' + stage);
  }

  window.SPIKE_HELPERS = {
    rowKey: rowKey,
    rowDecisionPr: rowDecisionPr,
    rowNeedsPerson: rowNeedsPerson,
    waitingOnYouRows: waitingOnYouRows,
    findRow: findRow,
    findDecisionTarget: findDecisionTarget,
    esc: esc,
    stageLabel: stageLabel
  };
})();
