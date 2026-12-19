package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/prosefilter"
)

// The forge relay's review queue (hivecommons/hive#20292, #22074).
//
// A reviewer on a forge-only hive records its verdict with a record_verdict
// review request, which writes nothing to the forge: the verdict lands in
// the report dir review.Collect reads, and the eval cycle aggregates it into
// the [hive-reviewed: ...] annotation. Without it the reviewer could never
// say it had judged a PR, so the same PR came back on every kick.
//
// record_verdict is served by the GitHub review watcher's own code
// (github.Client.ServeRecordVerdict) on a client with no GitHub REST client,
// whose PR reads go through the repo's forge (forgeReviewedPRReader). Every
// admission check of the GitHub path holds: the review authorizer on the
// request file's owning UID, the lane write allowlist, the repo pause,
// review.require_labels, the verdict's repo and number, the dispatch binding
// and the advisory rule. The repo must also pass the forge relay's
// repoRefusal, as every other request kind here does.
//
// The review events that post to the forge (approve, request_changes,
// comment and a comment with thread_id, a thread reply) are served through
// the repo's forge adapter with the same admission (#22074): the authorizer
// and allowlist, repoRefusal, review.require_labels over a forge PR read,
// and the verdict admission's dispatch binding, advisory rule and author
// rule (github.Client.AuthorizeReviewPosting). A review that posts also
// records the verdict it carried, so the two artifacts land together as on
// GitHub. resolve_thread reads GitHub's thread nodes and is answered with a
// policy reason instead (#22074).
//
// A sandboxed reviewer's requests arrive through its sandbox review spool
// (#20308) and are served by the same handler, after the GitHub watcher's
// spool code has checked the manifest and the request's MAC.

// forgeReviewedPRReader reads the reviewed PR through the repo's forge read
// adapter (forge.ReadAPI.PullView) for the verdict writer.
type forgeReviewedPRReader struct {
	cfg func() *config.Config
}

func (r forgeReviewedPRReader) ReviewedPR(ctx context.Context, repo string, number int) (github.ReviewedPR, error) {
	cfg := r.cfg()
	if cfg == nil {
		return github.ReviewedPR{}, errors.New("reviewed PR: no config")
	}
	canonical := canonicalManagedRepo(cfg, repo)
	if canonical == "" {
		return github.ReviewedPR{}, fmt.Errorf("reviewed PR: repo %q is not managed by this hive", repo)
	}
	api, err := forgeReadAPIForRepo(cfg, canonical)
	if err != nil {
		return github.ReviewedPR{}, err
	}
	pv, err := api.PullView(ctx, canonical, number)
	if err != nil {
		return github.ReviewedPR{}, err
	}
	return github.ReviewedPR{
		HeadSHA: strings.TrimSpace(pv.HeadSHA),
		Title:   pv.Title,
		Body:    pv.Body,
		Author:  pv.Author,
		Base:    pv.Base,
		Labels:  pv.Labels,
	}, nil
}

// newForgeVerdictClient builds the REST-less client the review queue records
// verdicts through.
func newForgeVerdictClient(cfg func() *config.Config, logger *slog.Logger) *github.Client {
	return github.NewReviewVerdictClient(forgeReviewedPRReader{cfg: cfg}, logger)
}

// withReviewRelay turns on record_verdict on the review queue with authz,
// the manager's review authorizer, and wake, told when a verdict bound to a
// review dispatch is recorded. A relay without it denies every verdict
// (fail closed).
func (r *forgeRequestRelay) withReviewRelay(authz github.ReviewRequestAuthorizer, wake github.ReviewVerdictHook) *forgeRequestRelay {
	r.reviewAuthz = authz
	r.verdicts.SetReviewVerdictHook(wake)
	return r
}

// syncForgeVerdictClient installs the review settings the verdict writer
// reads from cfg, on every request so a reload applies to the next one.
func (r *forgeRequestRelay) syncForgeVerdictClient(cfg *config.Config) {
	c := r.verdicts
	installReviewVerdictSettings(c, cfg, r.logger)
	c.SetWriteAllowlistFunc(cfg.AgentMayWrite)
	c.SetRepoPausedFunc(cfg.IsRepoPaused)
	c.SetReviewRequireLabels(func() []string { return cfg.Review.RequireLabels })
	c.SetHiveIdentity(hiveIdentity(cfg))
	if r.pushAudit != nil {
		c.SetAttributionAuditRecord(r.pushAudit)
	}
}

// handleReviewRequest serves a record_verdict review request and answers
// every other review event with a reason, so the agent stops waiting on it.
func (r *forgeRequestRelay) handleReviewRequest(ctx context.Context, path string) {
	r.handleReviewRequestAs(ctx, path, "")
}

// serveSandboxReviewSpools serves the review requests of every sandbox
// review spool (hivecommons/hive#20308). A reviewer whose kick runs in a
// sandbox (a Podman container or a Kubernetes Job) cannot reach reviewDir;
// it writes MAC-signed requests into a spool in its workspace instead. The
// GitHub review watcher's spool code verifies the manifest and the MAC,
// stages and mirrors (github.Client.ServeSandboxSpools); each staged review
// request is then served exactly as one in reviewDir, attributed to the
// manifest's agent.
func (r *forgeRequestRelay) serveSandboxReviewSpools(ctx context.Context) {
	if r.verdicts == nil {
		return
	}
	r.verdicts.ServeSandboxSpools(ctx, r.now, r.handleReviewRequestAs)
}

// handleReviewRequestAs serves one review request. spoolAgent, when set, is
// the agent a sandbox spool's manifest names: it replaces the request's own
// agent field, and the authorizer gets fileUID 0 because a staged file is
// owned by hive and its UID proves nothing (the MAC checked at ingest is the
// proof), as on the GitHub review watcher.
func (r *forgeRequestRelay) handleReviewRequestAs(ctx context.Context, path, spoolAgent string) {
	var req github.ReviewRequest
	fail := func(msg string) {
		writeRelayResult(path, github.ReviewResponse{OK: false, Number: req.Number, Error: msg, At: r.stamp()})
	}
	if !r.readRequest(path, &req, fail) {
		return
	}
	fileUID := github.RequestFileOwnerUID(path)
	if spoolAgent != "" {
		req.Agent, fileUID = spoolAgent, 0
	}
	if !strings.EqualFold(strings.TrimSpace(req.Event), github.ReviewEventRecordVerdict) {
		r.serveForgeReviewPosting(ctx, path, req, fileUID)
		return
	}
	cfg := r.cfg()
	if reason := repoRefusal(cfg, req.Agent, req.Repo); reason != "" {
		fail("review repo rejected: " + reason)
		r.settle(path, ".rejected", false)
		return
	}
	r.syncForgeVerdictClient(cfg)
	out := r.verdicts.ServeRecordVerdict(ctx, req, fileUID, r.reviewAuthz, r.now())
	writeRelayResult(path, out.Response)
	r.settle(path, out.Suffix, out.Retry)
	if !out.Response.OK {
		r.logger.Warn("forge request relay: verdict request refused", "agent", req.Agent, "repo", req.Repo, "number", req.Number, "error", out.Response.Error)
	}
}

// forgeReviewThreadCommentReads bounds the per-review comment reads of a
// thread-reply target lookup, as the read relay's reviews view does
// (forgeReadMaxReviewCommentReads).
const forgeReviewThreadCommentReads = 30

// serveForgeReviewPosting serves the review events that post to the forge:
// approve, request_changes, comment, and a comment with thread_id (an
// in-thread reply). The admission is the record_verdict path's
// (ServeRecordVerdict) with the posting half added: shape, the review
// authorizer on the request file's owning UID, the lane write allowlist,
// repoRefusal, review.require_labels over a forge PR read, and the verdict
// admission's repo-and-number match, dispatch binding, advisory rule and
// author rule (AuthorizeReviewPosting). The contributor guard then downgrades
// an approve or request-changes on a change request the relay did not open to
// a comment (#9590). The post goes through the repo's forge adapter, and a
// request that carried a verdict report records it after the post, so the
// review and the verdict land together as on GitHub
// (hivecommons/hive#22074).
func (r *forgeRequestRelay) serveForgeReviewPosting(ctx context.Context, path string, req github.ReviewRequest, fileUID int) {
	fail := func(msg string) {
		writeRelayResult(path, github.ReviewResponse{OK: false, Number: req.Number, Error: msg, At: r.stamp()})
	}
	// The verdict client's settings (perspectives, reviewer lanes, require
	// labels) are installed before anything reads them, as the record_verdict
	// path does with its own sync.
	r.syncForgeVerdictClient(r.cfg())
	apiEvent, state, okEvent := github.ReviewEventToAPI(req.Event)
	threadID := strings.TrimSpace(req.ThreadID)
	threadReply := okEvent && apiEvent == "COMMENT" && threadID != ""
	// Shape first, as on the GitHub review watcher: a hopeless request never
	// retries, and never reaches authorization.
	var shapeErr string
	switch {
	case strings.TrimSpace(req.Repo) == "" || req.Number <= 0:
		shapeErr = "review request requires repo and number"
	case github.IsResolveThreadEvent(req.Event):
		// Not a shape error: a policy refusal, below, so the agent reads why
		// rather than a malformed-request verdict.
	case !okEvent:
		shapeErr = "review request event must be approve|request_changes|comment|record_verdict"
	case okEvent && threadID != "" && apiEvent != "COMMENT":
		shapeErr = "thread_id is only valid with event comment (reply)"
	case okEvent && apiEvent != "APPROVE" && strings.TrimSpace(req.Body) == "":
		shapeErr = "review request body is required for request_changes/comment"
	case len(req.Comments) > 0 && threadID != "":
		shapeErr = "inline comments are only valid on a PR-level review (approve|request_changes|comment)"
	case len(req.Comments) > 0 && github.InlineCommentsShapeError(req.Comments) != "":
		shapeErr = github.InlineCommentsShapeError(req.Comments)
	case strings.TrimSpace(req.Body) != "":
		// A finding whose evidence is text a secret scrubber already masked
		// is wrong by construction, on any forge (#8067).
		shapeErr = github.RedactedQuoteRefusal(req.Body)
	}
	if shapeErr == "" && strings.TrimSpace(req.Report) != "" {
		// The report is recorded with the review, so it must validate before
		// anything is posted, exactly as record_verdict demands.
		if err := r.verdicts.ValidateReviewReports(strings.TrimSpace(req.Report)); err != nil {
			shapeErr = "verdict rejected, nothing posted: " + err.Error() +
				". Fix the JSON and resubmit the same review with it."
		}
	}
	if shapeErr != "" {
		fail(shapeErr)
		r.settle(path, ".bad", false)
		r.logger.Warn("forge request relay: malformed review request quarantined", "agent", req.Agent, "repo", req.Repo, "number", req.Number, "reason", shapeErr)
		return
	}
	if github.IsResolveThreadEvent(req.Event) {
		fail(forgeRelayThreadUnsupported)
		r.settle(path, ".rejected", false)
		r.logger.Warn("forge request relay: review request REJECTED (thread resolution is not served on a forge-only hive)", "agent", req.Agent, "repo", req.Repo, "number", req.Number)
		return
	}
	deny := func(reason string) {
		fail("authorization denied: " + reason)
		r.settle(path, ".denied", false)
		r.logger.Warn("forge request relay: review request DENIED (policy)", "agent", req.Agent, "repo", req.Repo, "number", req.Number, "reason", reason)
	}
	reject := func(reason string) {
		fail("review rejected: " + reason)
		r.settle(path, ".rejected", false)
		r.logger.Warn("forge request relay: review REJECTED", "agent", req.Agent, "repo", req.Repo, "number", req.Number, "reason", reason)
	}
	if r.reviewAuthz == nil {
		deny("no authorizer configured (fail closed)")
		return
	}
	if err := r.reviewAuthz(req.Agent, fileUID); err != nil {
		deny(err.Error())
		return
	}
	cfg := r.cfg()
	if !cfg.AgentMayWrite(req.Agent, github.WriteOpReview) {
		deny(github.WriteAllowlistReason(req.Agent, github.WriteOpReview))
		return
	}
	if reason := repoRefusal(cfg, req.Agent, req.Repo); reason != "" {
		reject(reason)
		return
	}
	r.syncForgeVerdictClient(cfg)
	// review.require_labels over a fresh PR read, as on GitHub: a PR the gate
	// does not admit is refused whatever the event.
	if admitted, err := r.verdicts.ReviewLabelGateAdmits(ctx, req.Repo, req.Number); err != nil {
		fail("review.require_labels: could not read PR labels: " + err.Error())
		r.settle(path, "", true)
		return
	} else if !admitted {
		if r.pushAudit != nil {
			r.pushAudit(github.ReviewLabelGateRefusedAuditRecord(req.Agent, req.Repo, req.Number, strings.TrimSpace(req.Event), cfg.Review.RequireLabels))
		}
		deny(config.ReviewRequireLabelsSkipReason + " (" + strings.Join(cfg.Review.RequireLabels, ", ") + ")")
		return
	}
	// The dispatch binding, the advisory rule and the author rule, over the
	// same state record_verdict admits from.
	refusal, aerr := r.verdicts.AuthorizeReviewPosting(ctx, req)
	if aerr != nil {
		fail("review admission could not be read: " + aerr.Error())
		r.settle(path, "", true)
		return
	}
	if refusal != "" {
		deny(refusal)
		return
	}
	// The contributor guard (hivecommons/hive#9590), over the relay's own
	// record where GitHub reads authorship: the hive reviews everyone's work
	// but adjudicates only its own, so an approve or request-changes aimed at
	// a change request this relay did not open (a person's) is posted as a
	// comment, with a note, exactly as the GitHub review watcher downgrades
	// one. A repo that set review_event: request_changes is not ported: its
	// blocking verdict is chosen from a validated report on GitHub.
	downgradeNote := ""
	if apiEvent == "APPROVE" || apiEvent == "REQUEST_CHANGES" {
		opened, oerr := forgeOpenedChangeRequestByNumber(r.openedPath, forgeOpenedKey(cfg, req.Repo, req.Number, ""))
		if oerr != nil {
			fail("reading the hive's change request record: " + oerr.Error())
			r.settle(path, "", true)
			return
		}
		if !opened {
			downgradeNote = apiEvent + " downgraded to COMMENT: the hive adjudicates only the pull requests it opened itself; leave the verdict on a person's pull request to its maintainer"
			apiEvent, state, _ = github.ReviewEventToAPI("comment")
		}
	}
	sanitize := func(text string) string {
		return github.NeutralizeSlashCommands(prosefilter.StripAgentAttribution(prosefilter.Sanitize(text)))
	}
	body := sanitize(req.Body)
	// Inline comments ride the one review call as line-anchored threads
	// (hivecommons/hive#25490), sanitized like the body: the adapter pins
	// them to the head it reads, so a line the diff cannot anchor fails
	// visibly, and a refusal is retried below with every comment folded
	// into the body - the same fold the GitHub watcher applies. The Gitea
	// family has no range comments, so a range anchors on its last line.
	var inline []forge.ReviewInlineComment
	for _, rc := range req.Comments {
		inline = append(inline, forge.ReviewInlineComment{Path: rc.Path, Line: rc.Line, Side: rc.Side, Body: sanitize(rc.Body)})
	}
	if downgradeNote != "" {
		// A comment the forge will accept: a downgraded approve may have had
		// no body of its own.
		body = github.ContributorCommentBody(body)
	}
	w, err := forgeRelayWriterForRepo(cfg, req.Repo)
	if err != nil {
		reject("forge unavailable: " + err.Error())
		return
	}
	poster, ok := w.(forge.ReviewPoster)
	if !ok {
		reject(fmt.Sprintf("review unavailable: the %s adapter cannot post reviews", cfg.ForgeKindForRepo(req.Repo)))
		return
	}
	if threadReply {
		commentID, perr := strconv.ParseInt(threadID, 10, 64)
		if perr != nil {
			reject(fmt.Sprintf("thread_id %q is not a forge review comment id; read the thread's comment ids with `hive-gh pr reviews`", threadID))
			return
		}
		// The reply target must be a review comment of this change request,
		// and a thread the hive itself opened: a person's conversation is
		// never replied in by this path, as the GitHub thread guard requires.
		hiveThread, terr := r.forgeReviewThreadBelongsToHive(ctx, cfg, req, commentID)
		if terr != nil {
			fail("reading the review thread: " + terr.Error())
			r.settle(path, "", true)
			return
		}
		if !hiveThread {
			reject(fmt.Sprintf("thread comment %d is not one of this hive's review comments on %s#%d; human threads are never replied in by this path", commentID, req.Repo, req.Number))
			return
		}
		err = poster.ReplyToChangeRequestReviewComment(ctx, req.Repo, req.Number, commentID, body) // writeback:solicited the agent's own review request
	} else {
		var event forge.ReviewEvent
		switch apiEvent {
		case "APPROVE":
			event = forge.ReviewEventApprove
		case "REQUEST_CHANGES":
			event = forge.ReviewEventRequestChanges
		default:
			event = forge.ReviewEventComment
		}
		// The event the post actually carries, so a later fallback retries
		// with the same verdict and not one the forge already refused.
		postedEvent := event
		err = poster.PostChangeRequestReview(ctx, req.Repo, req.Number, event, body, inline...) // writeback:solicited the agent's own review request
		if err != nil {
			// The forge refuses an approve or request-changes on the hive's own
			// pull request (the relay opens and reviews as the same user), the
			// same 422 GitHub gives the App on its own PR (#15666): post the same
			// text once more as a COMMENT review so the verdict still lands on
			// the change request, and say so.
			if (apiEvent == "APPROVE" || apiEvent == "REQUEST_CHANGES") && forgeOwnReviewRefusal(err) {
				body = github.ContributorCommentBody(body)
				postedEvent = forge.ReviewEventComment
				if cerr := poster.PostChangeRequestReview(ctx, req.Repo, req.Number, postedEvent, body, inline...); cerr == nil { // writeback:solicited the agent's own review request
					downgradeNote = apiEvent + " downgraded to COMMENT: the forge refuses a review on the hive's own pull request"
					err = nil
				}
			}
			// The forge refused a line the inline comments anchor to (a stale
			// head, a line outside the diff): submit once more with every
			// comment folded into the summary body, exactly as the GitHub
			// watcher resubmits on its own anchor refusal, so the findings
			// still land as one review.
			if err != nil && len(inline) > 0 && forge.IsInlineAnchorRefusal(err) {
				if cerr := poster.PostChangeRequestReview(ctx, req.Repo, req.Number, postedEvent, github.FoldInlineComments(body, req.Comments)); cerr == nil { // writeback:solicited the agent's own review request
					if downgradeNote != "" {
						downgradeNote += "\n"
					}
					downgradeNote += "inline comments folded into the review body: the forge refused a line anchor"
					err = nil
				}
			}
		}
	}
	if err != nil {
		fail(err.Error())
		if isPermanentForgeRefusal(err) {
			r.settle(path, ".rejected", false)
			return
		}
		r.settle(path, "", true)
		r.logger.Warn("forge request relay: review failed, will retry", "agent", req.Agent, "repo", req.Repo, "number", req.Number, "error", err.Error())
		return
	}
	if threadReply {
		state = "thread_replied"
	}
	if r.reviewAction != nil {
		r.reviewAction(github.AgentAction{Agent: req.Agent, Kind: github.AgentActionReview, At: r.now()})
	}
	// The verdict a posted review carried is recorded with it, after the
	// post, as on GitHub; a failure inside the writer is swallowed there
	// because the review is already posted.
	r.verdicts.RecordAdmittedReviewVerdict(ctx, req, r.now())
	if r.pushAudit != nil {
		r.pushAudit(github.AgentPRReviewedAuditRecord(req.Agent, req.Repo, req.Number, state))
	}
	writeRelayResult(path, github.ReviewResponse{OK: true, Number: req.Number, State: state, ThreadID: threadID, Note: downgradeNote, At: r.stamp()})
	r.settle(path, "", false)
	r.logger.Info("forge request relay: review posted", "agent", req.Agent, "repo", req.Repo, "number", req.Number, "state", state)
}

// forgeOwnReviewRefusal reports whether err is the forge's refusal to let
// the requesting account approve or request changes on its own pull request
// (Gitea and Forgejo answer 422 "approve your own pull is not allowed" and
// "reject your own pull is not allowed"). The relay opens and reviews change
// requests as the same user, so this is the forge's counterpart of the 422
// GitHub gives the App on its own pull requests.
func forgeOwnReviewRefusal(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "approve your own pull") || strings.Contains(msg, "reject your own pull")
}

// forgeReviewThreadBelongsToHive reports whether commentID names a review
// comment of req's change request whose author is one of the hive's own forge
// identities. It fails closed on a read the adapter cannot serve.
func (r *forgeRequestRelay) forgeReviewThreadBelongsToHive(ctx context.Context, cfg *config.Config, req github.ReviewRequest, commentID int64) (bool, error) {
	api, err := forgeReadAPIForRepo(cfg, req.Repo)
	if err != nil {
		return false, err
	}
	reviews, err := api.PullReviews(ctx, req.Repo, req.Number, forgeReviewThreadCommentReads)
	if err != nil {
		return false, err
	}
	hive := forgeHiveCommitIdentities(cfg)
	if cfg.Forgejo.Login != "" {
		hive.Logins = append(hive.Logins, cfg.Forgejo.Login)
	}
	isHive := func(login string) bool {
		login = strings.TrimSpace(login)
		return login != "" && slices.ContainsFunc(hive.Logins, func(l string) bool { return strings.EqualFold(l, login) })
	}
	for _, rv := range reviews {
		for _, c := range rv.Comments {
			if c.ID != commentID {
				continue
			}
			return isHive(c.Author), nil
		}
	}
	return false, nil
}
