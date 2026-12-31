package github

import (
	"context"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"time"
)

// A recommendation recorded through the review-request drop box
// (hivecommons/hive#28818).
//
// The hive's own (in-pod) adjudicator cannot use POST
// /api/contribute/role-work/recommendation: that route takes a recommendation
// only from an external worker with a verified login. An in-pod adjudicator
// has none, so a hive without an external adjudicator would get no
// recommendations at all. This file gives the drop box the same shape a review
// has: `hive-review <number> --repo <owner/repo> --recommendation-file <json>`
// writes a request file with event "recommendation", and the watcher hands it
// to the relay the dashboard installed.
//
// Who recommended is taken from the file's owner, never from the text: the
// request names its agent and the file's owning UID proves it, exactly as for
// a review (AuthorizeReviewRequest). A sandbox spool's manifest names the
// agent instead, as for every spooled kind. The payload carries no identity
// field at all.
//
// A recommendation writes nothing to the forge — no label, no comment, no
// push — so the lane write allowlist and repo pause do not apply; the
// dashboard's relay runs the same fact check and the same store the worker
// route uses, and its answer names every fact that refused an approval.

// ReviewEventRecommendation is the ReviewRequest.Event that carries an
// adjudicator's recommendation on an item that asks a person.
const ReviewEventRecommendation = "recommendation"

func isRecommendationEvent(event string) bool {
	return strings.EqualFold(strings.TrimSpace(event), ReviewEventRecommendation)
}

// RecommendationRequest is the payload of event "recommendation": what the
// adjudicator recommends on the item the request's repo and number name. The
// recommendation's own identity is not in it — see the file comment.
type RecommendationRequest struct {
	// Type is "change" or "issue".
	Type string `json:"type"`
	// Recommendation is approve, send-back, hold, close or needs-owner.
	Recommendation string `json:"recommendation"`
	// Reason is one or two plain sentences.
	Reason string `json:"reason"`
	// Note is the text to send with a send-back.
	Note string `json:"note,omitempty"`
	// Checked lists what the adjudicator says it looked at.
	Checked []string `json:"checked,omitempty"`
	// Revision is what was judged: the commit of a change, or the digest of
	// an issue's text. The kick's listing names it.
	Revision string `json:"revision"`
}

// RecommendationReceipt is the hive's answer to one recommendation request.
type RecommendationReceipt struct {
	// Recorded is true when the recommendation was stored.
	Recorded bool
	// Recommendation is what was stored, which can differ from what was
	// asked for: an approval the facts refuse is stored as needs-owner.
	Recommendation string
	// Note says what happened in one or two plain sentences: the refusal
	// when nothing was recorded, or what the fact check made of an approval.
	Note string
}

// RecommendationRelay records one recommendation. agent is the identity the
// request file's owning UID proved (or the sandbox manifest named). An error
// is transient: the watcher retries the request. A receipt with Recorded
// false is a final refusal; retrying the same request will not help.
type RecommendationRelay func(ctx context.Context, agent string, req ReviewRequest) (RecommendationReceipt, error)

// SetRecommendationRelay installs (or, with nil, removes) the relay that
// records a recommendation. nil fails closed: a request is denied with the
// reason rather than dropped.
func (c *Client) SetRecommendationRelay(relay RecommendationRelay) {
	c.recommendationMu.Lock()
	defer c.recommendationMu.Unlock()
	c.recommendationRelay = relay
}

func (c *Client) recommendationRelayFunc() RecommendationRelay {
	c.recommendationMu.RLock()
	defer c.recommendationMu.RUnlock()
	return c.recommendationRelay
}

// RecommendationRelayInstalledForTest reports whether a recommendation relay
// is installed, so the dashboard's client-swap test can assert the wiring
// survived a client adopted after an App credential rebuild, when nothing has
// called the relay yet (hivecommons/hive#28818).
func (c *Client) RecommendationRelayInstalledForTest() bool {
	return c.recommendationRelayFunc() != nil
}

// recommendationShapeError names the first thing wrong with a recommendation
// request, "" when it is well formed. These are the common mistakes, caught
// here so the agent reads the fix in its own shell's result file; the
// dashboard's relay validates the record authoritatively anyway.
func recommendationShapeError(req ReviewRequest) string {
	p := req.Recommendation
	switch {
	case strings.TrimSpace(req.Repo) == "" || req.Number <= 0:
		return "recommendation request requires repo and number"
	case p == nil:
		return "recommendation request requires its payload (--recommendation-file)"
	case strings.TrimSpace(p.Type) == "":
		return "recommendation requires type: change or issue"
	case strings.TrimSpace(p.Recommendation) == "":
		return "recommendation requires recommendation: approve, send-back, hold, close or needs-owner"
	case strings.TrimSpace(p.Reason) == "":
		return "recommendation requires its reason: one or two plain sentences"
	case strings.TrimSpace(p.Revision) == "":
		return "recommendation requires revision: the commit that was read, or the digest of the issue text that was read"
	case strings.EqualFold(strings.TrimSpace(p.Recommendation), "send-back") && strings.TrimSpace(p.Note) == "":
		return "a send-back requires note: what to send the author"
	}
	return ""
}

// handleRecommendationRequest is the recommendation tail of
// handleOneReviewRequest. The request file has been read and its agent
// attributed; fi is the post-open FileInfo of that same read, so the
// ownership proof below is taken from the inode the bytes came from; the
// staged spool case (src.agent) is exempt, hive owns those files.
// Everything else — shape, authorization, delivery, the result file —
// mirrors the review paths it sits beside.
func (c *Client) handleRecommendationRequest(ctx context.Context, path string, req ReviewRequest, src reviewRequestSource, fi fs.FileInfo, nowFn func() time.Time) {
	if shapeErr := recommendationShapeError(req); shapeErr != "" {
		c.writeReviewResult(path, ReviewResponse{OK: false, Error: shapeErr, At: nowFn().UTC().Format(time.RFC3339)})
		_ = os.Rename(path, path+".bad")
		c.reviewRetries.clear(path)
		c.logger.Warn("review-request watcher: malformed recommendation quarantined",
			slog.String("path", path), slog.String("reason", shapeErr))
		return
	}
	// Authorize: forge-resistance (the file's owning UID must be the agent
	// the request names) plus the same converse-or-push capability gate a
	// review is gated with. A nil authorizer fails closed. Which lane the
	// agent may work is the dashboard relay's question, answered there with
	// the live config. The UID comes from the FileInfo of the descriptor
	// the bytes were read from, never a fresh stat of the path: in the
	// group-write drop box a co-located process can rename its own entry
	// away and plant a symlink to a settled file between the read and a
	// re-stat, forging the record's identity (the same race a review's
	// O_NOFOLLOW open already closes at the read itself).
	fileUID := -1
	if fi != nil {
		fileUID = fileOwnerUID(fi)
	}
	if src.agent != "" {
		// A staged spool file is owned by hive; the manifest named the
		// agent and the request's MAC proved that agent's sandbox wrote it.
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
	relay := c.recommendationRelayFunc()
	if relay == nil {
		c.denyReviewRequest(path, req, "no recommendation relay configured (fail closed)", nowFn)
		return
	}
	receipt, err := relay(ctx, req.Agent, req)
	if err != nil {
		c.retryOrQuarantineReview(path, req, err, nowFn)
		return
	}
	if !receipt.Recorded {
		// A final refusal, not an authorization denial and not a transient
		// error: nothing was recorded, and the same request again will not
		// change that.
		c.writeReviewResult(path, ReviewResponse{OK: false, Error: receipt.Note, At: nowFn().UTC().Format(time.RFC3339)})
		_ = os.Rename(path, path+".denied")
		c.reviewRetries.clear(path)
		c.logger.Warn("review-request watcher: recommendation refused",
			slog.String("agent", req.Agent), slog.String("repo", req.Repo),
			slog.Int("number", req.Number), slog.String("reason", receipt.Note))
		return
	}
	c.writeReviewResult(path, ReviewResponse{OK: true, Number: req.Number, State: ReviewEventRecommendation,
		Note: receipt.Note, At: nowFn().UTC().Format(time.RFC3339)})
	_ = os.Remove(path)
	c.reviewRetries.clear(path)
	// The record is the write this path performs, so it is audited like one:
	// the same discipline record_verdict's agent_pr_reviewed entry follows
	// for a review that posts nothing (#9587, hivecommons/hive#28818).
	c.recordWriteAudit(AuditActionRecommendationRecorded, c.attributionMeta(req.Agent),
		WriteTarget{Repo: req.Repo, Number: req.Number},
		"recommendation", receipt.Recommendation)
	c.logger.Info("review-request watcher: recommendation recorded",
		slog.String("agent", req.Agent), slog.String("repo", req.Repo),
		slog.Int("number", req.Number), slog.String("recommendation", receipt.Recommendation))
}
