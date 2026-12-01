package github

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/review"
)

// Blocking reviews on an opted-in repo (hivecommons/hive#20137).
//
// By default the review swarm's reviews all reach GitHub as COMMENT: the
// reviewer calls `hive-review --comment` and the verdict travels as the
// report. A repo that sets project.repo_policies[].review_event:
// request_changes asks the relay to make a blocking verdict look like one, so
// the PR header and merge box say "Changes requested" and a ruleset that
// requires reviews holds the merge.
//
// The relay chooses the event from the validated report, never from the
// agent's flag, and pins the review to the head it judged (commit_id). It
// never chooses APPROVE. Because GitHub does not dismiss a change request on
// push, the relay also clears its own: each change request carries a hidden
// marker naming the perspectives whose verdict blocked, and a later verdict
// on a newer head dismisses it only when that request's non-blocking reports
// cover every one of those perspectives. One perspective's approve never
// clears another perspective's block. The automerge sweep clears it when a
// trusted person approves the current head
// (automerge_request_changes_clear.go).

// SetReviewRequestChanges wires project.repo_policies[].review_event into
// the review relay. fn reports whether a repo set request_changes; it is read
// per request so a config reload applies to the next review.
func (c *Client) SetReviewRequestChanges(fn func(repo string) bool) {
	if c == nil {
		return
	}
	c.reviewRequestChangesFn = fn
}

func (c *Client) reviewRequestChangesOn(repo string) bool {
	return c != nil && c.reviewRequestChangesFn != nil && c.reviewRequestChangesFn(strings.TrimSpace(repo))
}

// isBlockingVerdict reports whether v asks the author for changes.
func isBlockingVerdict(v review.Verdict) bool {
	return v == review.VerdictChangesRequested || v == review.VerdictReject
}

// reportsHead returns the one head every report names, or "" when a report
// names none or two reports disagree. An escalation or a dismissal is only
// ever made for a head the reports agree on.
func reportsHead(reports []review.PerspectiveReport) string {
	head := ""
	for _, r := range reports {
		h := strings.ToLower(strings.TrimSpace(r.HeadSHA))
		if h == "" {
			return ""
		}
		if head == "" {
			head = h
			continue
		}
		if !sameCommit(head, h) {
			return ""
		}
	}
	return head
}

// sameCommit compares two commit ids, either of which may be abbreviated
// (at least 7 hex characters), as reviewers sometimes write them.
func sameCommit(a, b string) bool {
	a, b = strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b))
	if len(a) < 7 || len(b) < 7 {
		return false
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	return strings.HasPrefix(b, a)
}

// blockingVerdictHead returns the head a blocking verdict judged: at least
// one report is changes_requested or reject, none asks for a maintainer
// decision, and the reports agree on head_sha. "" means the review stays a
// COMMENT.
func blockingVerdictHead(reports []review.PerspectiveReport, body string) string {
	if len(reports) == 0 {
		return ""
	}
	if decision, _ := reviewDecisionRequestFromBody(body); decision {
		return ""
	}
	blocking := false
	for _, r := range reports {
		if r.DecisionRequested {
			return ""
		}
		if isBlockingVerdict(r.Verdict) {
			blocking = true
		}
	}
	if !blocking {
		return ""
	}
	return reportsHead(reports)
}

// clearingVerdictHead returns the head a verdict that clears a standing
// change request judged: every report is approve or requires_human (a
// decision request included), and they agree on head_sha. "" clears nothing:
// a blocking or incomplete verdict never dismisses anything.
func clearingVerdictHead(reports []review.PerspectiveReport) string {
	if len(reports) == 0 {
		return ""
	}
	for _, r := range reports {
		if r.Verdict != review.VerdictApprove && r.Verdict != review.VerdictRequiresHuman {
			return ""
		}
	}
	return reportsHead(reports)
}

// requestChangesPerspectivesMarker opens the hidden line a change request
// carries naming the perspectives whose verdict blocked, comma-separated:
// <!-- hive:request-changes perspectives=correctness,security -->.
const requestChangesPerspectivesMarker = "<!-- hive:request-changes perspectives="

// blockingPerspectives returns the sorted, de-duplicated perspectives whose
// report in reports is changes_requested or reject.
func blockingPerspectives(reports []review.PerspectiveReport) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range reports {
		p := strings.ToLower(strings.TrimSpace(string(r.Perspective)))
		if p == "" || !isBlockingVerdict(r.Verdict) || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// perspectiveVerdictSummary names every report's perspective with its
// verdict, sorted and de-duplicated, e.g. "correctness approve, security
// approve", so a dismissal shows each perspective's verdict rather than only
// the first report's. A report with no perspective is named "unnamed".
func perspectiveVerdictSummary(reports []review.PerspectiveReport) string {
	seen := map[string]bool{}
	var out []string
	for _, r := range reports {
		p := strings.ToLower(strings.TrimSpace(string(r.Perspective)))
		if p == "" {
			p = "unnamed"
		}
		entry := p + " " + strings.TrimSpace(string(r.Verdict))
		if seen[entry] {
			continue
		}
		seen[entry] = true
		out = append(out, entry)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// requestChangesMarker is the hidden line appended to a change request's
// body, or "" when no perspective is named.
func requestChangesMarker(perspectives []string) string {
	if len(perspectives) == 0 {
		return ""
	}
	return requestChangesPerspectivesMarker + strings.Join(perspectives, ",") + " -->"
}

// requestChangesPerspectivesFromBody reads the marker back. nil means the
// review names no perspective, and the relay then never dismisses it. The
// relay appends its marker last, so the last one is read: a marker-shaped
// line in the agent's own text above it never decides what clears it.
func requestChangesPerspectivesFromBody(body string) []string {
	i := strings.LastIndex(body, requestChangesPerspectivesMarker)
	if i < 0 {
		return nil
	}
	rest := body[i+len(requestChangesPerspectivesMarker):]
	list, _, ok := strings.Cut(rest, "-->")
	if !ok {
		return nil
	}
	var out []string
	for _, p := range strings.Split(list, ",") {
		if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// requestChangesCommit decides whether a PR-level review request is posted
// as REQUEST_CHANGES on an opted-in repo. It returns the PR's current head
// (the review's commit_id) when the request's validated report is a blocking
// verdict on that head, with the perspectives that blocked, or "" to leave
// the event as it is. A verdict on a stale head stays a COMMENT: blocking the
// new head on findings about an old one is the next review's call. A failed
// PR read stays a COMMENT too.
func (c *Client) requestChangesCommit(ctx context.Context, req ReviewRequest, apiEvent string) (string, []string) {
	if apiEvent != "COMMENT" && apiEvent != "REQUEST_CHANGES" {
		return "", nil
	}
	if !c.reviewRequestChangesOn(req.Repo) || c.client == nil || strings.TrimSpace(req.Report) == "" {
		return "", nil
	}
	reports, err := review.ValidateReportsFor([]byte(strings.TrimSpace(req.Report)), c.perspectives)
	if err != nil {
		return "", nil
	}
	if !c.verdictReportsAuthorized(ctx, req, reports) {
		return "", nil
	}
	head := blockingVerdictHead(reports, req.Body)
	perspectives := blockingPerspectives(reports)
	if head == "" || len(perspectives) == 0 {
		return "", nil
	}
	owner, repoName := c.splitRepo(req.Repo)
	pr, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:review_request_changes"), owner, repoName, req.Number)
	if err != nil {
		c.logger.Warn("review-request watcher: could not read PR head for a request-changes review; posting a COMMENT",
			slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("error", err.Error()))
		return "", nil
	}
	current := strings.TrimSpace(pr.GetHead().GetSHA())
	if current == "" || !sameCommit(head, current) {
		return "", nil
	}
	return current, perspectives
}

// verdictReportsAuthorized reports whether every report is a swarm verdict
// the relay would record for req: it names the reviewed PR and binds to a
// dispatch row, or comes from a reviewer-role agent as an advisory verdict,
// and is not the author judging their own work (verdictDispatchAuthorizedAt,
// the same check writeOneVerdict applies). Only such a verdict lifts the
// COMMENT-only guard (#9608): a well-formed report any other agent attached
// stays a COMMENT.
func (c *Client) verdictReportsAuthorized(ctx context.Context, req ReviewRequest, reports []review.PerspectiveReport) bool {
	if len(reports) == 0 {
		return false
	}
	for _, r := range reports {
		if !strings.EqualFold(strings.TrimSpace(r.Repo), strings.TrimSpace(req.Repo)) || r.Number != req.Number {
			return false
		}
		if !c.verdictDispatchAuthorizedAt(ctx, r, req, nil).OK {
			return false
		}
	}
	return true
}

// clearsPerspectives reports whether the clearing reports re-judged every
// perspective that raised a change request. A change request with no marker
// (raised before the marker existed, or edited) is never cleared here: only
// a trusted person's approval clears it.
func clearsPerspectives(reports []review.PerspectiveReport, raised []string) bool {
	if len(raised) == 0 {
		return false
	}
	judged := map[string]bool{}
	for _, r := range reports {
		judged[strings.ToLower(strings.TrimSpace(string(r.Perspective)))] = true
	}
	for _, p := range raised {
		if !judged[p] {
			return false
		}
	}
	return true
}

// hiveChangeRequestDismisser returns the client that dismisses a change
// request posted by login, when login is one of the identities the relay
// posts reviews as: the reviewer App when one is installed (#20562, the
// identity reviewPoster picks), or the author App (every change request
// raised before a reviewer identity was installed). ok is false for any
// other login: the relay never dismisses a review it did not write.
func (c *Client) hiveChangeRequestDismisser(login string) (*gh.Client, bool) {
	login = strings.TrimSpace(login)
	if login == "" {
		return nil, false
	}
	if cl, reviewer, ok := c.postingReviewer(); ok && strings.EqualFold(login, reviewer) {
		return cl, true
	}
	if app := strings.TrimSpace(c.appBotLogin); app != "" && strings.EqualFold(login, app) && c.client != nil {
		return c.client, true
	}
	return nil, false
}

// DismissHiveChangeRequest dismisses review reviewID on owner/repo#number,
// posted by author, through the identity that posted it: the reviewer App
// client for the reviewer's own change request, the author App client for
// the author App's. It refuses any other author. The automerge sweep's
// trusted-approval clear calls it (hivecommons/hive#20137).
func (c *Client) DismissHiveChangeRequest(ctx context.Context, owner, repo string, number int, reviewID int64, author, message string) error {
	if c == nil {
		return fmt.Errorf("no GitHub client")
	}
	cl, ok := c.hiveChangeRequestDismisser(author)
	if !ok {
		return fmt.Errorf("review %d by %q is not the hive's own", reviewID, author)
	}
	_, _, err := cl.PullRequests.DismissReview(WithRESTCaller(ctx, "hive:review_request_changes"), owner, repo, number, reviewID,
		&gh.PullRequestReviewDismissalRequest{Message: gh.Ptr(message)})
	return err
}

// ReviewerBotLogin returns the reviewer App's bot login when reviews are
// posted as the reviewer App, or "" when the relay posts as the author App.
// The automerge sweep reads it to recognise the reviewer's change requests
// as the hive's own.
func (c *Client) ReviewerBotLogin() string {
	_, login, ok := c.postingReviewer()
	if !ok {
		return ""
	}
	return login
}

// dismissOwnStaleChangeRequests clears the hive's standing CHANGES_REQUESTED
// reviews on an opted-in repo once a verdict on the PR's current head does
// not block. The hive's own are those of the identity the relay posts with
// (the reviewer App when installed) and the author App's earlier ones, each
// dismissed through the identity that posted it. Only reviews on another
// (older) head are dismissed, and only those whose marker names perspectives
// this request's reports all re-judged: an approve from one perspective
// leaves another perspective's change request standing until that
// perspective clears it too. Because only a login's latest review counts,
// one identity's change requests are dismissed together, once every one of
// them is clearable, never one at a time. Every failure is logged and swallowed: the
// verdict is already recorded, and a dismissal the relay could not make is
// retried by the next clearing verdict.
func (c *Client) dismissOwnStaleChangeRequests(ctx context.Context, req ReviewRequest, reports []review.PerspectiveReport) {
	if !c.reviewRequestChangesOn(req.Repo) || c.client == nil {
		return
	}
	head := clearingVerdictHead(reports)
	if head == "" {
		return
	}
	if _, posterLogin, _ := c.reviewPoster(); strings.TrimSpace(posterLogin) == "" {
		return
	}
	owner, repoName := c.splitRepo(req.Repo)
	rctx := WithRESTCaller(ctx, "hive:review_request_changes")
	type staleChangeRequest struct {
		review *gh.PullRequestReview
		client *gh.Client
	}
	// Grouped per login: GitHub and the hive's own gate count only a
	// login's latest opinionated review, and a dismissed one counts as no
	// block. Dismissing one perspective's change request while the same
	// login still holds another perspective's older one would therefore
	// lift both, so a login's change requests are dismissed all together
	// or not at all.
	byLogin := map[string][]staleChangeRequest{}
	held := map[string]bool{}
	opts := &gh.ListOptions{PerPage: 100}
	for {
		reviews, resp, err := c.client.PullRequests.ListReviews(rctx, owner, repoName, req.Number, opts)
		if err != nil {
			c.logger.Warn("review-request watcher: could not list reviews to clear the hive's change request",
				slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("error", err.Error()))
			return
		}
		for _, r := range reviews {
			if !strings.EqualFold(r.GetState(), "CHANGES_REQUESTED") {
				continue
			}
			author := SafeGetLogin(r.GetUser())
			cl, own := c.hiveChangeRequestDismisser(author)
			if !own {
				continue
			}
			key := strings.ToLower(author)
			if sameCommit(r.GetCommitID(), head) || !clearsPerspectives(reports, requestChangesPerspectivesFromBody(r.GetBody())) {
				held[key] = true
				continue
			}
			byLogin[key] = append(byLogin[key], staleChangeRequest{review: r, client: cl})
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	var stale []staleChangeRequest
	for login, rs := range byLogin {
		if !held[login] {
			stale = append(stale, rs...)
		}
	}
	if len(stale) == 0 {
		return
	}
	// The verdict must be for the head the PR is on now: a late verdict for
	// an older head must not clear a change request made on a newer one.
	pr, _, err := c.client.PullRequests.Get(rctx, owner, repoName, req.Number)
	if err != nil {
		c.logger.Warn("review-request watcher: could not read PR head to clear the hive's change request",
			slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("error", err.Error()))
		return
	}
	current := strings.TrimSpace(pr.GetHead().GetSHA())
	if current == "" || !sameCommit(head, current) {
		return
	}
	verdicts := perspectiveVerdictSummary(reports)
	for _, s := range stale {
		r := s.review
		msg := fmt.Sprintf("Cleared by the hive: the review swarm's verdicts for head %s are %s, so this change request on %s no longer applies.",
			shortSHA(current), verdicts, shortSHA(r.GetCommitID()))
		if _, _, err := s.client.PullRequests.DismissReview(rctx, owner, repoName, req.Number, r.GetID(),
			&gh.PullRequestReviewDismissalRequest{Message: gh.Ptr(msg)}); err != nil {
			c.logger.Warn("review-request watcher: could not dismiss the hive's stale change request",
				slog.String("repo", req.Repo), slog.Int("number", req.Number),
				slog.Int64("review_id", r.GetID()), slog.String("error", err.Error()))
			continue
		}
		c.recordWriteAudit(AuditActionPRReviewDismissed, c.attributionMeta(req.Agent),
			WriteTarget{Repo: req.Repo, Number: req.Number},
			"review_id", strconv.FormatInt(r.GetID(), 10), "head", current)
		c.logger.Info("review-request watcher: dismissed the hive's stale change request",
			slog.String("repo", req.Repo), slog.Int("number", req.Number),
			slog.Int64("review_id", r.GetID()), slog.String("head", current))
	}
}

// withRequestChangesMarker appends the perspectives marker to a change
// request's body. Every body posted with Event REQUEST_CHANGES carries it,
// the inline-anchor retry's rebuilt body included: a change request without
// it is one clearsPerspectives can never dismiss.
func withRequestChangesMarker(body string, perspectives []string) string {
	marker := requestChangesMarker(perspectives)
	if marker == "" {
		return body
	}
	return strings.TrimRight(body, "\n") + "\n\n" + marker
}

// RecordPRReviewDismissedAudit records the automerge sweep dismissing the
// hive's own CHANGES_REQUESTED review after a trusted person approved head
// (automerge's request-changes clear, hivecommons/hive#20137). The relay's
// own dismissals record the same action from dismissOwnStaleChangeRequests.
func (c *Client) RecordPRReviewDismissedAudit(repo string, number int, reviewID int64, head, approver string) {
	if c == nil {
		return
	}
	c.recordWriteAudit(AuditActionPRReviewDismissed, InvocationMeta{Agent: AttributionAgentGovernor},
		WriteTarget{Repo: repo, Number: number},
		"review_id", strconv.FormatInt(reviewID, 10), "head", head, "approver", approver)
}
