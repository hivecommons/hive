package review

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review/autoscale"
)

// hivecommons/hive#24919: a provider-guard hold becomes a durable interval
// the review queue can expose as throttled_intervals. The record is created
// while the head is held, extended while the hold lasts, stamped once when
// it lifts, and never created for the review.spare_ci_pending setting, which
// is a deliberate policy rather than provider headroom.
func TestReconcileProviderHolds(t *testing.T) {
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	cycle := func(n int) time.Time { return base.Add(time.Duration(n) * time.Minute) }
	head := ReviewWait{Repo: "a", Number: 7, HeadSHA: "h1", Reason: autoscale.GuardProviderHeadroom}
	setting := ReviewWait{Repo: "a", Number: 8, HeadSHA: "h2", Reason: SpareCIPendingSettingHold}

	var records []ProviderHoldRecord
	records = reconcileProviderHolds(records, []ReviewWait{head, setting}, "acme", cycle(0))
	if len(records) != 1 {
		t.Fatalf("cycle 0 records = %+v, want only the provider hold (the setting hold is not provider headroom)", records)
	}
	r := records[0]
	if r.Repo != "acme/a" || r.Number != 7 || r.HeadSHA != "h1" || r.Reason != autoscale.GuardProviderHeadroom {
		t.Fatalf("cycle 0 record = %+v, want acme/a#7@h1 held by provider headroom", r)
	}
	if !r.FirstAt.Equal(cycle(0)) || !r.LastAt.Equal(cycle(0)) || !r.EndedAt.IsZero() {
		t.Fatalf("cycle 0 record times = %+v, want first/last at cycle 0 and no end", r)
	}

	records = reconcileProviderHolds(records, []ReviewWait{head}, "acme", cycle(5))
	r = records[0]
	if !r.FirstAt.Equal(cycle(0)) || !r.LastAt.Equal(cycle(5)) || !r.EndedAt.IsZero() {
		t.Fatalf("cycle 5 record = %+v, want first kept at cycle 0, last extended to cycle 5, still no end", r)
	}

	// The hold lifts: the interval closes once and stays closed.
	records = reconcileProviderHolds(records, nil, "acme", cycle(9))
	r = records[0]
	if !r.EndedAt.Equal(cycle(9)) {
		t.Fatalf("cycle 9 record = %+v, want ended at cycle 9", r)
	}
	records = reconcileProviderHolds(records, nil, "acme", cycle(12))
	if !records[0].EndedAt.Equal(cycle(9)) {
		t.Fatalf("cycle 12 record = %+v, want the end still at cycle 9 (stamped once)", records[0])
	}

	// A later hold on the same head is a new interval, not a reopen.
	records = reconcileProviderHolds(records, []ReviewWait{head}, "acme", cycle(20))
	if len(records) != 2 {
		t.Fatalf("records = %+v, want the closed interval plus a new one", records)
	}
	if !records[0].EndedAt.Equal(cycle(9)) || !records[1].FirstAt.Equal(cycle(20)) || !records[1].EndedAt.IsZero() {
		t.Fatalf("records = %+v, want the first closed at cycle 9 and the second open from cycle 20", records)
	}

	// Reason switches between the two provider guards while held: the
	// current guard wins, the interval itself is continuous.
	budget := head
	budget.Reason = autoscale.GuardProviderBudget
	records = reconcileProviderHolds(records, []ReviewWait{budget}, "acme", cycle(25))
	if len(records) != 2 || records[1].Reason != autoscale.GuardProviderBudget || !records[1].FirstAt.Equal(cycle(20)) {
		t.Fatalf("records = %+v, want one continuous interval now held by provider budget", records)
	}
}
