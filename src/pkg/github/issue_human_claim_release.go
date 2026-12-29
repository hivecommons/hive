package github

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// What the hive does on the issue when it ends a person's claim that showed no
// activity (governor.claims.no_evidence_release_s). The ledger's release hook
// takes the claim's labels off and re-derives the stage; the two things only
// this claim kind needs are here: the self-assignment the claim was read from
// comes off, and the person is told once, in plain words.

// BlockerIssue is an issue a blocked-on marker names.
type BlockerIssue struct {
	// Repo is "owner/name".
	Repo   string
	Number int
}

// BlockerIssuesIn returns the issues the issue-form blocked-on markers in text
// name (`<!-- hive:blocked-on issue=owner/repo#N -->`), in order and once
// each. The no-evidence rule reads them off a claimed issue's comments: a
// claimant whose open pull request is for the issue this one waits on is
// working, although nothing of it shows on the claimed issue.
func BlockerIssuesIn(text string) []BlockerIssue {
	var out []BlockerIssue
	for _, ref := range parseBlockedOnRefs(text) {
		if ref.issue {
			out = append(out, BlockerIssue{Repo: ref.repo, Number: ref.number})
		}
	}
	return out
}

// personClaimReleasedMarker marks the hive's release notice, so a reader can
// tell it from the person's own words when the hive posts under that person's
// login (a hive with no App identity).
const personClaimReleasedMarker = "<!-- hive:person-claim-released -->"

// personClaimReleasedTimeLayout is how the notice writes the claim's time.
const personClaimReleasedTimeLayout = "2006-01-02 15:04 UTC"

// PersonClaimReleasedComment is the one comment a released person's claim
// gets. The login is written bare: a mention would notify, and the release is
// not a request. It says "no recent activity" and not "none since the claim":
// a claimant who commented and then went quiet is released too.
func PersonClaimReleasedComment(login string, claimedAt time.Time) string {
	return personClaimReleasedMarker + "\n" + fmt.Sprintf("Released: the claim %s made at %s showed no recent activity. Comment /claim to take it again.",
		strings.TrimPrefix(strings.TrimSpace(login), "@"), claimedAt.UTC().Format(personClaimReleasedTimeLayout))
}

// personClaimReleasedMarkerPrefix opens both markers of a release notice.
const personClaimReleasedMarkerPrefix = "<!-- hive:person-claim-released"

// personClaimReleasedDraftMarker opens the hidden line of a release for idle
// drafts; their numbers follow it, comma separated. The pre-create cover checks
// (bin/gh-wrapper.sh, bin/hive-pr-cover-gh.sh) read it: such a draft is where
// the next worker starts and does not refuse that worker's pull request.
const personClaimReleasedDraftMarker = "<!-- hive:person-claim-released draft="

// PersonClaimReleasedForDraftsComment is PersonClaimReleasedComment for a claim
// that ended because its drafts were idle.
func PersonClaimReleasedForDraftsComment(login string, claimedAt time.Time, drafts []int, idle time.Duration) string {
	numbers, refs := make([]string, len(drafts)), make([]string, len(drafts))
	for i, n := range drafts {
		numbers[i], refs[i] = strconv.Itoa(n), "#"+strconv.Itoa(n)
	}
	what, them := "draft "+refs[0]+" had", "it"
	if len(refs) > 1 {
		what, them = "drafts "+strings.Join(refs, " and ")+" had", "them"
	}
	login = strings.TrimPrefix(strings.TrimSpace(login), "@")
	return personClaimReleasedDraftMarker + strings.Join(numbers, ",") + " -->\n" + fmt.Sprintf("Released: %s held this issue since %s, and %s no push or comment from %s for %s. Another worker may take the issue and start from %s, on a branch and pull request of their own. Comment /claim to take it again.",
		login, claimedAt.UTC().Format(personClaimReleasedTimeLayout), what, login, idleWords(idle), them)
}

// idleWords is a duration in whole minutes or hours.
func idleWords(d time.Duration) string {
	if d >= time.Hour && d%time.Hour == 0 {
		if d == time.Hour {
			return "1 hour"
		}
		return strconv.Itoa(int(d/time.Hour)) + " hours"
	}
	return strconv.Itoa(int(d/time.Minute)) + " minutes"
}

// WithdrawPersonClaim finishes, on the issue, the release of login's claim
// taken at claimedAt: the cached human-claim verdicts are dropped, login's
// SELF-assignment is removed (an assignment somebody else made is theirs to
// remove, and no longer counts as a claim either way: SetHumanClaimWithdrawn),
// and, when comment is set, the release notice is posted once. A closed issue
// or a pull request gets neither. The caller decides comment: it must be false
// for a claim whose release was already announced.
func (c *Client) WithdrawPersonClaim(ctx context.Context, repo string, number int, login string, claimedAt time.Time, comment bool) error {
	notice := ""
	if comment {
		notice = PersonClaimReleasedComment(login, claimedAt)
	}
	return c.WithdrawPersonClaimNoting(ctx, repo, number, login, notice)
}

// WithdrawPersonClaimNoting is WithdrawPersonClaim with the notice to post, ""
// for none. The notice carries one of the release markers.
func (c *Client) WithdrawPersonClaimNoting(ctx context.Context, repo string, number int, login, notice string) error {
	if c == nil || c.client == nil {
		return ErrNoGitHubClient
	}
	c.ForgetHumanClaim(repo, number)
	if notice != "" && !strings.HasPrefix(notice, personClaimReleasedMarkerPrefix) {
		return fmt.Errorf("the release notice for %s#%d carries no marker; not posting it", repo, number)
	}
	login = strings.TrimSpace(login)
	if login == "" {
		return nil
	}
	owner, name := c.splitRepo(repo)
	issue, _, err := c.client.Issues.Get(ctx, owner, name, number)
	if err != nil {
		return fmt.Errorf("reading %s/%s#%d to finish a claim release: %w", owner, name, number, err)
	}
	if issue.IsPullRequest() || strings.EqualFold(issue.GetState(), "closed") {
		return nil
	}
	var errs []error
	wanted := map[string]bool{}
	for _, assignee := range extractAssignees(issue.Assignees) {
		if strings.EqualFold(strings.TrimSpace(assignee), login) {
			wanted[strings.ToLower(login)] = true
		}
	}
	if len(wanted) > 0 {
		actors, terr := c.timelineClaimActors(ctx, owner, name, number, wanted, false)
		switch by := actors.assigned[strings.ToLower(login)].actor; {
		case terr != nil:
			errs = append(errs, terr)
		case strings.EqualFold(by, login):
			if _, _, rerr := c.client.Issues.RemoveAssignees(ctx, owner, name, number, []string{login}); rerr != nil { // writeback:solicited the person's own claim on this issue is what the hive ends
				errs = append(errs, fmt.Errorf("removing %s's self-assignment from %s/%s#%d: %w", login, owner, name, number, rerr))
			}
		}
	}
	if notice != "" {
		if cerr := c.CreateIssueCommentBudgeted(ctx, owner+"/"+name, number, notice); cerr != nil && !errors.Is(cerr, ErrIssueCommentBudget) {
			errs = append(errs, cerr)
		}
	}
	return errors.Join(errs...)
}
