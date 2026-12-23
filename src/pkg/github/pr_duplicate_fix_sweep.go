package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Same-issue duplicate-PR resolver (hivecommons/hive#14799,
// hivecommons/hive#26367). When two or more open pull requests on one base
// branch close the same issue, one of them survives and the others leave the
// pipeline. The survivor is picked by readiness (PickDuplicateFixSurvivor), so
// the owner is not asked to make a mechanical choice.
//
// What happens to a pull request that yields depends on who wrote it:
//
//   - the hive's App: one comment, then closed, when every change it makes is
//     in the survivor too (duplicateFixAddsNothing); held otherwise;
//   - a worker under a hive owner's login: held (DuplicatePRLabel) with one
//     comment; closed like the App's when scanner.duplicate_worker_prs is
//     "close";
//   - a worker under anyone else's login: held with one comment, never closed;
//   - a person: one comment, never held or closed.
//
// A held pull request leaves review, fixing, branch refresh and the merge
// train at once, and comes back when the pull request it yields to is gone.

const (
	// DuplicateFixSweepAuditPrefix prefixes the dashboard audit action for
	// every write the sweep takes.
	DuplicateFixSweepAuditPrefix = "duplicate-fix-"
	// DuplicateFixActionClosed: the duplicate was closed.
	DuplicateFixActionClosed = "closed"
	// DuplicateFixActionHeld: the duplicate wears DuplicatePRLabel.
	DuplicateFixActionHeld = "held"
	// DuplicateFixActionReleased: DuplicatePRLabel was taken off a pull
	// request that no longer yields to another one.
	DuplicateFixActionReleased = "released"
	// DuplicateFixActionCommented: the duplicate is a person's; the comment
	// was posted and nothing else was done.
	DuplicateFixActionCommented = "commented"
	// DuplicateFixActionSuppressed records a pair the write-back gate kept
	// off GitHub (dashboard only).
	DuplicateFixActionSuppressed = "suppressed"

	// DefaultDuplicateFixSweepMaxActions bounds writes per sweep.
	DefaultDuplicateFixSweepMaxActions = 10

	// DuplicatePRLabel holds a pull request that yields to another open one
	// for the same issue. It blocks like a hold (HasHoldLabelWith), and the
	// review and fix lanes, which do serve held pull requests, skip it too.
	DuplicatePRLabel            = "hive/duplicate-pr"
	duplicatePRLabelColor       = "cfd3d7"
	duplicatePRLabelDescription = "Held by Hive: another open PR fixes the same issue and is closer to merging"

	// duplicateFixMarker tags the sweep's comments.
	duplicateFixMarker = "<!-- hive:duplicate-fix -->"
	// duplicateFixCloseAnnouncement is the phrase that tells a comment
	// announcing a close from the other flavours. A pull request that
	// carries it and is still open was announced and never closed.
	duplicateFixCloseAnnouncement = "Closing as duplicate."
	// duplicateFixHoldAnnouncement is the same for a hold.
	duplicateFixHoldAnnouncement = "so this one is held:"
	// duplicateFixHumanLabel is the label the hive puts on PRs a person
	// authored; such PRs are commented on, never closed.
	duplicateFixHumanLabel = "author/human"
	// duplicateFixAuthorLabelPrefix is the hive's author attribution family.
	duplicateFixAuthorLabelPrefix = "author/"
	// duplicateFixLGTMLabel and duplicateFixApprovedLabel together admit a
	// pull request to the merge queue.
	duplicateFixLGTMLabel     = "lgtm"
	duplicateFixApprovedLabel = "approved"
)

// HasDuplicatePRLabel reports whether labels carry DuplicatePRLabel.
func HasDuplicatePRLabel(labels []string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), DuplicatePRLabel) {
			return true
		}
	}
	return false
}

// DuplicateFixCheckState is the rollup of the latest check runs on a PR head.
type DuplicateFixCheckState string

const (
	DuplicateFixChecksGreen   DuplicateFixCheckState = "green"
	DuplicateFixChecksPending DuplicateFixCheckState = "pending"
	DuplicateFixChecksRed     DuplicateFixCheckState = "red"
)

func (s DuplicateFixCheckState) rank() int {
	switch s {
	case DuplicateFixChecksGreen:
		return 2
	case DuplicateFixChecksPending:
		return 1
	}
	return 0
}

// DuplicateFixCandidate is what PickDuplicateFixSurvivor knows about one open
// pull request of a same-issue group.
type DuplicateFixCandidate struct {
	Number    int
	CreatedAt time.Time
	// Yielded: an earlier sweep already told this pull request that it is
	// the duplicate. The choice stands, so a check that flips between two
	// sweeps never makes both pull requests yield in turn.
	Yielded bool
	// MergeLabels: the pull request wears both labels that admit it to the
	// merge queue.
	MergeLabels bool
	// Approved: the review swarm approved the current head.
	Approved bool
	Checks   DuplicateFixCheckState
	// Conflicting: the head conflicts with its base.
	Conflicting bool
	// ClosedIssues and ChangedFiles say how complete the change is.
	ClosedIssues, ChangedFiles int
}

// PickDuplicateFixSurvivor returns the number of the pull request that
// survives: the one closest to merging. In order: merge labels, an approved
// verdict on the head, green and mergeable, the better check state, more
// issues closed, more files changed, opened first. 0 for no candidates.
func PickDuplicateFixSurvivor(cands []DuplicateFixCandidate) int {
	if len(cands) == 0 {
		return 0
	}
	best := cands[0]
	for _, c := range cands[1:] {
		if duplicateFixBetter(c, best) {
			best = c
		}
	}
	return best.Number
}

func duplicateFixBetter(a, b DuplicateFixCandidate) bool {
	ready := func(c DuplicateFixCandidate) bool {
		return c.Checks == DuplicateFixChecksGreen && !c.Conflicting
	}
	switch {
	case a.Yielded != b.Yielded:
		return !a.Yielded
	case a.MergeLabels != b.MergeLabels:
		return a.MergeLabels
	case a.Approved != b.Approved:
		return a.Approved
	case ready(a) != ready(b):
		return ready(a)
	case a.Checks != b.Checks:
		return a.Checks.rank() > b.Checks.rank()
	case a.ClosedIssues != b.ClosedIssues:
		return a.ClosedIssues > b.ClosedIssues
	case a.ChangedFiles != b.ChangedFiles:
		return a.ChangedFiles > b.ChangedFiles
	case !a.CreatedAt.Equal(b.CreatedAt):
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.Number < b.Number
}

// DuplicateFixAuthor is who wrote a pull request, as far as the sweep's right
// to act on it goes.
type DuplicateFixAuthor string

const (
	// DuplicateFixAuthorHive: the hive's own App or bot login.
	DuplicateFixAuthorHive DuplicateFixAuthor = "hive"
	// DuplicateFixAuthorOwnerWorker: an agent session under a hive owner's login.
	DuplicateFixAuthorOwnerWorker DuplicateFixAuthor = "owner-worker"
	// DuplicateFixAuthorWorker: an agent session under anyone else's login.
	DuplicateFixAuthorWorker DuplicateFixAuthor = "worker"
	// DuplicateFixAuthorPerson: a person, or a bot that is not the hive's.
	DuplicateFixAuthorPerson DuplicateFixAuthor = "person"
)

// duplicateFixMayClose reports whether the hive may close a duplicate by author
// at all. Another person's pull request is never closed.
func duplicateFixMayClose(author DuplicateFixAuthor, closeOwnerWorkers bool) bool {
	return author == DuplicateFixAuthorHive || (author == DuplicateFixAuthorOwnerWorker && closeOwnerWorkers)
}

// DecideDuplicateFixAction is the pure rule for a pull request that yields.
// addsNothing says the survivor holds every change it makes; one with content
// of its own waits for a person.
func DecideDuplicateFixAction(author DuplicateFixAuthor, closeOwnerWorkers, addsNothing bool) string {
	switch {
	case author == DuplicateFixAuthorPerson:
		return DuplicateFixActionCommented
	case addsNothing && duplicateFixMayClose(author, closeOwnerWorkers):
		return DuplicateFixActionClosed
	}
	return DuplicateFixActionHeld
}

// DuplicateFixEvent is one write the sweep took.
type DuplicateFixEvent struct {
	Repo      string
	Number    int
	Author    string
	IssueRepo string
	Issue     int
	// KeeperPR is the pull request that survives.
	KeeperPR int
	Action   string
	// Reason is the recorded disposition: "duplicate-of:<keeper>".
	Reason string
}

// DuplicateFixSweepOptions configures SweepDuplicateFixPRs.
type DuplicateFixSweepOptions struct {
	MaxActions int
	Audit      func(DuplicateFixEvent)
	// IsOwner reports whether a login is one of this hive's owners. Nil
	// means nobody is, so no worker's pull request is ever closed.
	IsOwner func(login string) bool
	// CloseOwnerWorkers closes a duplicate opened by a worker under an
	// owner's login (scanner.duplicate_worker_prs: close). Off, it is held.
	CloseOwnerWorkers bool
}

// DuplicateFixSweepResult summarises one sweep.
type DuplicateFixSweepResult struct {
	Closed    []DuplicateFixEvent
	Held      []DuplicateFixEvent
	Commented []DuplicateFixEvent
	Released  []DuplicateFixEvent
	// Pairs is the number of contested issues examined.
	Pairs   int
	Skipped int
}

// Actions counts the writes the sweep took, against MaxActions.
func (r *DuplicateFixSweepResult) Actions() int {
	if r == nil {
		return 0
	}
	return len(r.Closed) + len(r.Held) + len(r.Commented) + len(r.Released)
}

func (r *DuplicateFixSweepResult) add(ev DuplicateFixEvent) {
	switch ev.Action {
	case DuplicateFixActionClosed:
		r.Closed = append(r.Closed, ev)
	case DuplicateFixActionHeld:
		r.Held = append(r.Held, ev)
	case DuplicateFixActionCommented:
		r.Commented = append(r.Commented, ev)
	case DuplicateFixActionReleased:
		r.Released = append(r.Released, ev)
	}
}

// RenderDuplicateFixNotice is the one comment a duplicate receives for action
// (one of the DuplicateFixAction* constants).
func RenderDuplicateFixNotice(keeper, issue int, action string) string {
	lead := fmt.Sprintf("%s\nSuperseded by #%d, which also fixes #%d and is closer to merging. ", duplicateFixMarker, keeper, issue)
	switch action {
	case DuplicateFixActionClosed:
		return lead + duplicateFixCloseAnnouncement
	case DuplicateFixActionHeld:
		return lead + fmt.Sprintf("The hive carries one PR per issue, %s no review, no branch updates, no merge while #%d is open. "+
			"Close it if #%d covers the change, or move what only this one has there. To keep both, add the `%s` label.",
			duplicateFixHoldAnnouncement, keeper, keeper, SupersessionKeepOpenLabel)
	}
	return lead + fmt.Sprintf("Leaving this open because a person authored it: close it if #%d covers your change, or comment why both should land.", keeper)
}

// duplicateFixEscalationKeeperRe reads the keeper PR number out of the
// escalation notice; "#<n> opened first" appears in no other flavour.
var duplicateFixEscalationKeeperRe = regexp.MustCompile(`#(\d+) opened first`)

// duplicateFixEscalationKeeper returns the keeper PR the duplicate-fix
// escalation notice named, 0 for any other comment carrying the marker (the
// close, human and relay flavours park nothing, so there is nothing to lift).
func duplicateFixEscalationKeeper(body string) int {
	m := duplicateFixEscalationKeeperRe.FindStringSubmatch(body)
	if m == nil {
		return 0
	}
	keeper, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return keeper
}

// SweepDuplicateFixPRs walks every configured repo's open PRs (the same
// listing the pre-dispatch guard caches) and resolves each issue two or more
// of them close. One group that fails does not stop the others: its error is
// joined into the returned one and the group is tried again next sweep. Only
// a refusal for quota ends the sweep, since every later call would fail too.
func (c *Client) SweepDuplicateFixPRs(ctx context.Context, opts DuplicateFixSweepOptions) (*DuplicateFixSweepResult, error) {
	if c == nil {
		return nil, ErrNoGitHubClient
	}
	if opts.MaxActions <= 0 {
		opts.MaxActions = DefaultDuplicateFixSweepMaxActions
	}
	result := &DuplicateFixSweepResult{}
	var errs []error
	for _, repo := range c.getRepos() {
		if result.Actions() >= opts.MaxActions {
			break
		}
		idx, err := c.openPRIndexFor(ctx, repo)
		if err != nil {
			errs = append(errs, err)
			if duplicateFixQuotaRefused(err) {
				break
			}
			continue
		}
		before := result.Actions()
		err = c.sweepDuplicateFixRepo(ctx, repo, idx, opts, result)
		if result.Actions() > before {
			c.InvalidateOpenPRLinks(repo)
		}
		if err != nil {
			errs = append(errs, err)
			if duplicateFixQuotaRefused(err) {
				break
			}
		}
	}
	return result, errors.Join(errs...)
}

// duplicateFixQuotaRefused reports whether err is GitHub or the hive's own
// budget refusing calls, which the next call would meet as well.
func duplicateFixQuotaRefused(err error) bool {
	return errors.Is(err, ErrPacingShed) || isRateLimitErr(err)
}

func (c *Client) sweepDuplicateFixRepo(ctx context.Context, repo string, idx *openPRLinkIndex, opts DuplicateFixSweepOptions, result *DuplicateFixSweepResult) error {
	pass := &duplicateFixPass{
		repo: repo, opts: opts,
		byNumber: map[int]*gh.PullRequest{},
		closes:   map[int]map[string]bool{},
		settled:  map[int]bool{},
		yielding: map[int]bool{},
	}
	for _, pr := range idx.prs {
		if pr != nil {
			pass.byNumber[pr.GetNumber()] = pr
		}
	}
	for key, links := range idx.byIssue {
		for _, link := range links {
			if pass.closes[link.PRNumber] == nil {
				pass.closes[link.PRNumber] = map[string]bool{}
			}
			pass.closes[link.PRNumber][key] = true
		}
	}
	record := func(ev DuplicateFixEvent) {
		result.add(ev)
		if opts.Audit != nil {
			opts.Audit(ev)
		}
	}
	var errs []error
	complete := true
	for _, key := range sortedKeys(idx.byIssue) {
		for _, group := range pass.groupsByBase(idx.byIssue[key]) {
			if result.Actions() >= opts.MaxActions {
				return errors.Join(errs...)
			}
			result.Pairs++
			events, err := c.resolveDuplicateFixGroup(ctx, pass, group)
			for _, ev := range events {
				record(ev)
			}
			if err != nil {
				complete = false
				errs = append(errs, err)
				if duplicateFixQuotaRefused(err) {
					return errors.Join(errs...)
				}
				continue
			}
			if len(events) == 0 {
				result.Skipped++
			}
		}
	}
	// Only a pass that judged every group knows who no longer yields.
	if complete {
		events, err := c.releaseDuplicateFixHolds(ctx, pass)
		for _, ev := range events {
			record(ev)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func sortedKeys(m map[string][]OpenPRLink) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// duplicateFixPass is one repository's state for one sweep.
type duplicateFixPass struct {
	repo     string
	opts     DuplicateFixSweepOptions
	byNumber map[int]*gh.PullRequest
	// closes is every issue each open PR closes, by claim key.
	closes map[int]map[string]bool
	// settled PRs were closed this sweep and take part in no later group.
	settled map[int]bool
	// yielding PRs are duplicates of a survivor this sweep, so their hold stays.
	yielding map[int]bool
}

// groupsByBase splits one issue's open PRs by base branch and keeps the
// branches with two or more. The same fix opened on two release lines is the
// release process, not a duplicate, and a stacked PR's base is the branch
// under it, so neither is ever compared.
func (p *duplicateFixPass) groupsByBase(links []OpenPRLink) [][]OpenPRLink {
	if len(links) < 2 {
		return nil
	}
	byBase := map[string][]OpenPRLink{}
	var order []string
	for _, link := range links {
		pr := p.byNumber[link.PRNumber]
		if pr == nil || p.settled[link.PRNumber] {
			continue
		}
		base := pr.GetBase().GetRef()
		if _, seen := byBase[base]; !seen {
			order = append(order, base)
		}
		byBase[base] = append(byBase[base], link)
	}
	var out [][]OpenPRLink
	for _, base := range order {
		if len(byBase[base]) > 1 {
			out = append(out, byBase[base])
		}
	}
	return out
}

// notDuplicateReason says why later is not a duplicate of keeper although
// both close one issue, "" when it is one.
func (p *duplicateFixPass) notDuplicateReason(keeper, later *gh.PullRequest) string {
	k, l := keeper.GetNumber(), later.GetNumber()
	// A stage-074 adoption pair is one change: the superseding App PR carries
	// the original's commits and closes the original when it merges. Closing
	// either undoes the adoption (hivecommons/hive#14977 → #14947).
	if PRSupersedes(later.GetBody(), k) || PRSupersedes(keeper.GetBody(), l) {
		return "adoption pair"
	}
	for _, d := range []struct {
		body string
		on   int
	}{{later.GetBody(), k}, {keeper.GetBody(), l}} {
		for _, ref := range ParseDependsOn(d.body, p.repo) {
			if ref.Number == d.on && strings.EqualFold(ref.Repo, p.repo) {
				return "stacked pair"
			}
		}
	}
	// It is the only fix for another issue (hivecommons/hive#26308).
	for key := range p.closes[l] {
		if !p.closes[k][key] {
			return "also closes " + key
		}
	}
	return ""
}

// resolveDuplicateFixGroup resolves the open PRs that close one issue on one
// base branch.
func (c *Client) resolveDuplicateFixGroup(ctx context.Context, p *duplicateFixPass, links []OpenPRLink) ([]DuplicateFixEvent, error) {
	owner, repoName := c.splitRepo(p.repo)
	first := links[0]
	issueOwner, issueRepoName := c.splitRepo(first.Repo)
	issue, _, err := c.client.Issues.Get(WithRESTCaller(ctx, "hive:duplicate_fix"), issueOwner, issueRepoName, first.Issue)
	if err != nil {
		return nil, fmt.Errorf("reading issue %s#%d of a duplicate pair: %w", first.Repo, first.Issue, err)
	}
	// A closed issue is the supersession sweep's territory (its merged closer
	// decides), and several PRs under one tracking issue are its slices.
	if !strings.EqualFold(issue.GetState(), PRStateOpen) {
		return nil, nil
	}
	if _, tracking := isTrackingIssue(issue); tracking {
		return nil, nil
	}

	cands := make([]DuplicateFixCandidate, 0, len(links))
	notices := map[int]duplicateFixNotices{}
	for _, link := range links {
		pr := p.byNumber[link.PRNumber]
		n, err := c.readDuplicateFixNotices(ctx, owner, repoName, link.PRNumber)
		if err != nil {
			return nil, err
		}
		notices[link.PRNumber] = n
		cand, err := c.duplicateFixCandidate(ctx, owner, repoName, pr)
		if err != nil {
			return nil, err
		}
		cand.ClosedIssues = len(p.closes[link.PRNumber])
		cand.Yielded = n.closeAnnounced || supersessionHasLabel(pr, DuplicatePRLabel)
		cands = append(cands, cand)
	}
	keeper := p.byNumber[PickDuplicateFixSurvivor(cands)]

	var events []DuplicateFixEvent
	var errs []error
	for _, link := range links {
		if link.PRNumber == keeper.GetNumber() {
			continue
		}
		later := p.byNumber[link.PRNumber]
		if why := p.notDuplicateReason(keeper, later); why != "" {
			c.logger.Info("duplicate-fix sweep: not a duplicate, left alone", slog.String("repo", p.repo), slog.Int("issue", link.Issue),
				slog.Int("keeper", keeper.GetNumber()), slog.Int("pr", link.PRNumber), slog.String("reason", why))
			continue
		}
		ev, err := c.yieldDuplicateFixPR(ctx, p, later, keeper.GetNumber(), link, notices[link.PRNumber])
		if ev != nil {
			events = append(events, *ev)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return events, errors.Join(errs...)
}

// duplicateFixCandidate reads how close pr is to merging.
func (c *Client) duplicateFixCandidate(ctx context.Context, owner, repo string, pr *gh.PullRequest) (DuplicateFixCandidate, error) {
	cand := DuplicateFixCandidate{Number: pr.GetNumber(), CreatedAt: pr.GetCreatedAt().Time}
	checks, err := c.duplicateFixCheckState(ctx, owner, repo, pr)
	if err != nil {
		return cand, err
	}
	cand.Checks = checks
	cand.MergeLabels = supersessionHasLabel(pr, duplicateFixLGTMLabel) && supersessionHasLabel(pr, duplicateFixApprovedLabel)
	if c.headApproved != nil {
		cand.Approved = c.headApproved(owner+"/"+repo, pr.GetNumber(), pr.GetHead().GetSHA())
	}
	// The listing carries neither the merge state nor the size.
	full, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:duplicate_fix"), owner, repo, pr.GetNumber())
	if err != nil {
		return cand, fmt.Errorf("reading PR %s/%s#%d of a duplicate pair: %w", owner, repo, pr.GetNumber(), err)
	}
	cand.Conflicting = strings.EqualFold(full.GetMergeableState(), "dirty")
	cand.ChangedFiles = full.GetChangedFiles()
	return cand, nil
}

// yieldDuplicateFixPR takes later out of the pipeline in favour of keeper. It
// is safe to repeat: every step that already happened is skipped, and a step
// that failed is tried again on the next sweep. That matters most for a close:
// the comment used to be the record that the work was done, so a label write
// that failed after "Closing as duplicate" left the PR open for good
// (#26138, #26161). A nil event means nothing was written.
func (c *Client) yieldDuplicateFixPR(ctx context.Context, p *duplicateFixPass, later *gh.PullRequest, keeper int, link OpenPRLink, notices duplicateFixNotices) (*DuplicateFixEvent, error) {
	owner, repoName := c.splitRepo(p.repo)
	number := later.GetNumber()
	// An operator's hold, exemption or keep-open is an instruction to leave
	// the PR alone. The sweep's own hold is not one.
	var labels []string
	for _, l := range labelNames(later.Labels) {
		if !HasDuplicatePRLabel([]string{l}) {
			labels = append(labels, l)
		}
	}
	if c.isHeld(labels) || c.isExempt(labels) || supersessionHasLabel(later, SupersessionKeepOpenLabel) {
		return nil, nil
	}
	author := c.duplicateFixAuthorOf(later, p.opts.IsOwner)
	if author != DuplicateFixAuthorPerson && notices.closeAnnounced {
		reopened, err := c.duplicateFixReopened(ctx, owner, repoName, number)
		if err != nil {
			return nil, err
		}
		if reopened {
			return nil, nil
		}
	}
	addsNothing := false
	if duplicateFixMayClose(author, p.opts.CloseOwnerWorkers) {
		var err error
		if addsNothing, err = c.duplicateFixAddsNothing(ctx, owner, repoName, number, keeper); err != nil {
			return nil, err
		}
	}
	action := DecideDuplicateFixAction(author, p.opts.CloseOwnerWorkers, addsNothing)
	if action != DuplicateFixActionCommented {
		p.yielding[number] = true
	}
	labelled := supersessionHasLabel(later, DuplicatePRLabel)
	needNotice := !notices.any
	switch action {
	case DuplicateFixActionClosed:
		needNotice = !notices.closeAnnounced
	case DuplicateFixActionHeld:
		needNotice = !notices.holdAnnounced
	}
	if !needNotice && (action == DuplicateFixActionCommented || (action == DuplicateFixActionHeld && labelled)) {
		return nil, nil
	}
	event := &DuplicateFixEvent{
		Repo: p.repo, Number: number, Author: later.GetUser().GetLogin(),
		IssueRepo: link.Repo, Issue: link.Issue, KeeperPR: keeper,
		Action: action, Reason: fmt.Sprintf("duplicate-of:%d", keeper),
	}
	notice := RenderDuplicateFixNotice(keeper, link.Issue, action)
	// Write-back gate: the PR may be a contributor's. Below the level
	// duplicate_fix_notice needs, or without the opt-in label, the pair is
	// logged and nothing is written on it.
	item := c.sentinelWritebackItem(later)
	item.HiveAuthored = item.HiveAuthored || author != DuplicateFixAuthorPerson
	if d := c.WritebackAllowed(p.repo, item, writeback.KindDuplicateFixNotice, notice); !d.Allowed {
		event.Action = DuplicateFixActionSuppressed
		event.Reason = "write-back gate: " + d.Reason
		return event, nil
	}
	if needNotice {
		if err := c.CreateIssueComment(ctx, p.repo, number, notice); err != nil { // writeback:gated
			return nil, fmt.Errorf("commenting on duplicate PR %s#%d: %w", p.repo, number, err)
		}
	}
	switch action {
	case DuplicateFixActionClosed:
		if err := c.closeDuplicateFixPR(ctx, owner, repoName, number); err != nil {
			return nil, err
		}
		p.settled[number] = true
	case DuplicateFixActionHeld:
		if !labelled {
			if err := c.EnsureIssueLabel(ctx, p.repo, DuplicatePRLabel, duplicatePRLabelColor, duplicatePRLabelDescription); err != nil {
				c.logger.Warn("duplicate-fix sweep: could not ensure label", "label", DuplicatePRLabel, "repo", p.repo, "error", err)
			}
			if err := c.AddLabels(ctx, p.repo, number, []string{DuplicatePRLabel}); err != nil { // writeback:gated
				return nil, fmt.Errorf("holding duplicate PR %s#%d: %w", p.repo, number, err)
			}
		}
	}
	c.logger.Info("duplicate-fix sweep: resolved same-issue PR pair",
		slog.String("repo", p.repo), slog.Int("issue", link.Issue), slog.Int("keeper", keeper),
		slog.Int("pr", number), slog.String("author_kind", string(author)), slog.String("action", event.Action), slog.String("reason", event.Reason))
	return event, nil
}

// duplicateFixAddsNothing reports whether every line PR number adds or removes
// is added or removed by keeper too, file by file. An empty diff adds nothing.
// A file whose patch GitHub does not send (binary, or too large) counts only
// when both PRs leave it with the same content.
func (c *Client) duplicateFixAddsNothing(ctx context.Context, owner, repo string, number, keeper int) (bool, error) {
	mine, err := c.duplicateFixFiles(ctx, owner, repo, number)
	if err != nil || len(mine) == 0 {
		return err == nil, err
	}
	theirs, err := c.duplicateFixFiles(ctx, owner, repo, keeper)
	if err != nil {
		return false, err
	}
	for name, f := range mine {
		k, ok := theirs[name]
		if !ok {
			return false, nil
		}
		if f.GetSHA() != "" && f.GetSHA() == k.GetSHA() && f.GetStatus() == k.GetStatus() {
			continue
		}
		if f.GetPatch() == "" || k.GetPatch() == "" || !patchChangesWithin(f.GetPatch(), k.GetPatch()) {
			return false, nil
		}
	}
	return true, nil
}

func (c *Client) duplicateFixFiles(ctx context.Context, owner, repo string, number int) (map[string]*gh.CommitFile, error) {
	out := map[string]*gh.CommitFile{}
	opts := &gh.ListOptions{PerPage: 100}
	for {
		files, resp, err := c.client.PullRequests.ListFiles(WithRESTCaller(ctx, "hive:duplicate_fix"), owner, repo, number, opts)
		if err != nil {
			return nil, fmt.Errorf("listing files of %s/%s#%d: %w", owner, repo, number, err)
		}
		for _, f := range files {
			out[f.GetFilename()] = f
		}
		if resp == nil || resp.NextPage == 0 {
			return out, nil
		}
		opts.Page = resp.NextPage
	}
}

// patchChangesWithin reports whether every changed line of patch, counted as
// often as it occurs, is a changed line of other.
func patchChangesWithin(patch, other string) bool {
	left := map[string]int{}
	each := func(p string, fn func(line string) bool) bool {
		for _, line := range strings.Split(p, "\n") {
			if (strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-")) && !fn(line) {
				return false
			}
		}
		return true
	}
	each(other, func(line string) bool { left[line]++; return true })
	return each(patch, func(line string) bool { left[line]--; return left[line] >= 0 })
}

// closeDuplicateFixPR closes the PR first and labels it second: the close is
// what was announced, and SupersededLabel is only its explanation.
func (c *Client) closeDuplicateFixPR(ctx context.Context, owner, repo string, number int) error {
	closed := "closed"
	if _, _, err := c.client.Issues.Edit(ctx, owner, repo, number, &gh.IssueRequest{State: &closed}); err != nil {
		return fmt.Errorf("closing duplicate PR %s/%s#%d: %w", owner, repo, number, err)
	}
	full := owner + "/" + repo
	err := c.EnsureIssueLabel(ctx, full, SupersededLabel, supersededLabelColor, supersededLabelDescription)
	if addErr := c.AddLabels(ctx, full, number, []string{SupersededLabel}); addErr != nil {
		c.logger.Warn("duplicate-fix sweep: closed the duplicate but could not label it",
			"label", SupersededLabel, "repo", full, "pr", number, "error", errors.Join(err, addErr))
	}
	return nil
}

// duplicateFixReopened reports whether someone reopened the PR. An open PR
// that announces its close was either never closed, and the close is still
// owed, or reopened, and the person who did that has the last word.
func (c *Client) duplicateFixReopened(ctx context.Context, owner, repo string, number int) (bool, error) {
	opts := &gh.ListOptions{PerPage: 100}
	for {
		events, resp, err := c.client.Issues.ListIssueEvents(WithRESTCaller(ctx, "hive:duplicate_fix"), owner, repo, number, opts)
		if err != nil {
			return false, fmt.Errorf("listing events on %s/%s#%d: %w", owner, repo, number, err)
		}
		for _, ev := range events {
			if ev.GetEvent() == "reopened" {
				return true, nil
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return false, nil
		}
		opts.Page = resp.NextPage
	}
}

// releaseDuplicateFixHolds takes DuplicatePRLabel off every open PR that no
// longer yields to another one: the survivor closed, or the pair stopped
// being duplicates.
func (c *Client) releaseDuplicateFixHolds(ctx context.Context, p *duplicateFixPass) ([]DuplicateFixEvent, error) {
	numbers := make([]int, 0, len(p.byNumber))
	for n, pr := range p.byNumber {
		if supersessionHasLabel(pr, DuplicatePRLabel) && !p.yielding[n] && !p.settled[n] {
			numbers = append(numbers, n)
		}
	}
	sort.Ints(numbers)
	var events []DuplicateFixEvent
	for _, n := range numbers {
		if err := c.RemoveLabel(ctx, p.repo, n, DuplicatePRLabel); err != nil { // writeback:gated: removes the sweep's own label
			return events, fmt.Errorf("releasing duplicate hold on %s#%d: %w", p.repo, n, err)
		}
		events = append(events, DuplicateFixEvent{Repo: p.repo, Number: n, Author: p.byNumber[n].GetUser().GetLogin(),
			Action: DuplicateFixActionReleased, Reason: "no-longer-a-duplicate"})
	}
	return events, nil
}

// prSupersedesRe matches the "Supersedes #N" line the adoption writes into
// a superseding PR's body (AdoptionPRBody).
var prSupersedesRe = regexp.MustCompile(`(?im)^\s*Supersedes\s+#(\d+)\b`)

// PRSupersedes reports whether body declares the PR a supersession of
// pull request n ("Supersedes #n", the adoption's body line).
func PRSupersedes(body string, n int) bool {
	if n <= 0 {
		return false
	}
	for _, m := range prSupersedesRe.FindAllStringSubmatch(body, -1) {
		if v, err := strconv.Atoi(m[1]); err == nil && v == n {
			return true
		}
	}
	return false
}

// duplicateFixAuthorOf decides who wrote pr. An `author/human` label is a
// person whatever else the PR says. A login alone never makes a worker: an
// owner's hand-written PR and the owner's agent session share one login, so
// the PR has to carry the evidence (an author/* label, or the footer, trailer
// or marker an agent's PR body carries, pkg/authorkind). A registered relay
// login that is not an owner's counts without it, as it always has
// (hivecommons/hive#15469).
func (c *Client) duplicateFixAuthorOf(pr *gh.PullRequest, isOwner func(string) bool) DuplicateFixAuthor {
	login := pr.GetUser().GetLogin()
	labelled := false
	for _, l := range pr.Labels {
		name := strings.ToLower(strings.TrimSpace(l.GetName()))
		if name == duplicateFixHumanLabel {
			return DuplicateFixAuthorPerson
		}
		labelled = labelled || strings.HasPrefix(name, duplicateFixAuthorLabelPrefix)
	}
	if login == "" {
		return DuplicateFixAuthorPerson
	}
	owner := isOwner != nil && isOwner(login)
	if isHiveBotLogin(c.hiveBotLogins(), login) || (!owner && c.getHiveIdentity().Matches(login)) {
		return DuplicateFixAuthorHive
	}
	if strings.HasSuffix(strings.ToLower(login), "[bot]") {
		return DuplicateFixAuthorPerson
	}
	kind := authorkind.Detect(authorkind.Input{Author: login, Body: pr.GetBody()})
	worker := labelled || kind == authorkind.Clanker || kind == authorkind.Hive
	switch {
	case worker && owner:
		return DuplicateFixAuthorOwnerWorker
	case worker, !owner && c.IsRelayContributorLogin(login):
		return DuplicateFixAuthorWorker
	}
	return DuplicateFixAuthorPerson
}

// duplicateFixNotices is what the sweep already said on a PR.
type duplicateFixNotices struct {
	// any: some comment of the sweep's is there.
	any bool
	// closeAnnounced: one of them announced the close.
	closeAnnounced bool
	// holdAnnounced: one of them announced the hold.
	holdAnnounced bool
}

func (c *Client) readDuplicateFixNotices(ctx context.Context, owner, repo string, number int) (duplicateFixNotices, error) {
	var out duplicateFixNotices
	err := c.eachDuplicateFixComment(ctx, owner, repo, number, func(body string) bool {
		out.any = true
		out.holdAnnounced = out.holdAnnounced || strings.Contains(body, duplicateFixHoldAnnouncement)
		out.closeAnnounced = out.closeAnnounced || strings.Contains(body, duplicateFixCloseAnnouncement)
		return true
	})
	return out, err
}

// findDuplicateFixComment returns the sweep's first comment on the PR, ""
// when none has been posted.
func (c *Client) findDuplicateFixComment(ctx context.Context, owner, repo string, number int) (string, error) {
	found := ""
	err := c.eachDuplicateFixComment(ctx, owner, repo, number, func(body string) bool {
		found = body
		return false
	})
	return found, err
}

// eachDuplicateFixComment calls fn with every comment of the sweep's on the
// PR, oldest first, until fn returns false. Only a comment that opens with the
// marker counts: a reply that quotes the sweep is not the sweep speaking.
func (c *Client) eachDuplicateFixComment(ctx context.Context, owner, repo string, number int, fn func(body string) bool) error {
	opts := &gh.IssueListCommentsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	for {
		comments, resp, err := c.client.Issues.ListComments(WithRESTCaller(ctx, "hive:duplicate_fix"), owner, repo, number, opts)
		if err != nil {
			return fmt.Errorf("listing comments on %s/%s#%d: %w", owner, repo, number, err)
		}
		for _, cm := range comments {
			if strings.HasPrefix(strings.TrimSpace(cm.GetBody()), duplicateFixMarker) && !fn(cm.GetBody()) {
				return nil
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return nil
		}
		opts.Page = resp.NextPage
	}
}

// duplicateFixCheckState rolls the latest check runs on the PR head up to
// green, pending or red. No check runs at all is pending: the head may not
// have been built yet, and "nothing ran" must not read as a pass.
func (c *Client) duplicateFixCheckState(ctx context.Context, owner, repo string, pr *gh.PullRequest) (DuplicateFixCheckState, error) {
	sha := pr.GetHead().GetSHA()
	if sha == "" {
		return DuplicateFixChecksPending, nil
	}
	ctx = WithRESTCaller(ctx, "hive:duplicate_fix")
	var all []*gh.CheckRun
	opts := &gh.ListCheckRunsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	for {
		runs, resp, err := c.client.Checks.ListCheckRunsForRef(ctx, owner, repo, sha, opts)
		if err != nil {
			return "", fmt.Errorf("listing check runs for %s/%s#%d: %w", owner, repo, pr.GetNumber(), err)
		}
		if runs != nil {
			all = append(all, runs.CheckRuns...)
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	counted, pending := 0, false
	for _, cr := range latestCheckRunsByNameAndApp(all) {
		name := cr.GetName()
		if name == "" || isMetaCheck(name) || isIgnorableCICheck(name) {
			continue
		}
		counted++
		if cr.GetStatus() != "completed" {
			pending = true
			continue
		}
		if checkConclusionIsRed(cr.GetConclusion()) {
			return DuplicateFixChecksRed, nil
		}
	}
	if counted == 0 || pending {
		return DuplicateFixChecksPending, nil
	}
	return DuplicateFixChecksGreen, nil
}
