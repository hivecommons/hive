package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26608: on 2026-12-23 Let hive decide on forager#137, a
// Needs decision row withheld for issue_churn and partially_addressed with
// no parking label on the issue, posted "Approved to proceed" and nothing
// else: no approved-direction, no recorded direction, and the row kept
// asking. The approval is now recorded as the owner's standing direction.

func TestDelegatedApprovalOnUnparkedIssueRecordsTheDirection(t *testing.T) {
	mock := &repoItemDecisionMock{issueLabels: []string{"bug"}}
	srv := newDelegatedServer(t, mock)

	w := postDelegated(t, srv, 7, "writer", `{"type":"issue","reason":"requires_human"}`, nil)
	if w.Code != 200 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	job := decodeDelegatedJob(t, w)
	if job.Decision == nil || job.Decision.Verdict != delegatedecision.VerdictApprove {
		t.Fatalf("job = %+v", job)
	}
	mock.mu.Lock()
	added, removed, comments := strings.Join(mock.added, ","), append([]string(nil), mock.removed...), append([]string(nil), mock.comments...)
	mock.mu.Unlock()
	if !strings.Contains(added, github.HumanAckLabel) {
		t.Fatalf("added = %q, want %s so the enumeration reads the direction", added, github.HumanAckLabel)
	}
	if len(removed) != 0 {
		t.Fatalf("nothing may come off an issue that was not parked, removed %v", removed)
	}
	recorded := false
	for _, c := range comments {
		if strings.Contains(c, "Direction recorded from @writer") && strings.Contains(c, "Decision: ") {
			recorded = true
		}
	}
	if !recorded {
		t.Fatalf("want the recorded-direction reply the standing-direction rule reads, got %v", comments)
	}
	if strings.Contains(strings.Join(job.Notes, "\n"), "comment only") {
		t.Fatalf("notes still say comment only: %v", job.Notes)
	}
}

// A partially-addressed issue the owner gave a standing direction on is
// offered on the scanner lane; without a direction, or once a later pull
// request answered it, the label withholds it as before.
func TestScannerLaneDirectionReleasesPartiallyAddressed(t *testing.T) {
	row := func(number int, direction string) map[string]any {
		r := directedTrackerRow(number, direction)
		r["is_tracker"] = false
		labels := r["labels"].([]any)
		r["labels"] = append(labels, github.PartiallyAddressedLabel)
		return r
	}
	s, store := ownerDirectionLaneServer(t, row(137, "finish what is left"), row(138, ""), row(139, "finish what is left"))
	store.NoteDirection(stagelabels.Key(ownerDirectionRepo, 137), ownerDirectionAt, false)
	store.NoteDirection(stagelabels.Key(ownerDirectionRepo, 139), ownerDirectionAt, true)

	items, withheld := ownerDirectionLane(t, s)
	if _, ok := items[137]; !ok {
		t.Fatalf("#137: a standing direction releases the partially-addressed hold; withheld=%+v", withheld[137])
	}
	for _, n := range []int{138, 139} {
		if _, ok := items[n]; ok || withheld[n].Reason != withheldReasonPartiallyAddressed {
			t.Fatalf("#%d: want withheld %q, got offered=%v reason=%q", n, withheldReasonPartiallyAddressed, ok, withheld[n].Reason)
		}
	}
}
