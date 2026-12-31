package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/crux/sessiontaint"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/effects"
	"github.com/hivecommons/hive/pkg/factcheck"
	"github.com/hivecommons/hive/pkg/prstatus"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/reviewgate"
)

// ReviewRequestDir is where agents drop PR-review requests. An agent that wants
// to review a PR writes a request file here INSTEAD of running `gh pr review`
// from its own shell. The hive's watcher submits the review with the App token,
// so the review is authored by the App bot AND — unlike a direct agent-CLI
// review, which the hive never observes — it is recorded on the audit/activity
// trail. This is the review analogue of the PR-request watcher.
const ReviewRequestDir = "/var/run/hive-metrics/review-requests"

// reviewRequestDirForTest lets tests point the watcher at a temp dir.
var reviewRequestDirForTest string

func reviewRequestDir() string {
	if reviewRequestDirForTest != "" {
		return reviewRequestDirForTest
	}
	return ReviewRequestDir
}

// reviewRequestPollInterval mirrors prRequestPollInterval. Since #13378 it
// is the cadence only while webhooks are degraded or the request dir cannot
// be watched; see ReviewRequestWebhookFallbackInterval for the healthy
// cadence. A var so tests can drive the ticker quickly.
var reviewRequestPollInterval = 10 * time.Second

// reviewRequestTickBudget is how long one watcher tick may wait for its
// first pacing slot before the tick is shed to the next one.
const reviewRequestTickBudget = 5 * time.Second

// ReviewRequest is the JSON an agent writes to ReviewRequestDir. Event selects
// the review type: "approve" | "request_changes" | "comment" |
// "resolve_thread". Body is required for request_changes/comment (GitHub
// rejects an empty non-approve review) and optional for approve.
//
// On a pull request this hive did not open, "approve" and "request_changes"
// are rewritten to a COMMENT before they reach GitHub
// (review_contributor_guard.go, hivecommons/hive#9590).
//
// ThreadID (hivecommons/hive#7360) names one inline review thread — the
// "PRRT_…" node id review-threads.json lists. With Event "comment" it turns
// the request into an in-thread REPLY instead of a PR-level review; with
// Event "resolve_thread" it names the thread to resolve. Both are guarded
// server-side: the thread's first comment must be from a configured
// classification.review_bots login and the thread must still be open, so an
// agent can never reply in or resolve a human's conversation by this path.
type ReviewRequest struct {
	Repo     string `json:"repo"`
	Number   int    `json:"number"`
	Event    string `json:"event"` // approve | request_changes | comment | resolve_thread
	Body     string `json:"body,omitempty"`
	Agent    string `json:"agent,omitempty"`
	ThreadID string `json:"thread_id,omitempty"`
	// Report carries the reviewer's structured verdict alongside the comment it
	// is posting. The relay writes it server-side for review.Collect; see
	// recordReviewVerdict for why the agent cannot write it itself.
	Report string `json:"report,omitempty"`
	// Revise asks the relay to update the hive's existing review on this PR
	// instead of adding another one. Only honored for repos in
	// Review.ReviseRepos; see review_revise.go.
	Revise bool `json:"revise,omitempty"`
	// Comments are line-anchored findings (hivecommons/hive#18531),
	// submitted with Body in the SAME create-review call: one review, one
	// notification, one resolvable thread per comment. A comment the diff
	// cannot anchor is folded into Body. See review_inline_comments.go.
	Comments []ReviewInlineComment `json:"comments,omitempty"`
	// Recommendation carries event "recommendation": the adjudicator's
	// recommendation on the item that asks a person
	// (review_request_recommendation.go). Who recommended is not in it; the
	// file's owner is the identity.
	Recommendation *RecommendationRequest `json:"recommendation,omitempty"`
}

// ReviewResponse is written next to a consumed request as <name>.result.json.
type ReviewResponse struct {
	OK       bool   `json:"ok"`
	Number   int    `json:"number,omitempty"`
	State    string `json:"state,omitempty"`
	ThreadID string `json:"thread_id,omitempty"`
	Error    string `json:"error,omitempty"`
	// Note explains a successful result that did less than asked — the
	// per-head cap recording a verdict but suppressing its comment.
	Note string `json:"note,omitempty"`
	At   string `json:"at"`
}

// Review-thread states recorded in the audit detail (state=) for the two
// thread-scoped events. They share AuditActionPRReviewed with the PR-level
// reviews so the activity collector counts them as review output without a
// new action name.
const (
	reviewStateThreadReplied  = "thread_replied"
	reviewStateThreadResolved = "thread_resolved"
)

// reviewEventResolveThread is the Event value for resolving a thread; unlike
// the three review verbs it has no GitHub REST review event behind it.
const reviewEventResolveThread = "resolve_thread"

func isResolveThreadEvent(event string) bool {
	switch strings.TrimSpace(strings.ToLower(event)) {
	case reviewEventResolveThread, "resolve-thread", "resolve":
		return true
	}
	return false
}

// ReviewRequestAuthorizer mirrors PRRequestAuthorizer: it receives the claimed
// agent name and the request-file owning UID and returns nil to authorize.
// A nil authorizer denies everything (fail closed). Reviewing is a PR-write, so
// the caller gates it with the same push-capability check as opening a PR.
type ReviewRequestAuthorizer func(agent string, fileUID int) error

// reviewEventToAPI maps our lowercase Event to the GitHub review Event verb and
// the state string we record in the audit trail. ok=false for an unknown event.
func reviewEventToAPI(event string) (apiEvent, state string, ok bool) {
	switch strings.TrimSpace(strings.ToLower(event)) {
	case "approve", "approved":
		return "APPROVE", "approved", true
	case "request_changes", "changes_requested", "request-changes":
		return "REQUEST_CHANGES", "changes_requested", true
	case "comment", "commented":
		return "COMMENT", "commented", true
	default:
		return "", "", false
	}
}

// ReviewEventToAPI is reviewEventToAPI for the relays outside this package
// (the forge request relay, hivecommons/hive#22074), so a forge review event
// maps onto the same audit state strings a GitHub review does.
func ReviewEventToAPI(event string) (apiEvent, state string, ok bool) {
	return reviewEventToAPI(event)
}

// StartReviewRequestWatcher runs the loop that submits PR reviews for request
// files dropped in ReviewRequestDir. Same contract as StartPRRequestWatcher:
// returns immediately, runs until ctx cancel, nil client is a no-op (requests
// accumulate rather than silently dropping), nil authz fails closed.
//
// The returned channel closes when the watcher goroutine has exited (or
// immediately when it never starts), so callers — tests above all — can JOIN
// the loop after cancelling instead of sleeping and hoping: an unjoined
// watcher outliving its test races the test's global-seam restores.
func (c *Client) StartReviewRequestWatcher(ctx context.Context, authz ReviewRequestAuthorizer, nowFn func() time.Time) <-chan struct{} {
	done := make(chan struct{})
	if c == nil {
		close(done)
		return done
	}
	c.reviewAuthz = authz
	if nowFn == nil {
		nowFn = time.Now
	}
	// Agents (UID >= 2001, shared node group) must be able to DROP request files;
	// MkdirAll is umask-masked, so force group-write + setgid (same as the PR
	// watcher). The forge-check still holds via the file's owning UID.
	if !ensureRequestDir(c.logger, "review", reviewRequestDir()) {
		close(done)
		return done
	}
	// Capture the intervals BEFORE spawning: the goroutine's first read of
	// the package-level vars races with a test's fastTick cleanup restoring
	// them (the race detector flagged exactly that on v4 CI). Reading them
	// here is sequenced with the caller.
	poll, fallback := reviewRequestPollInterval, reviewRequestFallbackInterval
	dir, spools := reviewRequestDir(), sandboxReviewSpoolsDir()
	// Event-driven since #13378: a request-file drop (fsnotify) or a
	// review-shaped webhook delivery (reviewRequestWakeEvent) wakes the
	// loop; the timer is a reconcile that runs every fallback while webhooks
	// are healthy and every poll while they are degraded or the dir cannot be
	// watched. The wake channel is per client, so a delivery handled by
	// HandleWebhookEvent reaches this loop without a package-level seam.
	wake := c.reviewWake.c()
	dirNotify, stopNotify := watchReviewRequestDir(dir, c.logger)
	go func() {
		defer close(done)
		defer stopNotify()
		t := time.NewTimer(reviewRequestScanInterval(dirNotify != nil && !hasSandboxReviewSpools(spools), poll, fallback))
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-wake:
			case <-dirNotify:
			}
			// A cancelled ctx can lose the select to an already-ready tick
			// (select picks randomly among ready cases), letting the loop
			// process one more scan after cancellation. Fail the tick
			// closed so cancel means no further processing.
			if ctx.Err() != nil {
				return
			}
			c.reviewRequestTick(ctx, nowFn)
			if !t.Stop() {
				select {
				case <-t.C:
				default:
				}
			}
			// A registered sandbox spool keeps the poll cadence: its writes
			// land on a shared volume, often from another node, where no
			// change notification reaches this pod.
			t.Reset(reviewRequestScanInterval(dirNotify != nil && !hasSandboxReviewSpools(spools), poll, fallback))
		}
	}()
	c.logger.Info("review-request watcher started", slog.String("dir", dir),
		slog.Bool("dir_notify", dirNotify != nil),
		slog.Duration("webhook_fallback", fallback), slog.Duration("degraded_poll", poll))
	return done
}

// reviewRequestTick is one scheduled or woken pass of the watcher.
// Housekeeping cadence against the pacer (#13382): a pass whose requests
// would queue behind the governor's enumeration during a caution window is
// shed; the next wake or timer retries it.
func (c *Client) reviewRequestTick(ctx context.Context, nowFn func() time.Time) {
	if ShedLowPriorityTick("review-request-watcher", reviewRequestTickBudget) {
		return
	}
	c.processReviewRequests(WithPacingClass(ctx, PacingLow), nowFn)
}

// processReviewRequests drains the pod-local drop box, then every sandbox
// review spool (review_request_sandbox_spool.go).
func (c *Client) processReviewRequests(ctx context.Context, nowFn func() time.Time) {
	SweepSettledRequestFiles(c.logger, reviewRequestDir(), SettledRequestTTL, nowFn())
	c.processReviewRequestDir(ctx, reviewRequestDir(), reviewRequestSource{}, nowFn)
	c.processSandboxReviewSpools(ctx, nowFn)
}

func (c *Client) processReviewRequestDir(ctx context.Context, dir string, src reviewRequestSource, nowFn func() time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !isReviewRequestFile(e) {
			continue
		}
		c.handleOneReviewRequest(ctx, filepath.Join(dir, e.Name()), src, nowFn)
	}
}

// ProcessReviewRequestsOnce runs a single scan+process pass. Test/CLI entry.
func (c *Client) ProcessReviewRequestsOnce(ctx context.Context) {
	if c == nil {
		return
	}
	c.processReviewRequests(ctx, time.Now)
}

func (c *Client) handleOneReviewRequest(ctx context.Context, path string, src reviewRequestSource, nowFn func() time.Time) {
	if !c.reviewRetries.allows(path, nowFn()) {
		return
	}
	data, fi, err := readUntrustedFile(path, requestMaxBytes)
	if err != nil {
		if errors.Is(err, errDropBoxFileRejected) {
			// A FIFO, symlink, or oversize drop can never become a valid
			// request; move it aside so it stops being scanned every tick.
			_ = os.Rename(path, path+".rejected")
			c.logger.Warn("review-request watcher: REJECTED (unsafe file)",
				slog.String("path", path), slog.String("reason", err.Error()))
		}
		return // vanished between ReadDir and here
	}
	var req ReviewRequest
	if err := json.Unmarshal(data, &req); err != nil {
		// A torn read is not a malformed request: leave it for the next tick
		// rather than destroying it. See quarantinable.
		if !quarantinable(path, nowFn()) {
			return
		}
		c.writeReviewResult(path, ReviewResponse{OK: false, Error: "invalid JSON: " + err.Error(), At: nowFn().UTC().Format(time.RFC3339)})
		_ = os.Rename(path, path+".bad")
		c.reviewRetries.clear(path)
		c.logger.Warn("review-request watcher: bad request file quarantined",
			slog.String("path", path), slog.String("error", err.Error()))
		return
	}
	// A sandbox spool's requests belong to the agent its manifest names,
	// whatever the file says (hivecommons/hive#14986).
	if src.agent != "" {
		req.Agent = src.agent
	}

	// A recommendation is not a review: it writes nothing to the forge, so
	// none of the review machinery below (events, label gates, verdict
	// routing) applies. It shares only the drop box, the shape discipline
	// and the file-owner identity (review_request_recommendation.go).
	if isRecommendationEvent(req.Event) {
		c.handleRecommendationRequest(ctx, path, req, src, fi, nowFn)
		return
	}

	apiEvent, state, okEvent := reviewEventToAPI(req.Event)
	resolveThread := isResolveThreadEvent(req.Event)
	// record_verdict posts nothing. It exists because the verdict rides the
	// review relay, and a perspective that honestly has no comment to make must
	// still be able to record that it judged the PR — an unrecorded approve
	// reads downstream as "never reviewed", so the PR is dispatched again from
	// scratch, forever.
	recordOnly := strings.EqualFold(strings.TrimSpace(req.Event), ReviewEventRecordVerdict)
	threadID := strings.TrimSpace(req.ThreadID)
	// A "comment" that names a thread is an in-thread reply, not a PR review.
	threadReply := okEvent && apiEvent == "COMMENT" && threadID != ""
	// Quiet notification mode: a clean review — the one-line acknowledgement
	// ("**Reviewed** — no findings from …"), or a narrated body that says it
	// has no findings while its verdict report approves with none
	// (review.CleanReview; the plain reviewer lanes write the latter,
	// hivecommons/hive#16433) — is recorded as a verdict and never
	// submitted. Submitting it emails the author and every watcher to say
	// nothing happened; the verdict still reaches the evidence bundle and
	// the Activity Monitor, and the body is folded into the PR's status
	// comment below so the reasoning is not lost. The request keeps its
	// report, so the shape checks below treat it exactly as record_verdict.
	noFindingsSuppressed := false
	if okEvent && !recordOnly && !resolveThread && threadID == "" && !req.Revise && len(req.Comments) == 0 &&
		c.notificationsQuiet() && strings.TrimSpace(req.Report) != "" {
		reports, _ := review.ValidateReportsFor([]byte(strings.TrimSpace(req.Report)), c.perspectives)
		if review.CleanReview(req.Body, reports) {
			recordOnly = true
			noFindingsSuppressed = true
			req.Event = ReviewEventRecordVerdict
		}
	}
	// Validate shape BEFORE authorizing or touching the API — a hopeless request
	// must never retry.
	var shapeErr string
	switch {
	case strings.TrimSpace(req.Repo) == "" || req.Number <= 0:
		shapeErr = "review request requires repo and number"
	case resolveThread && threadID == "":
		shapeErr = "resolve_thread requires thread_id"
	case recordOnly && strings.TrimSpace(req.Report) == "":
		shapeErr = "record_verdict requires a verdict report"
	case !okEvent && !resolveThread && !recordOnly:
		shapeErr = "review request event must be approve|request_changes|comment|resolve_thread|record_verdict"
	case okEvent && threadID != "" && apiEvent != "COMMENT":
		shapeErr = "thread_id is only valid with event comment (reply) or resolve_thread"
	case okEvent && apiEvent != "APPROVE" && strings.TrimSpace(req.Body) == "":
		shapeErr = "review request body is required for request_changes/comment"
	case len(req.Comments) > 0 && (recordOnly || resolveThread || threadID != ""):
		shapeErr = "inline comments are only valid on a PR-level review (approve|request_changes|comment)"
	case len(req.Comments) > 0 && inlineCommentsShapeError(req.Comments) != "":
		shapeErr = inlineCommentsShapeError(req.Comments)
	case !recordOnly && !resolveThread && strings.TrimSpace(req.Body) != "":
		// A finding whose evidence is text a secret scrubber already masked
		// is wrong by construction (hivecommons/hive#8067). Refuse it here
		// rather than publish it: the quoted line is not what the file says,
		// and a maintainer cannot tell that from the comment. See
		// review_redaction_guard.go.
		shapeErr = redactedQuoteRefusal(req.Body)
	}
	// A verdict that will not validate is refused BEFORE anything is posted.
	// Recording it after the comment went out used to log a warning the agent
	// never saw and drop the verdict: the PR then read as never reviewed, was
	// handed back on the next kick, and collected the same comment again —
	// six near-identical duplicate notices on one PR in two hours. Failing
	// the whole request instead keeps the two artifacts atomic and puts the
	// validator's message where the agent reads it, so it can fix the JSON
	// and resubmit inside the same kick.
	if shapeErr == "" && strings.TrimSpace(req.Report) != "" {
		if _, err := review.ValidateReportsFor([]byte(strings.TrimSpace(req.Report)), c.perspectives); err != nil {
			shapeErr = malformedVerdictRefusal(err)
		}
	}
	if shapeErr != "" {
		c.writeReviewResult(path, ReviewResponse{OK: false, Error: shapeErr, At: nowFn().UTC().Format(time.RFC3339)})
		_ = os.Rename(path, path+".bad")
		c.reviewRetries.clear(path)
		c.logger.Warn("review-request watcher: malformed request quarantined",
			slog.String("path", path), slog.String("reason", shapeErr))
		return
	}

	// Authorize: forge-resistance (file UID must be the claimed agent) + the same
	// push-capability gate as opening a PR. A nil authorizer fails closed. The
	// UID is the owner of the inode the bytes were read from (fi above), not a
	// re-stat of the path, so a path swapped for a symlink after the read
	// cannot change whose request this is.
	fileUID := fileOwnerUID(fi)
	if src.agent != "" {
		// A staged spool file is owned by hive, not the agent: its owning
		// UID proves nothing. The proving was done at ingest instead: the
		// manifest names the agent, and the request's MAC under the run's
		// spool key shows that agent's sandbox wrote it
		// (ingestSandboxSpool). 0 is the authorizer's "no owning UID" value.
		fileUID = 0
	}
	if c.reviewAuthz == nil {
		c.denyReviewRequest(path, req, "no authorizer configured (fail closed)", nowFn)
		return
	}
	if err := c.reviewAuthz(req.Agent, fileUID); err != nil {
		c.denyReviewRequest(path, req, err.Error(), nowFn)
		return
	}
	// Lane write allowlist (#9587), keyed on the now-authorized agent name.
	reviewOp := WriteOpReview
	if resolveThread {
		reviewOp = WriteOpResolveThread
	}
	if reason, refused := c.refuseWrite(req.Agent, reviewOp, req.Repo, req.Number); refused {
		c.denyReviewRequest(path, req, reason, nowFn)
		return
	}

	// Reviews use the hive's credentials and bypass the agent proxy, just like
	// the other write relays. Pause applies to every review event.
	if c.RepoIsPaused(req.Repo) {
		c.denyReviewRequest(path, req, RepoPausedReason(req.Repo), nowFn)
		return
	}
	// review.require_labels (PR approval allow-list): the server-side half of
	// the gate. The kick lists never offer an unlabelled PR, but a reviewer
	// that found one anyway — or was told to by a prompt — is refused here,
	// whatever the event: a review, a thread reply, a resolution or a bare
	// record_verdict are all "the hive reviewed this PR". Labels are read
	// fresh with the App token; a fetch failure is retried, not waved through.
	if admitted, err := c.reviewLabelGateAdmits(ctx, req.Repo, req.Number); err != nil {
		c.retryOrQuarantineReview(path, req, fmt.Errorf("review.require_labels: could not read PR labels: %w", err), nowFn)
		return
	} else if !admitted {
		c.recordWriteAudit(AuditActionReviewLabelGateRefused, c.attributionMeta(req.Agent),
			WriteTarget{Repo: req.Repo, Number: req.Number},
			"event", strings.TrimSpace(req.Event), "require_labels", strings.Join(c.reviewRequireLabels(), ","))
		c.denyReviewRequest(path, req, config.ReviewRequireLabelsSkipReason+" ("+strings.Join(c.reviewRequireLabels(), ", ")+")", nowFn)
		return
	}
	if resolveThread || threadReply {
		c.handleReviewThreadRequest(ctx, path, req, threadID, resolveThread, nowFn)
		return
	}

	// A review the relay will treat as no verdict is not posted either
	// (hivecommons/hive#22721). When the reviewer could not read the head (a
	// rate limit, the agent's own GitHub cap refusing its reads), its
	// requires_human is not a judgement: the relay records nothing and the
	// perspective is asked again after review.pending_ttl. Posted, the same
	// report reached the PR as HUMAN DECISION NEEDED with @-mentions, took
	// the head's one review slot (perHeadReviewRefusal below), folded the
	// real verdicts that followed into the status comment, and stayed on the
	// PR after they landed. Nothing is posted, nothing is folded into the
	// status comment, and the head's review count is unchanged, so the
	// re-asked review posts as on a head with no earlier review.
	if !recordOnly {
		if reasons, unread := c.unreadableReviewRequest(req, nowFn().UTC()); unread {
			c.writeReviewResult(path, ReviewResponse{OK: true, Number: req.Number, State: ReviewEventRecordVerdict,
				Note: unreadableReviewNotPostedNote, At: nowFn().UTC().Format(time.RFC3339)})
			_ = os.Remove(path)
			c.reviewRetries.clear(path)
			c.logger.Warn("review-request watcher: review not posted: the reviewer could not read this head, so it is no verdict; the perspective is re-asked after the pending TTL",
				slog.String("agent", req.Agent), slog.String("repo", req.Repo),
				slog.Int("number", req.Number), slog.String("reason", strings.Join(reasons, "; ")))
			return
		}
	}

	sentinelBlockNote := ""
	if apiEvent == "APPROVE" {
		if blocked, err := c.sentinelReviewBlockReason(ctx, req.Repo, req.Number); err != nil {
			c.denyReviewRequest(path, req, "sentinel approval block could not read PR labels: "+err.Error(), nowFn)
			return
		} else if blocked != "" {
			meta := c.attributionMeta(req.Agent)
			c.recordWriteAudit(AuditActionSentinelBlockedApproval, meta,
				WriteTarget{Repo: req.Repo, Number: req.Number},
				"state", "approved", "label", blocked)
			if strings.TrimSpace(req.Body) == "" {
				c.recordReviewEvidence(ctx, req, nil, nil, nowFn())
				c.writeReviewResult(path, ReviewResponse{
					OK:     true,
					Number: req.Number,
					State:  ReviewEventRecordVerdict,
					Note:   fmt.Sprintf("approval suppressed: %s label requires human review", blocked),
					At:     nowFn().UTC().Format(time.RFC3339),
				})
				_ = os.Remove(path)
				c.reviewRetries.clear(path)
				c.logger.Warn("review-request watcher: approval suppressed by sentinel label",
					slog.String("agent", req.Agent), slog.String("repo", req.Repo),
					slog.Int("number", req.Number), slog.String("label", blocked))
				return
			}
			apiEvent, state, _ = reviewEventToAPI("comment")
			req.Report = ""
			sentinelBlockNote = fmt.Sprintf("approval downgraded to COMMENT: %s label requires human review", blocked)
			c.logger.Warn("review-request watcher: approval downgraded by sentinel label",
				slog.String("agent", req.Agent), slog.String("repo", req.Repo),
				slog.Int("number", req.Number), slog.String("label", blocked))
		}
	}
	// The review swarm's approval is gated like every other approval path
	// (hivecommons/hive#20067): an open change request from a writer turns
	// it into the same suppressed verdict or COMMENT a sentinel label does.
	if apiEvent == "APPROVE" {
		if gateErr := c.gateChangesRequested(ctx, req.Repo, req.Number, ChangesRequestedGateActionApprove, PRAuditPathRelay,
			changesRequestedGateOptions{supersedesOwn: true, supersedesReviewer: c.HasPostingReviewer()}); gateErr != nil {
			if errors.Is(gateErr, reviewgate.ErrUnreadable) {
				// A failed review read is transient: retry the request
				// rather than downgrade the verdict for good.
				c.retryOrQuarantineReview(path, req, gateErr, nowFn)
				return
			}
			if strings.TrimSpace(req.Body) == "" {
				c.recordReviewEvidence(ctx, req, nil, nil, nowFn())
				c.writeReviewResult(path, ReviewResponse{
					OK:     true,
					Number: req.Number,
					State:  ReviewEventRecordVerdict,
					Note:   "approval suppressed: " + gateErr.Error(),
					At:     nowFn().UTC().Format(time.RFC3339),
				})
				_ = os.Remove(path)
				c.reviewRetries.clear(path)
				return
			}
			apiEvent, state, _ = reviewEventToAPI("comment")
			req.Report = ""
			sentinelBlockNote = "approval downgraded to COMMENT: " + gateErr.Error()
		}
	}

	// COMMENT-only on contributor PRs (hivecommons/hive#9590). The hive
	// reviews everyone's work but adjudicates only its own: an APPROVE or
	// REQUEST_CHANGES aimed at a PR this hive did not open becomes a COMMENT
	// here, whatever the reviewer asked for. See review_contributor_guard.go.
	//
	// A repo that set review_event: request_changes (hivecommons/hive#20137)
	// gets a blocking verdict on the PR's current head as REQUEST_CHANGES,
	// pinned to that head, on any author's PR: the relay chose it from the
	// validated report, so the guard is lifted for it alone. APPROVE is never
	// chosen here and stays guarded. See review_request_changes.go.
	requestChangesCommit, requestChangesBy := "", []string(nil)
	if !recordOnly && !req.Revise {
		if commit, by := c.requestChangesCommit(ctx, req, apiEvent); commit != "" {
			apiEvent, state, _ = reviewEventToAPI("request_changes")
			requestChangesCommit, requestChangesBy = commit, by
		}
	}
	commentOnlyNote := ""
	if requestChangesCommit == "" {
		apiEvent, state, commentOnlyNote = c.enforceCommentOnlyForContributorPR(ctx, req, apiEvent, state)
	}
	if commentOnlyNote != "" {
		// COMMENT is the one review event GitHub refuses with an empty body,
		// and a downgraded APPROVE may have had none.
		req.Body = contributorCommentBody(req.Body)
	}

	// A stricter verdict for this head stands, and the relay will not record
	// this review's less strict one for that perspective
	// (review.KeepsPriorReport): an automatic second review of the head, not
	// one the planner asked for in view of that verdict. Posting it as
	// written would put, say, an approve on GitHub over the hive's own "needs
	// a person" review and mark the head approved in review-links.json
	// (projectbluefin/dakota-iso#376). When the perspectives the relay does
	// accept carry findings, they are posted as a COMMENT (never an approve)
	// that says the stricter verdict still stands; otherwise nothing is
	// posted. The accepted perspectives are recorded either way.
	sameHeadNote := ""
	// verdictReq is the request as the reviewer wrote it: the verdict and the
	// backlog are recorded from it, whatever body is posted, so a decision
	// marker or remediation in the original body still counts.
	verdictReq := req
	if !recordOnly {
		if kept := c.sameHeadStricterVerdicts(ctx, req, ""); len(kept) > 0 {
			standing := make([]string, 0, len(kept))
			for _, k := range kept {
				standing = append(standing, k.String())
			}
			body, ok := sameHeadAcceptedFindingsBody(req, kept, c.perspectives)
			if ok {
				// The composed body is reviewer text too: it gets the same
				// masked-quote refusal the original body got above. A
				// refused one is not posted.
				if refusal := redactedQuoteRefusal(body); refusal != "" {
					c.logger.Warn("review-request watcher: accepted findings not posted: "+refusal,
						slog.String("agent", req.Agent), slog.String("repo", req.Repo), slog.Int("number", req.Number))
					ok = false
				}
			}
			// A refused --revise posts nothing: the downgrade would edit the
			// App's standing review in place (reviseReview) and could wipe
			// the "needs a person" question it carries.
			if ok && !req.Revise {
				apiEvent, state, _ = reviewEventToAPI("comment")
				req.Body = body
				// Inline threads may anchor the refused perspectives'
				// text; the body carries the accepted findings instead.
				req.Comments = nil
				sameHeadNote = sameHeadStricterVerdictCommentNote + " (" + strings.Join(standing, ", ") + ")"
				c.logger.Warn("review-request watcher: review downgraded to COMMENT: a stricter verdict on this head stands",
					slog.String("agent", req.Agent), slog.String("repo", req.Repo),
					slog.Int("number", req.Number), slog.String("kept", strings.Join(standing, ", ")))
			} else {
				// Quiet mode folds only the accepted perspectives' findings,
				// never the refused review's own text; none, nothing.
				if c.notificationsQuiet() && ok {
					if _, ferr := c.UpsertPRStatusSection(ctx, req.Repo, req.Number, prstatus.KeyReviewFindingsPrefix+verdictSlug(req.Agent), sameHeadFindingsSection(req.Agent, body)); ferr != nil {
						c.logger.Warn("review-request watcher: could not fold findings into the status comment",
							slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("error", ferr.Error()))
					}
				}
				verdicts := c.recordReviewVerdict(ctx, verdictReq, "")
				c.recordReviewEvidence(ctx, verdictReq, verdicts, nil, nowFn())
				if len(verdicts) > 0 {
					c.notifyReviewAction(req, nowFn())
				}
				if err := c.fileOutOfScopeReviewBacklog(ctx, verdictReq, nowFn().UTC()); err != nil {
					c.logger.Warn("review-request watcher: could not file out-of-scope backlog",
						slog.String("repo", req.Repo), slog.Int("number", req.Number),
						slog.String("error", err.Error()))
				}
				c.writeReviewResult(path, ReviewResponse{OK: true, Number: req.Number, State: ReviewEventRecordVerdict,
					Note: sameHeadStricterVerdictNote + " (" + strings.Join(standing, ", ") + ")", At: nowFn().UTC().Format(time.RFC3339)})
				_ = os.Remove(path)
				c.reviewRetries.clear(path)
				c.logger.Warn("review-request watcher: review not posted: a stricter verdict on this head stands",
					slog.String("agent", req.Agent), slog.String("repo", req.Repo),
					slog.Int("number", req.Number), slog.String("kept", strings.Join(standing, ", ")))
				return
			}
		}
	}

	// Per-head backstop. Everything above depends on the agent doing the
	// right thing; this does not. A head that already carries as many hive
	// reviews as it can legitimately receive (one in combined mode, one per
	// perspective otherwise) gets no further top-level review comment from
	// an agent unless it is revising its own (--revise) or replying in a
	// thread. This is the guard that would have stopped 21 reviews landing
	// on one head of actions#548 in a day whatever the reviewer's prompt said.
	//
	// The COMMENT is what is suppressed, not the judgement. The verdict is
	// still recorded (it may be the dispatch lane's, binding this head's
	// pending entries); dropping it with the comment would leave the PR
	// pending forever with nothing left to post. The result is ok:true with
	// state record_verdict and a note, so the agent's own loop is done.
	// An analysis fact-check round (review.analysis_factcheck) is exempt: it
	// is the one review that pass is asked to post, often on a head the swarm
	// already covered, and the pass bounds its own rounds per PR.
	if !recordOnly && !req.Revise && apiEvent != "APPROVE" && !factcheck.IsMarkedReview(req.Body) {
		if reason := c.perHeadReviewRefusal(ctx, req); reason != "" {
			if c.notificationsQuiet() && strings.TrimSpace(req.Body) != "" {
				// The head already carries its one hive review. The
				// findings are not dropped: they go into the PR's status
				// comment, edited in place, where a later perspective's
				// findings for the same head join them without another
				// review submission (and another email).
				if _, ferr := c.UpsertPRStatusSection(ctx, req.Repo, req.Number, prstatus.KeyReviewFindingsPrefix+verdictSlug(req.Agent), reviewFindingsSection(req)); ferr != nil {
					c.logger.Warn("review-request watcher: could not fold findings into the status comment",
						slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("error", ferr.Error()))
				}
			}
			verdicts := c.recordReviewVerdict(ctx, verdictReq, "")
			c.recordReviewEvidence(ctx, verdictReq, verdicts, nil, nowFn())
			if len(verdicts) > 0 {
				c.notifyReviewAction(req, nowFn())
			}
			c.dismissOwnStaleChangeRequests(ctx, verdictReq, verdicts)
			if err := c.fileOutOfScopeReviewBacklog(ctx, verdictReq, nowFn().UTC()); err != nil {
				c.logger.Warn("review-request watcher: could not file out-of-scope backlog",
					slog.String("repo", req.Repo), slog.Int("number", req.Number),
					slog.String("error", err.Error()))
			}
			c.writeReviewResult(path, ReviewResponse{OK: true, Number: req.Number, State: ReviewEventRecordVerdict, Note: "comment suppressed: " + reason, At: nowFn().UTC().Format(time.RFC3339)})
			_ = os.Remove(path)
			c.reviewRetries.clear(path)
			c.logger.Warn("review-request watcher: comment suppressed by per-head cap, verdict recorded",
				slog.String("agent", req.Agent), slog.String("repo", req.Repo),
				slog.Int("number", req.Number), slog.String("reason", reason))
			return
		}
	}

	// The reviewer App identity (#20562) posts every review it writes, and
	// never approves: an APPROVE that survived the gates above becomes a
	// COMMENT, recorded as asked, the same way the contributor guard
	// downgrades one. That approval, or any verdict whose report is clean,
	// lifts the reviewer's own earlier change request on the PR.
	postClient, postLogin, viaReviewer := c.reviewPoster()
	if !viaReviewer {
		// The author path reconciles exactly as before, on the body alone.
		postLogin = ""
	}
	reviewerNote := ""
	clearsReviewerChange := false
	if viaReviewer {
		requestedChanges := apiEvent == "REQUEST_CHANGES"
		if apiEvent == "APPROVE" {
			apiEvent, state, _ = reviewEventToAPI("comment")
			req.Body = contributorCommentBody(req.Body)
			reviewerNote = reviewerApproveAsCommentNote
		}
		// Only a verdict that is clean for every perspective on the PR's
		// current head clears the reviewer's change request: one
		// perspective's clean verdict says nothing of another's request,
		// and a late verdict on an older head says nothing of a newer one.
		// A repo that set review_event: request_changes clears the
		// reviewer's change requests through dismissOwnStaleChangeRequests
		// instead: per perspective, from recorded verdicts, and audited.
		clearsReviewerChange = !requestedChanges && !resolveThread && !threadReply &&
			!c.reviewRequestChangesOn(req.Repo) &&
			c.verdictClearsOnCurrentHead(ctx, req.Repo, req.Number, req.Report)
	}

	// Authorized and well-formed, but nothing to post: record and finish
	// without touching the GitHub API. A forge-only hive serves the same
	// event through ServeRecordVerdict (review_verdict_forge_relay.go,
	// hivecommons/hive#20292); keep the two admission paths in step.
	if recordOnly {
		if clearsReviewerChange {
			ro, rn := c.splitRepo(req.Repo)
			c.clearReviewerChangesRequested(ctx, ro, rn, req.Number)
		}
		// A clean review over a stricter verdict on the same head is refused
		// by the relay (review.KeepsPriorReport): no "Reviewed — no findings"
		// line goes into the status comment for it either.
		if noFindingsSuppressed && len(c.sameHeadStricterVerdicts(ctx, req, "")) == 0 {
			// The clean verdict lands in the status comment, edited in
			// place, instead of a review submission of its own.
			if _, ferr := c.UpsertPRStatusSection(ctx, req.Repo, req.Number, prstatus.KeyReviewFindingsPrefix+verdictSlug(req.Agent), reviewNoFindingsSection(req)); ferr != nil {
				c.logger.Warn("review-request watcher: could not fold the clean verdict into the status comment",
					slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("error", ferr.Error()))
			}
		}
		verdicts := c.recordReviewVerdict(ctx, verdictReq, "")
		c.recordReviewEvidence(ctx, verdictReq, verdicts, nil, nowFn())
		if len(verdicts) > 0 {
			c.notifyReviewAction(req, nowFn())
		}
		c.dismissOwnStaleChangeRequests(ctx, verdictReq, verdicts)
		if err := c.fileOutOfScopeReviewBacklog(ctx, verdictReq, nowFn().UTC()); err != nil {
			c.logger.Warn("review-request watcher: could not file out-of-scope backlog",
				slog.String("repo", req.Repo), slog.Int("number", req.Number),
				slog.String("error", err.Error()))
		}
		resp := ReviewResponse{OK: true, Number: req.Number, State: ReviewEventRecordVerdict, At: nowFn().UTC().Format(time.RFC3339)}
		if noFindingsSuppressed {
			resp.Note = reviewNoFindingsSuppressedNote
		}
		c.writeReviewResult(path, resp)
		_ = os.Remove(path)
		c.reviewRetries.clear(path)
		c.logger.Info("review-request watcher: verdict recorded without a comment",
			slog.String("repo", req.Repo), slog.Int("number", req.Number),
			slog.String("agent", req.Agent), slog.Bool("no_findings_suppressed", noFindingsSuppressed))
		return
	}

	meta := c.attributionMeta(req.Agent)
	buildBody := func(text string) string {
		text = c.relayBody(req.Agent, text)
		// Only a reviewer-role lane may carry the adjudication marker the
		// stall fallback's needs-human lift reads: the review posts under
		// the hive App, so any other agent's body would otherwise forge the
		// clearance (#25831). The adjudicator is one such lane even though
		// it is not a review-capable agent (review.ReviewCapable is false
		// for it, hivecommons/hive#28781): its reviewer role exists to route
		// its kick to the adjudication lane, and the marker is its verdict.
		// Whether isReviewerAgent alone admits it depends on the wiring
		// (production installs ReviewsOrAdjudicates, true for it until
		// review.reviewer_agents excludes it), so the separate
		// isAdjudicationLane term keeps the marker carried in every
		// configuration.
		if !c.isReviewerAgent(req.Agent) && !c.isAdjudicationLane(req.Agent) {
			text = quoteAdjudicationMarker(text)
		}
		b := leadWithDecisionQuestion(text)
		// Not on a same-head COMMENT downgrade: the score would count the
		// refused perspectives' verdicts the body leaves out.
		if c.confidenceScoreOn() && sameHeadNote == "" {
			b = appendConfidenceLine(b, req.Report, c.perspectives, c.reviewBlockAt())
		}
		// A review whose every requested change is a low or info finding on
		// a PR the hive did not author says so plainly: the hive records it
		// as approve, and a maintainer must not be left to guess whether the
		// ask blocks the merge (hivecommons/hive#29138).
		b = c.appendNonBlockingChangeRequestNote(ctx, req, b, apiEvent)
		if c.attributionTrailerOn() {
			b = AppendTrailer(b, meta)
		}
		return b
	}

	owner, repoName := c.splitRepo(req.Repo)
	// Inline comments ride the one create-review call. An edit in place
	// (--revise, a refreshed decision question) cannot add threads, so
	// those paths carry every comment in the body; a fresh review carries
	// the anchorable ones as threads and folds the rest.
	var anchored []ReviewInlineComment
	bodyText := req.Body
	if len(req.Comments) > 0 {
		if req.Revise {
			bodyText = foldInlineComments(req.Body, req.Comments)
			c.logInlineFold(req, len(req.Comments), "revision edits the existing review in place")
		} else {
			var folded []ReviewInlineComment
			anchored, folded = c.partitionInlineComments(ctx, owner, repoName, req.Number, req.Comments)
			bodyText = foldInlineComments(req.Body, folded)
			c.logInlineFold(req, len(folded), "line is not part of the PR diff")
		}
	}
	body := buildBody(bodyText)
	reviewReq := &gh.PullRequestReviewRequest{Event: gh.Ptr(apiEvent)}
	if requestChangesCommit != "" {
		// Pin the change request to the head the verdict judged, not
		// whatever is current when GitHub receives it, and name the
		// perspectives that blocked so only they can clear it.
		reviewReq.CommitID = gh.Ptr(requestChangesCommit)
		body = withRequestChangesMarker(body, requestChangesBy)
	}
	if strings.TrimSpace(body) != "" {
		reviewReq.Body = gh.Ptr(body)
	}
	reviewReq.Comments = draftReviewComments(anchored, func(text string) string { return c.relayBody(req.Agent, text) })
	if len(reviewReq.Comments) > 0 {
		// Mark each thread with its finding's severity, so a merge lane
		// refused for unresolved conversations can tell the hive's own
		// non-blocking notes from blocking findings without reading prose
		// (review_own_threads.go).
		reports, _ := review.ValidateReportsFor([]byte(strings.TrimSpace(req.Report)), c.perspectives)
		stampInlineCommentSeverity(reviewReq.Comments, anchored, reports)
	}
	resp := ReviewResponse{At: nowFn().UTC().Format(time.RFC3339)}
	// Canary-gated like CreateIssue/CreatePR/CreateIssueComment
	// (kubestellar/hive#4960): a PR review body is agent-supplied text posted
	// straight to GitHub, the same exfiltration shape as an issue or comment,
	// so it must honor the same fail-closed contract and flow through the same
	// error/retry handling as a real CreateReview failure below.
	var created *gh.PullRequestReview
	decisionDeduped := false
	ownPRNote := ""
	reviewSubmitted := false
	reviewWritten := false
	// The reconciliation lookup's own error: ExecuteReconciling keeps only
	// its text, and a 404 there decides whether the request can ever land.
	var lookupErr error
	if leak, ok := c.scanCanaryText(req.Body+"\n"+inlineCommentsText(req.Comments), "hive-review:"+req.Repo); ok && c.canaryFailClosed {
		err = fmt.Errorf("ioscan canary leak detected: agent=%s source=%s", leak.Agent, leak.Source)
	} else if req.Revise {
		// Correct the record rather than shouting over it. A revision that
		// finds no prior review of its own falls through to posting
		// normally: a first review is not a revision.
		var revised bool
		created, revised, err = c.reviseReview(ctx, req, body)
		reviewWritten = revised && err == nil
		if err == nil && created == nil && !revised {
			reviewSubmitted = true
			created, _, err = postClient.PullRequests.CreateReview(ctx, owner, repoName, req.Number, reviewReq)
			reviewWritten = err == nil
		}
	} else if existing := c.findOwnOpenDecisionReview(ctx, owner, repoName, req.Number, req.Body); existing != nil && apiEvent == "COMMENT" {
		// The same decision question is already standing on this PR from
		// an earlier head (hivecommons/hive#15499): refresh that review in
		// place rather than asking the person again. The verdict for the
		// new head is still recorded below. An edit cannot add threads, so
		// every inline comment goes into the refreshed body.
		if len(req.Comments) > 0 {
			body = buildBody(foldInlineComments(req.Body, req.Comments))
			c.logInlineFold(req, len(req.Comments), "decision review refreshed in place")
		}
		changed := reviseBodyDigest(existing.GetBody()) != reviseBodyDigest(body)
		created, err = c.refreshDecisionReview(ctx, owner, repoName, req.Number, existing, body)
		if err == nil {
			reviewWritten = changed
			decisionDeduped = true
		}
	} else {
		reviewSubmitted = true
		provenance := owner + "/" + repoName + "#" + strconv.Itoa(req.Number)
		for {
			_, err = effects.ExecuteReconciling(ctx, c.mutationBoundary(), effects.Claim{
				Repo:   owner + "/" + repoName,
				Kind:   effects.KindReviewSubmit,
				Target: strconv.Itoa(req.Number),
				Actor:  req.Agent,
				// The request file is the unit of intent: retries of one file must
				// dedupe, but two files carrying byte-identical text (a second
				// "no findings" pass on a newer head) are two reviews, not a
				// replay. Without this the journal refused the second one as
				// already applied and the request retried until quarantine.
				Inputs: map[string]string{"event": apiEvent, "body": effects.StableDigest(body), "request": filepath.Base(path)},
			}, func(ctx context.Context) (effects.ExternalState, error) {
				var observed effects.ExternalState
				observed, lookupErr = c.observeReviewSubmit(ctx, owner, repoName, req.Number, body, "", postLogin, provenance)
				return observed, lookupErr
			}, effects.DefaultUnresolvedTTL, func(ctx context.Context) (effects.Result, error) {
				var apiErr error
				for {
					created, _, apiErr = postClient.PullRequests.CreateReview(ctx, owner, repoName, req.Number, reviewReq)
					if !IsOwnPullRequestReviewRefusal(apiErr) || ownPRNote != "" {
						reviewWritten = apiErr == nil
						if isDefiniteIssueRefusal(apiErr) {
							// GitHub answered and rejected it, so no review
							// exists: journal NotApplied, not Unknown.
							return effects.Result{}, effects.NotApplied(apiErr)
						}
						return effects.Result{Provenance: provenance}, apiErr
					}
					// GitHub never lets the App approve or request changes on
					// its own pull request (422), and no retry changes that:
					// post the same text once more as a COMMENT review so the
					// verdict still lands on the PR (hivecommons/hive#15666).
					// The verdict itself is recorded below as asked.
					ownPRNote = fmt.Sprintf("%s downgraded to COMMENT: GitHub refuses a review on the App's own pull request", apiEvent)
					commentEvent, _, _ := reviewEventToAPI("comment")
					reviewReq.Event = gh.Ptr(commentEvent)
					if reviewReq.Body == nil {
						reviewReq.Body = gh.Ptr(contributorCommentBody(""))
					}
				}
			})
			// GitHub refused an anchor the diff check let through (a
			// truncated file list, a race with a push). Resubmit ONCE as a
			// fresh claim with every comment in the body: the review and
			// its findings still land, as one review and one notification.
			if len(reviewReq.Comments) == 0 || !isInlineAnchorRefusal(err) {
				break
			}
			c.logInlineFold(req, len(anchored), "GitHub refused an inline anchor: "+err.Error())
			body = buildBody(foldInlineComments(req.Body, req.Comments))
			if requestChangesCommit != "" {
				// The resubmission is still a change request: it keeps the
				// marker so a later clearing verdict can dismiss it.
				body = withRequestChangesMarker(body, requestChangesBy)
			}
			reviewReq.Body = gh.Ptr(body)
			reviewReq.Comments = nil
		}
	}
	if reviewSubmitted {
		c.recordNotificationWrite(ctx, notificationWrite{kind: notificationWriteReview, repo: owner + "/" + repoName, item: req.Number, body: body, class: NotificationClassRequiredReview, err: err})
	}
	if errors.Is(err, errReviseNotAllowlisted) {
		// Policy, not a transient fault (#13252): the repo is not in
		// review.revise_repos, and no retry changes that. Deny once and move
		// the file aside so it is not re-attempted on every tick.
		c.denyReviewRequest(path, req, err.Error(), nowFn)
		return
	}
	if err == nil && ownPRNote != "" {
		_, state, _ = reviewEventToAPI("comment")
		c.logger.Warn("review-request watcher: own-PR review refused by GitHub, posted as COMMENT",
			slog.String("agent", req.Agent), slog.String("repo", req.Repo), slog.Int("number", req.Number))
	}
	if err != nil && (IsNotFound(err) || IsNotFound(lookupErr)) && c.reviewTargetMissing(ctx, owner, repoName, req.Number) {
		// No retry can land this review (hivecommons/hive#27119). An earlier
		// attempt whose outcome is unknown stays unknown in the journal: a
		// target that cannot be read does not prove the review is absent.
		c.failMissingReviewTarget(path, req, err, nowFn)
		return
	}
	if err != nil {
		// Retry with exponential backoff and quarantine at the give-up horizon
		// (request_retry.go) — an every-tick retry loop on a poisoned request
		// burns secondary-rate-limit budget for the whole App installation.
		resp.OK = false
		resp.Error = err.Error()
		c.writeReviewResult(path, resp)
		if c.reviewRetries.noteFailure(path, nowFn()) {
			_ = os.Rename(path, path+".failed")
			c.reviewRetries.clear(path)
			c.logger.Error("review-request watcher: request exceeded retry horizon, quarantined",
				slog.String("path", path), slog.String("repo", req.Repo),
				slog.Int("number", req.Number), slog.String("error", err.Error()))
			return
		}
		c.logger.Warn("review-request watcher: review failed, will retry with backoff",
			slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("error", err.Error()))
		return
	}
	// Session taint (#18987), observe only. Recorded once per review the hive
	// completed, after every gate and retry. The enforcement phases move this
	// check before the write.
	c.observeSessionTaint(ctx, req.Agent, sessiontaint.SinkRelayReview, req.Repo)
	resp.OK = true
	resp.Number = req.Number
	resp.State = state
	if commentOnlyNote != "" {
		resp.Note = commentOnlyNote
	}
	if ownPRNote != "" {
		resp.Note = ownPRNote
	}
	if sentinelBlockNote != "" {
		resp.Note = sentinelBlockNote
	}
	if reviewerNote != "" {
		resp.Note = reviewerNote
	}
	if decisionDeduped {
		resp.Note = decisionDedupedNote
	}
	if sameHeadNote != "" {
		resp.Note = sameHeadNote
	}
	if clearsReviewerChange {
		c.clearReviewerChangesRequested(ctx, owner, repoName, req.Number)
	}

	// Record where the review landed so the queue views can link to it. A
	// failure here is logged and swallowed: the review is already posted, and
	// losing its address must never turn a successful review into a retry
	// that posts it a second time.
	if created != nil {
		if err := RecordReviewLink("", req.Repo, req.Number, ReviewLink{
			URL:   created.GetHTMLURL(),
			State: state,
			// The CREATED review's commit_id, not the request's: the request
			// never sets one, so the ledger recorded every review with an
			// empty head and could not tell a re-review of the same head from
			// a review of a new one.
			HeadSHA: created.GetCommitID(),
			At:      nowFn().UTC(),
		}); err != nil {
			c.logger.Warn("review-request watcher: could not record review link",
				slog.String("repo", req.Repo), slog.Int("number", req.Number),
				slog.String("error", err.Error()))
		}
	}

	// Persist the structured verdict now that the comment is posted. The two
	// artifacts are recorded together so a verdict can never be attributed to a
	// review that never actually landed. The evidence bundle for the head
	// records the same two things (review_evidence.go).
	verdicts := c.recordReviewVerdict(ctx, verdictReq, "")
	if reviewWritten || len(verdicts) > 0 {
		c.notifyReviewAction(req, nowFn())
	}
	c.recordReviewEvidence(ctx, verdictReq, verdicts, created, nowFn())
	c.dismissOwnStaleChangeRequests(ctx, verdictReq, verdicts)
	if err := c.fileReviewBacklog(ctx, verdictReq, nowFn().UTC(), created); err != nil {
		c.logger.Warn("review-request watcher: could not file out-of-scope backlog",
			slog.String("repo", req.Repo), slog.Int("number", req.Number),
			slog.String("error", err.Error()))
	}

	c.recordWriteAudit(AuditActionPRReviewed, meta,
		WriteTarget{Repo: req.Repo, Number: req.Number},
		"state", state)
	c.writeReviewResult(path, resp)
	_ = os.Remove(path)
	c.reviewRetries.clear(path)
	c.logger.Info("review-request watcher: review submitted by App bot",
		slog.String("repo", req.Repo), slog.Int("number", req.Number),
		slog.String("state", state), slog.String("agent", req.Agent))
}

func (c *Client) notifyReviewAction(req ReviewRequest, at time.Time) {
	c.notifyAgentAction(AgentAction{Agent: req.Agent, Kind: AgentActionReview, Repo: req.Repo, Number: req.Number, At: at})
}

// reviewTargetMissing reports whether GitHub answers 404 for the pull request
// itself: the number names an issue, or the PR or repository is gone or
// outside the App's reach. A 404 on the reviews endpoint alone is not enough
// (editing a deleted review answers 404 on a live PR), and any other failure
// here leaves the request to the normal retry.
func (c *Client) reviewTargetMissing(ctx context.Context, owner, repoName string, number int) bool {
	_, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:review_target_missing"), owner, repoName, number)
	return IsNotFound(err)
}

// failMissingReviewTarget quarantines a request whose target is not a pull
// request, telling the agent why, instead of retrying it to the horizon.
func (c *Client) failMissingReviewTarget(path string, req ReviewRequest, err error, nowFn func() time.Time) {
	reason := fmt.Sprintf("%s#%d is not a pull request the hive can read (it may be an issue number, or the pull request or repository is gone); the review will not be retried: %v", req.Repo, req.Number, err)
	c.writeReviewResult(path, ReviewResponse{OK: false, Error: reason, At: nowFn().UTC().Format(time.RFC3339)})
	_ = os.Rename(path, path+".failed")
	c.reviewRetries.clear(path)
	c.logger.Warn("review-request watcher: review target is not a readable pull request, quarantined",
		slog.String("agent", req.Agent), slog.String("repo", req.Repo),
		slog.Int("number", req.Number), slog.String("error", err.Error()))
}

func (c *Client) denyReviewRequest(path string, req ReviewRequest, reason string, nowFn func() time.Time) {
	c.writeReviewResult(path, ReviewResponse{OK: false, Error: "authorization denied: " + reason, At: nowFn().UTC().Format(time.RFC3339)})
	_ = os.Rename(path, path+".denied")
	c.reviewRetries.clear(path)
	c.logger.Warn("review-request watcher: DENIED (policy)",
		slog.String("agent", req.Agent), slog.String("repo", req.Repo),
		slog.Int("number", req.Number), slog.String("reason", reason))
}

// handleReviewThreadRequest is the thread-scoped tail of handleOneReviewRequest
// (hivecommons/hive#7360): an in-thread reply (Event comment + ThreadID) or a
// resolveReviewThread mutation (Event resolve_thread). The request has already
// passed shape validation and the per-agent authorizer.
//
// The guard lives HERE, not in the prompt. Before touching the thread the
// watcher re-fetches it with the App token and denies when:
//   - classification.review_bots names no login (feature off → nothing is
//     ever resolvable, whatever the kick said);
//   - the id resolves to nothing, or to a thread on a different PR than the
//     request names (a stale or copy-pasted id must not act elsewhere);
//   - the thread's FIRST comment is not from a configured bot — a human's
//     conversation is never replied in or resolved by this path;
//   - the thread is already resolved;
//   - (reply only) the hive has already replied max_attempts_per_thread
//     times — the "one more attempt, then stop" ceiling is enforced even if
//     the monitor's filter is bypassed.
//
// Denials quarantine the request as .denied exactly like an authorization
// failure: they are policy verdicts, not transient errors, so they never
// retry. Forge errors on the mutation itself go through the same backoff +
// give-up horizon as a failed review.
func (c *Client) handleReviewThreadRequest(ctx context.Context, path string, req ReviewRequest, threadID string, resolve bool, nowFn func() time.Time) {
	bots := c.getReviewBots()
	if !bots.Enabled() {
		c.denyReviewRequest(path, req, "classification.review_bots is not configured; thread replies and resolution are disabled", nowFn)
		return
	}
	node, err := c.fetchReviewThreadNode(ctx, threadID)
	if err != nil {
		c.retryOrQuarantineReview(path, req, err, nowFn)
		return
	}
	switch {
	case node == nil:
		c.denyReviewRequest(path, req, "thread "+threadID+" not found", nowFn)
		return
	case node.Number != req.Number || !sameRepoRef(node.Repo, req.Repo, c.org):
		c.denyReviewRequest(path, req, fmt.Sprintf("thread %s belongs to %s#%d, not the requested PR", threadID, node.Repo, node.Number), nowFn)
		return
	case !bots.IsBot(node.FirstAuthor):
		author := node.FirstAuthor
		if author == "" {
			author = "(unknown)"
		}
		c.denyReviewRequest(path, req, "thread "+threadID+" was opened by "+author+", which is not a configured review bot; human threads are never resolved by the hive", nowFn)
		return
	case node.IsResolved:
		c.denyReviewRequest(path, req, "thread "+threadID+" is already resolved", nowFn)
		return
	case !resolve && node.HiveReplies >= bots.MaxAttempts():
		c.denyReviewRequest(path, req, fmt.Sprintf("thread %s already has %d hive replies (max_attempts_per_thread=%d); leaving it for a human", threadID, node.HiveReplies, bots.MaxAttempts()), nowFn)
		return
	}

	meta := c.attributionMeta(req.Agent)
	state := reviewStateThreadResolved
	if resolve {
		err = c.resolveReviewThread(ctx, threadID)
	} else {
		state = reviewStateThreadReplied
		body := c.relayBody(req.Agent, req.Body)
		if c.attributionTrailerOn() {
			body = AppendTrailer(body, meta)
		}
		// Same canary contract as the PR-level review body: agent-supplied
		// text posted straight to the forge.
		if leak, ok := c.scanCanaryText(req.Body, "hive-review:"+req.Repo); ok && c.canaryFailClosed {
			err = fmt.Errorf("ioscan canary leak detected: agent=%s source=%s", leak.Agent, leak.Source)
		} else {
			err = c.replyToReviewThread(ctx, threadID, body, true)
		}
	}
	if err != nil {
		c.retryOrQuarantineReview(path, req, err, nowFn)
		return
	}

	if !resolve {
		c.notifyReviewAction(req, nowFn())
	}
	c.recordWriteAudit(AuditActionPRReviewed, meta,
		WriteTarget{Repo: req.Repo, Number: req.Number},
		"state", state,
		"thread", threadID)
	c.writeReviewResult(path, ReviewResponse{OK: true, Number: req.Number, State: state, ThreadID: threadID, At: nowFn().UTC().Format(time.RFC3339)})
	_ = os.Remove(path)
	c.reviewRetries.clear(path)
	c.logger.Info("review-request watcher: review thread "+strings.TrimPrefix(state, "thread_")+" by App bot",
		slog.String("repo", req.Repo), slog.Int("number", req.Number),
		slog.String("thread", threadID), slog.String("agent", req.Agent))
}

// retryOrQuarantineReview is the shared forge-failure path: record the error
// in the result file, back off, and quarantine as .failed past the horizon.
func (c *Client) retryOrQuarantineReview(path string, req ReviewRequest, err error, nowFn func() time.Time) {
	c.writeReviewResult(path, ReviewResponse{OK: false, Error: err.Error(), At: nowFn().UTC().Format(time.RFC3339)})
	if c.reviewRetries.noteFailure(path, nowFn()) {
		_ = os.Rename(path, path+".failed")
		c.reviewRetries.clear(path)
		c.logger.Error("review-request watcher: request exceeded retry horizon, quarantined",
			slog.String("path", path), slog.String("repo", req.Repo),
			slog.Int("number", req.Number), slog.String("error", err.Error()))
		return
	}
	c.logger.Warn("review-request watcher: request failed, will retry with backoff",
		slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("error", err.Error()))
}

// sameRepoRef reports whether a thread's "owner/name" matches the request's
// repo, which may be bare ("name", resolved against org) or qualified.
func sameRepoRef(nameWithOwner, requested, org string) bool {
	nameWithOwner = strings.TrimSpace(nameWithOwner)
	requested = strings.TrimSpace(requested)
	if nameWithOwner == "" || requested == "" {
		return false
	}
	if !strings.Contains(requested, "/") {
		if org == "" {
			// No org to qualify with: match on the bare repo name only.
			_, name, _ := strings.Cut(nameWithOwner, "/")
			return strings.EqualFold(name, requested)
		}
		requested = org + "/" + requested
	}
	return strings.EqualFold(nameWithOwner, requested)
}

func (c *Client) writeReviewResult(reqPath string, resp ReviewResponse) {
	out := strings.TrimSuffix(reqPath, ".json") + ".result.json"
	if b, err := json.MarshalIndent(resp, "", "  "); err == nil {
		_ = writeRequestFile(out, b)
	}
}

// WriteReviewRequest is a helper (tests / in-process callers) to drop a
// well-formed review-request file into ReviewRequestDir.
func WriteReviewRequest(dir string, req ReviewRequest) (string, error) {
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return "", err
	}
	name := fmt.Sprintf("%s-%d.json", sanitizeAgentName(req.Agent), time.Now().UnixNano())
	path := filepath.Join(dir, name)
	if err := writeRequestFile(path, b); err != nil {
		return "", err
	}
	return path, nil
}

// appendConfidenceLine adds the derived mergeability score to a review comment
// (hivecommons/hive#8182). It is computed from the verdict file the agent
// hands over with the comment — the same reports the collector routes on — so
// the number a maintainer reads and the one in review-verdicts.json can never
// disagree. A request without a parseable verdict gets no line: the score is
// a function of the verdict, and a guess would be worse than silence. The
// line goes above the attribution trailer so it reads as part of the review.
// blockAt is review.severity.block_at, the line the aggregation judges with,
// so a low-only change request scores as one under P3 here too.
func appendConfidenceLine(body, rawReport string, set review.PerspectiveSet, blockAt string) string {
	raw := strings.TrimSpace(rawReport)
	if raw == "" {
		return body
	}
	reports, err := review.ValidateReportsFor([]byte(raw), set)
	if err != nil || len(reports) == 0 {
		return body
	}
	conf := review.ScoreConfidence(review.ScopeEffectiveReportsAt(reports, blockAt), set.Len())
	line := conf.Render()
	// A redundant PR is not bad code: name the reason instead of a 0/5.
	if of := redundantOfFromBody(body); of != "" && conf.Score < review.ConfidenceSafeFloor {
		line = "**no-op merge: duplicate of " + of + "**"
	}
	body = strings.TrimRight(body, "\n")
	if body == "" {
		return line
	}
	return body + "\n\n" + line
}

// redundantOfFromBody reads the PR a review marked as already containing this
// change (`<!-- hive-redundant-of: #334 -->`), or "" when it did not.
func redundantOfFromBody(body string) string {
	return hiddenMarkerValue(body, reviewRedundantOfMarker)
}

// leadWithDecisionQuestion renders the question carried by the
// `<!-- hive-decision-question: ... -->` marker as visible text at the top of
// the comment (hivecommons/hive#13116). GitHub hides the marker, which stays
// untouched for machine parsing.
func leadWithDecisionQuestion(body string) string {
	question := decisionQuestionFromBody(body)
	if question == "" || strings.Contains(body, "**Decision needed:** "+question) {
		return body
	}
	return "**Decision needed:** " + question + "\n\n" + body
}

// malformedVerdictRefusal is the result an agent reads when its --verdict-file
// does not validate. It carries the validator's exact complaint and a complete
// example object, because the agent that produced the bad shape is the one
// that has to fix it, in this kick, from this message alone.
func malformedVerdictRefusal(err error) string {
	return "verdict rejected, nothing posted: " + err.Error() +
		". Fix the JSON and resubmit the same comment with it. One object per perspective, or an array of them, shaped exactly like: " +
		review.VerdictSchemaExample + ". " + review.VerdictListItemShapes + "."
}

// perHeadReviewRefusal returns a denial reason when the PR's current head has
// already received the maximum number of hive reviews, or "" to proceed. It
// reads the head from GitHub (one GET) rather than trusting the verdict's
// head_sha, which the agent writes. A failed GET or an unreadable ledger
// proceeds: this is a backstop against a loop, not the primary gate, and a
// GitHub blip must not turn into a lost review.
func (c *Client) perHeadReviewRefusal(ctx context.Context, req ReviewRequest) string {
	limit := c.maxReviewsPerHead()
	if limit <= 0 {
		return ""
	}
	links, err := LoadReviewLinks("")
	if err != nil {
		return ""
	}
	link, ok := links[ReviewLinkKey(req.Repo, req.Number)]
	if !ok || link.HeadSHA == "" || link.HeadCount < limit {
		return ""
	}
	owner, repoName := c.splitRepo(req.Repo)
	pr, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:review_request_watcher"), owner, repoName, req.Number)
	if err != nil || pr.GetHead().GetSHA() == "" {
		return ""
	}
	if !strings.EqualFold(pr.GetHead().GetSHA(), link.HeadSHA) {
		return ""
	}
	return fmt.Sprintf("head %s of %s#%d already carries %d hive review(s) (limit %d): %s — pass --revise to update the existing review, --thread to reply in it, or wait for the author to push",
		link.HeadSHA[:min(7, len(link.HeadSHA))], req.Repo, req.Number, link.HeadCount, limit, link.URL)
}

// maxReviewsPerHead is how many top-level hive reviews one head may receive:
// the operator's review.max_reviews_per_head when set, else 1 in combined
// mode (one session, one comment) and one per perspective otherwise.
func (c *Client) maxReviewsPerHead() int {
	if c.maxReviewsPerHeadFn != nil {
		if n := c.maxReviewsPerHeadFn(); n != 0 {
			return n
		}
	}
	if c.combinedPerspectivesFn != nil && c.combinedPerspectivesFn() {
		return 1
	}
	if c.notificationsQuiet() {
		// One review submission per head, whatever the perspective count:
		// later perspectives' findings join it through the status comment.
		return 1
	}
	return c.perspectives.Len()
}

// unreadableReviewNotPostedNote is the result note for a review the watcher
// did not post because the reviewer could not read the head
// (hivecommons/hive#22721).
const unreadableReviewNotPostedNote = "review not posted: the reviewer could not read this head (rate limit or the agent's GitHub cap), so it is no verdict; the perspective is asked again after review.pending_ttl"

// sameHeadStricterVerdictNote is the result note for a review the watcher
// did not post because a stricter verdict on the head stands.
const sameHeadStricterVerdictNote = "review not posted: a stricter verdict on this head stands, and only a re-review the hive asks for after it, or a new head, replaces it"

// sameHeadStricterVerdictCommentNote is the result note for a review the
// watcher posted as a COMMENT carrying only the accepted perspectives'
// findings, because a stricter verdict on the head stands for the others.
const sameHeadStricterVerdictCommentNote = "posted as COMMENT: a stricter verdict on this head stands for some perspectives; the review carries the others' findings"

// reviewNoFindingsSuppressedNote is the result-file note for a clean
// acknowledgement the quiet mode recorded instead of submitting.
const reviewNoFindingsSuppressedNote = "comment suppressed: no-findings acknowledgement recorded as a verdict (github.notifications.mode: quiet)"

// reviewNoFindingsSection renders a suppressed clean review for the status
// comment: the verdict on its own line, the reviewer's reasoning folded.
func reviewNoFindingsSection(req ReviewRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Reviewed** by `%s` — no findings.", strings.TrimSpace(req.Agent))
	body := strings.TrimSpace(req.Body)
	if body != "" && !review.NoFindingsAcknowledgement(body) {
		b.WriteString("\n\n<details><summary>Reviewer notes</summary>\n\n")
		b.WriteString(NeutralizeSlashCommands(body))
		b.WriteString("\n\n</details>")
	}
	return b.String()
}

// sameHeadFindingsSection renders, for the status comment, the accepted
// perspectives' findings of a review the watcher did not post because a
// stricter verdict on the head stands (sameHeadAcceptedFindingsBody).
func sameHeadFindingsSection(agent, body string) string {
	return fmt.Sprintf("**Review findings** from `%s` (folded here because a stricter verdict on this head stands):\n\n%s", strings.TrimSpace(agent), strings.TrimSpace(body))
}

// reviewFindingsSection renders a perspective's findings for the status
// comment: who found them, then the body as written.
func reviewFindingsSection(req ReviewRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Review findings** from `%s`", strings.TrimSpace(req.Agent))
	b.WriteString(" (folded here because this head already carries its hive review):\n\n")
	b.WriteString(NeutralizeSlashCommands(foldInlineComments(strings.TrimSpace(req.Body), req.Comments)))
	return b.String()
}

// IsResolveThreadEvent is isResolveThreadEvent for the relays outside this
// package (the forge request relay, hivecommons/hive#22074).
func IsResolveThreadEvent(event string) bool {
	return isResolveThreadEvent(event)
}
