package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/review"
)

// External review verdicts.
//
// The review swarm's activity counter ("Review n/5") counts the perspectives
// present in review-verdicts.json, which review.Collect builds from the
// review-report-*.json files the resident relay writes through
// recordReviewVerdict. A reviewer running outside the hive (a ClankeR on an
// operator's laptop) could post a GitHub comment but had no authenticated way
// to deliver its structured verdict, so the counter never advanced for it.
//
// SubmitExternalVerdict is that way. It performs the admission checks the
// resident relay performs (shape, current head, authorship, one verdict per
// PR/head/perspective, rate limits), posts the review as COMMENT only under
// the hive's App identity, and records the verdict through the SAME
// recordReviewVerdict path a resident verdict uses. Nothing here keeps a
// second counter or writes a second artifact.
//
// An external verdict binds no dispatch record, so the relay's
// dispatch-gated governor wake does not fire for it. SubmitExternalVerdict
// therefore asks for the same wake itself: that eval cycle aggregates the
// report into review-verdicts.json and republishes the Activity Monitor's
// tracker, so the "Review n/5" chevrons advance within the same timeframe as
// a resident verdict's instead of waiting for the next scheduled cycle.

// ExternalVerdictStatus is the outcome kind of an external verdict
// submission. The dashboard maps it to an HTTP status; the client always
// prints Reason.
type ExternalVerdictStatus string

const (
	ExternalVerdictRecorded            ExternalVerdictStatus = "recorded"
	ExternalVerdictRefusedUnauthorized ExternalVerdictStatus = "unauthorized"
	ExternalVerdictRefusedShape        ExternalVerdictStatus = "malformed"
	ExternalVerdictRefusedStaleHead    ExternalVerdictStatus = "stale_head"
	ExternalVerdictRefusedDuplicate    ExternalVerdictStatus = "duplicate"
	ExternalVerdictRefusedAuthor       ExternalVerdictStatus = "author_self_review"
	// ExternalVerdictRefusedRedCI: a gating check on the head has failed.
	// The review swarm leaves such a head to the rework/fix lane, so a
	// verdict admitted here would be recorded against a commit the fix lane
	// is already replacing (#25168, #25422).
	ExternalVerdictRefusedRedCI     ExternalVerdictStatus = "red_ci"
	ExternalVerdictRefusedRateLimit ExternalVerdictStatus = "rate_limited"
	ExternalVerdictFailedPost       ExternalVerdictStatus = "post_failed"
	ExternalVerdictFailedRecord     ExternalVerdictStatus = "record_failed"
	// ExternalVerdictOverloaded: another submission for the same head was
	// still posting or recording when this one's wait ran out. Nothing was
	// read into the record, posted or charged; RetryAfter says when to send
	// the same verdict again.
	ExternalVerdictOverloaded ExternalVerdictStatus = "overloaded"
	// ExternalVerdictCommentRecovered is a suppressed re-submit whose
	// verdicts were already recorded and whose still-owed aggregated comment
	// this call posted. Nothing new was recorded.
	ExternalVerdictCommentRecovered ExternalVerdictStatus = "comment_recovered"
)

// externalVerdictOwnerSelfReviewAudit is the audit state recorded when a
// verdict on a PR the reviewer authored is admitted under the owner
// exemption. The resident relay records every verdict it adjudicates as
// agent_pr_reviewed; this row follows that same shape, and its state says the
// self-review rule was applied and waived for the hive owner, while the
// author/author_is_owner pairs name why.
const externalVerdictOwnerSelfReviewAudit = "external_verdict_owner_self_review"

// Rate limits. They are a backstop against a runaway client, not a review
// budget: an operator running their own Clanker fleet can raise them through
// review.external_verdicts without a code change. The values here are the
// defaults an unconfigured hive uses, and they match
// config.DefaultExternalVerdictReviewerLimitPerHour and
// config.DefaultExternalVerdictPRLimitPerHour.
const (
	// externalVerdictReviewerLimit is the default verdicts one reviewer may
	// submit in externalVerdictReviewerWindow, across every PR.
	externalVerdictReviewerLimit  = 30
	externalVerdictReviewerWindow = time.Hour
	// externalVerdictPRLimit is the verdicts all external reviewers together
	// may submit for one PR in externalVerdictPRWindow.
	externalVerdictPRLimit  = 10
	externalVerdictPRWindow = time.Hour
	// externalVerdictMinRetryAfter is the shortest wait a rate_limited
	// refusal names, so a slot that frees within the same second is never
	// reported as "retry in 0 seconds".
	externalVerdictMinRetryAfter = time.Second
)

// ExternalVerdictRequest is one verdict from one outside reviewer.
type ExternalVerdictRequest struct {
	Repo    string
	Number  int
	HeadSHA string
	Login   string
	Body    string
	Report  string
	// PostComment controls the comment-only review this submission posts.
	// nil (the default every existing caller keeps) posts, exactly as
	// before. A non-nil false records the perspective verdict and posts
	// nothing, so a reviewer that judges one perspective at a time advances
	// the Activity Monitor's "Review n/5" chevrons step by step instead of
	// jumping from 0/5 to 5/5 when it finally submits everything at once.
	// The submission that completes coverage for the head posts the one
	// aggregated comment (see SubmitExternalVerdict). Recording is identical
	// either way: same head binding, validator, duplicate guard and receipts.
	PostComment *bool
}

// PostsComment reports whether this submission posts its comment-only review.
// An unset option posts, so every caller that predates the option is
// unchanged.
func (r ExternalVerdictRequest) PostsComment() bool {
	return r.PostComment == nil || *r.PostComment
}

// ExternalVerdictResult is what an external submission came to.
type ExternalVerdictResult struct {
	OK           bool
	Status       ExternalVerdictStatus
	Reason       string
	Perspective  string
	Perspectives []string
	// Skipped names the perspectives an array submission did not record
	// because a verdict for that PR, head and perspective was already
	// recorded. The rest of the array is recorded, so the caller can read
	// exactly what landed and what a prior submission (often a
	// single-perspective turn) had already covered.
	Skipped       []string
	HeadSHA       string
	CommentPosted bool
	// CommentDeferred is set when the submission recorded its verdict but
	// posted nothing because it was suppressed (PostComment false) and the
	// head is not yet fully covered. The aggregated comment is owed by the
	// submission that completes coverage.
	CommentDeferred bool
	Recorded        bool
	// RetryAfter is set on a rate_limited refusal: how long until the window
	// has room for this whole submission. The verdict is finished work, so
	// the caller holds it and redelivers after this wait instead of
	// discarding the review. Zero means waiting cannot help (the submission
	// carries more verdicts than the limit admits in a whole window). An
	// overloaded answer sets it too: the wait for the submission ahead on the
	// same head.
	RetryAfter time.Duration
}

// externalVerdictState is the per-client state of the external verdict route.
// It is one pointer on Client so adding the route did not move the line
// numbers of the rest of the client; nil fails closed.
type externalVerdictState struct {
	mu       sync.RWMutex
	reviewer func(login, repo string) (bool, string)
	// owner reports whether login holds the hive's dashboard owner role. It
	// is the explicit owner check the self-review exemption uses; nil means
	// nobody is an owner, so the exemption is unavailable (fail closed).
	// Trust tier and merge rights are deliberately not consulted: a merger
	// who is not an owner is refused exactly like any other reviewer.
	owner func(login string) bool
	// post posts the comment-only review. Nil uses the hive's App identity.
	// Tests replace it to capture the request without a forge.
	post func(ctx context.Context, repo string, number int, review *gh.PullRequestReviewRequest) error
	// limiter enforces the per-reviewer and per-PR rate limits.
	limiter externalVerdictLimiter
	// reviewerLimit and prLimit are the per-hour admissions from
	// review.external_verdicts. Zero means the package default, which is
	// what an unconfigured hive uses.
	reviewerLimit int
	prLimit       int
	// reviewerLimitFor sizes one login's reviewer limit from what that login
	// is granted to run (hub.clanker_agent_grants max_runners). It can only
	// raise the limit above reviewerLimit, never lower it; nil keeps
	// reviewerLimit for everyone.
	reviewerLimitFor func(login string) int
	// submitLocks serialises the duplicate check through the record per
	// pull request head, so two identical submissions racing cannot both
	// post, while submissions for different heads never wait on each other
	// (external_verdict_serial.go).
	submitLocks externalVerdictKeyedLock
}

// externalVerdictsInitMu guards the lazy creation of Client.externalVerdicts.
// The route installs its resolver per request, so concurrent first requests
// would otherwise race on the pointer.
var externalVerdictsInitMu sync.Mutex

func (c *Client) externalVerdictState() *externalVerdictState {
	if c == nil {
		return nil
	}
	externalVerdictsInitMu.Lock()
	defer externalVerdictsInitMu.Unlock()
	if c.externalVerdicts == nil {
		c.externalVerdicts = &externalVerdictState{}
	}
	return c.externalVerdicts
}

// SetExternalReviewerFunc installs the external verdict grant
// (review.external_verdicts). nil fails closed: every external verdict is
// refused. Safe to call while handlers read.
func (c *Client) SetExternalReviewerFunc(fn func(login, repo string) (bool, string)) {
	state := c.externalVerdictState()
	if state == nil {
		return
	}
	state.mu.Lock()
	state.reviewer = fn
	state.mu.Unlock()
}

// SetExternalVerdictOwnerFunc installs the owner identity check the
// self-review exemption uses (the operator's decision: the owner's reviews
// come from a different session and a different agent run than the authoring
// work, so reviewing the owner's own PR is not a conflict of interest). It is
// an explicit owner check, never the reviewer grant or a trust tier: a merger
// who is not an owner is still refused as author_self_review. nil fails
// closed, so no login is treated as an owner.
func (c *Client) SetExternalVerdictOwnerFunc(fn func(login string) bool) {
	state := c.externalVerdictState()
	if state == nil {
		return
	}
	state.mu.Lock()
	state.owner = fn
	state.mu.Unlock()
}

// externalVerdictOwner reports whether login is a hive owner. A nil resolver
// is not an owner, so the exemption stays unavailable until the dashboard
// wires the real one.
func (c *Client) externalVerdictOwner(login string) bool {
	state := c.externalVerdictState()
	if state == nil {
		return false
	}
	state.mu.RLock()
	fn := state.owner
	state.mu.RUnlock()
	if fn == nil {
		return false
	}
	return fn(login)
}

// SetExternalVerdictLimits installs the per-hour admission limits from
// review.external_verdicts (reviewer_limit_per_hour, pr_limit_per_hour). A
// value of zero or less leaves the package default in place, so an
// unconfigured hive keeps its historic behaviour. Safe to call while handlers
// read: a raised limit applies to the next verdict.
func (c *Client) SetExternalVerdictLimits(reviewerLimit, prLimit int) {
	state := c.externalVerdictState()
	if state == nil {
		return
	}
	state.mu.Lock()
	state.reviewerLimit = reviewerLimit
	state.prLimit = prLimit
	state.mu.Unlock()
}

// externalVerdictLimits returns the admission limits to apply, falling back to
// the package defaults only for an unset value.
func (c *Client) externalVerdictLimits() (reviewer, pr int) {
	reviewer, pr = externalVerdictReviewerLimit, externalVerdictPRLimit
	state := c.externalVerdictState()
	if state == nil {
		return reviewer, pr
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	if state.reviewerLimit > 0 {
		reviewer = state.reviewerLimit
	}
	if state.prLimit > 0 {
		pr = state.prLimit
	}
	return reviewer, pr
}

// SetExternalVerdictReviewerLimitFunc installs the per-login reviewer limit
// (hivecommons/hive#25951). A reviewer farm runs many workers behind one
// login, so the limit for a login is sized from the runners that login is
// granted, not one number for everybody. The resolver is consulted with the
// server-verified login only: the worker instance a verdict names is asserted
// by the client, so it never keys or sizes a limit. nil keeps the single
// limit from SetExternalVerdictLimits. Safe to call while handlers read.
func (c *Client) SetExternalVerdictReviewerLimitFunc(fn func(login string) int) {
	state := c.externalVerdictState()
	if state == nil {
		return
	}
	state.mu.Lock()
	state.reviewerLimitFor = fn
	state.mu.Unlock()
}

// externalVerdictLimitsFor returns the admission limits login is held to. The
// per-login resolver may only raise the reviewer limit: a resolver that
// answers less than the base (a login granted no runners answers the base
// itself) leaves the base in place, so the fleet budget is never a way to
// throttle a reviewer below the configured floor.
func (c *Client) externalVerdictLimitsFor(login string) (reviewer, pr int) {
	reviewer, pr = c.externalVerdictLimits()
	state := c.externalVerdictState()
	if state == nil {
		return reviewer, pr
	}
	state.mu.RLock()
	fn := state.reviewerLimitFor
	state.mu.RUnlock()
	if fn == nil {
		return reviewer, pr
	}
	if scaled := fn(login); scaled > reviewer {
		reviewer = scaled
	}
	return reviewer, pr
}

func (c *Client) externalReviewerAllowed(login, repo string) (bool, string) {
	state := c.externalVerdictState()
	if state == nil {
		return false, "no external reviewer grant resolver (fail closed)"
	}
	state.mu.RLock()
	fn := state.reviewer
	state.mu.RUnlock()
	if fn == nil {
		return false, "external review verdicts are not enabled on this hive (fail closed)"
	}
	return fn(login, repo)
}

// ExternalReviewerAllowed reports whether login may submit an external review
// verdict for repo under the installed grant (review.external_verdicts). The
// dashboard's verdict route uses it to order its own refusals: a
// route-specific check must not answer anything — not even a claim's
// existence — to a caller the grant would refuse.
func (c *Client) ExternalReviewerAllowed(login, repo string) bool {
	allowed, _ := c.externalReviewerAllowed(login, repo)
	return allowed
}

// externalReviewerGranted reports whether login holds the external reviewer
// role for repo. The resident verdict writer consults it in the advisory
// rule, so a verdict admitted by the external route records exactly as a
// resident reviewer's advisory verdict does, with no second marker on the
// report.
func (c *Client) externalReviewerGranted(login, repo string) bool {
	ok, _ := c.externalReviewerAllowed(login, repo)
	return ok
}

// SubmitExternalVerdict admits, posts and records one external submission:
// one perspective, or an array of perspectives from a reviewer that fanned
// out and collected them. Every element is admitted on its own terms, and the
// whole submission becomes ONE comment-only review, exactly as a combined
// resident review does. It returns an error only for a transient
// infrastructure failure the caller may retry (a PR read, the post, the
// record). A policy refusal is a Result with OK=false and a Status the caller
// can present.
//
// A submission may also be suppressed (PostComment false): it is admitted and
// recorded exactly as above, but posts nothing. That is how a reviewer that
// judges one perspective at a time lets the "Review n/5" chevrons advance
// after each judgement instead of only at the end. The submission that
// completes coverage for the head posts the one aggregated comment a combined
// submission always posted, composed from the reports on file for that head,
// with the same footer naming the contributor whose grant authorized it.
func (c *Client) SubmitExternalVerdict(ctx context.Context, req ExternalVerdictRequest) (ExternalVerdictResult, error) {
	login := strings.TrimSpace(req.Login)
	repo := strings.TrimSpace(req.Repo)
	result := func(status ExternalVerdictStatus, reason string) (ExternalVerdictResult, error) {
		return ExternalVerdictResult{OK: false, Status: status, Reason: reason}, nil
	}

	if login == "" {
		return result(ExternalVerdictRefusedUnauthorized, "caller identity unknown")
	}
	if repo == "" || req.Number <= 0 {
		return result(ExternalVerdictRefusedShape, "external verdict requires repo and number")
	}
	// The grant names both the login and the repositories it covers. A
	// granted reviewer can therefore not review, or post an App-identity
	// review on, a repository outside its grant.
	if allowed, reason := c.externalReviewerAllowed(login, repo); !allowed {
		return result(ExternalVerdictRefusedUnauthorized, reason)
	}
	state := c.externalVerdictState()
	raw := strings.TrimSpace(req.Report)
	if raw == "" {
		return result(ExternalVerdictRefusedShape, "external verdict requires a structured report")
	}
	// The shape decides how the outcome is reported (a single object keeps its
	// one perspective field), not what is admitted.
	arraySubmission := strings.HasPrefix(raw, "[")
	// One submission may carry one perspective or a whole perspective set.
	// The resident relay has accepted both shapes since a combined review
	// started delivering every perspective as one array, and a local Clanker
	// that fans out one read-only sub-agent per perspective collects exactly
	// that array and submits it once. ValidateReportsFor applies the same
	// per-report admission a single object gets (each report one perspective,
	// every report judging the same PR), so the array form cannot assert
	// anything the single form could not.
	reports, err := review.ValidateReportsFor([]byte(raw), c.perspectives)
	if err != nil {
		return result(ExternalVerdictRefusedShape, "malformed verdict: "+err.Error())
	}
	for i := range reports {
		if !strings.EqualFold(strings.TrimSpace(reports[i].Repo), repo) || reports[i].Number != req.Number {
			return result(ExternalVerdictRefusedShape, fmt.Sprintf("verdict target %s#%d does not match the reviewed PR %s#%d",
				strings.TrimSpace(reports[i].Repo), reports[i].Number, repo, req.Number))
		}
	}

	reader := c.verdictPRReader()
	if reader == nil {
		return ExternalVerdictResult{OK: false, Status: ExternalVerdictFailedRecord, Reason: "no PR reader configured"}, ErrNoGitHubClient
	}
	// The forge reads that decide admission (the pull request, its checks)
	// run before any lock is taken and under their own deadline, so a slow
	// forge delays this submission only.
	readCtx, cancelRead := externalVerdictBounded(ctx, externalVerdictReadTimeout, true)
	pr, err := reader.ReviewedPR(readCtx, repo, req.Number)
	cancelRead()
	if err != nil {
		return ExternalVerdictResult{OK: false, Status: ExternalVerdictFailedRecord, Reason: "could not read the PR: " + err.Error()}, err
	}
	currentHead := strings.TrimSpace(pr.HeadSHA)
	if currentHead == "" {
		return result(ExternalVerdictRefusedStaleHead, "the PR reports no head SHA, so the verdict cannot be bound to a revision")
	}
	// A reviewer may not review its own work: the refusal below is the rule
	// and stays exactly as it is for everyone else. The hive owner is the one
	// explicit exemption, and only because the owner's review arrives from a
	// different session and a different agent run than the authoring work, so
	// it is not a conflict of interest. The check is ownership itself, not
	// the reviewer grant or a trust tier: a merger who is not an owner is
	// refused here like any other author.
	ownerSelfReview := false
	if externalVerdictSelfReview(pr.Author, login) {
		if !c.externalVerdictOwner(login) {
			return result(ExternalVerdictRefusedAuthor, "the reviewer authored this PR; a reviewer may not review its own work")
		}
		ownerSelfReview = true
	}
	// The head the verdict is recorded against must be the head the verdict
	// itself judged. A separate request-level head_sha is never the source of
	// truth: it may only confirm the report, so a caller cannot point the
	// recorder at a newer commit than the one the reviewer read. Every report
	// in an array is checked: one stale element would be recorded against a
	// revision it did not read.
	for i := range reports {
		reportHead := strings.TrimSpace(reports[i].HeadSHA)
		if reportHead == "" {
			return result(ExternalVerdictRefusedStaleHead, "the verdict report must carry head_sha so it names the revision it judged")
		}
		if requestHead := strings.TrimSpace(req.HeadSHA); requestHead != "" && !review.SameHeadSHA(requestHead, reportHead) {
			return result(ExternalVerdictRefusedShape, fmt.Sprintf("request head_sha %s does not match the verdict's head_sha %s", requestHead, reportHead))
		}
		if !review.SameHeadSHA(reportHead, currentHead) {
			return result(ExternalVerdictRefusedStaleHead, fmt.Sprintf("stale head: the verdict judged %s but the PR is at %s; re-review the current head", reportHead, currentHead))
		}
	}

	// A head whose gating CI is definitely red is rework, not review: the
	// swarm plans no perspective on it and the fix lane owns it until a
	// green head exists. Admitting a verdict here would attach it to a
	// commit already being replaced, which is exactly what parked #25422.
	// A CI read that fails refuses nothing: the verdict route must not fail
	// closed on a GitHub outage.
	ciCtx, cancelCI := externalVerdictBounded(ctx, externalVerdictReadTimeout, true)
	red := externalVerdictHeadRed(c, ciCtx, repo, req.Number, currentHead, pr.Base)
	cancelCI()
	red = withoutHeldPolicyChecks(pr.Labels, red)
	if externalVerdictRedHead(red) {
		return result(ExternalVerdictRefusedRedCI, fmt.Sprintf("the head is red (%s); the review swarm leaves it to the rework lane, so re-review when a green head exists", strings.Join(red, ", ")))
	}

	// Serialise the duplicate check through the record for THIS head: two
	// identical submissions racing must not both post and both record, and a
	// completing submission must see the perspective recorded just before
	// it. A submission for any other head is not waited for. A wait that runs
	// out is answered, with a Retry-After, rather than held until the
	// client's own timeout cuts the connection.
	unlock, locked := state.submitLocks.acquire(ctx, externalVerdictHeadKey(repo, req.Number, currentHead), externalVerdictHeadWait)
	if !locked {
		return ExternalVerdictResult{
			OK:         false,
			Status:     ExternalVerdictOverloaded,
			Reason:     fmt.Sprintf("another verdict for %s#%d at head %s is still being posted and recorded; nothing was recorded for this one, send it again in %s", repo, req.Number, currentHead, externalVerdictOverloadRetryAfter),
			HeadSHA:    currentHead,
			RetryAfter: externalVerdictOverloadRetryAfter,
		}, nil
	}
	defer unlock()
	// From here the submission is admitted work: a caller that hangs up must
	// not stop it between its post and its record, so each step below runs
	// under its own deadline instead of the request's cancellation.
	postCtx := func() (context.Context, context.CancelFunc) {
		return externalVerdictBounded(ctx, externalVerdictPostTimeout, false)
	}

	// A perspective already recorded for this head is not re-recorded. On a
	// hive where single-perspective turns have already run, a fan-out array
	// normally covers some perspectives that are recorded and some that are
	// new; refusing the whole array would throw away the new work. So the
	// recorded ones are skipped and the rest are admitted normally. An array
	// that is entirely recorded is still refused as a duplicate: a caller
	// retrying identical work must not get a success that posts nothing. A
	// single object therefore keeps its exact prior behaviour, since its one
	// perspective is either new or wholly recorded.
	dir := review.ReportDir("")
	// One listing of the pull request's report files answers every
	// perspective in the submission.
	onDisk := externalVerdictReportFiles(dir, repo, req.Number)
	admitted := make([]review.PerspectiveReport, 0, len(reports))
	skipped := make([]string, 0, len(reports))
	for i := range reports {
		if externalVerdictStoredIn(dir, onDisk, reports[i].Perspective, currentHead) {
			skipped = append(skipped, string(reports[i].Perspective))
			continue
		}
		admitted = append(admitted, reports[i])
	}
	if len(admitted) == 0 {
		// A repeat is also the recovery path for an aggregated comment whose
		// post failed after the last verdict was recorded: the duplicate guard
		// cannot re-record, but the ONE comment is still owed and nothing has
		// posted it. Re-submitting any recorded perspective posts it now,
		// once, instead of leaving the PR without its review comment for good.
		// Once the comment is on the PR the marker makes this fall through to
		// the ordinary duplicate refusal.
		recoverCtx, cancelRecover := postCtx()
		recovered, ok := c.recoverExternalVerdictComment(recoverCtx, repo, req.Number, currentHead, login, req.Body, reports)
		cancelRecover()
		if ok {
			return recovered, nil
		}
		return result(ExternalVerdictRefusedDuplicate, fmt.Sprintf("a verdict for %s#%d perspective %q at head %s is already recorded; a repeat is refused",
			repo, req.Number, reports[0].Perspective, currentHead))
	}
	// Everything below admits, posts and records only the new perspectives.
	// The skipped ones already passed every check when they were recorded, and
	// their stored verdicts are untouched.
	reports = admitted

	// One verdict per perspective: a five-perspective submission costs the
	// same five admissions five single submissions would. The submission is
	// admitted whole or not at all: a refused one consumes nothing, so the
	// caller can hold the finished verdict and redeliver it after RetryAfter
	// without the refusals themselves eating the budget it is waiting for.
	// The reviewer limit is the login's own, sized from the runners it is
	// granted; the key stays the verified login, never the client-asserted
	// worker instance.
	//
	// The admission is a reservation: it is handed back unless this
	// submission leaves something behind (a posted review or a recorded
	// verdict). A refusal found after it, a failed post or a failed record
	// therefore costs the retry nothing.
	reviewerLimit, prLimit := c.externalVerdictLimitsFor(login)
	reason, retryAfter, releaseAdmission, ok := state.limiter.reserveN(login, externalVerdictPRKey(repo, req.Number), time.Now().UTC(), len(reports),
		reviewerLimit, externalVerdictReviewerWindow,
		prLimit, externalVerdictPRWindow)
	if !ok {
		return ExternalVerdictResult{OK: false, Status: ExternalVerdictRefusedRateLimit, Reason: reason, RetryAfter: retryAfter}, nil
	}
	spent := false
	defer func() {
		if !spent {
			releaseAdmission()
		}
	}()

	for i := range reports {
		report := &reports[i]
		// The structured verdict is the only place a human decision may be
		// asked for. A decision_requested report is a requires_human report,
		// exactly as the resident relay stamps a body marker.
		if report.DecisionRequested {
			report.DecisionRequested = true
			report.Verdict = review.VerdictRequiresHuman
		}
		// redundant_of is a resident-relay close instruction, stamped from the
		// review body after the relay resolved it. An external reviewer may
		// not set it: doing so would let a granted login ask the hive to close
		// an arbitrary PR.
		if report.RedundantOf != 0 {
			return result(ExternalVerdictRefusedShape, "redundant_of is set by the resident relay from a review body and may not be set by an external verdict")
		}
		// Every text field that can reach a posted comment, an evidence bundle
		// or a status card is neutralised here, not only the free-form body:
		// the summary, the decision question and each finding's title and
		// summary are prose the reviewer supplied.
		report.Summary = c.sanitizeExternalReviewText(login, report.Summary)
		report.DecisionQuestion = c.sanitizeExternalReviewText(login, report.DecisionQuestion)
		for j := range report.Findings {
			report.Findings[j].Title = c.sanitizeExternalReviewText(login, report.Findings[j].Title)
			report.Findings[j].Summary = c.sanitizeExternalReviewText(login, report.Findings[j].Summary)
		}
		// Bind the verdict to the head the PR is actually at, the head the
		// report itself judged (proved equal above), and to the request's
		// spelling of the repo and number, so a downstream lookup finds it.
		report.Repo = repo
		report.Number = req.Number
		report.HeadSHA = currentHead
		// Stamp the verified login as the reporter before any comment body is
		// composed. reporter_agent is client-supplied and would otherwise
		// reach the hive-generated footer unsanitised, and an omitted one
		// would let a plain completer be credited with other logins' reports.
		// recordReviewVerdict stamps the same value at record time.
		report.ReporterAgent = login
	}
	// A single report is marshalled back as the object it arrived as, so the
	// stored file and the recorded verdict are byte-for-byte what a
	// single-object submission always produced. An array stays an array: the
	// resident relay's recordReviewVerdict reads either.
	var bound []byte
	if len(reports) == 1 {
		bound, err = json.Marshal(reports[0])
	} else {
		bound, err = json.Marshal(reports)
	}
	if err != nil {
		return ExternalVerdictResult{OK: false, Status: ExternalVerdictFailedRecord, Reason: "could not serialise the verdict"}, err
	}
	verdictReq := ReviewRequest{
		Repo:   repo,
		Number: req.Number,
		Event:  ReviewEventRecordVerdict,
		Agent:  login,
		Report: string(bound),
	}
	// A change request with no finding and no comment gives the fixer
	// nothing to fix; the resident writer refuses to record one, so an
	// external one must not be posted either.
	for i := range reports {
		if !review.EmptyChangeRequest(reports[i]) {
			continue
		}
		if len(reports) == 1 {
			return result(ExternalVerdictRefusedShape, "changes_requested with no findings is no verdict; put the findings in the structured report. Nothing was posted")
		}
		return result(ExternalVerdictRefusedShape, fmt.Sprintf("perspective %q: changes_requested with no findings is no verdict; put the findings in the structured report. Nothing was posted", reports[i].Perspective))
	}
	// A verdict the relay would set aside as "the reviewer could not read
	// the PR" is no judgement; the resident watcher does not post it either.
	// Each element is checked on its own: one unreadable perspective in an
	// array would post a review that then records only the rest, which the
	// caller would read as a successful combined review.
	for i := range reports {
		one := verdictReq
		single, marshalErr := json.Marshal(reports[i])
		if marshalErr != nil {
			return ExternalVerdictResult{OK: false, Status: ExternalVerdictFailedRecord, Reason: "could not serialise the verdict"}, marshalErr
		}
		one.Report = string(single)
		if _, unread := c.unreadableReviewRequest(one, time.Now().UTC()); unread {
			return result(ExternalVerdictRefusedShape, "the verdict reports no readable review of this head; nothing was posted or recorded")
		}
	}

	// Each admitted owner self-review perspective leaves the same
	// agent_pr_reviewed audit record as a resident verdict. Write these
	// after every admission check and before posting, so a failed post
	// cannot hide that the self-review rule was waived for the owner.
	if ownerSelfReview {
		for _, report := range reports {
			c.recordWriteAudit(AuditActionPRReviewed, c.attributionMeta(login),
				WriteTarget{Repo: repo, Number: req.Number},
				"state", externalVerdictOwnerSelfReviewAudit,
				"author", login,
				"author_is_owner", "true",
				"perspective", string(report.Perspective),
				"head", currentHead)
		}
	}

	// Whether this submission posts the comment-only review. A suppressed
	// submission records exactly what a posting one records and posts nothing
	// here; the submission that completes the head's coverage posts the one
	// aggregated comment below.
	postComment := req.PostsComment()
	state.mu.RLock()
	post := state.post
	state.mu.RUnlock()
	if post == nil {
		post = c.postCommentOnlyReview
	}
	if postComment {
		// A submission that completes the head's perspective coverage names
		// every perspective on file plus its own, so the documented "last one
		// plainly with --body-file" delivery posts the same aggregated body
		// and footer the suppressed completer does. Any other submission keeps
		// its own reports, exactly as before.
		owed := c.externalVerdictHeadOwed(repo, req.Number, currentHead)
		commentReports := externalVerdictCommentReports(repo, req.Number, currentHead, reports, owed, c.perspectives.List())
		body := c.externalReviewBody(login, req.Body, commentReports)
		ctxPost, cancelPost := postCtx()
		err := post(ctxPost, repo, req.Number, &gh.PullRequestReviewRequest{
			Event: gh.Ptr("COMMENT"),
			Body:  gh.Ptr(body),
		})
		cancelPost()
		if err != nil {
			// Nothing was posted or recorded: the reservation goes back, and
			// the same verdict can be sent again as it is.
			return ExternalVerdictResult{OK: false, Status: ExternalVerdictFailedPost, Reason: "could not post the review: " + err.Error()}, err
		}
		// The review is on the pull request: the admission is spent whatever
		// the record below comes to.
		spent = true
		// The comment now covers the head's owed set, so record it as posted:
		// a suppressed submission that arrives afterwards (a capped asked set
		// with the remaining configured perspectives delivered later, or a
		// replayed perspective) must not post a second full aggregated
		// comment for the same review.
		if externalVerdictCoverageComplete(commentReports, owed) {
			recordExternalVerdictCommentPosted(repo, req.Number, currentHead)
		}
	}

	// The record budget starts here, after the post, not at admission: a slow
	// post (up to externalVerdictPostTimeout) used to spend most of it, so the
	// record's own PR read ran out of time and logged "could not fetch PR to
	// bind verdict head and body digest: context deadline exceeded"
	// (hivecommons/hive#26550).
	recordCtx, cancelRecord := externalVerdictBounded(ctx, externalVerdictRecordTimeout, false)
	defer cancelRecord()
	recorded := c.recordReviewVerdict(recordCtx, verdictReq, "")
	spent = spent || len(recorded) > 0
	if len(recorded) == 0 {
		reason := "the review was posted but the verdict was not recorded; do not retry blindly, check the hive log"
		if !postComment {
			reason = "the verdict was not recorded; nothing was posted, so re-submit once the hive log explains why"
		}
		out := ExternalVerdictResult{
			OK:            false,
			Status:        ExternalVerdictFailedRecord,
			Reason:        reason,
			HeadSHA:       currentHead,
			CommentPosted: postComment,
		}
		if len(reports) == 1 {
			out.Perspective = string(reports[0].Perspective)
		}
		return out, nil
	}
	// A combined submission must record every new perspective it carried.
	// Some recorded and some not is a partial success the caller must not
	// retry blindly: the posted review is already on the PR.
	if len(recorded) != len(reports) {
		out := ExternalVerdictResult{
			OK:            false,
			Status:        ExternalVerdictFailedRecord,
			Reason:        fmt.Sprintf("the review was posted but only %d of %d new perspective verdicts were recorded; do not retry blindly, check the hive log", len(recorded), len(reports)),
			Perspectives:  externalVerdictPerspectives(recorded),
			Skipped:       skipped,
			HeadSHA:       currentHead,
			CommentPosted: postComment,
		}
		return out, nil
	}
	// The same wake the resident watcher gets: recordReviewVerdict notifies the
	// governor only for a verdict bound to a dispatch record, and an external
	// verdict binds none (advisoryVerdictAuthorized, Dispatched=false), so it
	// would record and then wait for the next scheduled eval cycle. That cycle
	// is what turns the per-perspective report into the review-verdicts.json
	// aggregate the Activity Monitor reads and what publishes the status that
	// drops the tracker cache, so without this wake the PR kept its old
	// "Review n/5" chevrons long after the verdict was recorded. The waker
	// coalesces, so the overlap with a dispatched external verdict costs one
	// cycle at most.
	//
	// This follow-through runs BEFORE the aggregated post below, so even when
	// that post fails the recorded verdicts advance the chevrons, land in the
	// evidence bundle and notify the activity feed; only the comment is owed.
	c.notifyReviewVerdict(repo, req.Number)
	// The same follow-through the resident watcher performs after a recorded
	// verdict: the evidence bundle and the activity notification.
	now := time.Now().UTC()
	c.recordReviewEvidence(recordCtx, verdictReq, recorded, nil, now)
	c.notifyReviewAction(verdictReq, now)

	// A suppressed submission posts nothing by itself. When it is the
	// submission that completes the head's coverage, it posts the ONE
	// aggregated comment here instead: the same body and footer a combined
	// submission always posted, composed from every perspective's report on
	// file for this head, in the hive's perspective order. Nothing is posted
	// per perspective, so a five-step review still leaves exactly one
	// comment.
	commentPosted := postComment
	commentDeferred := false
	if !postComment {
		onFile := externalVerdictHeadReports(repo, req.Number, currentHead, c.perspectives.List())
		complete := externalVerdictCoverageComplete(onFile, c.externalVerdictHeadOwed(repo, req.Number, currentHead))
		// The aggregated comment for a head is posted once. A replay or a
		// hive restart that reaches a completer again finds the marker and
		// posts nothing, so the one-comment rule survives it.
		alreadyPosted := complete && externalVerdictCommentPosted(repo, req.Number, currentHead)
		if !complete {
			commentDeferred = true
		} else if !alreadyPosted {
			body := c.externalReviewBody(login, req.Body, onFile)
			ctxPost, cancelPost := postCtx()
			err := post(ctxPost, repo, req.Number, &gh.PullRequestReviewRequest{
				Event: gh.Ptr("COMMENT"),
				Body:  gh.Ptr(body),
			})
			cancelPost()
			if err != nil {
				// The verdicts ARE recorded and their follow-through has run;
				// only the comment is missing, so it stays owed. A re-submit
				// of any recorded perspective posts it (the duplicate
				// recovery path), which is the retry that used to be refused.
				return ExternalVerdictResult{
					OK:              false,
					Status:          ExternalVerdictFailedPost,
					Reason:          "the perspective verdicts were recorded but the aggregated review comment could not be posted; re-submit any recorded perspective to post it, or check the hive log: " + err.Error(),
					Perspectives:    externalVerdictPerspectives(recorded),
					Skipped:         skipped,
					HeadSHA:         currentHead,
					CommentPosted:   false,
					CommentDeferred: true,
					Recorded:        true,
				}, nil
			}
			recordExternalVerdictCommentPosted(repo, req.Number, currentHead)
			commentPosted = true
		}
	}
	out := ExternalVerdictResult{
		OK:              true,
		Status:          ExternalVerdictRecorded,
		Skipped:         skipped,
		HeadSHA:         currentHead,
		CommentPosted:   commentPosted,
		CommentDeferred: commentDeferred,
		Recorded:        true,
	}
	// A single-object submission reports the one perspective field it always
	// has. An array reports the recorded set, including when only one
	// perspective in it was new, because the caller must be able to tell a
	// partial landing from a whole-array one. A one-element array with nothing
	// skipped keeps the older single-field shape.
	if arraySubmission && (len(recorded) > 1 || len(skipped) > 0) {
		out.Perspectives = externalVerdictPerspectives(recorded)
	} else if len(recorded) == 1 {
		out.Perspective = string(recorded[0].Perspective)
	} else {
		out.Perspectives = externalVerdictPerspectives(recorded)
	}
	return out, nil
}

// externalVerdictPerspectives names the perspectives a submission recorded,
// in the order the relay recorded them, for the response a fan-out caller
// reads back.
func externalVerdictPerspectives(reports []review.PerspectiveReport) []string {
	names := make([]string, 0, len(reports))
	for _, report := range reports {
		names = append(names, string(report.Perspective))
	}
	return names
}

// externalReviewBody sanitises the submitted text and appends the footer that
// names the contributor and says the review is comment-only. The footer is
// hive-generated, so it is added after sanitisation.
//
// One comment covers every report in the submission, exactly as a combined
// resident review posts one comment for all its perspectives. A single report
// produces the identical body it always has.
func (c *Client) externalReviewBody(login, text string, reports []review.PerspectiveReport) string {
	body := c.sanitizeExternalReviewText(login, text)
	if strings.TrimSpace(body) == "" {
		// Each summary was already neutralised alongside the other structured
		// fields, so it is safe to carry into the comment. With several
		// reports, name the perspective each summary judges so one comment
		// still reads as several judgements.
		if len(reports) == 1 {
			body = strings.TrimSpace(reports[0].Summary)
		} else {
			parts := make([]string, 0, len(reports))
			for _, report := range reports {
				summary := strings.TrimSpace(report.Summary)
				if summary == "" {
					summary = "no summary supplied."
				}
				parts = append(parts, fmt.Sprintf("**%s**: %s", report.Perspective, summary))
			}
			body = strings.Join(parts, "\n\n")
		}
	}
	if strings.TrimSpace(body) == "" {
		if len(reports) == 1 {
			body = fmt.Sprintf("Reviewed by %s (%s).", login, reports[0].Perspective)
		} else {
			body = fmt.Sprintf("Reviewed by %s (%s).", login, externalVerdictPerspectiveList(reports))
		}
	}
	for _, report := range reports {
		if report.DecisionRequested {
			if question := strings.TrimSpace(report.DecisionQuestion); question != "" {
				body += "\n\n**Decision requested:** " + question
			}
		}
	}
	// An aggregated body can carry perspectives another login submitted (a
	// resident reviewer, or a second contributor). Naming the completing
	// login as the submitter of every one would misattribute those reports,
	// so name each perspective's own reporter instead.
	if len(externalVerdictReporters(reports)) > 1 {
		return body + fmt.Sprintf("\n\n---\nComment-only review assembled by %s through the hive's external reviewer route from the perspective verdicts on file for this PR: %s. It is not an approval and does not decide the merge.",
			login, externalVerdictReporterList(reports))
	}
	if len(reports) == 1 {
		return body + fmt.Sprintf("\n\n---\nComment-only review submitted by %s through the hive's external reviewer route. It records the `%s` perspective verdict for this PR; it is not an approval and does not decide the merge.",
			login, reports[0].Perspective)
	}
	return body + fmt.Sprintf("\n\n---\nComment-only review submitted by %s through the hive's external reviewer route. It records the %s perspective verdicts for this PR; it is not an approval and does not decide the merge.",
		login, externalVerdictPerspectiveList(reports))
}

// externalVerdictPerspectiveList renders the submission's perspectives as
// quoted prose for a comment footer.
func externalVerdictPerspectiveList(reports []review.PerspectiveReport) string {
	names := make([]string, 0, len(reports))
	for _, report := range reports {
		names = append(names, "`"+string(report.Perspective)+"`")
	}
	return strings.Join(names, ", ")
}

// SanitizeWorkerSuppliedText neutralises text a farm worker supplied that the
// hive is about to post under its own identity, outside the relay path: the
// same rules sanitizeExternalReviewText applies to an external verdict, minus
// the relay attribution. A slash command (Prow, /hive, the dashboard approval
// parser) is escaped, every hive marker (an HTML comment such as
// <!-- hive-verdict: needs-decision --> or <!-- hive:unpark-reply: ... -->) is
// rendered as prose, the reviewer adjudication marker and the reviewer
// hand-off prefix are defanged, and the
// dashboard-approval attribution shape is broken. A caller that composes
// worker evidence into a hive-authored comment runs every worker-supplied
// field through this first: the hive's own comment author is trusted by
// IsReviewHoldReleaseCommand (any line) and by the marker readers, so
// unsanitized worker text could act as the hive.
func SanitizeWorkerSuppliedText(body string) string {
	body = NeutralizeSlashCommands(body)
	body = strings.ReplaceAll(body, "<!--", "&lt;!--")
	body = quoteAdjudicationMarker(body)
	body = quoteReviewerHandoffPrefix(body)
	body = strings.ReplaceAll(body, prApprovalCommentSuffix,
		" [quoted dashboard-attribution text; not a hive decision]")
	return strings.TrimSpace(body)
}

// reviewerAdjudicationMarker matches the reviewer lane's "REVIEWER
// ADJUDICATION:" verdict prefix in any case, and with the dotted/dotless i
// variants Unicode case folding does not unify (U+0131, U+0130). It must match
// a superset of what AdjudicationClears accepts (pr_adjudication_reviews.go).
var reviewerAdjudicationMarker = regexp.MustCompile(`(?i)rev[iıİ]ewer\s+adjud[iıİ]cat[iıİ]on\s*:`)

// quoteAdjudicationMarker defangs every spelling of the reviewer adjudication
// marker, so a body that carries it cannot read as the adjudicator's clearance.
func quoteAdjudicationMarker(body string) string {
	return reviewerAdjudicationMarker.ReplaceAllString(body, "reviewer adjudication (quoted):")
}

// reviewerHandoffPrefix mirrors scheduler.ReviewerHandoffNextStepPrefix: the
// bold line the reviewer lane's HAND-OFF verdict comment opens with, which the
// delegated decider reads as the adjudicator's hand-off
// (dashboard/clanker_adjudication_ruling.go, delegatedRelayedReviewerHandoff).
// Mirrored by value like the label spellings the packages share: the wire
// shape is frozen, and pkg/scheduler imports this package. The mirror is
// pinned against the scheduler constant by the dashboard test
// TestDelegatedHandoffPrefixCannotBeForgedThroughTheRelay.
const reviewerHandoffPrefix = "**Next step for a maintainer:**"

// quoteReviewerHandoffPrefix defangs the reviewer lane's hand-off prefix the
// same way quoteAdjudicationMarker defangs its marker: the relayed read is
// exact-prefix (strings.CutPrefix in the dashboard), so replacing the exact
// spelling — which is all the reader accepts — is enough to keep a body that
// is not the adjudicator's own from reading as its hand-off.
func quoteReviewerHandoffPrefix(body string) string {
	return strings.ReplaceAll(body, reviewerHandoffPrefix,
		"**Next step for a maintainer (quoted):**")
}

// sanitizeExternalReviewText neutralises everything a submitted body must not
// be able to do when the hive posts it as a review under its own App
// identity: a slash command (Prow, /hive, the dashboard approval parser), the
// dashboard-approval shape, and every hive marker (an HTML comment such as
// <!-- hive-verdict: needs-decision --> or <!-- hive:pr-approval ... -->).
func (c *Client) sanitizeExternalReviewText(login, body string) string {
	if c != nil {
		body = c.relayBody(login, body)
	} else {
		body = NeutralizeSlashCommands(body)
	}
	// Every hive marker, and the dashboard approval marker, is an HTML
	// comment. Escaping the opener neutralises all of them at once and is
	// what makes the text render as prose rather than a hidden directive.
	body = strings.ReplaceAll(body, "<!--", "&lt;!--")
	// The reviewer adjudication marker (reviewer-lane policy) is what the
	// stall fallback's needs-human lift reads as the adjudicator's clearance
	// on an App-authored review; a submitted body must not be able to carry it.
	body = quoteAdjudicationMarker(body)
	// The hand-off prefix is the other half of the adjudicator's verdict the
	// forge reads from App-authored reviews (the delegated decider's relayed
	// hand-off, dashboard/clanker_adjudication_ruling.go): an external
	// submitter is never the reviewer lane, so its body must not be able to
	// carry that line either.
	body = quoteReviewerHandoffPrefix(body)
	// Break the dashboard-approval shape even if a command line slipped
	// past the slash escaper: ParsePRApprovalCommandComment requires this
	// exact attribution suffix.
	body = strings.ReplaceAll(body, prApprovalCommentSuffix,
		" [quoted dashboard-attribution text; not a hive decision]")
	return strings.TrimSpace(body)
}

// postCommentOnlyReview posts an external verdict's review. It is comment-only
// by construction: the event is the constant "COMMENT", never APPROVE or
// REQUEST_CHANGES, so the merge decision stays a person's.
func (c *Client) postCommentOnlyReview(ctx context.Context, repo string, number int, req *gh.PullRequestReviewRequest) error {
	if c == nil || c.client == nil {
		return ErrNoGitHubClient
	}
	owner, name := c.splitRepo(strings.TrimSpace(repo))
	if owner == "" || name == "" || number <= 0 {
		return errors.New("external review: invalid repo or number")
	}
	postClient, _, _ := c.reviewPoster()
	if postClient == nil {
		return ErrNoGitHubClient
	}
	_, _, err := postClient.PullRequests.CreateReview(WithRESTCaller(ctx, "hive:external_review_verdict"), owner, name, number, req) // writeback:solicited an authenticated external reviewer explicitly submitted this verdict through the contribute route (#24977)
	return err
}

// externalVerdictStored reports whether review.Collect would already see a
// verdict for this PR, perspective and head. It scans the report files the
// resident relay writes, so an external repeat is refused whether the first
// verdict came from outside or from the swarm.
func externalVerdictStored(dir, repo string, number int, perspective review.Perspective, head string) bool {
	return externalVerdictStoredIn(dir, externalVerdictReportFiles(dir, repo, number), perspective, head)
}

// externalVerdictStoredIn is externalVerdictStored over a listing already
// taken (externalVerdictReportFiles), so a submission that carries several
// perspectives lists the directory once.
func externalVerdictStoredIn(dir string, names []string, perspective review.Perspective, head string) bool {
	for _, name := range names {
		prior, _, ok := review.ReadReportFile(filepath.Join(review.ReportDir(dir), name))
		if !ok || prior.Perspective != perspective {
			continue
		}
		if review.SameHeadSHA(prior.HeadSHA, head) {
			return true
		}
	}
	return false
}

// externalVerdictHeadOwed is the perspective set this head must hear from
// before its review counts as complete. The configured set is the default; a
// head the planner asked for a smaller set on (a capped split dispatch) is
// owed only what was asked, so a capped hive still posts its aggregated
// comment when its own swarm is done rather than waiting for perspectives it
// never planned. A dispatch state that cannot be read falls back to the
// configured set.
func (c *Client) externalVerdictHeadOwed(repo string, number int, head string) []review.Perspective {
	set := c.perspectives.List()
	state, err := review.LoadDispatchState("")
	if err != nil {
		return set
	}
	configured := make(map[review.Perspective]bool, len(set))
	for _, p := range set {
		configured[p] = true
	}
	asked := make(map[review.Perspective]bool, len(set))
	for _, a := range review.AskedFromState(state) {
		if !strings.EqualFold(strings.TrimSpace(a.Repo), strings.TrimSpace(repo)) || a.Number != number {
			continue
		}
		if !review.SameHeadSHA(a.HeadSHA, head) || !configured[a.Perspective] {
			continue
		}
		asked[a.Perspective] = true
	}
	if len(asked) == 0 || len(asked) >= len(set) {
		return set
	}
	// asked is built only from configured perspectives and is non-empty here,
	// so owed is too: the empty-set fallback above already returned the full
	// configured set.
	owed := make([]review.Perspective, 0, len(asked))
	for _, p := range set {
		if asked[p] {
			owed = append(owed, p)
		}
	}
	return owed
}

func externalVerdictPRKey(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + fmt.Sprint(number)
}

// externalVerdictLimiter is a process-local sliding window. A hive restart
// forgives the window, which is acceptable for a backstop whose purpose is to
// bound a runaway client, not to be an accounting ledger; the one-verdict
// rule and the documented report files bound what a restart can replay.
type externalVerdictLimiter struct {
	mu       sync.Mutex
	reviewer map[string][]time.Time
	pr       map[string][]time.Time
}

// admit admits one verdict. It returns a reason that names the limit it hit.
func (l *externalVerdictLimiter) admit(login, prKey string, now time.Time,
	reviewerLimit int, reviewerWindow time.Duration,
	prLimit int, prWindow time.Duration) (string, bool) {
	reason, _, ok := l.admitN(login, prKey, now, 1, reviewerLimit, reviewerWindow, prLimit, prWindow)
	return reason, ok
}

// admitN checks both windows for room for need verdicts and, when both have
// it, records all of them. It is all or nothing: a refusal records nothing,
// so a caller that waits and redelivers is not charged for having been
// refused. A refusal returns a reason that names the limit it hit and how
// long until the window has room for the whole submission (the longer wait
// when both windows are full); a zero wait means no wait can help, because
// need is more than a full window's limit admits in a whole window. That
// holds even when the other full window would free in time: redelivering the
// submission unchanged could still never be admitted.
func (l *externalVerdictLimiter) admitN(login, prKey string, now time.Time, need int,
	reviewerLimit int, reviewerWindow time.Duration,
	prLimit int, prWindow time.Duration) (string, time.Duration, bool) {
	if l == nil {
		return "", 0, true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.reviewer == nil {
		l.reviewer = map[string][]time.Time{}
	}
	if l.pr == nil {
		l.pr = map[string][]time.Time{}
	}
	reviewerTimes := pruneExternalVerdictTimes(l.reviewer[login], now.Add(-reviewerWindow))
	prTimes := pruneExternalVerdictTimes(l.pr[prKey], now.Add(-prWindow))
	l.reviewer[login] = reviewerTimes
	l.pr[prKey] = prTimes
	reviewerFull := len(reviewerTimes)+need > reviewerLimit
	prFull := len(prTimes)+need > prLimit
	if !reviewerFull && !prFull {
		for i := 0; i < need; i++ {
			reviewerTimes = append(reviewerTimes, now)
			prTimes = append(prTimes, now)
		}
		l.reviewer[login] = reviewerTimes
		l.pr[prKey] = prTimes
		return "", 0, true
	}
	var reason string
	var retryAfter time.Duration
	// A window the submission can never fit (need above its limit) makes the
	// whole refusal unretryable, whatever the other window would say.
	retryable := true
	if reviewerFull {
		retryable = need <= reviewerLimit
		retryAfter = externalVerdictRetryAfter(reviewerTimes, reviewerLimit, need, reviewerWindow, now)
		reason = fmt.Sprintf("rate limit: reviewer %q is limited to %d external verdicts per %s and has %d left, fewer than the %d this submission carries; the limit is the larger of review.external_verdicts.reviewer_limit_per_hour and the reviewer runners the login is granted (max_runners on its hub.clanker_agent_grants reviewer entry) x perspectives x review.external_verdicts.reviews_per_runner_per_hour, so raise one of those to admit more (external_verdict_reviewer_limit)",
			login, reviewerLimit, reviewerWindow, externalVerdictRoomLeft(reviewerLimit, len(reviewerTimes)), need)
	} else {
		reason = fmt.Sprintf("rate limit: %s is limited to %d external verdicts per %s and has %d left, fewer than the %d this submission carries; the limit is the larger of review.external_verdicts.pr_limit_per_hour and perspectives x review.external_verdicts.pr_reviews_per_hour, so raise one of those to admit more (external_verdict_pr_limit)",
			prKey, prLimit, prWindow, externalVerdictRoomLeft(prLimit, len(prTimes)), need)
	}
	if prFull {
		retryable = retryable && need <= prLimit
		if prWait := externalVerdictRetryAfter(prTimes, prLimit, need, prWindow, now); prWait > retryAfter {
			retryAfter = prWait
		}
	}
	if !retryable {
		retryAfter = 0
	}
	if retryAfter > 0 {
		reason += fmt.Sprintf("; hold the verdict and redeliver it in %s", retryAfter.Round(time.Second))
	}
	return reason, retryAfter, false
}

// externalVerdictRoomLeft is the admissions a window still has, never
// negative: a limit lowered below what the window already holds has none.
func externalVerdictRoomLeft(limit, used int) int {
	if used >= limit {
		return 0
	}
	return limit - used
}

// externalVerdictRetryAfter is how long until a window holding times (oldest
// first, already pruned to the window) has room for need more under limit:
// the moment the last admission that has to age out leaves the window. It is
// zero when need is more than limit, because no amount of waiting makes room
// for a submission larger than the whole window, and otherwise at least
// externalVerdictMinRetryAfter.
func externalVerdictRetryAfter(times []time.Time, limit, need int, window time.Duration, now time.Time) time.Duration {
	if need > limit {
		return 0
	}
	// need <= limit, so at most len(times) admissions must age out; a window
	// that already has the room needs none.
	mustExpire := len(times) + need - limit
	if mustExpire <= 0 {
		return 0
	}
	wait := times[mustExpire-1].Add(window).Sub(now)
	if wait < externalVerdictMinRetryAfter {
		wait = externalVerdictMinRetryAfter
	}
	return wait
}

func pruneExternalVerdictTimes(times []time.Time, cutoff time.Time) []time.Time {
	kept := times[:0]
	for _, t := range times {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	return kept
}

// externalVerdictHeadRedCI names the gating checks that failed on head, so
// SubmitExternalVerdict can refuse a verdict the review swarm would not have
// asked for. It reuses the EnrichCIStatus steps (check-run listing plus the
// base branch's required set) rather than a second CI implementation. A nil
// REST client, a missing base ref, or any read failure yields no names: a
// verdict is never refused because CI could not be read.
func (c *Client) externalVerdictHeadRedCI(ctx context.Context, repo string, number int, head, base string) []string {
	if c == nil || c.client == nil || strings.TrimSpace(head) == "" {
		return nil
	}
	pr := PullRequest{Repo: repo, Number: number, HeadSHA: head, BaseRef: strings.TrimSpace(base)}
	facts := newProtectionCollector(c)
	reported := c.enrichPRCI(ctx, &pr)
	facts.attach(ctx, &pr, reported)
	return pr.ReviewBlockingChecks()
}

// externalVerdictHeadRed is the CI read behind the red_ci refusal. A var so
// the admission tests can supply check state without a REST fake; nil names
// (the default) refuse nothing.
var externalVerdictHeadRed = func(c *Client, ctx context.Context, repo string, number int, head, base string) []string {
	return c.externalVerdictHeadRedCI(ctx, repo, number, head, base)
}
