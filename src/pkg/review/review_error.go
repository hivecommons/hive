package review

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Review errors (hivecommons/hive#21213). A reviewer that could not read a PR
// because of a fault on the hive's side (a missing per-agent GitHub token, a
// refused credential, a spent quota) used to report requires_human. That was
// stored as a final verdict: the PR sat on a maintainer's Decide band with a
// question nobody there could answer, and since only a new head re-triggers
// review, it stayed there after the fault was fixed. Such a report is now a
// review_error: the perspective counts as not yet reviewed, the head is kept
// off the Decide band, and the planner re-asks it after a backoff.

const (
	// ReviewErrorReason prefixes the aggregate reason recorded for a head whose
	// reviews failed for a hive-side reason.
	ReviewErrorReason = "review_error"
	// DefaultReviewErrorBackoff is the wait after the first hive-side failure
	// before the perspective is asked again. Each further failure on the same
	// head doubles it, up to MaxReviewErrorBackoff.
	DefaultReviewErrorBackoff = 15 * time.Minute
	MaxReviewErrorBackoff     = 4 * time.Hour
	// ReviewErrorEscalateAfter is how many hive-side failures on one head make
	// it an operator (hive health) problem. Retries continue at the capped
	// backoff; the head is still never handed to the repo maintainer.
	ReviewErrorEscalateAfter = 3
)

// ReviewErrorRetry is the per-head record behind the review_error backoff.
type ReviewErrorRetry struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	HeadSHA string `json:"head_sha,omitempty"`
	// Count is how many distinct hive-side failures this head has had.
	Count int `json:"count"`
	// FailedAt is when the latest of them was received.
	FailedAt     time.Time     `json:"failed_at"`
	Perspectives []Perspective `json:"perspectives,omitempty"`
}

// hiveSideFaultMarkers name a fault in the hive's own plumbing rather than in
// the PR. They only count together with a statement that the review did not
// happen (reviewInabilityMarkers), except for the gh wrapper's explicit
// token_cache_unavailable reason.
var hiveSideFaultMarkers = []string{
	"token_cache_unavailable",
	"token cache",
	"gh-token-",
	"github token",
	"gh token",
	"bad credentials",
	"credentials refused",
	"credential refused",
	"credential expired",
	"authentication failed",
	"api rate limit",
	"quota exhausted",
	"quota exceeded",
	"quota spent",
}

var reviewInabilityMarkers = []string{
	"could not review",
	"couldn't review",
	"cannot review",
	"can't review",
	"unable to review",
	"could not read",
	"unable to read",
	"could not access",
	"unable to access",
	"could not fetch",
	"unable to fetch",
}

// HiveSideFailureText reports whether a reviewer's requires_human text says
// the review could not run for a hive-side reason (credential, token or
// quota), not that the PR needs a person's judgement.
func HiveSideFailureText(text string) bool {
	lower := strings.ToLower(text)
	if strings.Contains(lower, "token_cache_unavailable") {
		return true
	}
	if !containsAny(lower, reviewInabilityMarkers) {
		return false
	}
	return containsAny(lower, hiveSideFaultMarkers)
}

func containsAny(text string, terms []string) bool {
	for _, term := range terms {
		if strings.Contains(text, term) {
			return true
		}
	}
	return false
}

// reportIsHiveSideFailure reports a requires_human report that asserts
// nothing about the PR and explains itself with a hive-side failure. A report
// carrying findings, a redundancy claim or the reviewer's high-risk marker is
// a judgement and is left alone.
func reportIsHiveSideFailure(r PerspectiveReport) bool {
	if r.Verdict != VerdictRequiresHuman || r.NotApplicable || len(r.Findings) > 0 ||
		r.RedundantOf > 0 || r.DecisionRiskHigh {
		return false
	}
	summary := strings.TrimSpace(r.Summary)
	question := strings.TrimSpace(r.DecisionQuestion)
	if summary == "" && question == "" {
		return false
	}
	if summary != "" && !HiveSideFailureText(summary) {
		return false
	}
	if question != "" && !HiveSideFailureText(question) {
		return false
	}
	return true
}

func splitHiveSideFailures(reports []PerspectiveReport) (judged, failed []PerspectiveReport) {
	for _, r := range reports {
		if reportIsHiveSideFailure(r) {
			failed = append(failed, r)
			continue
		}
		judged = append(judged, r)
	}
	return judged, failed
}

// reviewErrorAggregate aggregates a head where some reports failed for a
// hive-side reason. The failed perspectives count as not reported. When what
// remains is a judgement (changes requested, reject, a real requires_human,
// or a complete approval) that judgement stands; otherwise the head is
// incomplete with ReviewError set, so it is re-asked after a backoff instead
// of being parked for a person.
func reviewErrorAggregate(judged, failed []PerspectiveReport, opts AggregateOptions, aggregate func([]PerspectiveReport, AggregateOptions) Aggregate) Aggregate {
	var agg Aggregate
	if len(judged) > 0 {
		agg = aggregate(judged, opts)
		if agg.Verdict != VerdictIncomplete {
			return agg
		}
	} else {
		maxFix := opts.MaxFixAttempts
		if maxFix <= 0 {
			maxFix = DefaultFixCycleCap
		}
		threshold := opts.HumanThreshold
		if threshold == "" {
			threshold = DefaultHumanThreshold
		}
		first := failed[0]
		agg = Aggregate{
			Repo:              first.Repo,
			Number:            first.Number,
			HeadSHA:           first.HeadSHA,
			BodyDigest:        strings.TrimSpace(first.BodyDigest),
			AuthorModel:       first.AuthorModel,
			HiveAuthored:      reportsHiveAuthored(failed),
			HiveAuthoredKnown: true,
			HiveSuperseding:   reportsHiveSuperseding(failed),
			Threshold:         threshold,
			FixAttempts:       opts.FixAttempts,
			MaxFixAttempts:    maxFix,
			Perspectives:      map[Perspective]Verdict{},
		}
		agg.Confidence = ScoreConfidence(nil, opts.Perspectives.Len())
		for _, r := range failed {
			if agg.BodyDigest == "" {
				agg.BodyDigest = strings.TrimSpace(r.BodyDigest)
			}
		}
	}
	if agg.Perspectives == nil {
		agg.Perspectives = map[Perspective]Verdict{}
	}
	seen := map[Perspective]bool{}
	for _, r := range failed {
		if _, reported := agg.Perspectives[r.Perspective]; reported || seen[r.Perspective] {
			continue
		}
		seen[r.Perspective] = true
		agg.ReviewErrorPerspectives = append(agg.ReviewErrorPerspectives, r.Perspective)
	}
	if len(agg.ReviewErrorPerspectives) == 0 {
		return agg
	}
	sort.Slice(agg.ReviewErrorPerspectives, func(i, j int) bool {
		return agg.ReviewErrorPerspectives[i] < agg.ReviewErrorPerspectives[j]
	})
	agg.Verdict = VerdictIncomplete
	agg.ReviewError = true
	agg.MergeEligible = false
	agg.RequiresHuman = false
	agg.DecisionRequested = false
	agg.DecisionQuestion = ""
	agg.Reasons = append(agg.Reasons, fmt.Sprintf("%s: %s could not be reviewed for a hive-side reason (credential, token or quota); retried after a backoff",
		ReviewErrorReason, joinPerspectives(agg.ReviewErrorPerspectives)))
	sortReasons(agg.Reasons)
	return agg
}

func containsPerspective(ps []Perspective, want Perspective) bool {
	for _, p := range ps {
		if p == want {
			return true
		}
	}
	return false
}

// reviewErrorFailedAt is when the latest hive-side failure for this head was
// received, falling back to the verdict's own timestamp.
func reviewErrorFailedAt(agg Aggregate) time.Time {
	var latest time.Time
	for _, r := range agg.ReportReceipts {
		if containsPerspective(agg.ReviewErrorPerspectives, r.Perspective) && r.ReceivedAt.After(latest) {
			latest = r.ReceivedAt
		}
	}
	if latest.IsZero() {
		latest = agg.RecordedAt
	}
	return latest
}

// ReviewErrorBackoff is the wait before re-asking a head after its count-th
// hive-side failure.
func ReviewErrorBackoff(count int) time.Duration {
	backoff := DefaultReviewErrorBackoff
	for i := 1; i < count; i++ {
		backoff *= 2
		if backoff >= MaxReviewErrorBackoff {
			return MaxReviewErrorBackoff
		}
	}
	return backoff
}

// reviewErrorRetryDue records a newly seen hive-side failure on this head and
// reports whether its backoff has elapsed, so the failed perspectives may be
// asked again this cycle. A head that keeps failing is surfaced once per new
// failure in plan.ReviewErrorEscalations for the operator.
func (p *DispatchPlan) reviewErrorRetryDue(pr PullRequest, agg Aggregate, now time.Time) bool {
	failedAt := reviewErrorFailedAt(agg)
	idx := -1
	for i, r := range p.State.ReviewErrors {
		if samePRHead(r.Repo, r.Number, r.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) {
			idx = i
			break
		}
	}
	if idx < 0 {
		p.State.ReviewErrors = append(p.State.ReviewErrors, ReviewErrorRetry{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA})
		idx = len(p.State.ReviewErrors) - 1
	}
	rec := &p.State.ReviewErrors[idx]
	if rec.Count == 0 || failedAt.After(rec.FailedAt) {
		rec.Count++
		rec.FailedAt = failedAt
		rec.Perspectives = append([]Perspective(nil), agg.ReviewErrorPerspectives...)
		if rec.Count >= ReviewErrorEscalateAfter {
			p.ReviewErrorEscalations = append(p.ReviewErrorEscalations, *rec)
		}
	}
	if failedAt.IsZero() {
		return true
	}
	return now.Sub(failedAt) >= ReviewErrorBackoff(rec.Count)
}

// removeHiveSideFailureHolds drops this head's human holds that were recorded
// from a hive-side failure verdict before it was recognised as one.
func removeHiveSideFailureHolds(items []HumanReviewHold, pr PullRequest) []HumanReviewHold {
	kept := items[:0]
	for _, h := range items {
		if samePRHead(h.Repo, h.Number, h.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) && HiveSideFailureText(h.Reason) {
			continue
		}
		kept = append(kept, h)
	}
	return kept
}

func removeReviewErrorsForHead(items []ReviewErrorRetry, pr PullRequest) []ReviewErrorRetry {
	kept := items[:0]
	for _, r := range items {
		if samePRHead(r.Repo, r.Number, r.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) {
			continue
		}
		kept = append(kept, r)
	}
	return kept
}
