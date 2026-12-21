package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/writeback"
)

// The clanker-requested executor (hivecommons/hive#23935): it gathers one
// PR's facts lazily, runs the pure decision (clanker_decision.go) and
// carries the outcome out on GitHub. Every failure leaves the PR as it was:
// an action the hive cannot explain is worse than one a later poll applies.

// errClankerNoticeMarker is the sentinel for a rendered notice that lacks
// its hive marker, which must never be posted.
var errClankerNoticeMarker = errors.New("clanker-requested notice missing its hive marker")

// ClankerModeEntries is the policy's per-repository state: when each
// repository last entered close or report (the "already open" boundary),
// which open PRs have been evaluated with an approved author (losing
// approval parks them, never closes), and which PRs report mode has already
// recorded. The embedder owns persistence; nil means none of it is known,
// which makes close mode park rather than close.
type ClankerModeEntries interface {
	// EnteredAt reports when the repository last entered the action.
	EnteredAt(repo string, action config.ClankerAction) (time.Time, bool)
	// MarkSeenApproved records that an open PR's author was evaluated as
	// approved.
	MarkSeenApproved(repo string, number int, at time.Time)
	// SeenApproved reports whether that was recorded and not yet pruned.
	SeenApproved(repo string, number int) bool
	// MarkReportedWouldClose records one report-mode "would close" entry.
	MarkReportedWouldClose(repo string, number int, at time.Time)
	// ReportedWouldClose reports whether the PR was already recorded.
	ReportedWouldClose(repo string, number int) bool
	// PrunePR drops a PR's per-PR records once it has closed.
	PrunePR(repo string, number int)
}

// SetClankerPolicy installs the per-repository policy resolver. The closure
// reads the live configuration, so a dashboard or hub change takes effect on
// the next evaluation. nil keeps the legacy hive-wide park-only resolution.
func (c *Client) SetClankerPolicy(fn func(repo string) config.ClankerPolicy) {
	if c == nil {
		return
	}
	c.reporterTrustMu.Lock()
	defer c.reporterTrustMu.Unlock()
	c.clankerPolicyFn = fn
}

// SetClankerApproval installs the per-repository approval predicate. nil
// keeps the legacy trusted-reporter check.
func (c *Client) SetClankerApproval(fn ClankerApprovalFunc) {
	if c == nil {
		return
	}
	c.reporterTrustMu.Lock()
	defer c.reporterTrustMu.Unlock()
	c.clankerApprovalFn = fn
}

// SetClankerModeEntries installs the policy's mode-entry state.
func (c *Client) SetClankerModeEntries(entries ClankerModeEntries) {
	if c == nil {
		return
	}
	c.reporterTrustMu.Lock()
	defer c.reporterTrustMu.Unlock()
	c.clankerModeEntries = entries
}

// clankerPolicyForRepo resolves the effective policy: the installed closure
// when the embedder provided one, otherwise the legacy hive-wide settings
// read from the issue filter (park when the switch is on, off otherwise).
func (c *Client) clankerPolicyForRepo(repo string) config.ClankerPolicy {
	c.reporterTrustMu.RLock()
	fn := c.clankerPolicyFn
	c.reporterTrustMu.RUnlock()
	if fn != nil {
		return fn(repo)
	}
	cc, ok := reporterTrustClankerConfig(c.getIssueFilter())
	if !ok || !cc.ReporterTrustClankerRequestedOn() {
		return config.ClankerPolicy{Action: config.ClankerActionOff}
	}
	return config.ClankerPolicy{
		Action:        config.ClankerActionPark,
		Label:         strings.TrimSpace(cc.ReporterTrustClankerRequestedLabel()),
		Addendum:      strings.TrimSpace(cc.ReporterTrustClankerRequestedAddendum()),
		ApprovedTiers: config.DefaultClankerApprovedTiers,
	}
}

// clankerApprovalFor answers the approval question: the installed predicate
// when the embedder provided one, otherwise the legacy trusted-reporter
// check the park policy always used.
func (c *Client) clankerApprovalFor(repo, login string, id int64, association string) (ClankerApproval, error) {
	c.reporterTrustMu.RLock()
	fn := c.clankerApprovalFn
	c.reporterTrustMu.RUnlock()
	if fn != nil {
		return fn(repo, login, id, association)
	}
	cc, ok := reporterTrustClankerConfig(c.getIssueFilter())
	if ok && cc.ReporterTrustTrusts(login, association) {
		return ClankerApproval{Approved: true}, nil
	}
	return ClankerApproval{Reasons: []ClankerReason{ClankerReasonNoAssociation, ClankerReasonNotOnAccountList}}, nil
}

// clankerModeState returns the installed mode-entry state, or nil.
func (c *Client) clankerModeState() ClankerModeEntries {
	c.reporterTrustMu.RLock()
	defer c.reporterTrustMu.RUnlock()
	return c.clankerModeEntries
}

// clankerRepoKey is the qualified repository name the mode-entry state is
// keyed by, so bare and qualified spellings of one repo share one entry.
func (c *Client) clankerRepoKey(repo string) string {
	owner, name := c.splitRepo(repo)
	if owner == "" {
		return name
	}
	return owner + "/" + name
}

// clankerEnteredAt reads the mode-entry time for the policy's current
// action. Only close and report have one; park needs no boundary.
func (c *Client) clankerEnteredAt(repo string, action config.ClankerAction) (time.Time, bool) {
	if action != config.ClankerActionClose && action != config.ClankerActionReport {
		return time.Time{}, false
	}
	entries := c.clankerModeState()
	if entries == nil {
		return time.Time{}, false
	}
	return entries.EnteredAt(c.clankerRepoKey(repo), action)
}

func (c *Client) clankerMarkSeenApproved(repo string, number int) {
	if entries := c.clankerModeState(); entries != nil {
		entries.MarkSeenApproved(c.clankerRepoKey(repo), number, time.Now())
	}
}

func (c *Client) clankerSeenApproved(repo string, number int) bool {
	entries := c.clankerModeState()
	if entries == nil {
		return false
	}
	return entries.SeenApproved(c.clankerRepoKey(repo), number)
}

func (c *Client) clankerReportedWouldClose(repo string, number int) bool {
	entries := c.clankerModeState()
	if entries == nil {
		return false
	}
	return entries.ReportedWouldClose(c.clankerRepoKey(repo), number)
}

func (c *Client) clankerMarkReportedWouldClose(repo string, number int) {
	if entries := c.clankerModeState(); entries != nil {
		entries.MarkReportedWouldClose(c.clankerRepoKey(repo), number, time.Now())
	}
}

// PruneClankerModeEntries drops a PR's per-PR records once it has closed, so
// the state file does not grow without bound.
func (c *Client) PruneClankerModeEntries(repo string, number int) {
	if entries := c.clankerModeState(); entries != nil {
		entries.PrunePR(c.clankerRepoKey(repo), number)
	}
}

// evaluateClankerRequestedPR runs the clanker-requested policy on one open
// PR from the governor poll (the backstop path) and returns the PR's labels
// as they now stand.
func (c *Client) evaluateClankerRequestedPR(ctx context.Context, repo string, pr *gh.PullRequest, labels []string, budget *reporterTrustWaitBudget) []string {
	return c.evaluateClankerRequestedPRWithEvent(ctx, repo, pr, labels, budget, ClankerEventPoll, "")
}

// EvaluateClankerRequestedPR evaluates one PR named by a verified webhook
// delivery. It re-reads the PR so the decision sees its live labels and
// state, then runs the same decision and executor the poll backstop uses;
// this is what lets a close land within minutes of an "opened" or "reopened"
// delivery instead of waiting for the next poll. Off and park repositories
// are left to the poll. It never blocks the webhook response (the caller
// runs it on a bounded worker).
func (c *Client) EvaluateClankerRequestedPR(ctx context.Context, repo string, number int, event ClankerEvent, sender string) []string {
	if c == nil || c.client == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return nil
	}
	p := c.clankerPolicyForRepo(repo)
	if p.Action != config.ClankerActionClose && p.Action != config.ClankerActionReport {
		return nil
	}
	// Remembered before the read, so a backstop pass racing this worker
	// does not count the PR as one whose opening never arrived.
	c.clankerHealth.markSeen(c.clankerPRKey(repo, number), time.Now())
	owner, repoName := c.splitRepo(repo)
	pr, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:clanker_event"), owner, repoName, number)
	if err != nil {
		c.warnClankerRequested("event PR read failed", repo, number, err)
		return nil
	}
	if pr == nil {
		return nil
	}
	labels := extractPRLabels(pr.Labels)
	labels = c.evaluateClankerRequestedPRWithEvent(ctx, repo, pr, labels, nil, event, sender)
	// Event delivery is working for this repository again.
	c.clankerNoteEventHandled(repo)
	return labels
}

// evaluateClankerRequestedPRWithEvent runs the clanker-requested policy on
// one open PR and returns the PR's labels as they now stand. It replaces the
// old park-only routine: the same cheap exits (policy off, non-human author,
// relay provenance, trusted author, already labelled in park mode) still
// settle the outcome without a single GitHub API call. event is what
// triggered this pass (poll, opened, reopened) and sender is the webhook
// actor, used to tell a maintainer's reopen from the author's own when the
// issue timeline has not caught up.
func (c *Client) evaluateClankerRequestedPRWithEvent(ctx context.Context, repo string, pr *gh.PullRequest, labels []string, budget *reporterTrustWaitBudget, event ClankerEvent, sender string) []string {
	if c == nil || c.client == nil || pr == nil || pr.GetUser() == nil {
		return labels
	}
	p := c.clankerPolicyForRepo(repo)
	number := pr.GetNumber()
	if p.Action == config.ClankerActionOff || p.Label == "" {
		c.clearClankerReviewHold(repo, number)
		return labels
	}
	// App-authored (hive-open-pr), bot and hive-identity PRs are not a
	// stranger's direct PR.
	if !c.isHumanAuthor(pr.GetUser()) {
		c.clearClankerReviewHold(repo, number)
		return labels
	}
	login := strings.TrimSpace(pr.GetUser().GetLogin())
	if c.isRelayPR(repo, number, login) {
		c.clearClankerReviewHold(repo, number)
		return labels
	}
	approval, err := c.clankerApprovalFor(repo, login, pr.GetUser().GetID(), strings.TrimSpace(pr.GetAuthorAssociation()))
	if err != nil {
		// No action without certainty; the next poll retries. In a close
		// repository the PR stays held from review until a decision lands.
		c.markClankerReviewHold(repo, number, p.Action)
		c.warnClankerRequested("approval check failed", repo, number, err)
		c.clankerNoteCheck(repo, false)
		c.clankerNoteSkipped(repo, pr, "approval_check_failed")
		return labels
	}
	c.clankerNoteCheck(repo, true)
	if approval.Approved {
		c.clearClankerReviewHold(repo, number)
	} else {
		// An unapproved author in a close repository gets no review work
		// before the policy decides, including when the decision defers.
		c.markClankerReviewHold(repo, number, p.Action)
	}
	labelled := hasExactLabel(labels, p.Label)
	if approval.Approved {
		// Recorded while the PR is open, so a later loss of approval parks
		// it instead of closing it.
		c.clankerMarkSeenApproved(repo, number)
		if !labelled {
			return labels
		}
		if p.Action == config.ClankerActionPark {
			// Parked stays parked, and in park mode the policy never closed
			// anything, so there is no label cleanup to do either: the same
			// zero-API-call exit the park-only policy always had.
			return labels
		}
		// A labelled PR whose author is approved needs its history read
		// before anything happens: only a reopen of a policy-closed PR
		// cleans the label up; a parked PR stays parked.
	} else if labelled && p.Action == config.ClankerActionPark {
		// Parked stays parked: releasing it is a person's decision.
		return labels
	}
	if p.Action == config.ClankerActionReport && c.clankerReportedWouldClose(repo, number) {
		// Already recorded: report mode re-reads nothing.
		c.clearClankerReviewHold(repo, number)
		return labels
	}
	facts, ok, settled := c.gatherClankerFacts(ctx, repo, pr, p, labels, event)
	if !ok {
		// The read failed: no action this time, and the PR stays held from
		// review until a later pass can decide.
		return labels
	}
	if settled {
		// The policy acted before and the label is gone: released.
		c.clearClankerReviewHold(repo, number)
		return labels
	}
	// A webhook reopen names its actor even before the issue timeline lists
	// the reopen, so a maintainer's reopen (a release) is told apart from the
	// author's own (which follows the current action). The delivery also
	// proves the reopen, so a lagging timeline does not hide it.
	if event == ClankerEventReopened {
		if strings.TrimSpace(facts.ReopenedBy) == "" {
			facts.ReopenedBy = strings.TrimSpace(sender)
		}
		if !facts.HasReopen {
			facts.HasReopen = true
			if at := pr.GetUpdatedAt(); !at.IsZero() {
				facts.ReopenedAt = at.Time
				if at.Time.After(facts.OpenedAt) {
					facts.OpenedAt = at.Time
				}
			}
		}
	}
	facts.SeenApproved = c.clankerSeenApproved(repo, number)
	entered, enteredOK := c.clankerEnteredAt(repo, p.Action)
	outcome := DecideClankerRequested(p, facts, approval, false, entered, enteredOK)
	labels = c.executeClankerOutcome(ctx, repo, pr, labels, budget, p, facts, outcome)
	if outcome.Kind != ClankerOutcomeDefer && outcome.Kind != ClankerOutcomePark {
		// The decision landed (closed, re-closed, released, reported or
		// nothing to do): normal review rules apply again.
		c.clearClankerReviewHold(repo, number)
	}
	return labels
}

// gatherClankerFacts collects the decision's inputs that cost GitHub API
// calls: the PR's comments (for the policy's own notices) and its issue
// events (for the label-removal release and the reopen actor). ok is false
// when a read failed, in which case the caller takes no action. settled is
// true when the comments alone settled the outcome (the policy acted on
// this PR before and its label is gone), so the events are not read at all.
func (c *Client) gatherClankerFacts(ctx context.Context, repo string, pr *gh.PullRequest, p config.ClankerPolicy, labels []string, event ClankerEvent) (facts ClankerPRFacts, ok, settled bool) {
	owner, repoName := c.splitRepo(repo)
	number := pr.GetNumber()
	comments, err := c.listIssueComments(ctx, owner, repoName, number)
	if err != nil {
		c.warnClankerRequested("comment scan failed", repo, number, err)
		return ClankerPRFacts{}, false, false
	}
	hasPark := hasClankerNoticeMarker(comments, c.appBotLogin, ClankerRequestedNoticeMarker)
	hasClose := hasClankerCloseNotice(comments, c.appBotLogin)
	labelled := hasExactLabel(labels, p.Label)
	if !labelled && (hasPark || hasClose) {
		// Already parked or closed once and the label is gone: released (or
		// the park was rolled back and re-run). Never act on it again.
		return ClankerPRFacts{}, true, true
	}
	humanRemoved, hasReopen, reopenedBy, reopenedAt, err := c.clankerLabelAndReopenHistory(ctx, owner, repoName, number, p.Label)
	if err != nil {
		c.warnClankerRequested("label history scan failed", repo, number, err)
		return ClankerPRFacts{}, false, false
	}
	user := pr.GetUser()
	openedAt := time.Time{}
	if at := pr.GetCreatedAt(); !at.IsZero() {
		openedAt = at.Time
	}
	// A reopen counts as a new PR: the boundary it is compared against is
	// the reopen moment, not the original creation.
	if hasReopen && reopenedAt.After(openedAt) {
		openedAt = reopenedAt
	}
	return ClankerPRFacts{
		Repo:              repo,
		Number:            number,
		AuthorLogin:       strings.TrimSpace(user.GetLogin()),
		AuthorID:          user.GetID(),
		AuthorType:        user.GetType(),
		Association:       strings.TrimSpace(pr.GetAuthorAssociation()),
		OpenedAt:          openedAt,
		Event:             event,
		HasReopen:         hasReopen,
		ReopenedBy:        reopenedBy,
		ReopenedAt:        reopenedAt,
		ClosedByPolicy:    hasClose,
		HasParkNotice:     hasPark,
		HasCloseNotice:    hasClose,
		Labelled:          labelled,
		Draft:             pr.GetDraft(),
		HumanLabelRemoval: humanRemoved,
	}, true, false
}

// clankerLabelAndReopenHistory reads one PR's issue events once and answers
// both history questions the decision asks: has a person ever removed the
// policy label (the permanent release), and who reopened the PR last.
func (c *Client) clankerLabelAndReopenHistory(ctx context.Context, owner, repo string, number int, label string) (humanRemoved, hasReopen bool, reopenedBy string, reopenedAt time.Time, err error) {
	opts := &gh.ListOptions{PerPage: 100}
	for {
		events, resp, err := c.client.Issues.ListIssueEvents(ctx, owner, repo, number, opts)
		if err != nil {
			return false, false, "", time.Time{}, fmt.Errorf("listing issue events for %s/%s#%d: %w", owner, repo, number, err)
		}
		for _, event := range events {
			if event == nil {
				continue
			}
			switch event.GetEvent() {
			case "unlabeled":
				if !strings.EqualFold(strings.TrimSpace(event.GetLabel().GetName()), label) {
					continue
				}
				actor := safeGetLogin(event.GetActor())
				if strings.TrimSpace(c.appBotLogin) == "" || !strings.EqualFold(actor, c.appBotLogin) {
					humanRemoved = true
				}
			case "reopened":
				hasReopen = true
				reopenedBy = safeGetLogin(event.GetActor())
				if at := event.GetCreatedAt(); !at.IsZero() {
					reopenedAt = at.Time
				}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return humanRemoved, hasReopen, reopenedBy, reopenedAt, nil
		}
		opts.Page = resp.NextPage
	}
}

// clankerLinkedIssues returns the issue numbers this PR says it fixes, for
// the notices' linked-issue text.
func (c *Client) clankerLinkedIssues(pr *gh.PullRequest, repo string) []int {
	text := pr.GetTitle() + "\n" + pr.GetBody()
	return GitHubClosingRefs(text, repo)
}

// executeClankerOutcome carries one decision out on GitHub.
func (c *Client) executeClankerOutcome(ctx context.Context, repo string, pr *gh.PullRequest, labels []string, budget *reporterTrustWaitBudget, p config.ClankerPolicy, facts ClankerPRFacts, outcome ClankerOutcome) []string {
	number := pr.GetNumber()
	switch outcome.Kind {
	case ClankerOutcomeNone, ClankerOutcomeDefer:
		return labels
	case ClankerOutcomeReleaseCleanup:
		if !facts.Labelled {
			return labels
		}
		if err := c.RemoveLabel(ctx, repo, number, p.Label); err != nil {
			c.warnClankerRequested("release label cleanup failed", repo, number, err)
			return labels
		}
		c.recordClankerAudit(AuditActionClankerRequestedReleased, repo, number, facts, outcome, "via", clankerReleaseVia(facts))
		return removeExactLabel(labels, p.Label)
	case ClankerOutcomeWouldClose:
		// Report mode changes nothing on GitHub; it records what close
		// would have closed, once per PR.
		if c.clankerReportedWouldClose(repo, number) {
			return labels
		}
		c.clankerMarkReportedWouldClose(repo, number)
		c.recordClankerAudit(AuditActionClankerRequestedWouldClose, repo, number, facts, outcome)
		return labels
	case ClankerOutcomePark:
		return c.parkClankerPR(ctx, repo, pr, labels, budget, p, facts, outcome)
	case ClankerOutcomeClose:
		if !c.clankerSafetyLimitAllows(repo, time.Now()) {
			// Beyond the hourly limit the PR is parked instead, with the
			// park notice, so its author still learns why.
			c.recordClankerAudit(AuditActionClankerRequestedSafetyDeferred, repo, number, facts, outcome)
			return c.parkClankerPR(ctx, repo, pr, labels, budget, p, facts, outcome)
		}
		return c.closeClankerPR(ctx, repo, pr, labels, budget, p, facts, outcome, false, true, "")
	case ClankerOutcomeReclose:
		// A silent re-close: no second notice, and it does not count
		// against the hourly limit.
		return c.closeClankerPR(ctx, repo, pr, labels, budget, p, facts, outcome, true, false, "")
	}
	return labels
}

// Release-cleanup audit "via" values: what released the PR. The activity
// counts read ClankerReleaseViaReopen as a maintainer's override of a close.
const (
	ClankerReleaseViaLabelRemoved = "label_removed"
	ClankerReleaseViaReopen       = "reopen"
	ClankerReleaseViaApproved     = "approved_reopen"
)

// clankerReleaseVia names what released a PR whose label is being cleaned
// up: a person removing the label, someone other than the author reopening
// a policy-closed PR (a maintainer's override), or the author reopening
// after becoming approved.
func clankerReleaseVia(f ClankerPRFacts) string {
	if f.HumanLabelRemoval {
		return ClankerReleaseViaLabelRemoved
	}
	if clankerReleased(f) {
		return ClankerReleaseViaReopen
	}
	return ClankerReleaseViaApproved
}

// parkClankerPR applies the policy label and the one-shot park notice. Every
// failure leaves the PR unparked.
func (c *Client) parkClankerPR(ctx context.Context, repo string, pr *gh.PullRequest, labels []string, budget *reporterTrustWaitBudget, p config.ClankerPolicy, facts ClankerPRFacts, outcome ClankerOutcome) []string {
	number := pr.GetNumber()
	if facts.Labelled {
		// Already parked; parked stays parked.
		return labels
	}
	if !budget.reserve() {
		if c.logger != nil {
			c.logger.Info("clanker-requested notice budget exhausted", slog.String("repo", repo), slog.Int("number", number))
		}
		return labels
	}
	notice := clankerParkNotice(p, c.clankerLinkedIssues(pr, repo))
	// The marker is the one-notice-per-PR guard: a notice without it would
	// be posted again on every later evaluation.
	if !strings.Contains(notice, ClankerRequestedNoticeMarker) {
		c.warnClankerRequested("park notice missing marker", repo, number, errClankerNoticeMarker)
		return labels
	}
	if err := c.EnsureIssueLabel(ctx, repo, p.Label, "ededed", "Parked until resubmitted through the ClankeR contributor relay"); err != nil {
		c.warnClankerRequested("label ensure failed", repo, number, err)
		c.clankerNoteRefusedWrite(repo)
		return labels
	}
	if err := c.AddLabels(ctx, repo, number, []string{p.Label}); err != nil {
		c.warnClankerRequested("label add failed", repo, number, err)
		c.clankerNoteRefusedWrite(repo)
		return labels
	}
	if err := c.CreateIssueComment(ctx, repo, number, notice); err != nil {
		c.warnClankerRequested("comment post failed", repo, number, err)
		c.clankerNoteRefusedWrite(repo)
		if removeErr := c.RemoveLabel(ctx, repo, number, p.Label); removeErr != nil {
			c.warnClankerRequested("label cleanup failed", repo, number, removeErr)
		}
		return labels
	}
	c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
		WriteTarget{Repo: c.reporterTrustAuditRepo(repo), Number: number}, "label", p.Label, "reason", "clanker_requested")
	c.recordClankerAudit(AuditActionClankerRequestedParked, repo, number, facts, outcome)
	return append(labels, p.Label)
}

// closeClankerPR closes the PR through the writeback gate. A first close
// posts the one-shot close notice and applies the policy label first:
// nothing is closed without its notice, and a failed notice rolls the label
// back. A re-close closes silently.
func (c *Client) closeClankerPR(ctx context.Context, repo string, pr *gh.PullRequest, labels []string, budget *reporterTrustWaitBudget, p config.ClankerPolicy, facts ClankerPRFacts, outcome ClankerOutcome, reclose, countSafety bool, actor string) []string {
	number := pr.GetNumber()
	owner, repoName := c.splitRepo(repo)
	item := writeback.Item{Number: number, IsPR: true, Author: facts.AuthorLogin}
	if d := c.WritebackAllowed(repo, item, writeback.KindClankerRequestedClose, "close PR from an author not approved for this repository"); !d.Allowed {
		return labels
	}
	added := false
	if !reclose {
		if !facts.Labelled {
			if err := c.EnsureIssueLabel(ctx, repo, p.Label, "ededed", "Parked until resubmitted through the ClankeR contributor relay"); err != nil {
				c.warnClankerRequested("label ensure failed", repo, number, err)
				c.clankerNoteRefusedWrite(repo)
				return labels
			}
			if err := c.AddLabels(ctx, repo, number, []string{p.Label}); err != nil {
				c.warnClankerRequested("label add failed", repo, number, err)
				c.clankerNoteRefusedWrite(repo)
				return labels
			}
			added = true
		}
		if !facts.HasCloseNotice {
			if !budget.reserve() {
				if c.logger != nil {
					c.logger.Info("clanker-requested notice budget exhausted", slog.String("repo", repo), slog.Int("number", number))
				}
				if added {
					if removeErr := c.RemoveLabel(ctx, repo, number, p.Label); removeErr != nil {
						c.warnClankerRequested("label cleanup failed", repo, number, removeErr)
					}
				}
				return labels
			}
			notice := clankerCloseNotice(p, c.clankerLinkedIssues(pr, repo))
			// Same guard as the park notice: the close marker is what keeps
			// the re-close path silent.
			if !strings.Contains(notice, ClankerRequestedCloseNoticeMarker) {
				c.warnClankerRequested("close notice missing marker", repo, number, errClankerNoticeMarker)
				return labels
			}
			if err := c.CreateIssueComment(ctx, repo, number, notice); err != nil {
				c.warnClankerRequested("comment post failed", repo, number, err)
				c.clankerNoteRefusedWrite(repo)
				if added || facts.Labelled {
					if removeErr := c.RemoveLabel(ctx, repo, number, p.Label); removeErr != nil {
						c.warnClankerRequested("label cleanup failed", repo, number, removeErr)
					}
				}
				return labels
			}
		}
	}
	closed := "closed"
	if _, _, err := c.client.Issues.Edit(ctx, owner, repoName, number, &gh.IssueRequest{State: &closed}); err != nil { // writeback:gated: WritebackAllowed(KindClankerRequestedClose) consulted at the top of closeClankerPR
		c.warnClankerRequested("close failed", repo, number, err)
		c.clankerNoteRefusedWrite(repo)
		return labels
	}
	c.clankerNoteClosed(repo, number, facts.Event, countSafety)
	if reclose {
		c.recordClankerAuditActor(AuditActionClankerRequestedReclosed, repo, number, facts, outcome, actor)
		return labels
	}
	if countSafety {
		c.clankerRecordSafetyClose(repo, time.Now())
	}
	c.recordClankerAuditActor(AuditActionClankerRequestedClosed, repo, number, facts, outcome, actor)
	if added {
		return append(labels, p.Label)
	}
	return labels
}

// recordClankerAudit writes one policy action's audit row with the author's
// login and account identity, the recorded reasons and the actor.
func (c *Client) recordClankerAudit(action, repo string, number int, facts ClankerPRFacts, outcome ClankerOutcome, extra ...string) {
	c.recordClankerAuditActor(action, repo, number, facts, outcome, AttributionAgentGovernor, extra...)
}

// recordClankerAuditActor is recordClankerAudit with an explicit actor, so an
// operator-run action (the backlog close) names the operator instead of the
// governor.
func (c *Client) recordClankerAuditActor(action, repo string, number int, facts ClankerPRFacts, outcome ClankerOutcome, actor string, extra ...string) {
	if actor == "" {
		actor = AttributionAgentGovernor
	}
	pairs := make([]string, 0, 8+len(extra))
	pairs = append(pairs,
		"author_login", facts.AuthorLogin,
		"author_id", strconv.FormatInt(facts.AuthorID, 10),
		"reasons", ClankerReasonsText(outcome.Reasons),
		"actor", actor,
	)
	pairs = append(pairs, extra...)
	c.recordWriteAudit(action, hiveWriteMeta(), WriteTarget{Repo: c.reporterTrustAuditRepo(repo), Number: number}, pairs...)
}

// removeExactLabel drops one occurrence of label from labels.
func removeExactLabel(labels []string, label string) []string {
	out := make([]string, 0, len(labels))
	for _, l := range labels {
		if !strings.EqualFold(strings.TrimSpace(l), label) {
			out = append(out, l)
		}
	}
	return out
}
