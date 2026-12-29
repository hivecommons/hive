package main

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
)

type fakeStatusPublisher struct {
	epoch     uint64
	published []uint64
	accept    bool
}

func (f *fakeStatusPublisher) BeginStatusSnapshot() uint64 { return f.epoch }

func (f *fakeStatusPublisher) UpdateStatusIfFresh(_ *dashboard.StatusPayload, buildEpoch uint64) bool {
	f.published = append(f.published, buildEpoch)
	return f.accept
}

// restoredListing is a stored snapshot as bootCollectors restores it.
func restoredListing(at time.Time) *github.ActionableResult {
	return &github.ActionableResult{GeneratedAt: at.Add(-10 * time.Minute), RestoredAt: at}
}

// The first listing after a restart replaces the restored snapshot at once,
// as a copy the cycle's later edits do not reach (hivecommons/hive#27873).
func TestPublishFirstListingReplacesTheRestoredSnapshot(t *testing.T) {
	now := time.Now()
	var last atomic.Pointer[github.ActionableResult]
	last.Store(restoredListing(now))
	listed := &github.ActionableResult{GeneratedAt: now}
	listed.Issues.Items = []github.Issue{{Repo: "org/repo", Number: 3, Labels: []string{"a", "b"}}}
	pub := &fakeStatusPublisher{epoch: 7, accept: true}
	stamped, built := 0, (*github.ActionableResult)(nil)
	ok := publishFirstListing(pub, &last, listed, func(*github.ActionableResult) { stamped++ }, func(r *github.ActionableResult) *dashboard.StatusPayload {
		built = r
		return &dashboard.StatusPayload{}
	}, restoreTestLogger())
	if !ok || stamped != 1 || len(pub.published) != 1 || pub.published[0] != 7 {
		t.Fatalf("published=%v stamped=%d epochs=%v, want one publish with the epoch taken before the build", ok, stamped, pub.published)
	}
	stored := last.Load()
	if stored == listed || built != stored || !stored.RestoredAt.IsZero() || !stored.GeneratedAt.Equal(now) {
		t.Fatalf("stored = %+v, want a copy of the new listing", stored)
	}
	listed.Issues.Items[0].Labels[0] = "edited"
	if got := stored.Issues.Items[0].Labels[0]; got != "a" {
		t.Fatalf("an edit of the cycle's listing reached the stored copy: label %q", got)
	}
}

// With a listing of this process on the board the cycle publishes at its end.
func TestPublishFirstListingOnlyAfterARestart(t *testing.T) {
	var last atomic.Pointer[github.ActionableResult]
	live := &github.ActionableResult{GeneratedAt: time.Now()}
	last.Store(live)
	pub := &fakeStatusPublisher{accept: true}
	build := func(*github.ActionableResult) *dashboard.StatusPayload { return &dashboard.StatusPayload{} }
	if publishFirstListing(pub, &last, &github.ActionableResult{}, nil, build, restoreTestLogger()) || last.Load() != live || len(pub.published) != 0 {
		t.Fatal("a later cycle published its listing early")
	}
	last.Store(restoredListing(time.Now()))
	if publishFirstListing(nil, &last, &github.ActionableResult{}, nil, build, restoreTestLogger()) {
		t.Fatal("published without a server")
	}
}

// The whole cycle: the first one after a restart publishes the listing and
// then its evaluation, a later one only its evaluation.
func TestRunEvalCycle_FirstListingIsPublishedBeforeTheCycleEnds(t *testing.T) {
	f := newEvalCycleFixture(t)
	f.last.Store(restoredListing(time.Now()))
	f.run(t)
	if got := f.status(t)["statusSeq"]; got != float64(2) {
		t.Fatalf("statusSeq after the first cycle = %v, want 2: the listing, then the evaluation", got)
	}
	if !f.last.Load().RestoredAt.IsZero() {
		t.Fatal("the restored snapshot is still stored")
	}
	f.run(t)
	if got := f.status(t)["statusSeq"]; got != float64(3) {
		t.Fatalf("statusSeq after the second cycle = %v, want 3", got)
	}
}
