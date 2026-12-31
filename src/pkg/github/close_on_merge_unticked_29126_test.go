package github

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// newUntickedBoxesServer serves the close-on-merge decision path for issue 7
// in o/r: the issue row carries issueBody, the comment list carries
// existingComments, and commentPOST answers the unticked-boxes note's POST.
// The returns report what the pass wrote.
func newUntickedBoxesServer(t *testing.T, issueBody string, existingComments []map[string]any, commentPOST func(w http.ResponseWriter, body string)) (srv *httptest.Server, patched *bool, posted *[]string, edited *[]string) {
	t.Helper()
	patched, posted, edited = new(bool), new([]string), new([]string)
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/repos/o/r/issues/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "open", "body": issueBody, "user": map[string]string{"login": "human", "type": "User"}, "labels": []map[string]string{}})
		case r.Method == "GET" && r.URL.Path == "/repos/o/r/issues/7/comments":
			if existingComments == nil {
				_ = json.NewEncoder(w).Encode([]map[string]string{})
			} else {
				_ = json.NewEncoder(w).Encode(existingComments)
			}
		case r.Method == "GET" && r.URL.Path == "/repos/o/r/issues/7/timeline":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == "POST" && r.URL.Path == "/repos/o/r/issues/7/comments":
			var req map[string]string
			_ = json.NewDecoder(r.Body).Decode(&req)
			commentPOST(w, req["body"])
			*posted = append(*posted, req["body"])
		case r.Method == "PATCH" && strings.HasPrefix(r.URL.Path, "/repos/o/r/issues/comments/"):
			var req map[string]string
			_ = json.NewDecoder(r.Body).Decode(&req)
			*edited = append(*edited, req["body"])
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "body": req["body"]})
		case r.Method == "PATCH" && r.URL.Path == "/repos/o/r/issues/7":
			*patched = true
			var req map[string]string
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["state"] != "closed" || req["state_reason"] != "completed" {
				t.Errorf("patch = %+v, want closed/completed", req)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "closed"})
		case r.Method == "DELETE" && r.URL.Path == "/repos/o/r/issues/7/labels/needs-reporter-confirmation":
			// CloseIssue clears the label best-effort after every close
			// (issue_close.go); the issue never carried it here.
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, patched, posted, edited
}

func runUntickedBoxesClose(t *testing.T, srv *httptest.Server) CloseOnMergeResult {
	t.Helper()
	c := newTestClient(t, srv, "o", []string{"r"})
	pr := mergedTestPR(42, "hive[bot]", "scanner/fix-7", "Fixes #7")
	pr.MergedBy = &gh.User{Login: gh.Ptr("hive[bot]")}
	return c.closeIssueForMergedPRClaim(context.Background(), "o/r", 7, pr, true, CloseOnMergeOptions{
		Identity: HiveIdentity{AppLogin: "hive[bot]"},
	})
}

// TestCloseOnMergeUntickedBoxesWithholdsClose is the #29126 incident shape:
// a merged PR's strong claim must not close an issue whose own body still
// has unticked task-list boxes, and the issue gets one note saying why.
func TestCloseOnMergeUntickedBoxesWithholdsClose(t *testing.T) {
	body := "## Verification\n\n- [x] reproduced the misparse\n- [ ] confirm the roadmap item\n- [ ] confirm no other issue closed\n"
	srv, patched, posted, _ := newUntickedBoxesServer(t, body, nil, func(w http.ResponseWriter, _ string) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
	})
	res := runUntickedBoxesClose(t, srv)
	if res.Action != CloseOnMergeSkipped || res.Reason != "unticked_task_boxes" {
		t.Fatalf("result = %s (%s), want skipped unticked_task_boxes", res.Action, res.Reason)
	}
	if !res.Settles() {
		t.Fatalf("result %+v must settle the claim for one recheck window", res)
	}
	if *patched {
		t.Fatalf("issue was closed despite unticked boxes")
	}
	if len(*posted) != 1 {
		t.Fatalf("posted = %#v, want exactly one note", *posted)
	}
	for _, want := range []string{closeOnMergeUntickedMarker, "PR #42", "2 unticked task-list box(es)", "1 of 3 ticked"} {
		if !strings.Contains((*posted)[0], want) {
			t.Fatalf("note = %q, want it to contain %q", (*posted)[0], want)
		}
	}
}

// TestCloseOnMergeUntickedBoxesTickedOrFencedCloses keeps the gate narrow:
// an issue whose boxes are all ticked, or whose only boxes sit inside a
// fenced code block, still closes on a strong claim.
func TestCloseOnMergeUntickedBoxesTickedOrFencedCloses(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "all boxes ticked", body: "- [x] done\n- [x] also done\n"},
		{name: "boxes only inside a fence are examples, not work", body: "body\n\n```\n- [ ] example from the policy template\n```\n"},
		{name: "no boxes at all", body: "plain body\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, patched, posted, _ := newUntickedBoxesServer(t, tc.body, nil, func(w http.ResponseWriter, _ string) {
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
			})
			res := runUntickedBoxesClose(t, srv)
			if res.Action != CloseOnMergeClosed || res.Reason != "closed_completed" {
				t.Fatalf("result = %s (%s), want closed", res.Action, res.Reason)
			}
			if !*patched {
				t.Fatalf("issue was not closed")
			}
			if len(*posted) != 1 || !strings.Contains((*posted)[0], "Reply /reopen") {
				t.Fatalf("close comment = %#v", *posted)
			}
		})
	}
}

// TestCloseOnMergeUntickedNoteIsIdempotent: a second pass that finds its own
// prior note with an unchanged body writes nothing — no new comment, no edit.
func TestCloseOnMergeUntickedNoteIsIdempotent(t *testing.T) {
	body := "## Verification\n\n- [x] reproduced the misparse\n- [ ] confirm the roadmap item\n- [ ] confirm no other issue closed\n"
	existing := []map[string]any{{"id": 9, "body": closeOnMergeUntickedComment(42, 1, 2)}}
	srv, patched, posted, edited := newUntickedBoxesServer(t, body, existing, func(w http.ResponseWriter, _ string) {
		t.Errorf("note was posted again")
	})
	res := runUntickedBoxesClose(t, srv)
	if res.Action != CloseOnMergeSkipped || res.Reason != "unticked_task_boxes" {
		t.Fatalf("result = %s (%s), want skipped unticked_task_boxes", res.Action, res.Reason)
	}
	if *patched || len(*posted) != 0 || len(*edited) != 0 {
		t.Fatalf("patched = %v, posted = %#v, edited = %#v; want no writes", *patched, *posted, *edited)
	}
}

// TestCloseOnMergeUntickedNoteFailureIsTransient: when the note cannot be
// posted the close is still withheld, and the verdict must not settle the
// claim, so the next sweep retries the note instead of forgetting it.
func TestCloseOnMergeUntickedNoteFailureIsTransient(t *testing.T) {
	body := "- [ ] one box remains\n"
	srv, patched, _, _ := newUntickedBoxesServer(t, body, nil, func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	res := runUntickedBoxesClose(t, srv)
	if res.Action != CloseOnMergeNoop || res.Reason != "unticked_comment_failed" {
		t.Fatalf("result = %s (%s), want noop unticked_comment_failed", res.Action, res.Reason)
	}
	if res.Settles() {
		t.Fatalf("result %+v must stay transient so the note is retried", res)
	}
	if *patched {
		t.Fatalf("issue was closed despite unticked boxes")
	}
}

// TestCloseOnMergeUntickedNoteGateRefusal: the note is close-on-merge's
// write on an issue the hive did not open, so it asks the write-back gate
// before posting; a refusal withholds the note and the close together, as a
// settled skip (the dedupe lane's writeback_gated), never a transient retry.
func TestCloseOnMergeUntickedNoteGateRefusal(t *testing.T) {
	body := "## Verification\n\n- [x] reproduced the misparse\n- [ ] confirm the roadmap item\n"
	srv, patched, posted, edited := newUntickedBoxesServer(t, body, nil, func(w http.ResponseWriter, _ string) {
		t.Errorf("note was posted despite the write-back gate refusing it")
	})
	c := newTestClient(t, srv, "o", []string{"r"})
	c.SetWritebackGate(writeback.New(writeback.Config{PerRepo: map[string]writeback.RepoOverride{"o/r": {Mode: writeback.RepoModeOff}}}, writeback.Deps{}, ""))
	pr := mergedTestPR(42, "hive[bot]", "scanner/fix-7", "Fixes #7")
	pr.MergedBy = &gh.User{Login: gh.Ptr("hive[bot]")}
	res := c.closeIssueForMergedPRClaim(context.Background(), "o/r", 7, pr, true, CloseOnMergeOptions{
		Identity: HiveIdentity{AppLogin: "hive[bot]"},
	})
	if res.Action != CloseOnMergeSkipped || res.Reason != "writeback_gated" {
		t.Fatalf("result = %s (%s), want skipped writeback_gated", res.Action, res.Reason)
	}
	if !res.Settles() {
		t.Fatalf("result %+v must settle: a gate refusal is a verdict, not a failed step", res)
	}
	if *patched || len(*posted) != 0 || len(*edited) != 0 {
		t.Fatalf("patched = %v, posted = %#v, edited = %#v; want no writes", *patched, *posted, *edited)
	}
}

// TestCloseOnMergeUntickedMarkerIsNotACloseMarker pins the marker-safety the
// note depends on: closeOnMergeMarkers matches CloseOnMergeMarker issue-wide,
// so the unticked note must never read as a completed close.
func TestCloseOnMergeUntickedMarkerIsNotACloseMarker(t *testing.T) {
	note := closeOnMergeUntickedComment(42, 1, 2)
	if strings.Contains(note, CloseOnMergeMarker) {
		t.Fatalf("unticked note contains CloseOnMergeMarker; a later sweep would read it as a completed close")
	}
	if checked, unchecked := countTaskListBoxes("## Verification\n\n- [x] a\n- [ ] b\n"); checked != 1 || unchecked != 1 {
		t.Fatalf("countTaskListBoxes = (%d, %d), want (1, 1)", checked, unchecked)
	}
}

// TestSyncIssueStageLabels_MergedFullFixPRLeavesIssueWithUntickedBoxes pins
// that the issue-stage lane's merged-PR close (handleMergedPRIssueStage)
// honours the same unticked-boxes gate as close-on-merge, leaving the issue
// open without a "Fixed by" comment and booking its fall to 010 as progress,
// while still closing once every box is ticked.
func TestSyncIssueStageLabels_MergedFullFixPRLeavesIssueWithUntickedBoxes(t *testing.T) {
	mergedPRUntickedHoldLogged = coveredByPRLabelState{}
	t.Cleanup(func() { mergedPRUntickedHoldLogged = coveredByPRLabelState{} })

	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	key := stagelabels.Key("acme/widgets", 64)
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	makeResult := func(body string, labels ...string) *ActionableResult {
		result := &ActionableResult{}
		result.Issues = IssueResultFromItems([]Issue{{
			Repo: "acme/widgets", Number: 64, Body: body, Labels: labels,
			ClaimContext: &IssueClaimContext{PRNumber: 67, PRURL: "https://x/pr/67", Closing: true, MergedPR: true},
		}})
		return result
	}
	sweep := func(result *ActionableResult) IssueStageResult {
		fake.seed(result)
		ResetRateLimitPacingForTest()
		resetRESTAccountingForTest(t, stageNow())
		return SyncIssueStageLabels(context.Background(), c, result, store, stageNow(), logger)
	}

	unticked := makeResult("- [x] done\n- [ ] still open\n", stagelabels.CoveredByPR.Label())
	res := sweep(unticked)
	if res.MergedPRIssuesClosed != 0 || res.Comments != 0 {
		t.Fatalf("unticked: result = %+v, want no close and no comment", res)
	}
	fake.mu.Lock()
	_, closed := fake.closed[64]
	commentCount := fake.comments[64]
	fake.mu.Unlock()
	if closed || commentCount != 0 {
		t.Fatalf("unticked: closed=%v comments=%d, want false and 0", closed, commentCount)
	}
	if rec, ok := store.Get(key); !ok || rec.Stage != stagelabels.Actionable || rec.LastRegression != "" {
		t.Fatalf("unticked: store record = %+v (ok=%v), want 010-actionable with no regression", rec, ok)
	}

	ticked := makeResult("- [x] done\n- [x] also done\n", stagelabels.Actionable.Label())
	res = sweep(ticked)
	if res.MergedPRIssuesClosed != 1 || res.Comments != 1 {
		t.Fatalf("ticked: result = %+v, want 1 close and 1 comment", res)
	}
	fake.mu.Lock()
	_, closed = fake.closed[64]
	fake.mu.Unlock()
	if !closed {
		t.Fatalf("ticked: expected issue 64 to be closed")
	}
}
