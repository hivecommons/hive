package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/outputschema"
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
	v, ok := selfSatisfyVerdictFor(artifact, "hivecommons/hive", 25151, head, "")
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
	v, ok := selfSatisfyVerdictFor(artifact, "hivecommons/hive", 7, head, "")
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
		v, ok := selfSatisfyVerdictFor(artifact, repo, 42, head, "")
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
		v, ok := selfSatisfyVerdictFor(review.Artifact{Items: items}, "hivecommons/hive", 43, head, "")
		if !ok || v.Approved || v.Verdict != string(review.VerdictChangesRequested) {
			t.Fatalf("items order selected %+v ok=%v, want the newer changes_requested", v, ok)
		}
	}
}

// TestSelfSatisfyVerdictForUnknownPR keeps a PR with no aggregate on the
// historical stage rule.
func TestSelfSatisfyVerdictForUnknownPR(t *testing.T) {
	if _, ok := selfSatisfyVerdictFor(review.Artifact{}, "hivecommons/hive", 9, "abc", ""); ok {
		t.Fatal("an empty artifact returned a verdict")
	}
}

// writeSelfSatisfyReports writes one perspective report per entry of verdicts
// for repo#number@head under bodyDigest, named so two body digests do not
// overwrite each other's files.
func writeSelfSatisfyReports(t *testing.T, dir, tag, head, bodyDigest string, verdicts map[review.Perspective]review.Verdict) {
	t.Helper()
	for p, v := range verdicts {
		report := review.PerspectiveReport{
			AgentReport: outputschema.AgentReport{
				Lane:       "review-swarm",
				Kind:       outputschema.KindReview,
				Findings:   []outputschema.Finding{},
				PRsOpened:  []outputschema.PROpened{},
				BeadsFiled: []outputschema.BeadFiled{},
				Summary:    string(p) + " summary",
			},
			Perspective: p,
			Verdict:     v,
			Repo:        "hivecommons/hive",
			Number:      2807,
			HeadSHA:     head,
			BodyDigest:  bodyDigest,
		}
		raw, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		name := review.ReviewReportFilePrefix + tag + "-" + string(p) + review.ReviewReportFileSuffix
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSelfSatisfyVerdictForBodyEditOnSameHeadFromCollect builds the artifact
// with the real writer rather than hand-set timestamps. A body edit without a
// push re-dispatches the review on the same head; both body digests' reports
// stay on disk, so every later collect stamps both aggregates with the same
// RecordedAt. The superseded approve must not authorise the labels over the
// newer changes_requested.
func TestSelfSatisfyVerdictForBodyEditOnSameHeadFromCollect(t *testing.T) {
	const head = "0123456789abcdef0123456789abcdef01234567"
	dir := t.TempDir()
	artifactPath := filepath.Join(dir, review.ReviewVerdictsFile)
	oldBody := review.PullRequestBodyDigest("fix links", "Closes #12397")
	newBody := review.PullRequestBodyDigest("fix links", "Refs #12397")

	approveAll := map[review.Perspective]review.Verdict{}
	newVerdicts := map[review.Perspective]review.Verdict{}
	for _, p := range review.DefaultPerspectives {
		approveAll[p] = review.VerdictApprove
		newVerdicts[p] = review.VerdictApprove
	}
	newVerdicts[review.PerspectiveIntentAlignment] = review.VerdictChangesRequested

	t0 := time.Now().UTC().Truncate(time.Second)
	writeSelfSatisfyReports(t, dir, "old", head, oldBody, approveAll)
	if _, err := review.CollectAndMerge(dir, artifactPath, review.AggregateOptions{}, t0); err != nil {
		t.Fatal(err)
	}
	writeSelfSatisfyReports(t, dir, "new", head, newBody, newVerdicts)
	if _, err := review.CollectAndMerge(dir, artifactPath, review.AggregateOptions{}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	artifact, err := review.CollectAndMerge(dir, artifactPath, review.AggregateOptions{}, t0.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	var sameHead []review.Aggregate
	for _, item := range artifact.Items {
		if item.Number == 2807 && review.SameHeadSHA(item.HeadSHA, head) {
			sameHead = append(sameHead, item)
		}
	}
	if len(sameHead) != 2 {
		t.Fatalf("same-head aggregates = %+v, want one per body digest", sameHead)
	}
	if !sameHead[0].RecordedAt.Equal(sameHead[1].RecordedAt) {
		t.Fatalf("premise: collect stamped RecordedAt %s and %s, want identical", sameHead[0].RecordedAt, sameHead[1].RecordedAt)
	}

	v, ok := selfSatisfyVerdictFor(artifact, "hivecommons/hive", 2807, head, newBody)
	if !ok || v.Approved || v.Verdict != string(review.VerdictChangesRequested) {
		t.Fatalf("current body: verdict %+v ok=%v, want the newer changes_requested", v, ok)
	}
	// Without the current body digest the selector cannot tell which is
	// current, and must not let the approve win.
	v, ok = selfSatisfyVerdictFor(artifact, "hivecommons/hive", 2807, head, "")
	if !ok || v.Approved {
		t.Fatalf("unknown body: verdict %+v ok=%v, want a withholding verdict", v, ok)
	}
	// The old body's aggregate is still selectable for that body.
	v, ok = selfSatisfyVerdictFor(artifact, "hivecommons/hive", 2807, head, oldBody)
	if !ok || !v.Approved {
		t.Fatalf("old body: verdict %+v ok=%v, want its approve", v, ok)
	}
}

// TestSelfSatisfyVerdictForBodyDigestWinsOverTimestamps keeps the current
// body's aggregate in charge even when another same-head aggregate looks
// newer, in either list order.
func TestSelfSatisfyVerdictForBodyDigestWinsOverTimestamps(t *testing.T) {
	const head = "0123456789abcdef0123456789abcdef01234567"
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	current := review.Aggregate{
		Repo: "hivecommons/hive", Number: 44, HeadSHA: head, BodyDigest: "current",
		Verdict: review.VerdictReject, MergeEligible: false,
		Perspectives: map[review.Perspective]review.Verdict{review.PerspectiveCorrectness: review.VerdictReject},
		RecordedAt:   at, FirstRecordedAt: at,
	}
	other := review.Aggregate{
		Repo: "hivecommons/hive", Number: 44, HeadSHA: head, BodyDigest: "other",
		Verdict: review.VerdictApprove, MergeEligible: true,
		Perspectives: map[review.Perspective]review.Verdict{review.PerspectiveCorrectness: review.VerdictApprove},
		RecordedAt:   at.Add(time.Hour), FirstRecordedAt: at.Add(time.Hour),
	}
	for _, items := range [][]review.Aggregate{{current, other}, {other, current}} {
		v, ok := selfSatisfyVerdictFor(review.Artifact{Items: items}, "hivecommons/hive", 44, head, "current")
		if !ok || v.Approved || v.Verdict != string(review.VerdictReject) {
			t.Fatalf("selected %+v ok=%v, want the current body's reject", v, ok)
		}
	}
}
