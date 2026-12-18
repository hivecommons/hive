package main

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// TestSelfSatisfyVerdictForPrefersTheHead keeps a stale aggregate from
// shadowing the one recorded for the head the PR is at.
func TestSelfSatisfyVerdictForPrefersTheHead(t *testing.T) {
	const head = "0123456789abcdef0123456789abcdef01234567"
	const old = "fedcbafedcbafedcbafedcbafedcbafedcbafedc"
	artifact := review.Artifact{Items: []review.Aggregate{
		{
			Repo: "hivecommons/hive", Number: 25151, HeadSHA: old,
			Verdict: review.VerdictChangesRequested, MergeEligible: false,
			RecordedAt: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
		},
		{
			Repo: "hivecommons/hive", Number: 25151, HeadSHA: head,
			Verdict: review.VerdictApprove, MergeEligible: true,
			Perspectives: map[review.Perspective]review.Verdict{
				review.PerspectiveCorrectness: review.VerdictApprove,
			},
			RecordedAt: time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC),
		},
	}}
	v, ok := selfSatisfyVerdictFor(artifact, "hivecommons/hive", 25151, head)
	if !ok || !v.Approved {
		t.Fatalf("verdict for the current head = %+v ok=%v, want approved", v, ok)
	}
}

// TestSelfSatisfyVerdictForReturnsStaleForRefusal keeps the newest aggregate
// for a PR with no verdict on the current head, so the pass refuses it as
// stale instead of falling back to the stage label.
func TestSelfSatisfyVerdictForReturnsStaleForRefusal(t *testing.T) {
	const head = "0123456789abcdef0123456789abcdef01234567"
	const old = "fedcbafedcbafedcbafedcbafedcbafedcbafedc"
	artifact := review.Artifact{Items: []review.Aggregate{{
		Repo: "hivecommons/hive", Number: 7, HeadSHA: old,
		Verdict: review.VerdictApprove, MergeEligible: true,
		Perspectives: map[review.Perspective]review.Verdict{
			review.PerspectiveCorrectness: review.VerdictApprove,
		},
	}}}
	v, ok := selfSatisfyVerdictFor(artifact, "hivecommons/hive", 7, head)
	if !ok {
		t.Fatal("no verdict returned for a PR that has only an older head's aggregate")
	}
	if v.HeadSHA != old {
		t.Fatalf("verdict head = %q, want the older head %q", v.HeadSHA, old)
	}
}

// TestSelfSatisfyVerdictForTwoAggregatesSameHeadTakesTheNewest is the
// shadowing case: a body or title edit without a push re-dispatches a review,
// so the artifact can hold two aggregates for one head under different body
// digests (review.reviewKey), and mergeCollected appends the newer key after
// the older. Selecting by list order would let a superseded approve apply
// lgtm/approved over a newer changes_requested or reject.
func TestSelfSatisfyVerdictForTwoAggregatesSameHeadTakesTheNewest(t *testing.T) {
	const head = "0123456789abcdef0123456789abcdef01234567"
	const repo = "hivecommons/hive"
	for _, newer := range []review.Verdict{review.VerdictChangesRequested, review.VerdictReject, review.VerdictIncomplete} {
		artifact := review.Artifact{Items: []review.Aggregate{
			{
				Repo: repo, Number: 42, HeadSHA: head, BodyDigest: "aaa",
				Verdict: review.VerdictApprove, MergeEligible: true,
				Perspectives: map[review.Perspective]review.Verdict{
					review.PerspectiveCorrectness: review.VerdictApprove,
					review.PerspectiveSecurity:    review.VerdictApprove,
				},
				RecordedAt: time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC),
			},
			{
				Repo: repo, Number: 42, HeadSHA: head, BodyDigest: "bbb",
				Verdict: newer, MergeEligible: false,
				Perspectives: map[review.Perspective]review.Verdict{
					review.PerspectiveCorrectness: review.VerdictApprove,
					review.PerspectiveSecurity:    newer,
				},
				RecordedAt: time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC),
			},
		}}
		v, ok := selfSatisfyVerdictFor(artifact, repo, 42, head)
		if !ok {
			t.Fatalf("%s: no verdict returned", newer)
		}
		if v.Approved {
			t.Fatalf("%s: the superseded approve was selected; the labels would be applied", newer)
		}
		if v.Verdict != string(newer) {
			t.Fatalf("selected verdict = %q, want the newer %q", v.Verdict, newer)
		}
		if !v.RecordedAt.Equal(time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC)) {
			t.Fatalf("selected RecordedAt = %s, want the newer aggregate's", v.RecordedAt)
		}
	}
}

// TestSelfSatisfyVerdictForNewestHeadMatchWinsRegardlessOfOrder repeats the
// shadowing case with the newer aggregate listed first, so the fix does not
// depend on list order in either direction.
func TestSelfSatisfyVerdictForNewestHeadMatchWinsRegardlessOfOrder(t *testing.T) {
	const head = "0123456789abcdef0123456789abcdef01234567"
	older := review.Aggregate{
		Repo: "hivecommons/hive", Number: 43, HeadSHA: head,
		Verdict: review.VerdictApprove, MergeEligible: true,
		Perspectives: map[review.Perspective]review.Verdict{review.PerspectiveCorrectness: review.VerdictApprove},
		RecordedAt:   time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC),
	}
	newer := review.Aggregate{
		Repo: "hivecommons/hive", Number: 43, HeadSHA: head,
		Verdict: review.VerdictChangesRequested, MergeEligible: false,
		Perspectives: map[review.Perspective]review.Verdict{review.PerspectiveCorrectness: review.VerdictChangesRequested},
		RecordedAt:   time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC),
	}
	for _, items := range [][]review.Aggregate{{older, newer}, {newer, older}} {
		v, ok := selfSatisfyVerdictFor(review.Artifact{Items: items}, "hivecommons/hive", 43, head)
		if !ok || v.Approved || v.Verdict != string(review.VerdictChangesRequested) {
			t.Fatalf("items order selected %+v ok=%v, want the newer changes_requested", v, ok)
		}
	}
}

// TestSelfSatisfyVerdictForUnknownPR keeps a PR with no aggregate on the
// historical stage rule.
func TestSelfSatisfyVerdictForUnknownPR(t *testing.T) {
	if _, ok := selfSatisfyVerdictFor(review.Artifact{}, "hivecommons/hive", 9, "abc"); ok {
		t.Fatal("an empty artifact returned a verdict")
	}
}
