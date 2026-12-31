package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
)

// NewReviewVerdictClient returns a Client with no GitHub REST client, for a
// request relay on another forge that records review verdicts
// (hivecommons/hive#20292). Every PR read the verdict writer and the
// review.require_labels gate make goes through reader. Only
// ServeRecordVerdict and the setters it reads are meant for it: every other
// method either needs GitHub or does nothing.
func NewReviewVerdictClient(reader ReviewedPRReader, logger *slog.Logger) *Client {
	c := &Client{logger: logger}
	c.SetReviewedPRReader(reader)
	return c
}

// SandboxSpoolReviewHandler serves one staged review request of a sandbox
// spool for a relay with no GitHub REST client. agent is the manifest's
// agent: the request is attributed to it alone, whatever its own agent field
// says, and the staged file's owning UID proves nothing (hive wrote it), so
// the handler authorizes with fileUID 0 as the review watcher does. The
// handler writes the request's result next to it and removes or renames it.
type SandboxSpoolReviewHandler func(ctx context.Context, path, agent string)

// SandboxSpoolKindUnsupported answers a spooled issue or topic request on a
// relay that serves only the review kind.
const SandboxSpoolKindUnsupported = "this sandbox spool request kind is not served on a forge-only hive yet"

// ServeSandboxSpools drains every registered sandbox spool for a relay with
// no GitHub REST client (hivecommons/hive#20308). The manifest checks, MAC
// verification, replay guard, staging and result mirroring are the review
// watcher's own (drainSandboxSpools). Review requests go to review, step
// requests to the configured step handler, and issue and topic requests are
// answered with SandboxSpoolKindUnsupported.
func (c *Client) ServeSandboxSpools(ctx context.Context, nowFn func() time.Time, review SandboxSpoolReviewHandler) {
	if c == nil || review == nil {
		return
	}
	c.drainSandboxSpools(ctx, nowFn, func(staging string, s sandboxReviewSpool) {
		for _, path := range spoolRequestPaths(staging) {
			if ctx.Err() != nil {
				return
			}
			review(ctx, path, s.Agent)
		}
		stamp := nowFn().UTC().Format(time.RFC3339)
		for _, path := range spoolRequestPaths(stagingFor(staging, crux.SandboxSpoolKindIssue)) {
			if b, err := json.MarshalIndent(IssueResponse{OK: false, Error: SandboxSpoolKindUnsupported, At: stamp}, "", "  "); err == nil {
				_ = writeRequestFile(strings.TrimSuffix(path, ".json")+".result.json", b)
			}
			_ = os.Rename(path, path+".rejected")
		}
		for _, path := range spoolRequestPaths(stagingFor(staging, crux.SandboxSpoolKindTopic)) {
			c.finishSandboxTopicRequest(path, ".rejected", SandboxTopicResponse{Error: SandboxSpoolKindUnsupported}, nowFn)
		}
		c.processSandboxStepDir(ctx, stagingFor(staging, crux.SandboxSpoolKindStep), s.Agent, nowFn)
	})
}

// RecordVerdictOutcome is how a relay settles one record_verdict request:
// the result to write next to it, and the suffix the request is renamed
// with ("" removes it). Retry marks a transient failure the request is kept
// for, with Suffix empty.
type RecordVerdictOutcome struct {
	Response ReviewResponse
	Suffix   string
	Retry    bool
}

// ServeRecordVerdict admits and records one record_verdict request for a
// relay with no GitHub REST client. The checks are the review watcher's
// (handleOneReviewRequest) for that event, in the same order: shape and
// verdict validation, the review authorizer on the request file's owning
// UID, the lane write allowlist, the repo pause, review.require_labels, and
// then the verdict writer's own repo and number match, dispatch binding and
// advisory rule. Keep the two in step.
//
// As on GitHub, a verdict the writer discards (no dispatch and not a
// reviewer, the PR's author, no head SHA) still answers OK: the request was
// admitted, and the writer logs why nothing was recorded.
func (c *Client) ServeRecordVerdict(ctx context.Context, req ReviewRequest, fileUID int, authz ReviewRequestAuthorizer, now time.Time) RecordVerdictOutcome {
	stamp := now.UTC().Format(time.RFC3339)
	refuse := func(suffix, msg string) RecordVerdictOutcome {
		return RecordVerdictOutcome{Response: ReviewResponse{OK: false, Number: req.Number, Error: msg, At: stamp}, Suffix: suffix}
	}
	deny := func(reason string) RecordVerdictOutcome {
		c.logger.Warn("review verdict relay: DENIED (policy)",
			slog.String("agent", req.Agent), slog.String("repo", req.Repo),
			slog.Int("number", req.Number), slog.String("reason", reason))
		return refuse(".denied", "authorization denied: "+reason)
	}

	var shapeErr string
	switch {
	case !strings.EqualFold(strings.TrimSpace(req.Event), ReviewEventRecordVerdict):
		shapeErr = "this relay serves only record_verdict review requests"
	case strings.TrimSpace(req.Repo) == "" || req.Number <= 0:
		shapeErr = "review request requires repo and number"
	case strings.TrimSpace(req.Report) == "":
		shapeErr = "record_verdict requires a verdict report"
	case len(req.Comments) > 0:
		shapeErr = "inline comments are only valid on a PR-level review (approve|request_changes|comment)"
	}
	if shapeErr == "" {
		if _, err := review.ValidateReportsFor([]byte(strings.TrimSpace(req.Report)), c.perspectivesForRepo(req.Repo)); err != nil {
			shapeErr = malformedVerdictRefusal(err)
		}
	}
	if shapeErr != "" {
		return refuse(".bad", shapeErr)
	}

	if authz == nil {
		return deny("no authorizer configured (fail closed)")
	}
	if err := authz(req.Agent, fileUID); err != nil {
		return deny(err.Error())
	}
	if reason, refused := c.refuseWrite(req.Agent, WriteOpReview, req.Repo, req.Number); refused {
		return deny(reason)
	}
	if c.RepoIsPaused(req.Repo) {
		return deny(RepoPausedReason(req.Repo))
	}
	if admitted, err := c.reviewLabelGateAdmits(ctx, req.Repo, req.Number); err != nil {
		out := refuse("", "review.require_labels: could not read PR labels: "+err.Error())
		out.Retry = true
		return out
	} else if !admitted {
		c.recordWriteAudit(AuditActionReviewLabelGateRefused, c.attributionMeta(req.Agent),
			WriteTarget{Repo: req.Repo, Number: req.Number},
			"event", strings.TrimSpace(req.Event), "require_labels", strings.Join(c.reviewRequireLabels(), ","))
		return deny(config.ReviewRequireLabelsSkipReason + " (" + strings.Join(c.reviewRequireLabels(), ", ") + ")")
	}

	verdicts := c.recordReviewVerdict(ctx, req, "")
	c.recordReviewEvidence(ctx, req, verdicts, nil, now)
	if len(verdicts) > 0 {
		c.notifyReviewAction(req, now)
	}
	c.logger.Info("review verdict relay: verdict request served",
		slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("agent", req.Agent))
	return RecordVerdictOutcome{Response: ReviewResponse{OK: true, Number: req.Number, State: ReviewEventRecordVerdict, At: stamp}}
}

// AuthorizeReviewPosting admits a review event that posts to the forge
// (approve, request changes, comment, thread reply) for a relay with no
// GitHub REST client (hivecommons/hive#22074). The checks are the verdict
// writer's admission (ServeRecordVerdict) applied to a request whose output
// is a posted review, in the same spirit: a carried report's repo and number
// must match the reviewed pull request, the request must bind to a review
// dispatch row for that pull request (the requesting lane, or any lane when
// the requester is a reviewer lane), and with no row the advisory rule holds
// - a reviewer lane that is not the pull request's author, and a head SHA
// the PR reader reports. The author rule is enforced on every path: the lane
// that authored the pull request never reviews it, bound or not.
//
// refusal is a policy verdict the caller denies the request with; err is a
// transient failure the caller retries. Keep in step with ServeRecordVerdict.
func (c *Client) AuthorizeReviewPosting(ctx context.Context, req ReviewRequest) (refusal string, err error) {
	if raw := strings.TrimSpace(req.Report); raw != "" {
		reports, verr := review.ValidateReportsFor([]byte(raw), c.perspectivesForRepo(req.Repo))
		if verr != nil {
			return "the verdict report does not validate: " + verr.Error(), nil
		}
		for _, report := range reports {
			if !strings.EqualFold(strings.TrimSpace(report.Repo), strings.TrimSpace(req.Repo)) || report.Number != req.Number {
				return fmt.Sprintf("the verdict target %s#%d does not match the reviewed pull request %s#%d", strings.TrimSpace(report.Repo), report.Number, strings.TrimSpace(req.Repo), req.Number), nil
			}
		}
	}
	state, serr := review.LoadDispatchState("")
	if serr != nil && !errors.Is(serr, os.ErrNotExist) {
		return "", serr
	}
	reviewerRole := c.isReviewerAgent(req.Agent)
	authorAgent := func(rowAuthor string) string {
		if strings.TrimSpace(rowAuthor) != "" {
			return strings.TrimSpace(rowAuthor)
		}
		return auditAuthorAgentForPR(req.Repo, req.Number, reviewVerdictAuditPath, time.Now().UTC().Add(-reviewVerdictAuditLookback))
	}
	bound, refused := false, ""
	considerRow := func(rowAgent, rowAuthor string) {
		if bound {
			return
		}
		if strings.TrimSpace(rowAgent) != strings.TrimSpace(req.Agent) && !reviewerRole {
			return
		}
		bound = true
		if c.sameVerdictAuthor(authorAgent(rowAuthor), req.Agent) {
			refused = "the requesting lane authored this pull request; a reviewer may not approve, request changes or comment on its own work. Leave the review to another lane"
		}
	}
	for _, p := range state.Pending {
		if strings.EqualFold(strings.TrimSpace(p.Repo), strings.TrimSpace(req.Repo)) && p.Number == req.Number {
			considerRow(p.Agent, p.AuthorAgent)
		}
	}
	if !bound {
		cutoff := time.Now().UTC().Add(-review.RecentDispatchTTL)
		for _, r := range state.Recent {
			if !r.Confirmed.IsZero() && r.Confirmed.Before(cutoff) {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(r.Repo), strings.TrimSpace(req.Repo)) && r.Number == req.Number {
				considerRow(r.Agent, r.AuthorAgent)
			}
		}
	}
	if refused != "" {
		return refused, nil
	}
	if bound {
		return "", nil
	}
	if !reviewerRole {
		return "no review dispatch covers this pull request for this lane, and only a reviewer lane may review without one", nil
	}
	reader := c.verdictPRReader()
	if reader == nil {
		return "", ErrNoGitHubClient
	}
	pr, rerr := reader.ReviewedPR(ctx, strings.TrimSpace(req.Repo), req.Number)
	if rerr != nil {
		return "", rerr
	}
	if strings.TrimSpace(pr.HeadSHA) == "" {
		return "the pull request reports no head SHA, so the review cannot be bound to a revision", nil
	}
	if author := auditAuthorAgentForPR(req.Repo, req.Number, reviewVerdictAuditPath, time.Now().UTC().Add(-reviewVerdictAuditLookback)); c.sameVerdictAuthor(author, req.Agent) {
		return "the requesting lane authored this pull request; a reviewer may not approve, request changes or comment on its own work. Leave the review to another lane", nil
	}
	return "", nil
}

// RecordAdmittedReviewVerdict records the verdict a review event that posted
// to the forge carried, after the relay admitted and posted it, so the two
// artifacts land together as on GitHub. Failures are logged and swallowed
// inside the writer: the review is already posted, and losing the verdict
// must never turn a successful post into a retry that posts it twice.
func (c *Client) RecordAdmittedReviewVerdict(ctx context.Context, req ReviewRequest, now time.Time) {
	if strings.TrimSpace(req.Report) == "" {
		return
	}
	c.recordReviewEvidence(ctx, req, c.recordReviewVerdict(ctx, req, ""), nil, now)
}

// ValidateReviewReports validates a verdict report against the perspectives
// of the repository the report is for, for the relays outside this package
// (the forge request relay, hivecommons/hive#22074): a report that will not
// validate is refused before anything is posted, exactly as record_verdict
// demands — so it judges by the same set every in-package admission site
// does (perspectivesForRepo), not the hive-wide one: on a repo whose bound
// workflow declares its own perspectives, the hive-wide set would refuse a
// verdict that workflow dispatched (#28661).
func (c *Client) ValidateReviewReports(repo, raw string) error {
	_, err := review.ValidateReportsFor([]byte(raw), c.perspectivesForRepo(repo))
	return err
}
