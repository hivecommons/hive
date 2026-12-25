package claims

import (
	"strings"
	"testing"
	"time"
)

// The escalation comment names the reply that releases the issue. A bare
// `/hive approve` accepts a recommendation, and this comment makes none, so
// the hive refused the reply its own comment asked for
// (Danathar/atomic-image-builder#1094, 2026-12-25).
func TestEscalationCommentNamesAReplyThatReleasesTheIssue(t *testing.T) {
	at := time.Date(2026, 12, 25, 2, 53, 31, 0, time.UTC)
	got := EscalationComment(Stall{Repo: "o/r", Issue: 5, Holder: "scanner", Attempts: []Attempt{
		{Holder: "scanner-5", ClaimedAt: at, EndedAt: at.Add(time.Minute), Ended: "released by the holding agent"},
		{Holder: "scanner", ClaimedAt: at.Add(82 * time.Minute), EndedAt: at.Add(83 * time.Minute), Ended: "released by the holding agent"},
	}}, "needs-human")
	if strings.Contains(got, "/hive approve") {
		t.Fatal("the escalation comment offers `/hive approve`, which the hive refuses on a park that recommends nothing")
	}
	if want := "`/hive decision try again, and start from any branch an earlier claim pushed`"; !strings.Contains(got, want) {
		t.Fatalf("the escalation comment does not offer %s:\n%s", want, got)
	}
}
