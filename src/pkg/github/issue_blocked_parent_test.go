package github

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"
)

// hivecommons/hive#29166: an issue blocked on its own parent stays blocked
// after the part it needs has merged, because the parent closes only after
// the issue itself does. The block now ends once a pull request that belongs
// to the parent merges after the block began, and stays while none has.
func TestReconcileBlockedIssuesLiftsBlockOnOwnParent(t *testing.T) {
	const sliceMerged = `"merged_at":"2026-12-31T04:09:00Z"`
	// The pull request that belongs to the parent: its body refers to it
	// after a relation word, as parkRefersTo reads. An empty mergedAt leaves
	// the field out, as an open pull request reports none.
	belongingPR := func(n int, body, mergedAt string) string {
		pr := `{"number":` + strconv.Itoa(n) + `,"state":"closed","body":` + strconv.Quote(body) + `,"repository":{"full_name":"o/r"},"pull_request":{`
		if mergedAt != "" {
			pr += mergedAt
		}
		return `{"event":"cross-referenced","source":{"issue":` + pr + `}}}}`
	}
	labelEvent := `[{"event":"labeled","created_at":"2026-12-30T00:00:00Z","label":{"name":"blocked"},"actor":{"login":"` + testBot + `"}}]`

	t.Run("slice merged after the block", func(t *testing.T) {
		f := newBlockedSuccessorFake()
		f.issues["o/r#9500"] = `{"number":9500,"state":"open","parent_issue_url":"https://api.github.com/repos/o/r/issues/2"}`
		f.issues["o/r#2"] = `{"number":2,"state":"open"}`
		f.timelines["o/r#9500"] = labelEvent
		f.timelines["o/r#2"] = `[` + belongingPR(17, "Part of #2: slice 1.", sliceMerged) + `]`
		c := testClient(t, f.server(t).URL)
		rows := []RepoWorkIssue{blockedSuccessorRow(9500, "o/r#2")}
		res := ReconcileBlockedIssues(context.Background(), c, &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{"o/r": {Issues: rows}}}, nil)
		if res.Unblocked != 1 || res.Errors != 0 {
			t.Fatalf("result = %+v, want Unblocked=1 Errors=0", res)
		}
		if len(f.removed) != 1 || f.removed[0] != "o/r#9500 blocked" {
			t.Fatalf("the blocked label must come off o/r#9500, removed=%v", f.removed)
		}
		if len(f.posts["o/r#9500"]) != 1 {
			t.Fatalf("one unblocked note must be posted, got %v", f.posts["o/r#9500"])
		}
		note := f.posts["o/r#9500"][0]
		for _, want := range []string{blockedUnblockedMarker, "o/r#2", "#17", "merged after this block began"} {
			if !strings.Contains(note, want) {
				t.Errorf("note must mention %q:\n%s", want, note)
			}
		}
		// The merge time is when the block was answered, as a closed
		// blocker's closing time is for another lift.
		want := time.Date(2026, 12, 31, 4, 9, 0, 0, time.UTC)
		if got := blockerClosedAt(t, "o/r", 9500); !got.Equal(want) {
			t.Errorf("BlockerClosedAt = %v, want %v", got, want)
		}
	})

	t.Run("no belonging pull request merged", func(t *testing.T) {
		f := newBlockedSuccessorFake()
		f.issues["o/r#9501"] = `{"number":9501,"state":"open","parent_issue_url":"https://api.github.com/repos/o/r/issues/2"}`
		f.issues["o/r#2"] = `{"number":2,"state":"open"}`
		f.timelines["o/r#9501"] = labelEvent
		// One pull request merged before the block began, one is still
		// open, and one merged without referring to the parent.
		f.timelines["o/r#2"] = `[` +
			belongingPR(18, "Refs #2.", `"merged_at":"2026-12-01T00:00:00Z"`) + `,` +
			belongingPR(19, "Part of #2.", "") + `,` +
			belongingPR(20, "Unrelated work.", sliceMerged) + `]`
		c := testClient(t, f.server(t).URL)
		rows := []RepoWorkIssue{blockedSuccessorRow(9501, "o/r#2")}
		res := ReconcileBlockedIssues(context.Background(), c, &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{"o/r": {Issues: rows}}}, nil)
		if res.Unblocked != 0 || res.Errors != 0 {
			t.Fatalf("result = %+v, want Unblocked=0 Errors=0", res)
		}
		if len(f.removed) != 0 || len(f.posts["o/r#9501"]) != 0 {
			t.Fatalf("the block must stay, removed=%v posts=%v", f.removed, f.posts["o/r#9501"])
		}
	})

	t.Run("blocker is not the parent", func(t *testing.T) {
		f := newBlockedSuccessorFake()
		f.issues["o/r#9502"] = `{"number":9502,"state":"open","parent_issue_url":"https://api.github.com/repos/o/r/issues/2"}`
		f.issues["o/r#9"] = `{"number":9,"state":"open"}`
		f.timelines["o/r#9502"] = labelEvent
		f.timelines["o/r#2"] = `[` + belongingPR(17, "Part of #2.", sliceMerged) + `]`
		c := testClient(t, f.server(t).URL)
		rows := []RepoWorkIssue{blockedSuccessorRow(9502, "o/r#9")}
		res := ReconcileBlockedIssues(context.Background(), c, &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{"o/r": {Issues: rows}}}, nil)
		if res.Unblocked != 0 || res.Errors != 0 {
			t.Fatalf("result = %+v, want Unblocked=0 Errors=0", res)
		}
		if len(f.removed) != 0 || len(f.posts["o/r#9502"]) != 0 {
			t.Fatalf("an open blocker that is not the parent must keep the block, removed=%v posts=%v", f.removed, f.posts["o/r#9502"])
		}
		if f.called("GET /repos/o/r/issues/2/timeline") {
			t.Fatal("the parent's timeline must not be read when the blocker is another issue")
		}
	})

	t.Run("parent named by the body marker", func(t *testing.T) {
		f := newBlockedSuccessorFake()
		f.issues["o/r#9503"] = `{"number":9503,"state":"open","body":"` + ParentMarker(2) + `"}`
		f.issues["o/r#2"] = `{"number":2,"state":"open"}`
		f.timelines["o/r#9503"] = labelEvent
		f.timelines["o/r#2"] = `[` + belongingPR(17, "Refs #2.", sliceMerged) + `]`
		c := testClient(t, f.server(t).URL)
		rows := []RepoWorkIssue{blockedSuccessorRow(9503, "o/r#2")}
		res := ReconcileBlockedIssues(context.Background(), c, &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{"o/r": {Issues: rows}}}, nil)
		if res.Unblocked != 1 || res.Errors != 0 {
			t.Fatalf("result = %+v, want Unblocked=1 Errors=0", res)
		}
		if len(f.removed) != 1 || f.removed[0] != "o/r#9503 blocked" {
			t.Fatalf("the blocked label must come off o/r#9503, removed=%v", f.removed)
		}
	})
}
