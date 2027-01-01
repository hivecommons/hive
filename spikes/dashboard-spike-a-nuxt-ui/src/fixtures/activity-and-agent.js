import activityFixture from './tracker-activity-density.json';

export const FIXTURE_META = {
  source: 'src/pkg/dashboard/webstatic/testdata/tracker-activity-density.json',
  clock: activityFixture.clock,
  baseCommit: '9f135061f5',
};

export const STAGE_LABELS = {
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
  90: 'Manual merge',
};

export function createInitialActivityRows() {
  const rows = structuredClone(activityFixture.rows);
  for (const row of rows) {
    if (row.decision_needed && !row.decision_needed.options) {
      row.decision_needed.options = [
        { action: 'decide:approve', label: 'Approve & admit', color: 'primary' },
        { action: 'decide:hold', label: 'Hold for review', color: 'neutral' },
      ];
    }
    for (const pr of row.linked_prs || []) {
      if (pr.decision_needed && !pr.decision_needed.options) {
        pr.decision_needed.options = [
          { action: 'decide:approve', label: 'Approve admission edit', color: 'primary' },
          { action: 'decide:hold', label: 'Hold PR', color: 'neutral' },
          { action: 'delegate', label: 'Let hive decide', color: 'neutral' },
        ];
      }
    }
  }
  return rows;
}

export function createInitialAgent() {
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
    lastActionAt: '2m ago',
  };
}
