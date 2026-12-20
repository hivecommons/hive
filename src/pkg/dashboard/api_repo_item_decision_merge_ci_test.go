package dashboard

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

const mergeNowCITestHead = "feedfacefeedfacefeedfacefeedfacefeedface"

func assertMergeNowWroteNothing(t *testing.T, srv *Server, mock *repoItemDecisionMock) {
	t.Helper()
	mock.mu.Lock()
	defer mock.mu.Unlock()
	if len(mock.merges) != 0 || len(mock.comments) != 0 || len(mock.reviews) != 0 || len(mock.added) != 0 {
		t.Fatalf("a refused merge-now must write nothing: merges=%v comments=%q reviews=%v added=%v", mock.merges, mock.comments, mock.reviews, mock.added)
	}
	if slices.Contains(decisionAuditActions(srv), auditRepoItemDecisionMerge) {
		t.Fatalf("a refused merge-now must not audit a merge: %v", decisionAuditActions(srv))
	}
}

// TestMergeNowRefusesFailingChecks: a red check on the head refuses merge-now
// with 409 and names the check (hivecommons/hive#25431).
func TestMergeNowRefusesFailingChecks(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prRedCI: true, prLabels: []string{"stage/090-ready-for-human-merge"}}
	srv := newRepoItemDecisionServer(t, mock)
	w := postRepoItemDecisionAs(t, srv, 8, "writer", "merger", `{"decision":"merge-now","type":"pr","head":"`+mergeNowCITestHead+`"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "checks failed") || !strings.Contains(w.Body.String(), "ci/test") {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	assertMergeNowWroteNothing(t, srv, mock)
}

// TestMergeNowRefusesRunningChecks: a check still running on the head refuses
// merge-now with 409.
func TestMergeNowRefusesRunningChecks(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prCIRunning: true, prLabels: []string{"stage/090-ready-for-human-merge"}}
	srv := newRepoItemDecisionServer(t, mock)
	w := postRepoItemDecisionAs(t, srv, 8, "writer", "merger", `{"decision":"merge-now","type":"pr","head":"`+mergeNowCITestHead+`"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "1 check(s) are still running") {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	assertMergeNowWroteNothing(t, srv, mock)
}

// TestMergeNowRefusesUnreadableChecks: when the head's checks cannot be read,
// merge-now fails closed with 409.
func TestMergeNowRefusesUnreadableChecks(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, checkRunsFailures: 1, prLabels: []string{"stage/090-ready-for-human-merge"}}
	srv := newRepoItemDecisionServer(t, mock)
	w := postRepoItemDecisionAs(t, srv, 8, "writer", "merger", `{"decision":"merge-now","type":"pr"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "could not be read") {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	assertMergeNowWroteNothing(t, srv, mock)
}

// TestMergeNowRefusesUnbuiltHead: a head with no check runs and no statuses
// is not green. A push that starts no workflow leaves CI silent, and reading
// that silence as success would merge an unbuilt head, so merge-now fails
// closed on zero checks read (hivecommons/hive#25431).
func TestMergeNowRefusesUnbuiltHead(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prNoCI: true, prLabels: []string{"stage/090-ready-for-human-merge"}}
	srv := newRepoItemDecisionServer(t, mock)
	w := postRepoItemDecisionAs(t, srv, 8, "writer", "merger", `{"decision":"merge-now","type":"pr","head":"`+mergeNowCITestHead+`"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "no CI checks reported") {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	assertMergeNowWroteNothing(t, srv, mock)
}

// TestMergeNowRefusesFailingDCO: the DCO context is summarized apart from the
// CI counts, but it is still a check on the head: a red one refuses merge-now
// and is named in the 409, matching the dialog's promise.
func TestMergeNowRefusesFailingDCO(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prDCORed: true, prLabels: []string{"stage/090-ready-for-human-merge"}}
	srv := newRepoItemDecisionServer(t, mock)
	w := postRepoItemDecisionAs(t, srv, 8, "writer", "merger", `{"decision":"merge-now","type":"pr","head":"`+mergeNowCITestHead+`"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "checks failed") || !strings.Contains(w.Body.String(), "DCO") {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	assertMergeNowWroteNothing(t, srv, mock)
}

// TestMergeNowRefusesPendingDCO: a DCO context that has not concluded is a
// running check, so merge-now waits for it like any other.
func TestMergeNowRefusesPendingDCO(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prDCOPending: true, prLabels: []string{"stage/090-ready-for-human-merge"}}
	srv := newRepoItemDecisionServer(t, mock)
	w := postRepoItemDecisionAs(t, srv, 8, "writer", "merger", `{"decision":"merge-now","type":"pr","head":"`+mergeNowCITestHead+`"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "1 check(s) are still running") {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	assertMergeNowWroteNothing(t, srv, mock)
}

// TestQueueMergeRefusesFailingDCO: the queue-merge red refusal reads the
// same summary as merge-now's CI gate, where the DCO sign-off is counted
// apart from the CI checks. A red sign-off must refuse queue-merge too — the
// sweep's merge gate refuses on it, so queueing would park the row in the
// merge band on a head that can never merge (hivecommons/hive#25338).
func TestQueueMergeRefusesFailingDCO(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prDCORed: true, prLabels: []string{"stage/090-ready-for-human-merge"}}
	srv := newRepoItemDecisionServer(t, mock)
	w := postRepoItemDecisionAs(t, srv, 8, "writer", "merger", `{"decision":"queue-merge","type":"pr"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "not queue") || !strings.Contains(w.Body.String(), "DCO") {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	assertMergeNowWroteNothing(t, srv, mock)
	if actions := decisionAuditActions(srv); slices.Contains(actions, auditRepoItemDecisionQueue) {
		t.Fatalf("a refused queue-merge must not audit a queue: %v", actions)
	}
}

// TestQueueMergeWaitsForPendingDCO: a sign-off that has not concluded is a
// running check, and the queue is allowed to wait for those: a pending DCO
// does not refuse queue-merge.
func TestQueueMergeWaitsForPendingDCO(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prDCOPending: true, prLabels: []string{"stage/090-ready-for-human-merge"}}
	srv := newRepoItemDecisionServer(t, mock)
	w := postRepoItemDecisionAs(t, srv, 8, "writer", "merger", `{"decision":"queue-merge","type":"pr"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("queue-merge on a pending-DCO head: code=%d body=%s", w.Code, w.Body.String())
	}
	if len(mock.merges) != 0 {
		t.Fatalf("queue-merge must not merge: %v", mock.merges)
	}
}

// TestMergeNowRefusesMovedHead: the head the row showed is no longer the PR
// head, so merge-now refuses instead of merging a version nobody saw.
func TestMergeNowRefusesMovedHead(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prLabels: []string{"stage/090-ready-for-human-merge"}}
	srv := newRepoItemDecisionServer(t, mock)
	w := postRepoItemDecisionAs(t, srv, 8, "writer", "merger", `{"decision":"merge-now","type":"pr","head":"0000000000000000000000000000000000000000"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "its head is now feedfac, not the 0000000 you saw") {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	assertMergeNowWroteNothing(t, srv, mock)
}

// TestMergeNowMergesSeenGreenHead: the head the row showed, with green CI,
// merges pinned to that head.
func TestMergeNowMergesSeenGreenHead(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prLabels: []string{"stage/090-ready-for-human-merge"}}
	srv := newRepoItemDecisionServer(t, mock)
	w := postRepoItemDecisionAs(t, srv, 8, "writer", "merger", `{"decision":"merge-now","type":"pr","head":"`+strings.ToUpper(mergeNowCITestHead)+`"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"merged"`) {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	if len(mock.merges) != 1 || mock.merges[0]["sha"] != mergeNowCITestHead {
		t.Fatalf("merge must pin the seen head: %v", mock.merges)
	}
}

// TestMergeNowIgnoresTidePending: a pending tide merge-metadata context is not
// a running check (SummarizeCommitChecks skips it), so merge-now merges.
func TestMergeNowIgnoresTidePending(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prTidePending: true, prLabels: []string{"stage/090-ready-for-human-merge"}}
	srv := newRepoItemDecisionServer(t, mock)
	w := postRepoItemDecisionAs(t, srv, 8, "writer", "merger", `{"decision":"merge-now","type":"pr"}`)
	if w.Code != http.StatusOK || len(mock.merges) != 1 {
		t.Fatalf("code=%d merges=%v body=%s", w.Code, mock.merges, w.Body.String())
	}
}

// TestMergeNowNeedsRebaseSkipsCICheck: a head that needs a rebase still arms
// rebase-then-merge while its CI runs; the follow-through waits for green.
func TestMergeNowNeedsRebaseSkipsCICheck(t *testing.T) {
	useRebaseMergeStore(t)
	mock := &repoItemDecisionMock{prForeign: true, prMergeState: "dirty", prCIRunning: true, prLabels: []string{"stage/085-needs-decision", "needs-rebase"}}
	srv := newRepoItemDecisionServer(t, mock)
	w := postRepoItemDecisionAs(t, srv, 8, "writer", "merger", `{"decision":"merge-now","type":"pr"}`)
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), repoItemStatusRebaseQd) {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	if len(mock.merges) != 0 {
		t.Fatalf("nothing merges on a dirty head: %v", mock.merges)
	}
}

// TestMergeNowNeedsRebaseRefusesMovedHead: the rebase path records an
// approval for whichever head is current, so it checks the head identity too.
// A row drawn before a new commit is refused before any approval, rebase or
// merge (hivecommons/hive#25431).
func TestMergeNowNeedsRebaseRefusesMovedHead(t *testing.T) {
	useRebaseMergeStore(t)
	mock := &repoItemDecisionMock{prForeign: true, prMergeState: "dirty", prCIRunning: true, prLabels: []string{"stage/085-needs-decision", "needs-rebase"}}
	srv := newRepoItemDecisionServer(t, mock)
	w := postRepoItemDecisionAs(t, srv, 8, "writer", "merger", `{"decision":"merge-now","type":"pr","head":"0000000000000000000000000000000000000000"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "not the 0000000 you saw") {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	assertMergeNowWroteNothing(t, srv, mock)
	if mock.updates != 0 {
		t.Fatalf("a refused rebase must not update the branch: %d", mock.updates)
	}
	if f, armed := rebaseMergeStore().Get("testorg/testrepo", 8); armed {
		t.Fatalf("a refused rebase must not arm the follow-through: %+v", f)
	}
}

// TestMergeNowHeadAndCIRefusal covers every branch of the pure refusals.
func TestMergeNowHeadAndCIRefusal(t *testing.T) {
	h := mergeNowCITestHead
	green := ghpkg.PRMergeState{HeadSHA: h, CIKnown: true, CITotal: 1}
	for _, tc := range []struct {
		name, seen, merge string
		ms                ghpkg.PRMergeState
		want              string // "" = no refusal; else a substring of the refusal
	}{
		{"seen head, green", h, h, green, ""},
		{"no seen head, green", "", h, green, ""},
		{"seen head in upper case", strings.ToUpper(h), h, green, ""},
		{"seen head differs", "0000000000000000000000000000000000000000", h, green, "not the 0000000 you saw"},
		{"head moved after GetPRState", "", "1111111111111111111111111111111111111111", green, "its head moved to feedfac"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mergeNowHeadRefusal(8, tc.seen, tc.merge, tc.ms.HeadSHA)
			if tc.want == "" && got != "" {
				t.Fatalf("want no refusal, got %q", got)
			}
			if tc.want != "" && (!strings.Contains(got, tc.want) || !strings.HasPrefix(got, "#8 was not merged: ")) {
				t.Fatalf("got %q, want it to start with %q and contain %q", got, "#8 was not merged: ", tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name string
		ms   ghpkg.PRMergeState
		want string
	}{
		{"checks unreadable", ghpkg.PRMergeState{HeadSHA: h}, "could not be read"},
		{"checks failed", ghpkg.PRMergeState{HeadSHA: h, CIKnown: true, CITotal: 1, CIRed: true, RedChecks: []string{"lint", "unit"}}, "checks failed on its head feedfac (lint, unit)"},
		{"checks running", ghpkg.PRMergeState{HeadSHA: h, CIKnown: true, CITotal: 1, CIPending: 2}, "2 check(s) are still running on its head feedfac"},
		{"no checks reported", ghpkg.PRMergeState{HeadSHA: h, CIKnown: true}, "no CI checks reported on its head feedfac"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mergeNowCIRefusal(8, tc.ms)
			if !strings.Contains(got, tc.want) || !strings.HasPrefix(got, "#8 was not merged: ") {
				t.Fatalf("got %q, want it to start with %q and contain %q", got, "#8 was not merged: ", tc.want)
			}
		})
	}
}
