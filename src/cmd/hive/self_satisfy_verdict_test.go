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

// TestSelfSatisfyVerdictForUnknownPR keeps a PR with no aggregate on the
// historical stage rule.
func TestSelfSatisfyVerdictForUnknownPR(t *testing.T) {
	if _, ok := selfSatisfyVerdictFor(review.Artifact{}, "hivecommons/hive", 9, "abc"); ok {
		t.Fatal("an empty artifact returned a verdict")
	}
}
