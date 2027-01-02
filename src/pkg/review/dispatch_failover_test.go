package review

import (
	"testing"
	"time"
)

func TestReleaseUndeliveredReleasesOnlyWithheldNativeWork(t *testing.T) {
	now := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	withheld := DispatchKick{
		Kind: "review", Agent: "reviewer", Repo: "acme/widgets", Number: 7, HeadSHA: "withheld",
		Perspective: PerspectiveCorrectness, Perspectives: []Perspective{PerspectiveCorrectness, PerspectiveSecurity},
	}
	kept := DispatchKick{Kind: "review", Agent: "reviewer-2", Repo: "acme/widgets", Number: 8, HeadSHA: "kept", Perspective: PerspectiveCorrectness}
	withheldFix := DispatchKick{Kind: "fix", Agent: "ci-maintainer", Repo: "acme/widgets", Number: 9, HeadSHA: "red"}
	state := DispatchState{
		Pending: []PendingReview{
			{Agent: "reviewer", Repo: "acme/widgets", Number: 7, HeadSHA: "withheld", Perspective: PerspectiveCorrectness, Dispatched: now},
			{Agent: "reviewer", Repo: "acme/widgets", Number: 7, HeadSHA: "withheld", Perspective: PerspectiveSecurity, Dispatched: now},
			{Agent: "reviewer-2", Repo: "acme/widgets", Number: 8, HeadSHA: "kept", Perspective: PerspectiveCorrectness, Dispatched: now},
		},
		Fixes: []PendingFix{
			{Agent: "ci-maintainer", Repo: "acme/widgets", Number: 9, HeadSHA: "red", Dispatched: now},
			{Agent: "scanner", Repo: "acme/widgets", Number: 10, HeadSHA: "native", Dispatched: now},
		},
	}

	got := ReleaseUndelivered(state, []DispatchKick{withheld, withheldFix})
	if len(got.Pending) != 1 || got.Pending[0].Number != 8 {
		t.Fatalf("pending = %+v, want only the native review that was not withheld", got.Pending)
	}
	if len(got.Fixes) != 1 || got.Fixes[0].Number != 10 {
		t.Fatalf("fixes = %+v, want only the native fix that was not withheld", got.Fixes)
	}
	if len(got.Recent) != 0 {
		t.Fatalf("withheld work became a confirmed recent dispatch: %+v", got.Recent)
	}
	if !got.Pending[0].Delivered.IsZero() {
		t.Fatal("a review merely left for native delivery was marked delivered")
	}
}
