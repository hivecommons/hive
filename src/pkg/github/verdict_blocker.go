package github

// Verdict-named blockers (hivecommons/hive#15023).
//
// A contributor relay backs a blocked verdict with the repository's `blocked`
// label, but writes nothing the hive can read about WHAT it is blocked on, so
// only a human could ever lift it — and the next agent re-discovered the same
// dependency (projectbluefin/testsuite#975, blocked on server#450, was
// re-reported by eight agents in two weeks). When the verdict's reason names
// its blocker, the hub records it in a form the hive already lifts on close:
//
//   - an open issue becomes a native GitHub "blocked by" link, which holds
//     the issue while it is open and releases it the moment it closes (the
//     live blocked read, then the blocked sweep taking the label off) —
//     except the issue's own parent, which closes only after the issue itself
//     does: that report gets the issue form of the blocked-on marker instead
//     (hivecommons/hive#29166), which the blocked sweep ends once a pull
//     request that belongs to the parent merges;
//   - an open pull request becomes a `<!-- hive:blocked-on pr=… -->` marker
//     comment, which ReconcileBlockedIssues lifts once it merges or closes;
//   - anything else records nothing: a closed target, or one that does not
//     exist, holds nothing — the live blocked read returns unblocked and the
//     claim gate strips the label — while a target that cannot be read still
//     counts as blocked (hivecommons/hive#29179).

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/writeback"
)

// VerdictBlocker is one blocker reference parsed from a blocked verdict.
type VerdictBlocker struct {
	Repo   string // owner/repo
	Number int
}

// String renders the reference as owner/repo#N.
func (b VerdictBlocker) String() string {
	return b.Repo + "#" + strconv.Itoa(b.Number)
}

// verdictBlockerRefRE matches, leftmost first, a GitHub issue or PR URL, an
// owner/repo#N reference, or a bare #N. The qualified and bare forms consume
// the preceding character (Go regexp has no look-behind) so a reference glued
// to a word, a path or an HTML entity (`&#39;`) is not taken.
var verdictBlockerRefRE = regexp.MustCompile(
	`https?://github\.com/([A-Za-z0-9-]+/[A-Za-z0-9_.-]+)/(?:issues|pull)/(\d+)` +
		`|(?:^|[^A-Za-z0-9_./#&-])([A-Za-z0-9-]+/[A-Za-z0-9_.-]+)#(\d+)\b` +
		`|(?:^|[^A-Za-z0-9_./#&-])#(\d+)\b`)

// ParseVerdictBlocker returns the first blocker reference in a blocked
// verdict's reason. A bare #N names taskRepo. A reference to the task issue
// itself is skipped, so "#975 is blocked on server#450" yields server#450.
func ParseVerdictBlocker(reason, taskRepo string, taskNumber int) (VerdictBlocker, bool) {
	taskRepo = strings.TrimSpace(taskRepo)
	for _, m := range verdictBlockerRefRE.FindAllStringSubmatch(reason, -1) {
		var ref VerdictBlocker
		var num string
		switch {
		case m[1] != "":
			ref.Repo, num = m[1], m[2]
		case m[3] != "":
			ref.Repo, num = m[3], m[4]
		default:
			if taskRepo == "" {
				continue
			}
			ref.Repo, num = taskRepo, m[5]
		}
		n, err := strconv.Atoi(num)
		if err != nil || n <= 0 {
			continue
		}
		ref.Number = n
		if n == taskNumber && strings.EqualFold(ref.Repo, taskRepo) {
			continue
		}
		return ref, true
	}
	return VerdictBlocker{}, false
}

// VerdictBlockerOutcome is what RecordVerdictBlocker did.
type VerdictBlockerOutcome string

const (
	// VerdictBlockerLinked: a native "blocked by" link was added.
	VerdictBlockerLinked VerdictBlockerOutcome = "linked"
	// VerdictBlockerAlreadyLinked: the native link already existed.
	VerdictBlockerAlreadyLinked VerdictBlockerOutcome = "already_linked"
	// VerdictBlockerMarked: a blocked-on marker comment was posted — the pr=
	// form for a pull request, the issue= form for the issue's own parent.
	VerdictBlockerMarked VerdictBlockerOutcome = "marked"
	// VerdictBlockerAlreadyMarked: the marker comment already existed.
	VerdictBlockerAlreadyMarked VerdictBlockerOutcome = "already_marked"
	// VerdictBlockerClosed: the blocker is already closed; nothing recorded.
	VerdictBlockerClosed VerdictBlockerOutcome = "closed"
	// VerdictBlockerOwnFix: the named pull request closes the issue itself.
	// That is work in progress, not a block: nothing is recorded, and a
	// `blocked` label the hive put on for the report is taken off.
	VerdictBlockerOwnFix VerdictBlockerOutcome = "own_fix"
)

// RecordVerdictBlocker records blocker as what repo#number is blocked on. It
// reads the blocker once: an open issue is linked natively (unless the link
// exists), an open PR gets the blocked-on marker comment (unless it is
// already there), and a closed one records nothing. A read failure is
// returned and nothing is written.
func (c *Client) RecordVerdictBlocker(ctx context.Context, repo string, number int, blocker VerdictBlocker) (VerdictBlockerOutcome, error) {
	if c == nil || c.client == nil {
		return "", ErrNoGitHubClient
	}
	owner, repoName := c.splitRepo(repo)
	if err := validateRepoRef(owner, repoName); err != nil {
		return "", fmt.Errorf("RecordVerdictBlocker: %w", err)
	}
	bOwner, bRepo := c.splitRepo(blocker.Repo)
	if err := validateRepoRef(bOwner, bRepo); err != nil || number <= 0 || blocker.Number <= 0 {
		return "", fmt.Errorf("RecordVerdictBlocker: invalid blocker %q for %s/%s#%d", blocker.String(), owner, repoName, number)
	}
	item, err := c.WritebackItemForNumber(ctx, owner+"/"+repoName, number)
	if err != nil {
		return "", err
	}
	if d := c.WritebackAllowed(owner+"/"+repoName, item, writeback.KindGateComment, "blocked on "+blocker.String()); !d.Allowed {
		noteRefusedVerdictBlocker(owner+"/"+repoName, number, blocker)
		return "", fmt.Errorf("%w: %s", writeback.ErrSuppressed, d.Detail)
	}
	return c.writeVerdictBlocker(ctx, owner, repoName, number, blocker)
}

// writeVerdictBlocker is RecordVerdictBlocker's write, after the write-back
// gate has allowed it.
func (c *Client) writeVerdictBlocker(ctx context.Context, owner, repoName string, number int, blocker VerdictBlocker) (VerdictBlockerOutcome, error) {
	bOwner, bRepo := c.splitRepo(blocker.Repo)
	issue, _, err := c.client.Issues.Get(ctx, bOwner, bRepo, blocker.Number)
	if err != nil {
		return "", fmt.Errorf("reading blocker %s/%s#%d: %w", bOwner, bRepo, blocker.Number, err)
	}
	if !strings.EqualFold(issue.GetState(), "open") {
		return VerdictBlockerClosed, nil
	}
	if issue.IsPullRequest() {
		if pullRequestFixes(issue, bOwner+"/"+bRepo, owner+"/"+repoName, number) {
			// Blocked on its own fix, the issue would hold back the pull
			// request that ends the block (hivecommons/hive#27782).
			if ours, err := c.BlockedLabelAppliedByHive(ctx, owner+"/"+repoName, number); err == nil && ours {
				if err := c.LiftBlocked(ctx, owner+"/"+repoName, number); err != nil {
					return "", fmt.Errorf("lifting a block on its own fix from %s/%s#%d: %w", owner, repoName, number, err)
				}
			}
			return VerdictBlockerOwnFix, nil
		}
		posted, err := c.postBlockedOnPRMarker(ctx, owner+"/"+repoName, number, bOwner+"/"+bRepo, blocker.Number, verdictBlockerMarkerComment(bOwner+"/"+bRepo, blocker.Number))
		if err != nil {
			return "", err
		}
		if !posted {
			return VerdictBlockerAlreadyMarked, nil
		}
		return VerdictBlockerMarked, nil
	}
	// The issue's own parent is the one open issue a native link can never
	// release: the parent closes only after this issue does, and this issue is
	// parked blocked. The marker the blocked sweep can end goes on instead
	// (hivecommons/hive#29166).
	if isParent, err := c.blockerIsOwnParent(ctx, owner+"/"+repoName, number, bOwner+"/"+bRepo, blocker.Number); err != nil {
		return "", fmt.Errorf("reading the parent of %s/%s#%d: %w", owner, repoName, number, err)
	} else if isParent {
		posted, err := c.postBlockedOnMarkerComment(ctx, owner+"/"+repoName, number, blockedOnIssueMarker(bOwner+"/"+bRepo, blocker.Number), verdictBlockerParentMarkerComment(bOwner+"/"+bRepo, blocker.Number))
		if err != nil {
			return "", err
		}
		if !posted {
			return VerdictBlockerAlreadyMarked, nil
		}
		return VerdictBlockerMarked, nil
	}
	existing, err := c.fetchBlockedBy(ctx, owner, repoName, number)
	if err != nil {
		return "", fmt.Errorf("listing blockers of %s/%s#%d: %w", owner, repoName, number, err)
	}
	for _, b := range existing {
		if b.Number == blocker.Number && strings.EqualFold(b.Owner, bOwner) && strings.EqualFold(b.Repo, bRepo) {
			return VerdictBlockerAlreadyLinked, nil
		}
	}
	if err := c.AddBlockedBy(ctx, owner+"/"+repoName, number, issue.GetID()); err != nil {
		return "", err
	}
	return VerdictBlockerLinked, nil
}

// pullRequestFixes reports a pull request whose own title or body closes
// issueRepo#number.
func pullRequestFixes(pr *gh.Issue, prRepo, issueRepo string, number int) bool {
	_, closes := FindClosingKeywordReference(pr.GetTitle()+"\n"+pr.GetBody(), prRepo, issueRepo, number)
	return closes
}

// PullRequestFixesIssue reports whether prRepo#pr is an open pull request that
// closes issueRepo#number. A number that names an issue is not one.
func (c *Client) PullRequestFixesIssue(ctx context.Context, prRepo string, pr int, issueRepo string, number int) (bool, error) {
	if c == nil || c.client == nil {
		return false, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(prRepo)
	iOwner, iName := c.splitRepo(issueRepo)
	item, _, err := c.client.Issues.Get(ctx, owner, name, pr)
	if err != nil {
		return false, fmt.Errorf("reading %s/%s#%d: %w", owner, name, pr, err)
	}
	return item.IsPullRequest() && strings.EqualFold(item.GetState(), "open") && pullRequestFixes(item, owner+"/"+name, iOwner+"/"+iName, number), nil
}

// refusedVerdictBlockers remembers the blocker of a blocked verdict whose
// record the write-back gate refused, by issue. The blocked sweep, which may
// write to an issue whose `blocked` the hive applied itself, records it there
// instead of asking a person what the issue waits on. It is lost on a restart;
// the sweep then asks, as it does for a verdict that named nothing.
var refusedVerdictBlockers = struct {
	sync.Mutex
	m map[string]VerdictBlocker
}{m: map[string]VerdictBlocker{}}

func noteRefusedVerdictBlocker(repo string, number int, blocker VerdictBlocker) {
	refusedVerdictBlockers.Lock()
	defer refusedVerdictBlockers.Unlock()
	refusedVerdictBlockers.m[blockedOnSeenKey(repo, number)] = blocker
}

func refusedVerdictBlocker(repo string, number int) (VerdictBlocker, bool) {
	refusedVerdictBlockers.Lock()
	defer refusedVerdictBlockers.Unlock()
	blocker, ok := refusedVerdictBlockers.m[blockedOnSeenKey(repo, number)]
	return blocker, ok
}

func forgetRefusedVerdictBlocker(repo string, number int) {
	refusedVerdictBlockers.Lock()
	defer refusedVerdictBlockers.Unlock()
	delete(refusedVerdictBlockers.m, blockedOnSeenKey(repo, number))
}

// recordRefusedVerdictBlocker writes the blocker a worker named on an issue
// the sweep would otherwise ask a person about. The caller has asked the
// write-back gate. False when the blocker is closed or could not be recorded:
// a person is asked, as before.
func recordRefusedVerdictBlocker(ctx context.Context, client *Client, t blockedIssueTarget, blocker VerdictBlocker, logger *slog.Logger) bool {
	owner, name := client.splitRepo(t.repo)
	forgetRefusedVerdictBlocker(owner+"/"+name, t.number)
	outcome, err := client.writeVerdictBlocker(ctx, owner, name, t.number, blocker)
	if err != nil || outcome == VerdictBlockerClosed {
		logger.Info("blocked sweep: the blocker a worker named was not recorded; asking a person", "repo", t.repo, "issue", t.number, "blocker", blocker.String(), "outcome", string(outcome), "error", err)
		return false
	}
	logger.Info("blocked sweep: recorded the blocker a worker named", "repo", t.repo, "issue", t.number, "blocker", blocker.String(), "outcome", string(outcome))
	return true
}

// verdictBlockerCommentLead opens the text of the hive's own blocked-on PR
// comment; relayRepeatsOutsideEvent recognises the comment by it, so a PR the
// report only mentions does not replace the worker's outside-event wait
// (hivecommons/hive#28211).
const verdictBlockerCommentLead = "Hive: a contributor's agent reported this issue blocked on"

// verdictBlockerMarkerComment is the comment that carries the blocked-on
// marker for a PR a blocked verdict named.
func verdictBlockerMarkerComment(prRepo string, pr int) string {
	return BlockedOnMarker(prRepo, pr) + "\n" +
		fmt.Sprintf(verdictBlockerCommentLead+" %s#%d, an open pull request. The `%s` label is lifted when it merges or closes.", prRepo, pr, BlockedLabel)
}

// verdictBlockerParentMarkerComment is the comment that carries the blocked-on
// marker for the issue's own parent a blocked verdict named.
func verdictBlockerParentMarkerComment(parentRepo string, parent int) string {
	return blockedOnIssueMarker(parentRepo, parent) + "\n" +
		fmt.Sprintf(verdictBlockerCommentLead+" %s#%d, this issue's own parent. The `%s` label is lifted when a pull request that belongs to the parent merges, or the parent closes.", parentRepo, parent, BlockedLabel)
}

// postBlockedOnPRMarker posts comment, which must carry BlockedOnMarker(prRepo,
// pr), on repo#number unless a comment there already carries that marker.
// It is shared by a relay's blocked verdict (RecordVerdictBlocker) and a PR's
// Depends-on placement (SweepBlockedPRDependencies). A lane worker's blocked
// report posts its own comment (dashboard's parkLaneIssueOnBlocker). All build
// the marker with BlockedOnMarker, so the blocked sweep reads the same one
// whichever wrote it. Callers consult the write-back gate first.
// Reports whether a comment was posted.
func (c *Client) postBlockedOnPRMarker(ctx context.Context, repo string, number int, prRepo string, pr int, comment string) (bool, error) {
	return c.postBlockedOnMarkerComment(ctx, repo, number, BlockedOnMarker(prRepo, pr), comment)
}

// postBlockedOnMarkerComment posts comment, which must carry marker, on
// repo#number unless a comment there already carries that marker. It is
// postBlockedOnPRMarker for either marker form. Reports whether a comment was
// posted.
func (c *Client) postBlockedOnMarkerComment(ctx context.Context, repo string, number int, marker, comment string) (bool, error) {
	if !strings.Contains(comment, marker) {
		return false, fmt.Errorf("blocked-on comment for %s#%d does not carry its marker", repo, number)
	}
	posted, err := c.IssueCommentsContain(ctx, repo, number, marker)
	if err != nil || posted {
		return false, err
	}
	if err := c.CreateIssueComment(ctx, repo, number, comment); err != nil { // writeback:gated
		return false, err
	}
	return true, nil
}
