package dashboard

import (
	"strings"
	"testing"
)

// Several relays can run on one GitHub account. The review round lists the
// account's open pull requests, so it has to say which of them this relay
// opened. Observed 2026-12-29 on hivecommons/hive#27760: three relays of one
// account were in the round together, and two wrote a fix for the same pull
// request, which the third had opened.
func TestRelayReviewRoundKeepsToItsOwnPullRequests(t *testing.T) {
	const stub = "const buildReviewPrompt = (repos) => 'review ' + repos.join(',');\n"
	if !strings.Contains(reviewRoundStubs, stub) {
		t.Fatal("setup: reviewRoundStubs no longer has the buildReviewPrompt stand-in this test takes out")
	}
	stubs := strings.Replace(reviewRoundStubs, stub, `
const isSafeRepoName = (name) => /^[\w-]+\/[\w.-]+$/.test(name), isSafeAuthorLogin = () => true;
`, 1)
	names := append([]string{"buildReviewPrompt"}, reviewRoundFunctions...)
	quotaScopeRunRelayJS(t, names, stubs, `
const pull = (n) => 'https://github.com/acme/app/pull/' + n;
const has = (name, text, part, expected) => {
  if (text.includes(part) !== expected) wrong.push(name + ': "' + part + '" in the prompt: ' + !expected + ', want ' + expected);
};
finish(4, pull(1));
const first = finish(5, pull(2));
has('first round', first, 'Work only on the pull requests this relay opened: ' + pull(1) + ' ' + pull(2) + '.', true);
has('first round', first, 'do not wait for CI', true);
has('first round', first, 'gh pr list --repo acme/app --author ct-bot --state open', true);
// The round's own end names a pull request it was reading.
currentTask = { task_id: 'pr-review-1', kind: 'review', repo: 'acme/app', number: 0, synthetic: true };
finishCurrentTask({ prURL: pull(3), tmuxLines: [] });
// So does a fix task: another relay may have opened that pull request.
tasksCompletedCount = 7;
currentTask = { task_id: 'fix-1', kind: 'fix-pr', repo: 'acme/app', number: 4 };
finishCurrentTask({ prURL: pull(4), tmuxLines: [] });
const second = finish(10, pull(5));
has('second round', second, 'this relay opened: ' + pull(1) + ' ' + pull(2) + ' ' + pull(5) + '.', true);
has('second round', second, pull(3), false);
has('second round', second, pull(4), false);
// Only a fix since the last round: nothing of this relay's own to look at.
tasksCompletedCount = 14;
currentTask = { task_id: 'fix-2', kind: 'fix-pr', repo: 'acme/app', number: 4 };
calls.length = 0;
finishCurrentTask({ prURL: pull(4), tmuxLines: [] });
want('only a fix since the last round', calls.join(' + '), 'ready');
`+reviewRoundEnd, "the relay's review round is not limited to its own pull requests")
}
