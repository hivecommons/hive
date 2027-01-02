package github

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/writeback"
)

// Same-issue duplicate-PR resolver (hivecommons/hive#14799,
// hivecommons/hive#26367). When two open pull requests on one base line
// both link an issue with a closing keyword, the hive used to label the
// pair conflicts-with-open-pr and park the later one at stage/085 for the
// owner to pick. The pick is mechanical, so the sweep makes it: the most
// ready PR is the keeper — merge labels, then a trusted approving review on
// the head, then green checks, then a green, mergeable and freshly updated
// head, then the older PR, then the more complete diff as a capped
// tie-break — and every other member gets one comment and is closed with
// the reason duplicate-of:<keeper>. PRs on different base branches never
// compete: the
// same fix on two release lines is the release process, not a duplicate.
// A later PR that also closes an issue the keeper does not is left
// untouched, so that issue keeps its only fix (hivecommons/hive#26308).
// A close the sweep announced but could not finish (the comment landed and
// a later write failed) is retried on later sweeps until it lands;
// a pull request a person reopened after the announcement is left alone,
// and so is one whose announced keeper has since closed. Only a notice one
// of the hive's own accounts posted counts — anyone can type the marker,
// and a hive that cannot name its own accounts finishes no announced close
// rather than trust a notice it cannot attribute — and a pull request that
// still owes an announced close is never picked as the keeper.
// A person's PR is never closed by this sweep: it gets the comment and
// stays open where it is. A registered relay contributor's PR
// (hivecommons/hive#15469) is the hive's own agent for the write-back gate
// yet is also left open: one comment, held out of the merge queue, parked
// with its author at stage 072 by the stage engine. The one case still
// parked for the owner is a keeper whose merge labels or head approval
// outweighed a green loser while its own checks are red or stale
// (DecideDuplicateFix's escalate verdict). A settlement is sticky — the
// keeper pick never re-decides a PR the sweep's own notice already settled
// behind another line member — and a mutual hold past fixes created is
// arbitrated automatically
// (pr_duplicate_fix_arbitration.go, hivecommons/hive#29523).

const (
	// DuplicateFixSweepAuditPrefix prefixes the dashboard audit action for
	// every write the sweep takes.
	DuplicateFixSweepAuditPrefix = "duplicate-fix-"
	// DuplicateFixActionClosed: the losing hive-authored PR was closed.
	DuplicateFixActionClosed = "closed"
	// DuplicateFixActionCommented: the losing PR is a person's; the comment
	// was posted and the PR left open.
	DuplicateFixActionCommented = "commented"
	// DuplicateFixActionEscalated: the keeper is red or stale while the
	// loser is green; the loser was parked for the owner.
	DuplicateFixActionEscalated = "escalated"
	// DuplicateFixActionArbitrated: a mutual hold (each of two or more PRs
	// settled behind another) was broken by the automatic vehicle pick; the
	// vehicle's notice was released and any mispointed loser re-pointed
	// (hivecommons/hive#29523).
	DuplicateFixActionArbitrated = "arbitrated"
	// DuplicateFixActionSuppressed records a pair the write-back gate kept
	// off GitHub (dashboard only).
	DuplicateFixActionSuppressed = "suppressed"

	// DefaultDuplicateFixSweepMaxActions bounds writes per sweep.
	DefaultDuplicateFixSweepMaxActions = 10
	// DuplicateFixStaleAfter is how long a keeper may go without an
	// update before a green, freshly updated loser outranks it on the
	// readiness pick instead of earning the owner's attention.
	DuplicateFixStaleAfter = 24 * time.Hour

	// duplicateFixMarker tags the sweep's comment so a later sweep posts it
	// at most once per PR.
	duplicateFixMarker = "<!-- hive:duplicate-fix -->"
	// duplicateFixHumanLabel is the label the hive puts on PRs a person
	// authored; such PRs are commented on, never closed.
	duplicateFixHumanLabel = "author/human"
	// duplicateFixAuthorLabelPrefix is the hive's author attribution family.
	duplicateFixAuthorLabelPrefix = "author/"
	// duplicateFixClosePhrase appears only in the notice flavour that
	// announced a close; the human, relay and escalation flavours announce
	// no close, so an unfinished close is only retried behind it.
	duplicateFixClosePhrase = "Closing as duplicate"
)

// DuplicateFixCheckState is the rollup of the latest check runs on a PR head.
type DuplicateFixCheckState string

const (
	DuplicateFixChecksGreen   DuplicateFixCheckState = "green"
	DuplicateFixChecksPending DuplicateFixCheckState = "pending"
	DuplicateFixChecksRed     DuplicateFixCheckState = "red"
)

// DuplicateFixFacts is everything DecideDuplicateFix needs about one pair.
type DuplicateFixFacts struct {
	EarlierChecks DuplicateFixCheckState
	LaterChecks   DuplicateFixCheckState
	// EarlierStale: the keeper has had no update for DuplicateFixStaleAfter.
	EarlierStale bool
	// LaterHuman: a person authored the losing PR.
	LaterHuman bool
	// LaterRelay: a relay contributor registered on this hive authored the
	// losing PR (hivecommons/hive#15469). It is the hive's own agent, so the
	// notice is never gated as unsolicited — but the PR is left open and
	// parked with its author (stage 072, "duplicate of #keeper") rather
	// than closed: the relay's own hive or the delegate decides.
	LaterRelay bool
}

// DuplicateFixVerdict is DecideDuplicateFix's outcome.
type DuplicateFixVerdict string

const (
	// DuplicateFixVerdictClose: comment on and close the losing PR.
	DuplicateFixVerdictClose DuplicateFixVerdict = "close"
	// DuplicateFixVerdictCommentOnly: comment on the losing PR, leave it open.
	DuplicateFixVerdictCommentOnly DuplicateFixVerdict = "comment-only"
	// DuplicateFixVerdictEscalate: park the losing PR for the owner.
	DuplicateFixVerdictEscalate DuplicateFixVerdict = "escalate"
)

// DecideDuplicateFix is the pure rule for one keeper/loser pair, with the
// keeper mapped onto the Earlier* fields and the loser onto the Later*
// ones (the names predate the readiness pick, hivecommons/hive#26367).
// The keeper wins when its checks are green or pending; a red or stale
// keeper facing a green loser — possible when its merge labels or head
// approval outweighed the loser's green on the readiness pick — is the
// owner's call. A person's losing PR is never closed — the verdict degrades
// to comment-only (or escalate, which also leaves it open).
func DecideDuplicateFix(f DuplicateFixFacts) DuplicateFixVerdict {
	earlierWeak := f.EarlierChecks == DuplicateFixChecksRed || f.EarlierStale
	if earlierWeak && f.LaterChecks == DuplicateFixChecksGreen {
		return DuplicateFixVerdictEscalate
	}
	if f.LaterHuman || f.LaterRelay {
		return DuplicateFixVerdictCommentOnly
	}
	return DuplicateFixVerdictClose
}

// DuplicateFixCandidate is one member of a contested same-issue, same-base
// group as the keeper pick reads it (hivecommons/hive#26367): the survivor
// is the most ready PR, not merely the earliest.
type DuplicateFixCandidate struct {
	Number int
	// MergeLabels: the PR carries a label that approves it for merging —
	// the configured auto-merge label, Prow's lgtm or approved.
	MergeLabels bool
	// Approved: the newest review on the head SHA by a reviewer with a
	// standing relationship to the repository (trusted association)
	// approves, and none later on that SHA from such a reviewer requests
	// changes.
	Approved bool
	// Green: the head's check runs roll up green.
	Green bool
	// Mergeable: green, reported mergeable, and updated within
	// DuplicateFixStaleAfter — a head GitHub is still computing, one with
	// conflicts, or one gone quiet for a day is not ready to land.
	Mergeable bool
	// Complete: changed files plus diff lines, the rough size of the fix —
	// an untrusted signal (anyone can pad a diff), so it only breaks an age
	// tie and is capped at duplicateFixCompleteCap.
	Complete int
	// CreatedAt breaks the final tie: the older PR wins.
	CreatedAt time.Time
}

// DuplicateFixBetter reports whether a is the better survivor than b:
// merge labels first, then an approving verdict on the head, then green
// checks, then a green, mergeable, freshly updated head, then the older
// PR, then the more complete diff — a tie-break only, capped at
// duplicateFixCompleteCap, because changed files plus diff lines is a
// signal any GitHub user can manufacture by padding and so must never
// override age (hivecommons/hive#26367 review) — and the lower number on
// a full tie. This is the ordering hivecommons/hive#26367 prescribes, and
// it is mechanical — the sweep makes the pick instead of parking the pair
// for the owner.
func DuplicateFixBetter(a, b DuplicateFixCandidate) bool {
	if a.MergeLabels != b.MergeLabels {
		return a.MergeLabels
	}
	if a.Approved != b.Approved {
		return a.Approved
	}
	if a.Green != b.Green {
		return a.Green
	}
	if a.Mergeable != b.Mergeable {
		return a.Mergeable
	}
	if !a.CreatedAt.Equal(b.CreatedAt) && !a.CreatedAt.IsZero() && !b.CreatedAt.IsZero() {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	if ca, cb := duplicateFixCompleteScore(a), duplicateFixCompleteScore(b); ca != cb {
		return ca > cb
	}
	return a.Number < b.Number
}

// duplicateFixCompleteCap bounds the completeness tie-break on the
// readiness pick: changed files plus diff lines is a signal any GitHub
// user can manufacture by padding, so past a sane fix's size it stops
// ordering same-aged candidates and the pick falls through to the number
// (hivecommons/hive#26367 review).
const duplicateFixCompleteCap = 500

// duplicateFixCompleteScore is a candidate's completeness read through
// duplicateFixCompleteCap.
func duplicateFixCompleteScore(c DuplicateFixCandidate) int {
	if c.Complete > duplicateFixCompleteCap {
		return duplicateFixCompleteCap
	}
	return c.Complete
}

// DuplicateFixEvent is one write the sweep took.
type DuplicateFixEvent struct {
	Repo      string
	Number    int
	Author    string
	IssueRepo string
	Issue     int
	// KeeperPR is the PR that stays open.
	KeeperPR int
	Action   string
	// Reason is the recorded disposition: "duplicate-of:<keeper>" for a
	// close or comment, "keeper-<red|stale>-loser-green" for an escalation.
	Reason string
}

// DuplicateFixSweepOptions configures SweepDuplicateFixPRs.
type DuplicateFixSweepOptions struct {
	MaxActions int
	Audit      func(DuplicateFixEvent)
	// Now overrides the clock (tests).
	Now func() time.Time
}

// DuplicateFixSweepResult summarises one sweep.
type DuplicateFixSweepResult struct {
	Closed     []DuplicateFixEvent
	Commented  []DuplicateFixEvent
	Escalated  []DuplicateFixEvent
	Arbitrated []DuplicateFixEvent
	// Pairs is the number of same-issue open-PR groups examined.
	Pairs   int
	Skipped int
}

// Actions counts the writes the sweep took, against MaxActions.
func (r *DuplicateFixSweepResult) Actions() int {
	if r == nil {
		return 0
	}
	return len(r.Closed) + len(r.Commented) + len(r.Escalated) + len(r.Arbitrated)
}

// RenderDuplicateFixComment is the one comment the losing PR receives.
func RenderDuplicateFixComment(keeper, issue int, human bool) string {
	if human {
		return fmt.Sprintf("%s\nSuperseded by #%d (fix for #%d). Leaving open because a person authored this PR — "+
			"close it if #%d covers your change, or comment why both should land.", duplicateFixMarker, keeper, issue, keeper)
	}
	return fmt.Sprintf("%s\nSuperseded by #%d (fix for #%d). Closing as duplicate.", duplicateFixMarker, keeper, issue)
}

// RenderDuplicateFixRelayComment is the one comment a registered relay
// contributor's losing PR receives (hivecommons/hive#15469): held out of
// the merge queue and returned to its author as superseded, never closed by
// the sweep.
func RenderDuplicateFixRelayComment(keeper, issue int) string {
	return fmt.Sprintf("%s\nSuperseded by #%d (fix for #%d). The merge queue carries one PR per issue, so this PR is held out of it "+
		"and returned to its author; close it if #%d covers the change, or let the delegate decide.", duplicateFixMarker, keeper, issue, keeper)
}

// renderDuplicateFixEscalationComment is the body of the one comment the
// escalated losing PR receives (the poster prefixes duplicateFixMarker):
// the readiness pick kept the keeper for its merge labels or head approval
// while its checks are red or stale and this PR is green, so the owner
// picks. "The hive kept #<keeper>" appears only in this flavour, and the
// supersession release matches it to lift the park once the pair dissolves
// (duplicateFixEscalationKeeper).
func renderDuplicateFixEscalationComment(keeper, issue int, keeperChecks DuplicateFixCheckState, stale bool) string {
	return fmt.Sprintf("Both this PR and #%d fix #%d. The hive kept #%d but its checks are %s%s while this PR is green, "+
		"so the hive is asking the owner to pick rather than closing either.",
		keeper, issue, keeper, keeperChecks, duplicateFixStaleNote(stale))
}

// duplicateFixEscalationKeeperRe reads the keeper PR number out of the
// escalation notice; "The hive kept #<n>" appears in no other flavour.
var duplicateFixEscalationKeeperRe = regexp.MustCompile(`The hive kept #(\d+)`)

// duplicateFixLegacyEscalationKeeperRe matched the pre-#26367 escalation
// notice ("#<n> opened first") and still reads the dedupe-checklist flavour
// ("#<n> is the survivor", hivecommons/hive#26376); parks carried in the field
// still cite those phrases, so the release keeps reading them.
var duplicateFixLegacyEscalationKeeperRe = regexp.MustCompile(`#(\d+) (?:opened first|is the survivor)`)

// duplicateFixEscalationKeeper returns the keeper PR the duplicate-fix
// escalation notice named, 0 for any other comment carrying the marker (the
// close, human and relay flavours park nothing, so there is nothing to lift).
func duplicateFixEscalationKeeper(body string) int {
	for _, re := range []*regexp.Regexp{duplicateFixEscalationKeeperRe, duplicateFixLegacyEscalationKeeperRe} {
		if m := re.FindStringSubmatch(body); m != nil {
			if keeper, err := strconv.Atoi(m[1]); err == nil {
				return keeper
			}
		}
	}
	return 0
}

// DuplicateFixSupersededBy reports the keeper PR the duplicate-fix sweep's
// superseded notice on owner/repo#number named: superseded is true only
// when one of the hive's own accounts posted the sweep's marker there AND
// the notice is a superseded flavour — every flavour opens with
// "Superseded by #<keeper>", while the escalation flavour announces no
// keeper and parks the pair for the owner, so it settles nothing here. The
// merge train's claim-conflict gate and the 07x interrupt guard read it so
// a pair the sweep already settled is not re-decided
// (hivecommons/hive#26367): the settled keeper is admitted rather than
// parked behind its own loser, and the settled loser is held out behind
// its keeper — parked with its author, out of review and branch refresh —
// instead of waiting on a person at 085.
//
// The notice gets the same two refusals finishAnnouncedDuplicateFixClose
// already applies before it may direct a close, because this read directs
// the stronger merge path: a hive that cannot name its own accounts leaves
// the pair unsettled rather than act on a notice it cannot attribute (the
// legacy any-author fallback of markerAuthorTrusted must not let one
// untrusted comment park a PR out of review and admit its rival past the
// 085 gate), and the keeper is re-read from the forge before its name
// parks anything — one that closed without merging since the announcement
// may have been the wrong pick, and the loser may be the issue's only
// remaining fix. The refusal and void paths log only when the Client carries
// a logger: the automerge Engine's transport is built logger-less in tests
// (newAutoMergeSweepClient passes nil, as every automerge harness does), and
// a refused settlement must settle nothing without taking the process down.
func (c *Client) DuplicateFixSupersededBy(ctx context.Context, owner, repo string, number int) (keeper int, superseded bool, err error) {
	if c == nil {
		return 0, false, nil
	}
	notice, err := c.findDuplicateFixComment(ctx, owner, repo, number)
	if err != nil {
		return 0, false, err
	}
	if notice == nil {
		return 0, false, nil
	}
	if !c.knowsOwnAccounts() || !c.isHiveAccount(notice.GetUser()) {
		if c.logger != nil {
			c.logger.Info("duplicate-fix settlement: notice authorship not verified against the hive's own accounts, settling nothing",
				slog.String("repo", owner+"/"+repo), slog.Int("pr", number))
		}
		return 0, false, nil
	}
	keeper = duplicateFixAnnouncedKeeper(notice.GetBody())
	if keeper <= 0 {
		return 0, false, nil
	}
	keeperPR, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:duplicate_fix"), owner, repo, keeper)
	if err != nil {
		if c.logger != nil {
			c.logger.Warn("duplicate-fix settlement: could not read the named keeper, settling nothing",
				slog.String("repo", owner+"/"+repo), slog.Int("pr", number), slog.Int("keeper", keeper), slog.String("error", err.Error()))
		}
		return 0, false, nil
	}
	if keeperPR != nil && !strings.EqualFold(keeperPR.GetState(), "open") {
		if c.logger != nil {
			c.logger.Info("duplicate-fix settlement: the named keeper is no longer open, settling nothing",
				slog.String("repo", owner+"/"+repo), slog.Int("pr", number), slog.Int("keeper", keeper))
		}
		return 0, false, nil
	}
	return keeper, true, nil
}

// duplicateFixSupersededByRe reads the keeper PR number out of any
// superseded notice ("Superseded by #<n>", every flavour's opening).
var duplicateFixSupersededByRe = regexp.MustCompile(`Superseded by #(\d+)`)

// duplicateFixAnnouncedKeeper returns the keeper PR a superseded notice
// named, 0 when it names none.
func duplicateFixAnnouncedKeeper(body string) int {
	m := duplicateFixSupersededByRe.FindStringSubmatch(body)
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
// of them close.
func (c *Client) SweepDuplicateFixPRs(ctx context.Context, opts DuplicateFixSweepOptions) (*DuplicateFixSweepResult, error) {
	if c == nil {
		return nil, ErrNoGitHubClient
	}
	maxActions := opts.MaxActions
	if maxActions <= 0 {
		maxActions = DefaultDuplicateFixSweepMaxActions
	}
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}
	result := &DuplicateFixSweepResult{}
	for _, repo := range c.getRepos() {
		if result.Actions() >= maxActions {
			break
		}
		idx, err := c.openPRIndexFor(ctx, repo)
		if err != nil {
			return result, err
		}
		byNumber := map[int]*gh.PullRequest{}
		for _, pr := range idx.prs {
			if pr != nil {
				byNumber[pr.GetNumber()] = pr
			}
		}
		// closes maps a PR number to every issue key it closes, so a later
		// PR that also fixes an issue the keeper does not is not treated as
		// a duplicate (hivecommons/hive#26308).
		closes := map[int]map[string]bool{}
		for key, issueLinks := range idx.byIssue {
			for _, l := range issueLinks {
				if closes[l.PRNumber] == nil {
					closes[l.PRNumber] = map[string]bool{}
				}
				closes[l.PRNumber][key] = true
			}
		}
		for _, key := range sortedKeys(idx.byIssue) {
			if result.Actions() >= maxActions {
				break
			}
			links := idx.byIssue[key]
			if len(links) < 2 {
				continue
			}
			result.Pairs++
			events, err := c.resolveDuplicateFixGroup(ctx, repo, links, byNumber, closes, now())
			if err != nil {
				return result, err
			}
			if len(events) == 0 {
				result.Skipped++
			}
			for _, ev := range events {
				switch ev.Action {
				case DuplicateFixActionClosed:
					result.Closed = append(result.Closed, ev)
				case DuplicateFixActionCommented:
					result.Commented = append(result.Commented, ev)
				case DuplicateFixActionEscalated:
					result.Escalated = append(result.Escalated, ev)
				case DuplicateFixActionArbitrated:
					result.Arbitrated = append(result.Arbitrated, ev)
				}
				if opts.Audit != nil {
					opts.Audit(ev)
				}
			}
		}
		if result.Actions() > 0 {
			c.InvalidateOpenPRLinks(repo)
		}
	}
	return result, nil
}

func sortedKeys(m map[string][]OpenPRLink) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// resolveDuplicateFixGroup resolves one issue's open PRs, partitioned by
// base branch: the same fix on two release lines is the release process,
// not a duplicate (hivecommons/hive#26367; the merge train's
// mergeTrainSameLine serves the same one-PR-per-issue-per-line rule, except
// that it compares a PR with no base recorded as the same line while this
// partition groups empty bases apart), so each base line is resolved
// against its own keeper.
func (c *Client) resolveDuplicateFixGroup(ctx context.Context, repo string, links []OpenPRLink, byNumber map[int]*gh.PullRequest, closes map[int]map[string]bool, now time.Time) ([]DuplicateFixEvent, error) {
	first := byNumber[links[0].PRNumber]
	if first == nil {
		return nil, nil
	}
	// The issue must still be open: a closed issue is the supersession
	// sweep's territory (its merged closer decides), not this one's.
	issueOwner, issueRepoName := c.splitRepo(links[0].Repo)
	issue, _, err := c.client.Issues.Get(WithRESTCaller(ctx, "hive:duplicate_fix"), issueOwner, issueRepoName, links[0].Issue)
	if err != nil {
		c.logger.Warn("duplicate-fix sweep: could not read issue, skipping", slog.String("repo", links[0].Repo), slog.Int("issue", links[0].Issue), slog.String("error", err.Error()))
		return nil, nil
	}
	if issue != nil && !strings.EqualFold(issue.GetState(), "open") {
		return nil, nil
	}

	var order []string
	byBase := map[string][]*gh.PullRequest{}
	for _, link := range links {
		pr := byNumber[link.PRNumber]
		if pr == nil {
			continue
		}
		base := strings.ToLower(strings.TrimSpace(pr.GetBase().GetRef()))
		if _, seen := byBase[base]; !seen {
			order = append(order, base)
		}
		byBase[base] = append(byBase[base], pr)
	}
	var events []DuplicateFixEvent
	for _, base := range order {
		if len(byBase[base]) < 2 {
			continue
		}
		evs, err := c.resolveDuplicateFixLine(ctx, repo, links[0].Repo, links[0].Issue, byBase[base], closes, now)
		if err != nil {
			return events, err
		}
		events = append(events, evs...)
	}
	return events, nil
}

// resolveDuplicateFixLine resolves one base line of an issue's open PRs:
// the most ready PR (DuplicateFixBetter) that does not already owe the
// sweep a close is the keeper, every other eligible member is decided
// against it, and a member the sweep already announced a close on gets that
// close finished unless a person reopened it.
func (c *Client) resolveDuplicateFixLine(ctx context.Context, repo, issueRepo string, issueNumber int, prs []*gh.PullRequest, closes map[int]map[string]bool, now time.Time) ([]DuplicateFixEvent, error) {
	owner, repoName := c.splitRepo(repo)
	var eligible []*gh.PullRequest
	for _, pr := range prs {
		if pr == nil {
			continue
		}
		// An operator's hold or exemption is an instruction to leave the PR
		// alone, as every other sweep honours it — including keeper
		// candidacy: closing the group's duplicates in favour of a PR the
		// operator may still reject would settle the pair around a PR that
		// is itself off limits.
		labels := labelNames(pr.Labels)
		if c.isHeld(labels) || c.isExempt(labels) {
			continue
		}
		eligible = append(eligible, pr)
	}
	if len(eligible) < 2 {
		return nil, nil
	}
	facts := make(map[int]duplicateFixMemberFacts, len(eligible))
	for _, pr := range eligible {
		f, err := c.duplicateFixFactsFor(ctx, owner, repoName, pr, now)
		if err != nil {
			return nil, err
		}
		facts[pr.GetNumber()] = f
	}
	// The keeper pick, with its demotions, lives in
	// pickDuplicateFixKeeper (pr_duplicate_fix_arbitration.go): the most
	// ready PR that neither owes the sweep an announced close nor is
	// already settled behind another member of this line.
	sel, err := c.pickDuplicateFixKeeper(ctx, owner, repoName, eligible, facts, prs)
	if err != nil {
		return nil, err
	}
	keeper := sel.keeper
	if keeper == nil {
		// Every eligible member was demoted. When the demotions form a
		// mutual hold — a cycle of members each settled behind another, the
		// flipped-pick deadlock of hivecommons/hive#29523 — the arbitration
		// breaks it and this pass is done: members that also owe closes are
		// finished on a later pass, the way any announced close is retried.
		if cycle := duplicateFixMutualHoldCycle(sel.settledBehind); len(cycle) >= 2 {
			var members []*gh.PullRequest
			for _, pr := range eligible {
				if slices.Contains(cycle, pr.GetNumber()) {
					members = append(members, pr)
				}
			}
			return c.arbitrateMutualDuplicateHold(ctx, repo, issueRepo, issueNumber, members, sel.notices)
		}
		// Otherwise every member already owes the sweep a close, so there is
		// no keeper to resolve against: finish each announcement directly.
		// The pick visited every member, so its notice cache is complete.
		var events []DuplicateFixEvent
		for _, pr := range eligible {
			notice := sel.notices[pr.GetNumber()]
			if notice == nil {
				continue
			}
			ev, acted, err := c.finishAnnouncedDuplicateFixClose(ctx, repo, issueRepo, issueNumber, pr, notice)
			if err != nil {
				return events, err
			}
			if acted {
				events = append(events, ev)
			}
		}
		return events, nil
	}
	keeperFacts := facts[keeper.GetNumber()]

	var events []DuplicateFixEvent
	for _, pr := range eligible {
		if pr.GetNumber() == keeper.GetNumber() {
			continue
		}
		// A PR that also closes an issue the keeper does not close is not a
		// duplicate: closing it would drop the only fix for that issue
		// (hivecommons/hive#26308).
		if extra := duplicateFixExtraIssues(closes[pr.GetNumber()], closes[keeper.GetNumber()]); len(extra) > 0 {
			c.logger.Info("duplicate-fix sweep: PR also closes issues the keeper does not, left open",
				slog.String("repo", repo), slog.Int("issue", issueNumber), slog.Int("keeper", keeper.GetNumber()),
				slog.Int("pr", pr.GetNumber()), slog.String("other_issues", strings.Join(extra, ",")))
			continue
		}
		event, err := c.resolveDuplicateFixPair(ctx, repo, keeper, pr, issueNumber, issueRepo, keeperFacts.checks, keeperFacts.stale, now, duplicateFixCommentSet{
			close:    RenderDuplicateFixComment(keeper.GetNumber(), issueNumber, false),
			human:    RenderDuplicateFixComment(keeper.GetNumber(), issueNumber, true),
			relay:    RenderDuplicateFixRelayComment(keeper.GetNumber(), issueNumber),
			escalate: duplicateFixMarker + "\n" + renderDuplicateFixEscalationComment(keeper.GetNumber(), issueNumber, keeperFacts.checks, keeperFacts.stale),
		})
		if err != nil {
			return events, err
		}
		if event != nil {
			events = append(events, *event)
		}
	}
	return events, nil
}

// duplicateFixExtraIssues lists, sorted, the issue keys later closes that
// keeper does not.
func duplicateFixExtraIssues(later, keeper map[string]bool) []string {
	var extra []string
	for key := range later {
		if !keeper[key] {
			extra = append(extra, key)
		}
	}
	sort.Strings(extra)
	return extra
}

// duplicateFixCommentSet carries the four notice bodies one pair resolution
// may post, pre-rendered for its caller's flavour: the same-issue sweep
// names the shared issue, the dedupe-action sweep (hivecommons/hive#26376)
// names the checklist that verified the pair. Everything else about the
// write — the marker, the filters, the author rules, the verdict — is shared
// in resolveDuplicateFixPair, so the two callers cannot drift apart.
type duplicateFixCommentSet struct {
	close    string
	human    string
	relay    string
	escalate string
}

// resolveDuplicateFixPair decides and acts on ONE later pull request against
// one keeper: the same guards, author rules and DecideDuplicateFix verdict
// for every caller. It returns nil (nothing to do: held, exempt, an adoption
// pair, or already commented), one event for an action taken or a gate
// suppression, or an error. The caller renders the four notice bodies for
// its own flavour and computes the keeper's check state and staleness once.
func (c *Client) resolveDuplicateFixPair(ctx context.Context, repo string, keeper, later *gh.PullRequest, issue int, issueRepo string, earlierChecks DuplicateFixCheckState, earlierStale bool, now time.Time, comments duplicateFixCommentSet) (*DuplicateFixEvent, error) {
	// Every body posted below (comments.escalate, comments.human,
	// comments.relay, comments.close) carries duplicateFixMarker, so a later
	// sweep finds the pair already commented and skips it
	// (findDuplicateFixComment).
	owner, repoName := c.splitRepo(repo)
	labels := labelNames(later.Labels)
	// An operator's hold or exemption is an instruction to leave the PR
	// alone, as every other sweep honours it.
	if c.isHeld(labels) || c.isExempt(labels) {
		return nil, nil
	}
	// A stage-074 adoption pair is not a duplicate: the superseding App
	// PR carries the original's commits and closes the original when it
	// merges. Closing the adoptee as "duplicate of" the PR it supersedes
	// (hivecommons/hive#14977 → #14947) undoes the adoption.
	if PRSupersedes(later.GetBody(), keeper.GetNumber()) || PRSupersedes(keeper.GetBody(), later.GetNumber()) {
		c.logger.Info("duplicate-fix sweep: adoption pair left to the stage pass", slog.String("repo", repo), slog.Int("issue", issue), slog.Int("keeper", keeper.GetNumber()), slog.Int("pr", later.GetNumber()))
		return nil, nil
	}
	notice, err := c.findDuplicateFixComment(ctx, owner, repoName, later.GetNumber())
	if err != nil {
		return nil, err
	}
	if notice != nil {
		// The sweep already spoke on this PR (findDuplicateFixComment only
		// returns one of the hive's own comments, so a forged marker neither
		// suppresses the pair nor directs a close). When that notice
		// announced a close that never landed, finish it
		// (hivecommons/hive#26367); every other flavour meant the PR to stay
		// open, so it is left as it is.
		ev, acted, err := c.finishAnnouncedDuplicateFixClose(ctx, repo, issueRepo, issue, later, notice)
		if err != nil {
			return nil, err
		}
		if acted {
			return &ev, nil
		}
		return nil, nil
	}
	laterChecks, err := c.duplicateFixCheckState(ctx, owner, repoName, later)
	if err != nil {
		return nil, err
	}
	laterRelay := c.duplicateFixIsRelay(later)
	facts := DuplicateFixFacts{
		EarlierChecks: earlierChecks,
		LaterChecks:   laterChecks,
		EarlierStale:  earlierStale,
		LaterHuman:    !laterRelay && c.duplicateFixIsHuman(later),
		LaterRelay:    laterRelay,
	}
	verdict := DecideDuplicateFix(facts)
	event := &DuplicateFixEvent{
		Repo:      repo,
		Number:    later.GetNumber(),
		Author:    later.GetUser().GetLogin(),
		IssueRepo: issueRepo,
		Issue:     issue,
		KeeperPR:  keeper.GetNumber(),
	}
	// Write-back gate: the later PR may be a contributor's. Below the
	// level duplicate_fix_notice needs, or without the opt-in label,
	// the pair is logged and nothing is written on it.
	item := c.sentinelWritebackItem(later)
	item.HiveAuthored = item.HiveAuthored || !facts.LaterHuman
	if d := c.WritebackAllowed(repo, item, writeback.KindDuplicateFixNotice, comments.human); !d.Allowed {
		event.Action = DuplicateFixActionSuppressed
		event.Reason = "write-back gate: " + d.Reason
		return event, nil
	}
	switch verdict {
	case DuplicateFixVerdictEscalate:
		event.Action = DuplicateFixActionEscalated
		event.Reason = "keeper-red-loser-green"
		if earlierChecks != DuplicateFixChecksRed {
			event.Reason = "keeper-stale-loser-green"
		}
		if err := c.CreateIssueComment(ctx, repo, later.GetNumber(), comments.escalate); err != nil { // writeback:gated
			return nil, fmt.Errorf("commenting on duplicate PR %s#%d: %w", repo, later.GetNumber(), err)
		}
		if err := c.parkSupersededPR(ctx, repo, later.GetNumber()); err != nil {
			return nil, err
		}
	case DuplicateFixVerdictCommentOnly:
		event.Action = DuplicateFixActionCommented
		event.Reason = fmt.Sprintf("duplicate-of:%d", keeper.GetNumber())
		body := comments.human
		if facts.LaterRelay {
			body = comments.relay
		}
		if err := c.CreateIssueComment(ctx, repo, later.GetNumber(), body); err != nil { // writeback:gated
			return nil, fmt.Errorf("commenting on duplicate PR %s#%d: %w", repo, later.GetNumber(), err)
		}
	default:
		event.Action = DuplicateFixActionClosed
		event.Reason = fmt.Sprintf("duplicate-of:%d", keeper.GetNumber())
		if err := c.CreateIssueComment(ctx, repo, later.GetNumber(), comments.close); err != nil { // writeback:gated
			return nil, fmt.Errorf("commenting on duplicate PR %s#%d: %w", repo, later.GetNumber(), err)
		}
		if err := c.labelAndCloseSupersededPR(ctx, owner, repoName, later.GetNumber()); err != nil {
			return nil, err
		}
	}
	c.logger.Info("duplicate-fix sweep: resolved duplicate PR pair",
		slog.String("repo", repo), slog.Int("issue", issue), slog.Int("keeper", keeper.GetNumber()),
		slog.Int("pr", later.GetNumber()), slog.String("action", event.Action), slog.String("reason", event.Reason),
		slog.String("earlier_checks", string(earlierChecks)), slog.String("later_checks", string(laterChecks)))
	return event, nil
}

// duplicateFixMemberFacts is one eligible member's readiness candidate plus
// the raw signals the loser verdict re-uses.
type duplicateFixMemberFacts struct {
	candidate DuplicateFixCandidate
	checks    DuplicateFixCheckState
	stale     bool
}

// duplicateFixFactsFor collects one eligible member's readiness signals.
// The single-PR read (files, mergeability) and the review list degrade on
// failure — the listing's PR still answers checks, labels and age, and one
// unreadable detail must not wedge the group — while a check-run failure is
// returned, as it always was, so the sweep retries the group next pass.
func (c *Client) duplicateFixFactsFor(ctx context.Context, owner, repo string, pr *gh.PullRequest, now time.Time) (duplicateFixMemberFacts, error) {
	checks, err := c.duplicateFixCheckState(ctx, owner, repo, pr)
	if err != nil {
		return duplicateFixMemberFacts{}, err
	}
	stale := now.Sub(pr.GetUpdatedAt().Time) > DuplicateFixStaleAfter
	complete, mergeable := 0, false
	if full, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:duplicate_fix"), owner, repo, pr.GetNumber()); err != nil {
		c.logger.Warn("duplicate-fix sweep: could not read PR details, scoring on the listing alone",
			slog.String("repo", owner+"/"+repo), slog.Int("pr", pr.GetNumber()), slog.String("error", err.Error()))
	} else if full != nil {
		complete = full.GetChangedFiles() + full.GetAdditions() + full.GetDeletions()
		mergeable = full.GetMergeable()
	}
	approved, err := c.duplicateFixApprovedOnHead(ctx, owner, repo, pr)
	if err != nil {
		c.logger.Warn("duplicate-fix sweep: could not read reviews, scoring as unapproved",
			slog.String("repo", owner+"/"+repo), slog.Int("pr", pr.GetNumber()), slog.String("error", err.Error()))
	}
	return duplicateFixMemberFacts{
		candidate: DuplicateFixCandidate{
			Number:      pr.GetNumber(),
			MergeLabels: c.approvalLabels(labelNames(pr.Labels)),
			Approved:    approved,
			Green:       checks == DuplicateFixChecksGreen,
			Mergeable:   checks == DuplicateFixChecksGreen && mergeable && !stale,
			Complete:    complete,
			CreatedAt:   pr.GetCreatedAt().Time,
		},
		checks: checks,
		stale:  stale,
	}, nil
}

// duplicateFixApprovedOnHead reports whether the PR's head SHA carries an
// approving review verdict: the newest APPROVED or CHANGES_REQUESTED review
// on the head from a reviewer with a standing relationship to the repository
// (trustedCommentAssociations, the same filter the protection facts and the
// comment router apply) says approved. Reviews on older commits are stale
// and never count, and neither does a verdict any GitHub user can leave
// without write access: the pick this feeds closes a PR, so an untrusted
// approval must not buy readiness (hivecommons/hive#26367 review).
func (c *Client) duplicateFixApprovedOnHead(ctx context.Context, owner, repo string, pr *gh.PullRequest) (bool, error) {
	sha := pr.GetHead().GetSHA()
	if sha == "" {
		return false, nil
	}
	var newest time.Time
	approved := false
	opts := &gh.ListOptions{PerPage: 100}
	for {
		reviews, resp, err := c.client.PullRequests.ListReviews(WithRESTCaller(ctx, "hive:duplicate_fix"), owner, repo, pr.GetNumber(), opts)
		if err != nil {
			return false, fmt.Errorf("listing reviews for %s/%s#%d: %w", owner, repo, pr.GetNumber(), err)
		}
		for _, r := range reviews {
			if r == nil || r.GetCommitID() != sha {
				continue
			}
			if !trustedCommentAssociations[strings.ToUpper(strings.TrimSpace(r.GetAuthorAssociation()))] {
				continue
			}
			state := r.GetState()
			if state != string(ReviewDecisionApproved) && state != string(ReviewDecisionChangesRequested) {
				continue
			}
			at := r.GetSubmittedAt().Time
			if newest.IsZero() || at.After(newest) {
				newest = at
				approved = state == string(ReviewDecisionApproved)
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return approved, nil
		}
		opts.Page = resp.NextPage
	}
}

// finishAnnouncedDuplicateFixClose finishes a close the sweep announced but
// never completed (hivecommons/hive#26367): the "Closing as duplicate"
// notice landed, a later write — the label, the close — failed, and the
// marker used to make every later sweep skip the PR for good, so #26138 and
// #26161 carried the comment and never got hive/superseded. The close is
// retried while the PR is still open, the notice still names its keeper,
// the notice's author is verified as one of the hive's own accounts (not
// the legacy any-author fallback: at merge-base a forged marker could only
// suppress the sweep, and this retry must not hand it the stronger power to
// direct a close — a hive that cannot name its own accounts leaves the
// announced close unfinished rather than act on a notice it cannot
// attribute), that keeper is still open (one that closed without merging
// since the announcement may have been the wrong pick, and closing the
// announced duplicate now could drop the issue's only remaining fix), no
// person reopened the PR after the announcement, its author is still not a
// person's, and the write-back gate — evaluated with the same forcing the
// fresh close path applies, so the retry can never be stricter than the
// announcement — still allows the sweep to write on it. Every other notice
// flavour (a person's PR, a relay's, an escalation) announced no close, so
// it is left as it is.
func (c *Client) finishAnnouncedDuplicateFixClose(ctx context.Context, repo, issueRepo string, issueNumber int, pr *gh.PullRequest, notice *gh.IssueComment) (DuplicateFixEvent, bool, error) {
	owner, repoName := c.splitRepo(repo)
	body := notice.GetBody()
	if !strings.Contains(body, duplicateFixClosePhrase) {
		return DuplicateFixEvent{}, false, nil
	}
	keeper := duplicateFixAnnouncedKeeper(body)
	if keeper <= 0 {
		return DuplicateFixEvent{}, false, nil
	}
	if supersessionHasLabel(pr, SupersessionKeepOpenLabel) {
		return DuplicateFixEvent{}, false, nil
	}
	if !c.knowsOwnAccounts() || !c.isHiveAccount(notice.GetUser()) {
		c.logger.Info("duplicate-fix sweep: notice authorship not verified against the hive's own accounts, leaving the announced close unfinished",
			slog.String("repo", repo), slog.Int("pr", pr.GetNumber()), slog.Int("keeper", keeper))
		return DuplicateFixEvent{}, false, nil
	}
	// The keeper is read from the notice, not the current group, so it must
	// be re-read from the forge before its name is acted on: a merged keeper
	// closes the issue (and a closed issue never reaches this retry), but
	// one that closed without merging leaves the announced duplicate as
	// possibly the issue's only remaining fix.
	keeperPR, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:duplicate_fix"), owner, repoName, keeper)
	if err != nil {
		c.logger.Warn("duplicate-fix sweep: could not read the announced keeper, skipping the close retry",
			slog.String("repo", repo), slog.Int("pr", pr.GetNumber()), slog.Int("keeper", keeper), slog.String("error", err.Error()))
		return DuplicateFixEvent{}, false, nil
	}
	if keeperPR != nil && !strings.EqualFold(keeperPR.GetState(), "open") {
		c.logger.Info("duplicate-fix sweep: the announced keeper is no longer open, leaving the announced close unfinished",
			slog.String("repo", repo), slog.Int("pr", pr.GetNumber()), slog.Int("keeper", keeper))
		return DuplicateFixEvent{}, false, nil
	}
	// The hive only closes, never reopens, so a reopened event after the
	// announcement is a person's doing: the PR is off limits.
	reopened, err := c.duplicateFixReopenedSince(ctx, owner, repoName, pr.GetNumber(), notice.GetCreatedAt().Time)
	if err != nil {
		return DuplicateFixEvent{}, false, err
	}
	if reopened {
		c.logger.Info("duplicate-fix sweep: a person reopened the announced duplicate, leaving it open",
			slog.String("repo", repo), slog.Int("pr", pr.GetNumber()), slog.Int("keeper", keeper))
		return DuplicateFixEvent{}, false, nil
	}
	// The author may have been re-attributed since the announcement; a
	// person's PR is never closed and a relay's is its own hive's to close.
	laterRelay := c.duplicateFixIsRelay(pr)
	laterHuman := !laterRelay && c.duplicateFixIsHuman(pr)
	if laterHuman || laterRelay {
		return DuplicateFixEvent{}, false, nil
	}
	// Write-back gate with the same forcing the fresh close path applies
	// (resolveDuplicateFixPair): a loser that is not a person's passes as
	// the hive's own, so announce and retry cannot apply different gate
	// policies to the same PR — an agent's PR under a person's login would
	// otherwise be refused in a default-mode repo without the opt-in label,
	// stranding the announced close exactly as before #26367.
	item := c.sentinelWritebackItem(pr)
	item.HiveAuthored = item.HiveAuthored || !laterHuman
	if d := c.WritebackAllowed(repo, item, writeback.KindDuplicateFixNotice, body); !d.Allowed {
		c.logger.Info("duplicate-fix sweep: write-back gate refused the announced close retry",
			slog.String("repo", repo), slog.Int("pr", pr.GetNumber()), slog.Int("keeper", keeper), slog.String("reason", d.Reason))
		return DuplicateFixEvent{}, false, nil
	}
	if err := c.labelAndCloseSupersededPR(ctx, owner, repoName, pr.GetNumber()); err != nil {
		return DuplicateFixEvent{}, false, err
	}
	c.logger.Info("duplicate-fix sweep: finished the announced close",
		slog.String("repo", repo), slog.Int("pr", pr.GetNumber()), slog.Int("keeper", keeper))
	return DuplicateFixEvent{
		Repo:      repo,
		Number:    pr.GetNumber(),
		Author:    pr.GetUser().GetLogin(),
		IssueRepo: issueRepo,
		Issue:     issueNumber,
		KeeperPR:  keeper,
		Action:    DuplicateFixActionClosed,
		Reason:    fmt.Sprintf("duplicate-of:%d", keeper),
	}, true, nil
}

// duplicateFixReopenedSince reports whether the PR was reopened after
// since. The hive never reopens what it closes, so any reopened event is a
// person's.
func (c *Client) duplicateFixReopenedSince(ctx context.Context, owner, repo string, number int, since time.Time) (bool, error) {
	opts := &gh.ListOptions{PerPage: 100}
	for {
		events, resp, err := c.client.Issues.ListIssueTimeline(WithRESTCaller(ctx, "hive:duplicate_fix"), owner, repo, number, opts)
		if err != nil {
			return false, fmt.Errorf("listing timeline for %s/%s#%d: %w", owner, repo, number, err)
		}
		for _, ev := range events {
			if ev != nil && strings.EqualFold(ev.GetEvent(), "reopened") && ev.GetCreatedAt().Time.After(since) {
				return true, nil
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return false, nil
		}
		opts.Page = resp.NextPage
	}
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

func duplicateFixStaleNote(stale bool) string {
	if stale {
		return " and it has had no update for over 24h"
	}
	return ""
}

// duplicateFixIsHuman: the hive's author/* attribution is authoritative
// when present — author/human is a person, author/clanker or another
// author/* is an agent run under a person's login and may be closed. With
// no attribution yet, any login that is not the hive's identity or a bot
// is treated as a person.
// duplicateFixIsRelay: the author has a contributor profile on this hive
// (SetRelayKnownFunc) and no author/human attribution says otherwise.
func (c *Client) duplicateFixIsRelay(pr *gh.PullRequest) bool {
	for _, l := range pr.Labels {
		name := strings.ToLower(strings.TrimSpace(l.GetName()))
		if strings.HasPrefix(name, duplicateFixAuthorLabelPrefix) {
			return name != duplicateFixHumanLabel && c.IsRelayContributorLogin(pr.GetUser().GetLogin())
		}
	}
	return c.IsRelayContributorLogin(pr.GetUser().GetLogin())
}

func (c *Client) duplicateFixIsHuman(pr *gh.PullRequest) bool {
	for _, l := range pr.Labels {
		name := strings.ToLower(strings.TrimSpace(l.GetName()))
		if strings.HasPrefix(name, duplicateFixAuthorLabelPrefix) {
			return name == duplicateFixHumanLabel
		}
	}
	identity := c.getHiveIdentity()
	if identity.AppLogin == "" {
		identity.AppLogin = c.appBotLogin
	}
	return supersessionIsHuman(pr.GetUser().GetLogin(), pr.GetUser().GetType(), identity)
}

// findDuplicateFixComment returns the sweep's marker comment on the PR, nil
// when none has been posted. Only one of the hive's own accounts counts
// (markerAuthorTrusted, the findOwnMarkerComment rule): anyone who can
// comment can type the marker, and the notice drives privileged writes —
// the announced-close retry and the park release both read state back out
// of it — so a comment of unverified authorship must not be read as the
// hive's. A hive that cannot name its own accounts keeps the legacy
// any-author rule.
func (c *Client) findDuplicateFixComment(ctx context.Context, owner, repo string, number int) (*gh.IssueComment, error) {
	comment, found, err := findMarkerCommentWhere(WithRESTCaller(ctx, "hive:duplicate_fix"), c.client, owner, repo, number, duplicateFixMarker, func(cm *gh.IssueComment) bool {
		return c.markerAuthorTrusted(cm.GetUser())
	})
	if err != nil {
		return nil, fmt.Errorf("listing comments on %s/%s#%d: %w", owner, repo, number, err)
	}
	if !found || comment == nil {
		return nil, nil
	}
	return comment, nil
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
