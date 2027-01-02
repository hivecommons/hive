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

// Mutual-hold arbitration (hivecommons/hive#29523 section 2). The readiness
// pick's signals — green checks, mergeability — flap while both authors keep
// pushing, and a PR the sweep had already settled behind another could still
// win the pick on a later pass, so two relay PRs on one issue each ended up
// carrying the sweep's superseded notice naming the other: each returned to
// its contributor and was held behind the other, and nothing could merge
// until a person picked a vehicle (#29416 and #29427, both `Fixes #29407`,
// 2027-01-01). Two changes close that, both in the dedupe lane that already
// resolves same-issue pairs:
//
//   - The keeper pick no longer re-decides a settled pair
//     (resolveDuplicateFixLine): a member whose notice already names another
//     member of the same line is demoted from keeper candidacy, exactly like
//     a member that owes the sweep a close, so the pick cannot flip a
//     settlement and manufacture a mutual hold.
//   - A mutual hold that already exists is arbitrated automatically: the
//     vehicle is the member with the fewest surviving mutation mutants at
//     its latest head, then the newest head, then the earliest-opened PR —
//     the rule the owner applied by hand on 2027-01-01 (#29427 over #29416,
//     3 vs 6 surviving mutants). The vehicle's notice is rewritten to a
//     released flavour that names no keeper, so the settlement read
//     (DuplicateFixSupersededBy) stops holding it and it returns to its
//     normal path; a cycle member whose notice does not name the vehicle is
//     re-pointed at it. A maintainer overrides the pick the existing way:
//     park either PR (a hold label keeps the sweep off both).

// DuplicateFixArbitrationCandidate is one mutual-hold member as the vehicle
// pick reads it.
type DuplicateFixArbitrationCandidate struct {
	Number int
	// Mutants is the surviving-mutant count of the PR's mutation report at
	// its current head. MutantsAtHead is false when no usable report names
	// the current head — none posted, a report for an older head, an
	// errored, budgeted or misrouted run — in which case the count does not
	// order the pair at all: untested is not clean, and neither is a smaller
	// count from a run that covered fewer packages.
	Mutants       int
	MutantsAtHead bool
	// HeadAt is the head commit's committer date; zero when it could not be
	// read, in which case only the later tie-breaks order the pair.
	HeadAt time.Time
	// CreatedAt is the PR's creation time: the final tie-break.
	CreatedAt time.Time
}

// DuplicateFixArbitrationBetter reports whether a is the vehicle over b:
// fewest surviving mutation mutants at the latest head first — only when
// both sides carry a usable count at their current head — then the newest
// head, then the earliest-opened PR, then the lower number. This is the rule
// hivecommons/hive#29523 prescribes for the mutual hold, and it is
// deliberately independent of the readiness pick's flapping signals (checks
// and mergeability): a rule that re-read them would flip with them.
func DuplicateFixArbitrationBetter(a, b DuplicateFixArbitrationCandidate) bool {
	if a.MutantsAtHead && b.MutantsAtHead && a.Mutants != b.Mutants {
		return a.Mutants < b.Mutants
	}
	if !a.HeadAt.Equal(b.HeadAt) && !a.HeadAt.IsZero() && !b.HeadAt.IsZero() {
		return a.HeadAt.After(b.HeadAt)
	}
	if !a.CreatedAt.Equal(b.CreatedAt) && !a.CreatedAt.IsZero() && !b.CreatedAt.IsZero() {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.Number < b.Number
}

// The mutation advisory workflow's PR comment (src/scripts/mutation-report.sh):
// the marker it opens with, the login its GITHUB_TOKEN attributes the comment
// to (the workflow's own upsert filters on it, and so does the read, so a
// body anyone else pasted is not a report), and the pieces the count is read
// from.
const (
	mutationReportMarker = "<!-- hive-mutation -->"
	mutationReportBot    = "github-actions[bot]"
)

var (
	// The head value is matched for exact equality against the PR's head
	// SHA, so its charset is not constrained here.
	mutationReportHeadRe      = regexp.MustCompile("(?m)^Head `([^`\r\n]+)`\\.$")
	mutationReportSurvivorsRe = regexp.MustCompile(`gremlins found \*\*([0-9]+) surviving mutant\(s\)\*\*`)
)

// mutationSurvivorsAtHead reads the surviving-mutant count a mutation report
// body carries for head. It returns ok=false when the body is not a usable
// report for that head: not a report at all (the marker must open the body,
// the way the workflow writes it), a report for a different or unnamed head
// (the pass flavour's one-line "Resolved" note names none), or a report that
// declares its own results incomplete — an errored package, the mutation
// budget running out, mutants misrouted by diff matching. A green run that
// names the head and killed every mutant counts, as zero.
func mutationSurvivorsAtHead(body, head string) (int, bool) {
	if head == "" || !strings.HasPrefix(body, mutationReportMarker) {
		return 0, false
	}
	for _, incomplete := range []string{
		"mutation budget ran out",
		"gremlins did not produce a report",
		"were SKIPPED**: gremlins did not recognise the diff",
	} {
		if strings.Contains(body, incomplete) {
			return 0, false
		}
	}
	m := mutationReportHeadRe.FindStringSubmatch(body)
	if m == nil || !strings.EqualFold(m[1], head) {
		return 0, false
	}
	if s := mutationReportSurvivorsRe.FindStringSubmatch(body); s != nil {
		n, err := strconv.Atoi(s[1])
		if err != nil {
			return 0, false
		}
		return n, true
	}
	if strings.Contains(body, "were killed.") || strings.Contains(body, "No mutants in changed files") {
		return 0, true
	}
	return 0, false
}

// duplicateFixMutationSurvivors reads pr's mutation report and returns the
// surviving-mutant count at its current head. A PR with no report, or one
// not at the head, returns ok=false without error; a comment read that
// fails is returned so the caller can decline to arbitrate on half the
// evidence rather than score a missing report as clean.
func (c *Client) duplicateFixMutationSurvivors(ctx context.Context, owner, repo string, pr *gh.PullRequest) (int, bool, error) {
	head := pr.GetHead().GetSHA()
	if head == "" {
		return 0, false, nil
	}
	comments, err := c.listIssueComments(WithRESTCaller(ctx, "hive:duplicate_fix"), owner, repo, pr.GetNumber())
	if err != nil {
		return 0, false, err
	}
	for _, cm := range comments {
		if cm == nil || !strings.HasPrefix(cm.GetBody(), mutationReportMarker) {
			continue
		}
		if safeGetLogin(cm.GetUser()) != mutationReportBot {
			continue
		}
		count, atHead := mutationSurvivorsAtHead(cm.GetBody(), head)
		return count, atHead, nil
	}
	return 0, false, nil
}

// duplicateFixMutualHoldCycle returns the members of a mutual hold: a set of
// line members whose notices each name another member of the set, so every
// one of them is settled behind another and none can win the keeper pick.
// settledBehind maps each already-settled member to the line member its
// notice names. The chain is followed from every member; one that returns to
// its start is the cycle. Nil when no cycle exists — a chain that ends at a
// member with no notice, or at one outside the settled set, is an ordinary
// settled loser behind a real keeper, not a mutual hold.
func duplicateFixMutualHoldCycle(settledBehind map[int]int) []int {
	for start := range settledBehind {
		cycle := []int{start}
		cur := start
		for {
			next, ok := settledBehind[cur]
			if !ok {
				break
			}
			if next == start {
				return cycle
			}
			if slices.Contains(cycle, next) {
				break
			}
			cycle = append(cycle, next)
			cur = next
		}
	}
	return nil
}

// duplicateFixKeeperSelection is pickDuplicateFixKeeper's answer.
type duplicateFixKeeperSelection struct {
	// keeper is the most ready eligible member that is neither owing the
	// sweep an announced close nor already settled behind another member of
	// the line; nil when every eligible member was demoted.
	keeper *gh.PullRequest
	// settledBehind maps each eligible member the sweep's own notice
	// settled behind another member of the line to that member. A member
	// that owes a close is left out of it, because finishing that close
	// dissolves a cycle the honest way.
	settledBehind map[int]int
	// notices caches the sweep's own notice on each eligible member the
	// pick visited (nil where there is none). When keeper is nil the pick
	// visited every member, so the cache is complete.
	notices map[int]*gh.IssueComment
}

// pickDuplicateFixKeeper runs the readiness pick over one base line's
// eligible members (resolveDuplicateFixLine). A PR carrying one of the
// sweep's own close-flavour notices already owes the sweep a close (or a
// person reopened it, which the retry honours too): winning the pick would
// settle the group around a PR the sweep has promised to close, and could
// close the notice's keeper as a duplicate of its own announced duplicate,
// so such a PR is demoted and the pick runs again without it. A PR the
// sweep's own notice already settled behind another member of the line is
// demoted too (hivecommons/hive#29523): the readiness pick re-decides every
// pass from signals that flap — green checks, mergeability — and letting a
// settled loser win the pick on a later pass flipped the settlement and
// left each of the pair held behind the other (#29416/#29427).
func (c *Client) pickDuplicateFixKeeper(ctx context.Context, owner, repoName string, eligible []*gh.PullRequest, facts map[int]duplicateFixMemberFacts, line []*gh.PullRequest) (*duplicateFixKeeperSelection, error) {
	notices := map[int]*gh.IssueComment{}
	noticeFor := func(pr *gh.PullRequest) (*gh.IssueComment, error) {
		if n, ok := notices[pr.GetNumber()]; ok {
			return n, nil
		}
		n, err := c.findDuplicateFixComment(ctx, owner, repoName, pr.GetNumber())
		if err != nil {
			return nil, err
		}
		notices[pr.GetNumber()] = n
		return n, nil
	}
	inLine := map[int]bool{}
	for _, pr := range line {
		inLine[pr.GetNumber()] = true
	}
	settledBehind := map[int]int{}
	demote := func(pr *gh.PullRequest) (bool, error) {
		notice, err := noticeFor(pr)
		if err != nil {
			return false, err
		}
		if notice == nil {
			return false, nil
		}
		if strings.Contains(notice.GetBody(), duplicateFixClosePhrase) {
			return true, nil
		}
		named := duplicateFixAnnouncedKeeper(notice.GetBody())
		if named <= 0 || named == pr.GetNumber() || !inLine[named] {
			return false, nil
		}
		settledBehind[pr.GetNumber()] = named
		return true, nil
	}
	sel := &duplicateFixKeeperSelection{settledBehind: settledBehind, notices: notices}
	demoted := map[int]bool{}
	for {
		var best *gh.PullRequest
		for _, pr := range eligible {
			if demoted[pr.GetNumber()] {
				continue
			}
			if best == nil || DuplicateFixBetter(facts[pr.GetNumber()].candidate, facts[best.GetNumber()].candidate) {
				best = pr
			}
		}
		if best == nil {
			return sel, nil
		}
		demoteBest, err := demote(best)
		if err != nil {
			return nil, err
		}
		if !demoteBest {
			sel.keeper = best
			return sel, nil
		}
		demoted[best.GetNumber()] = true
	}
}

// arbitrateMutualDuplicateHold breaks a mutual hold the sweep's flipped
// picks created: members is the cycle (each settled behind another), notices
// the sweep's own notice on each. The vehicle is picked by
// DuplicateFixArbitrationBetter; its notice is rewritten to the released
// flavour, and a member whose notice does not name the vehicle is re-pointed
// at it. A member whose notice already names the vehicle — the pair case,
// where the loser's notice needed no change — is left exactly as it is.
//
// The rewrite is a privileged write: it directs parks and releases, so it
// runs only when the hive can name its own accounts and every notice in the
// cycle is one of them (the same refusal finishAnnouncedDuplicateFixClose
// applies — a forged marker must not steer the release), and each edit
// passes the write-back gate the fresh notice path applies.
func (c *Client) arbitrateMutualDuplicateHold(ctx context.Context, repo, issueRepo string, issueNumber int, members []*gh.PullRequest, notices map[int]*gh.IssueComment) ([]DuplicateFixEvent, error) {
	owner, repoName := c.splitRepo(repo)
	if !c.knowsOwnAccounts() {
		c.logger.Info("duplicate-fix sweep: mutual hold left alone, the hive cannot name its own accounts",
			slog.String("repo", repo), slog.Int("issue", issueNumber))
		return nil, nil
	}
	for _, pr := range members {
		notice := notices[pr.GetNumber()]
		if notice == nil || !c.isHiveAccount(notice.GetUser()) {
			c.logger.Info("duplicate-fix sweep: mutual hold left alone, a member's notice is not verifiably the hive's own",
				slog.String("repo", repo), slog.Int("issue", issueNumber), slog.Int("pr", pr.GetNumber()))
			return nil, nil
		}
	}

	cands := make(map[int]DuplicateFixArbitrationCandidate, len(members))
	for _, pr := range members {
		mutants, atHead, err := c.duplicateFixMutationSurvivors(ctx, owner, repoName, pr)
		if err != nil {
			return nil, err
		}
		headAt := time.Time{}
		if sha := pr.GetHead().GetSHA(); sha != "" {
			commit, _, err := c.client.Repositories.GetCommit(WithRESTCaller(ctx, "hive:duplicate_fix"), owner, repoName, sha, nil)
			if err != nil {
				c.logger.Warn("duplicate-fix sweep: could not date the head, scoring the arbitration on the later tie-breaks only",
					slog.String("repo", repo), slog.Int("pr", pr.GetNumber()), slog.String("error", err.Error()))
			} else if commit != nil {
				headAt = commit.GetCommit().GetCommitter().GetDate().Time
			}
		}
		cands[pr.GetNumber()] = DuplicateFixArbitrationCandidate{
			Number:        pr.GetNumber(),
			Mutants:       mutants,
			MutantsAtHead: atHead,
			HeadAt:        headAt,
			CreatedAt:     pr.GetCreatedAt().Time,
		}
	}
	var vehicle *gh.PullRequest
	for _, pr := range members {
		if vehicle == nil || DuplicateFixArbitrationBetter(cands[pr.GetNumber()], cands[vehicle.GetNumber()]) {
			vehicle = pr
		}
	}
	losers := make([]int, 0, len(members)-1)
	for _, pr := range members {
		if pr.GetNumber() != vehicle.GetNumber() {
			losers = append(losers, pr.GetNumber())
		}
	}
	sort.Ints(losers)
	memberNums := make([]any, 0, len(members))
	for _, pr := range members {
		memberNums = append(memberNums, pr.GetNumber())
	}
	c.logger.Info("duplicate-fix sweep: arbitrating a mutual hold",
		slog.String("repo", repo), slog.Int("issue", issueNumber), slog.Int("vehicle", vehicle.GetNumber()),
		slog.Any("members", memberNums))

	var events []DuplicateFixEvent
	for _, pr := range members {
		notice := notices[pr.GetNumber()]
		if notice == nil {
			continue
		}
		relay := c.duplicateFixIsRelay(pr)
		var body string
		if pr.GetNumber() == vehicle.GetNumber() {
			body = renderDuplicateFixArbitrationReleaseComment(vehicle.GetNumber(), issueNumber, losers, cands[vehicle.GetNumber()], cands[losers[0]])
		} else if duplicateFixAnnouncedKeeper(notice.GetBody()) == vehicle.GetNumber() {
			// The pair case: the loser's notice already points at the
			// vehicle, which is the pointer it was returned to its author
			// with. Rewriting it would only repeat it.
			continue
		} else {
			body = renderDuplicateFixArbitrationRepointComment(vehicle.GetNumber(), issueNumber, relay || !c.duplicateFixIsHuman(pr))
		}
		event := DuplicateFixEvent{
			Repo:      repo,
			Number:    pr.GetNumber(),
			Author:    pr.GetUser().GetLogin(),
			IssueRepo: issueRepo,
			Issue:     issueNumber,
			KeeperPR:  vehicle.GetNumber(),
			Action:    DuplicateFixActionArbitrated,
			Reason:    fmt.Sprintf("mutual-hold-arbitration:%d", vehicle.GetNumber()),
		}
		// Write-back gate with the same forcing the fresh notice path
		// applies (resolveDuplicateFixPair): a relay's or an agent's PR
		// passes as the hive's own, so the rewrite and the notice it
		// replaces can never be subject to different gate policies.
		item := c.sentinelWritebackItem(pr)
		item.HiveAuthored = item.HiveAuthored || !(!relay && c.duplicateFixIsHuman(pr))
		if d := c.WritebackAllowed(repo, item, writeback.KindDuplicateFixNotice, body); !d.Allowed {
			event.Action = DuplicateFixActionSuppressed
			event.Reason = "write-back gate: " + d.Reason
			events = append(events, event)
			continue
		}
		if _, _, err := c.client.Issues.EditComment(WithRESTCaller(ctx, "hive:duplicate_fix"), owner, repoName, notice.GetID(), &gh.IssueComment{Body: gh.Ptr(body)}); err != nil { // writeback:gated — WritebackAllowed consulted above
			return events, fmt.Errorf("rewriting the duplicate-fix notice on %s#%d: %w", repo, pr.GetNumber(), err)
		}
		events = append(events, event)
	}
	return events, nil
}

// renderDuplicateFixArbitrationReleaseComment is the body the vehicle's
// notice is rewritten to. It keeps the sweep's marker — so a later sweep
// sees it already spoke and neither re-comments nor re-decides the pair —
// but names no keeper, because duplicateFixSupersededByRe reads "Superseded
// by #<n>" out of any notice body and would re-settle the vehicle behind
// the very member it is being released from. The wording therefore avoids
// every phrase the settlement and escalation readers match: "Superseded by
// #<n>", "The hive kept #<n>" and "#<n> is the survivor".
func renderDuplicateFixArbitrationReleaseComment(vehicle, issue int, losers []int, vehicleCand, loserCand DuplicateFixArbitrationCandidate) string {
	rule := "fewest surviving mutation mutants at the latest head, then newest head, then earliest opened"
	if vehicleCand.MutantsAtHead && loserCand.MutantsAtHead {
		rule = fmt.Sprintf("fewest surviving mutation mutants at the latest head, %d vs %d", vehicleCand.Mutants, loserCand.Mutants)
	}
	named := make([]string, len(losers))
	for i, n := range losers {
		named[i] = fmt.Sprintf("#%d", n)
	}
	list := strings.Join(named, ", ")
	verb := "stay"
	fold := "they carry"
	if len(losers) == 1 {
		verb = "stays"
		fold = "it carries"
	}
	return fmt.Sprintf("%s\nMutual-hold arbitration: this PR and %s both fix #%d, and each had been held behind the other by an earlier flip of the readiness pick. "+
		"The automatic arbitration rule kept THIS PR as the vehicle (%s), so the hold naming it is released and this PR returns to its normal path. "+
		"%s %s superseded by this PR: close %s, or fold anything %s that this branch lacks into it. "+
		"A maintainer can override this pick by parking either PR with a hold label.",
		duplicateFixMarker, list, issue, rule, list, verb, list, fold)
}

// renderDuplicateFixArbitrationRepointComment is the body a cycle member's
// notice is rewritten to when it named another loser rather than the
// vehicle: the settlement opener points it at the vehicle, and the flavour
// follows the member's authorship the way the fresh notice path's does — a
// person's PR is left open, anything else is returned to its author as
// superseded.
func renderDuplicateFixArbitrationRepointComment(vehicle, issue int, toAuthor bool) string {
	if toAuthor {
		return fmt.Sprintf("%s\nSuperseded by #%d (fix for #%d). Mutual-hold arbitration re-pointed this notice at #%d, the vehicle the rule kept. "+
			"The merge queue carries one PR per issue, so this PR is held out of it and returned to its author; close it if #%d covers the change, or let the delegate decide.",
			duplicateFixMarker, vehicle, issue, vehicle, vehicle)
	}
	return fmt.Sprintf("%s\nSuperseded by #%d (fix for #%d). Mutual-hold arbitration re-pointed this notice at #%d, the vehicle the rule kept. "+
		"Leaving open because a person authored this PR; close it if #%d covers your change, or comment why both should land.",
		duplicateFixMarker, vehicle, issue, vehicle, vehicle)
}
