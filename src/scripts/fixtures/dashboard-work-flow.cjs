// Synthetic GET /api/work-flow answer for the "Where the work went" chart
// (hivecommons/hive#28087): tests and screenshots only, no real item.
'use strict';

const example = n => ({ repo: 'example-org/app', number: n, url: `https://github.com/example-org/app/issues/${n}`, title: `Example title ${n}` });

function workFlowFixture() {
  const band = (key, label, count, group) => ({ key, label, count, group, definition: `${label}: what it counts.`, examples: count ? [example(100 + count), example(200 + count)] : [] });
  const stage = (label, entered, waiting, closed) => ({ label, entered, waiting, closed, waiting_examples: waiting ? [example(300 + entered)] : [], closed_examples: closed ? [example(400 + entered)] : [] });
  return {
    hours: 168, windows: [24, 168, 720], from: '2026-12-22T12:00:00Z', to: '2026-12-29T12:00:00Z', complete: true, ready: true, notes: [], total: 64,
    sources: [
      band('role:guide', 'Guide', 14), band('role:quality', 'Quality', 12), band('role:operations', 'Operations', 9), band('maintainers', 'Maintainers', 9),
      band('role:strategist', 'Strategist', 7), band('hive:selfreport', 'Hive self-reports', 5), band('role:telemetry', 'Telemetry', 4), band('outside', 'Outside contributors', 4),
    ],
    outcomes: [
      band('merged', 'Merged', 31, 'good'), band('closed-done', 'Closed as done, no merge on record', 3, 'other'), band('in-flight', 'Still in flight', 10, 'other'),
      band('in-review', 'Held in review', 5, 'waiting'), band('red-ci', 'Stuck on red CI', 4, 'waiting'), band('waiting-security', 'Waiting for a person: security', 1, 'waiting'),
      band('waiting-untrusted-author', 'Waiting for a person: untrusted author', 1, 'waiting'), band('waiting-person', 'Waiting for a person: other', 2, 'waiting'),
      band('superseded', 'Superseded', 0, 'lost'), band('closed-duplicate', 'Closed as duplicate', 4, 'lost'), band('closed-not-planned', 'Closed as not planned', 3, 'lost'),
    ],
    stages: [stage('Open', 64, 5, 8), stage('Claimed', 51, 3, 0), stage('PR in progress', 48, 3, 1), stage('CI', 44, 4, 0), stage('Review', 40, 6, 1), stage('Merge queue', 33, 2, 0), stage('Merged', 31, 0, 0)],
  };
}

module.exports = { workFlowFixture };
