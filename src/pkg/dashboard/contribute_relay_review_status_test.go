package dashboard

import "testing"

// relay-status.json lists every task the relay holds in `tasks`. The review of
// its own pull requests that an interactive relay starts after every fifth
// finished task belongs there too: the image auto-update waits until `tasks` is
// empty, and `hivectl relay status` has nothing else that shows it.
//
// The test runs the relay's own relayTaskTable under node.
func TestRelayStatusListsItsReviewRound(t *testing.T) {
	quotaScopeRunRelayJS(t,
		[]string{"statusTaskID", "currentTaskRepository", "relayTaskTable"}, `
let currentTask = null, currentTaskStartedAt = null, taskAssignedAt = 0, frozen = null;
const parallelFixes = new Map(), parkedTasks = new Map(), pausedTasks = new Map();
const canonicalHiveID = (url) => url, canonicalRepositoryID = (id) => id;
const pausedTaskIsCurrent = () => frozen !== null, heldPause = () => frozen;
const wrong = [];
const want = (name, expected) => {
  const got = relayTaskTable().map((r) => [r.task_id, r.role, r.state, r.hive, r.repository, r.issue, r.started_at].join(' ')).join(' + ');
  if (got !== expected) wrong.push(name + ': tasks are "' + got + '", want "' + expected + '"');
};
`, `
want('no task', '');
const hub = { sourceURL: 'https://one.example' };
currentTask = { task_id: 't-1', repo: 'acme/app', number: 7, url: 'https://github.com/acme/app/issues/7', _hub: hub };
currentTaskStartedAt = '2026-12-27T10:00:00.000Z';
want('a task of the hive', 't-1 primary running https://one.example github/github.com/acme/app 7 2026-12-27T10:00:00.000Z');
currentTask = { task_id: 'pr-review-1', kind: 'review', repo: 'acme/app', number: 0, title: 'Review open PRs for comments', synthetic: true };
currentTaskStartedAt = null;
taskAssignedAt = Date.parse('2026-12-27T11:00:00.000Z');
want('the review round', 'pr-review-1 review_round running    2026-12-27T11:00:00.000Z');
frozen = { paused_at: '2026-12-27T11:05:00.000Z', hold_deadline: null };
want('the review round, paused', 'pr-review-1 review_round paused    2026-12-27T11:00:00.000Z');
process.stdout.write(wrong.join('\n'));
process.exit(wrong.length ? 1 : 0);
`, "relay-status.json does not list what the relay works on")
}
