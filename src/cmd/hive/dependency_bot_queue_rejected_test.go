package main

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// The merge-queue trigger of the stranded check (queueRejectedStep). GitHub's
// merge queue rejected a Renovate PR's head because its branch was behind its
// base, and the native-queue lanes hold that head as behind and leave the
// rebase to the bot. Renovate does not rebase a branch that is merely behind
// by default, so the PR waited until a person ticked its rebase box. The
// sweep now ticks it, once per head. These tests stand in for the lanes'
// mark with the fake's NativeQueueRejectedBehind; the mark itself is pinned
// in pkg/github/automerge (TestNativeQueueRejectedBehindIsTheLanesMarkForThatHead).

func (r *depBotRebaseFakeReader) NativeQueueRejectedBehind(_ string, _ int, head string) bool {
	return r.queueRejected[head]
}

var _ depBotQueueRejectionReader = (*depBotRebaseFakeReader)(nil)

// depBotQRPR is a Renovate PR (or another bot's, by author) on a queue base
// whose rules do not require up-to-date branches: GitHub reports the behind
// PR "blocked", never "behind".
func depBotQRPR(author, sha string) github.PullRequest {
	return depBotPR(author, sha, func(p *github.PullRequest) {
		p.MergeableState = "blocked"
		p.HeadRef = "renovate/widget-2.x"
		if author == depBotDependabotAuthor {
			p.HeadRef = "dependabot/npm_and_yarn/widget-2.0.0"
		}
	})
}

// untick puts the rebase box back as Renovate leaves it, so any later
// request shows up as an edit.
func (h *depBotRebaseHarness) untick() { h.reader.body = renovateDefaultBody }

func TestDependencyBotQueueRejectedBehindAsksOncePerHead(t *testing.T) {
	h := newDepBotRebaseHarness(t, renovateDefaultBody, depBotRRCommit("renovate[bot]", "sha-1"))
	h.reader.queueRejected = map[string]bool{"sha-1": true}
	pr := depBotQRPR("renovate[bot]", "sha-1")

	// No window: the queue already showed this head cannot merge as it is.
	h.passAt(depBotT0, pr)
	h.assertWrites("first pass after the rejection", 1, 0, 0)
	depBotRRWantCheckboxEdit(t, renovateDefaultBody, h.reader.edits[0])
	st, ok := h.store.rebaseState(depBotKey)
	if !ok || st.HeadSHA != "sha-1" || !st.RequestedAt.Equal(depBotT0) || st.Via != depBotViaRenovateCheckbox || st.Trigger != "" {
		t.Fatalf("state = %+v (ok=%v), want the request recorded for sha-1 like a stranded branch's", st, ok)
	}

	h.untick()
	h.passAt(depBotT0.Add(time.Minute), pr)
	h.passAt(depBotT0.Add(depBotRebaseWindow+time.Minute), pr)
	h.passAt(depBotT0.Add(3*depBotRebaseWindow), pr)
	h.assertWrites("later passes on the same head", 1, 0, 0)

	// A restart reloads the record: the head is not asked about again.
	h.store = loadDepBotConflictStore(h.path)
	h.passAt(depBotT0.Add(4*depBotRebaseWindow), pr)
	h.assertWrites("after a restart", 1, 0, 0)
	if h.reader.commitReads != 1 {
		t.Fatalf("commit reads = %d, want 1 for the one request", h.reader.commitReads)
	}
}

func TestDependencyBotQueueRejectedBehindNewHeadIsFresh(t *testing.T) {
	h := newDepBotRebaseHarness(t, renovateDefaultBody, depBotRRCommit("renovate[bot]", "sha-1"))
	h.reader.queueRejected = map[string]bool{"sha-1": true}
	h.passAt(depBotT0, depBotQRPR("renovate[bot]", "sha-1"))
	h.assertWrites("request on sha-1", 1, 0, 0)

	// Renovate rebased: a new head, a fresh description, not rejected.
	h.untick()
	h.reader.commits = []github.PRCommit{depBotRRCommit("renovate[bot]", "sha-2")}
	next := depBotQRPR("renovate[bot]", "sha-2")
	h.passAt(depBotT0.Add(10*time.Minute), next)
	h.assertWrites("new head, not rejected", 1, 0, 0)
	if st, ok := h.store.rebaseState(depBotKey); ok && strings.EqualFold(st.HeadSHA, "sha-2") && !st.RequestedAt.IsZero() {
		t.Fatalf("state = %+v, want no request on sha-2 yet", st)
	}

	// The queue rejects the new head as behind too: it is asked about once.
	h.reader.queueRejected["sha-2"] = true
	h.passAt(depBotT0.Add(time.Hour), next)
	h.assertWrites("new head rejected as behind", 2, 0, 0)
	h.untick()
	h.passAt(depBotT0.Add(time.Hour+time.Minute), next)
	h.assertWrites("next pass on the new head", 2, 0, 0)
}

// On a base that requires up-to-date branches GitHub does report "behind":
// the request is the regular stranded record, so a head the bot has not
// moved one window later goes to a person, as for any stranded branch.
func TestDependencyBotQueueRejectedBehindUnmovedHeadGoesToAPerson(t *testing.T) {
	h := newDepBotRebaseHarness(t, renovateDefaultBody, depBotRRCommit("renovate[bot]", "sha-1"))
	h.reader.queueRejected = map[string]bool{"sha-1": true}
	pr := depBotRRBehindPR("renovate[bot]", "sha-1")
	h.passAt(depBotT0, pr)
	h.passAt(depBotT0.Add(depBotRebaseWindow-time.Minute), pr)
	h.assertWrites("within the window", 1, 0, 0)
	h.passAt(depBotT0.Add(depBotRebaseWindow), pr)
	h.assertWrites("a window after the request", 1, 1, 1)
	if c := h.writer.comments[0]; !strings.Contains(c, "Hive ticked the rebase/retry box") {
		t.Fatalf("comment = %q, want it to say the box was ticked", c)
	}
}

func TestDependencyBotQueueRejectedBehindOnlyAsksABotItCanAsk(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pr      github.PullRequest
		commits []github.PRCommit
		denied  bool
		// rejected is whether the lanes' mark names the head: false is a
		// rejection whose head a lane found up to date with its base.
		rejected bool
	}{
		{
			name: "a person's PR",
			pr: depBotPR("alice", "sha-1", func(p *github.PullRequest) {
				p.MergeableState, p.HeadRef = "blocked", "fix-widget"
			}),
			commits:  []github.PRCommit{depBotRRCommit("alice", "sha-1")},
			rejected: true,
		},
		{
			name:     "Dependabot, which refuses commands from apps",
			pr:       depBotQRPR(depBotDependabotAuthor, "sha-1"),
			commits:  []github.PRCommit{depBotRRCommit(depBotDependabotAuthor, "sha-1")},
			rejected: true,
		},
		{
			name:     "bot_rebase_request refused",
			pr:       depBotQRPR("renovate[bot]", "sha-1"),
			commits:  []github.PRCommit{depBotRRCommit("renovate[bot]", "sha-1")},
			denied:   true,
			rejected: true,
		},
		{
			name:     "someone else's commit on the branch",
			pr:       depBotQRPR("renovate[bot]", "sha-1"),
			commits:  []github.PRCommit{depBotRRCommit("renovate[bot]", "c1"), depBotRRCommit("alice", "sha-1")},
			rejected: true,
		},
		{
			name:    "the rejected head is up to date with its base",
			pr:      depBotQRPR("renovate[bot]", "sha-1"),
			commits: []github.PRCommit{depBotRRCommit("renovate[bot]", "sha-1")},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDepBotRebaseHarness(t, renovateDefaultBody, tc.commits...)
			h.reader.denied = tc.denied
			h.reader.queueRejected = map[string]bool{"sha-1": tc.rejected}
			for _, at := range []time.Duration{0, time.Minute, depBotRebaseWindow + time.Minute, 3 * depBotRebaseWindow} {
				h.passAt(depBotT0.Add(at), tc.pr)
			}
			h.assertWrites(tc.name, 0, 0, 0)
			if st, ok := h.store.rebaseState(depBotKey); ok && !st.RequestedAt.IsZero() {
				t.Fatalf("state = %+v, want no request recorded", st)
			}
		})
	}
}

// The sweep's production reader is the hive's client: the question goes to
// an auto-merge engine over that client, which shares the lanes' memory. A
// reader that is neither the client nor answers itself turns it off.
func TestDepBotQueueRejectedBehindForReaders(t *testing.T) {
	if depBotQueueRejectedBehindFor(&depBotFakeReader{}) != nil {
		t.Fatal("a reader without the question must turn the trigger off")
	}
	fake := &depBotRebaseFakeReader{queueRejected: map[string]bool{"sha-1": true}}
	if fn := depBotQueueRejectedBehindFor(fake); fn == nil || !fn("acme/widgets", 42, "sha-1") || fn("acme/widgets", 42, "sha-2") {
		t.Fatal("a reader that answers itself must be asked")
	}
	client := github.NewClient("token", "acme", []string{"widgets"}, nil, "http://unused.invalid")
	if fn := depBotQueueRejectedBehindFor(client); fn == nil || fn("acme/widgets", 42, "sha-1") {
		t.Fatal("the hive's client must answer from the lanes' memory, which holds no mark here")
	}
	var none *github.Client
	if depBotQueueRejectedBehindFor(none) != nil {
		t.Fatal("a nil client must turn the trigger off")
	}
}
