package github

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// hivecommons/hive#26470: every change request keeps the commit it was made
// on, and one GitHub reports no commit for has none.
func TestReviewStateFromNodeKeepsChangeRequestCommits(t *testing.T) {
	c := humanCommentTestClient(t, "http://127.0.0.1:1")
	var n reviewDecisionNode
	if err := json.Unmarshal([]byte(`{"latestOpinionatedReviews":{"nodes":[
		{"state":"CHANGES_REQUESTED","submittedAt":"2026-12-22T00:19:00Z","authorAssociation":"MEMBER","author":{"__typename":"User","login":"Danathar"},"commit":{"oid":"00ea1cf"}},
		{"state":"CHANGES_REQUESTED","submittedAt":"2026-12-22T00:20:00Z","authorAssociation":"MEMBER","author":{"__typename":"User","login":"nate"},"commit":null},
		{"state":"APPROVED","submittedAt":"2026-12-22T00:21:00Z","authorAssociation":"MEMBER","author":{"__typename":"User","login":"owner"},"commit":{"oid":"0d2a888"}}
	]}}`), &n); err != nil {
		t.Fatal(err)
	}
	st := c.reviewStateFromNode(n)
	if want := map[string]string{"Danathar": "00ea1cf"}; !reflect.DeepEqual(st.changesRequestedCommits, want) {
		t.Fatalf("commits = %v, want %v", st.changesRequestedCommits, want)
	}
}

func TestPullRequestReReviewWaits(t *testing.T) {
	base := func() PullRequest {
		return PullRequest{HeadSHA: "0d2a888", CIStatus: "success", MergeableState: "blocked", Protection: &ProtectionFacts{
			ChangesRequestedBy: []string{"Danathar", "passerby"}, ChangesRequestedByWriters: []string{"Danathar"},
			ChangesRequestedCommits: map[string]string{"Danathar": "00ea1cf", "passerby": "00ea1cf"},
		}}
	}
	if got, want := base().ReReviewWaits(), []ReReviewWait{{Reviewer: "Danathar", Commit: "00ea1cf"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("waits = %+v, want %+v", got, want)
	}
	for name, mutate := range map[string]func(*PullRequest){
		"no protection facts":   func(pr *PullRequest) { pr.Protection = nil },
		"nobody asked":          func(pr *PullRequest) { pr.Protection.ChangesRequestedBy = nil },
		"no head":               func(pr *PullRequest) { pr.HeadSHA = "" },
		"request on the head":   func(pr *PullRequest) { pr.Protection.ChangesRequestedCommits["passerby"] = "0D2A888" },
		"commit unknown":        func(pr *PullRequest) { delete(pr.Protection.ChangesRequestedCommits, "Danathar") },
		"checks unknown":        func(pr *PullRequest) { pr.CIStatus = "" },
		"checks pending":        func(pr *PullRequest) { pr.CIStatus = "pending" },
		"checks still running":  func(pr *PullRequest) { pr.CIChecksRunning = true },
		"failing check":         func(pr *PullRequest) { pr.FailingChecks = []string{"unit"} },
		"conflict":              func(pr *PullRequest) { pr.MergeableState = "dirty" },
		"needs-rebase label":    func(pr *PullRequest) { pr.Labels = []string{"needs-rebase"} },
		"only a reader's asked": func(pr *PullRequest) { pr.Protection.ChangesRequestedByWriters = nil },
	} {
		pr := base()
		mutate(&pr)
		if got := pr.ReReviewWaits(); len(got) != 0 {
			t.Errorf("%s: waits = %+v, want none", name, got)
		}
	}
}

func TestReReviewWaitNote(t *testing.T) {
	note := ReReviewWaitNote(ReReviewWait{Reviewer: "Danathar", Commit: "00ea1cf0000"}, "0d2a8880000")
	for _, want := range []string{ReviewRerequestedMarker("Danathar", "0d2a8880000"), "`Danathar`", "`00ea1cf`", "`0d2a888`", "never dismisses"} {
		if !strings.Contains(note, want) {
			t.Errorf("note missing %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "@Danathar") {
		t.Errorf("note must not @-mention the reviewer:\n%s", note)
	}
	if !reviewRerequestedPattern.MatchString(note) {
		t.Errorf("the marker does not read back:\n%s", note)
	}
}
