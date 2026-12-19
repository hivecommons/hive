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

// TestMergeNowHeadCIRefusal covers every branch of the pure refusal.
func TestMergeNowHeadCIRefusal(t *testing.T) {
	h := mergeNowCITestHead
	green := ghpkg.PRMergeState{HeadSHA: h, CIKnown: true}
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
		{"checks unreadable", h, h, ghpkg.PRMergeState{HeadSHA: h}, "could not be read"},
		{"checks failed", h, h, ghpkg.PRMergeState{HeadSHA: h, CIKnown: true, CIRed: true, RedChecks: []string{"lint", "unit"}}, "checks failed on its head feedfac (lint, unit)"},
		{"checks running", h, h, ghpkg.PRMergeState{HeadSHA: h, CIKnown: true, CIPending: 2}, "2 check(s) are still running on its head feedfac"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mergeNowHeadCIRefusal(8, tc.seen, tc.merge, tc.ms)
			if tc.want == "" && got != "" {
				t.Fatalf("want no refusal, got %q", got)
			}
			if tc.want != "" && (!strings.Contains(got, tc.want) || !strings.HasPrefix(got, "#8 was not merged: ")) {
				t.Fatalf("got %q, want it to start with %q and contain %q", got, "#8 was not merged: ", tc.want)
			}
		})
	}
}
