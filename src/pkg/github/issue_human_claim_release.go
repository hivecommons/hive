package github

import (
	"context"
	"errors"
	"fmt"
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

// PersonClaimDraft is the claimant's open draft pull request a release names:
// where the work stands when the claim ends (hivecommons/hive#28005).
type PersonClaimDraft struct {
	// Repo is the draft's repository, "owner/name".
	Repo string
	// Number is the draft's number in that repository.
	Number int
	// LastMoved is when the draft last moved: its newest commit, or its
	// opening where that is later.
	LastMoved time.Time
}

// PersonClaimReleasedDraftComment is the release notice a claim ended by an
// idle draft gets instead of PersonClaimReleasedComment: it names the draft as
// the starting point and says the next worker opens a pull request of their
// own, because nobody pushes to the holder's draft.
func PersonClaimReleasedDraftComment(login string, claimedAt time.Time, draft PersonClaimDraft) string {
	login = strings.TrimPrefix(strings.TrimSpace(login), "@")
	return personClaimReleasedMarker + "\n" + fmt.Sprintf("Released: the claim %s made at %s showed no recent activity, and their draft pull request %s#%d has not moved since %s. That draft is where the work stands: read it before starting. Nobody pushes to it — the next worker opens a pull request of their own. Comment /claim to take it again.",
		login, claimedAt.UTC().Format(personClaimReleasedTimeLayout), draft.Repo, draft.Number, draft.LastMoved.UTC().Format(personClaimReleasedTimeLayout))
}

// WithdrawPersonClaim finishes, on the issue, the release of login's claim
// taken at claimedAt: the cached human-claim verdicts are dropped, login's
// SELF-assignment is removed (an assignment somebody else made is theirs to
// remove, and no longer counts as a claim either way: SetHumanClaimWithdrawn),
// and, when comment is set, the release notice is posted once. A closed issue
// or a pull request gets neither. draft, when not nil, is the claimant's open
// draft pull request the claim ended on: the notice names it as the starting
// point (PersonClaimReleasedDraftComment). The caller decides comment: it must
// be false for a claim whose release was already announced.
func (c *Client) WithdrawPersonClaim(ctx context.Context, repo string, number int, login string, claimedAt time.Time, draft *PersonClaimDraft, comment bool) error {
	if c == nil || c.client == nil {
		return ErrNoGitHubClient
	}
	c.ForgetHumanClaim(repo, number)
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
	if comment {
		body := PersonClaimReleasedComment(login, claimedAt) // carries personClaimReleasedMarker
		if draft != nil {
			body = PersonClaimReleasedDraftComment(login, claimedAt, *draft)
		}
		if cerr := c.CreateIssueCommentBudgeted(ctx, owner+"/"+name, number, body); cerr != nil && !errors.Is(cerr, ErrIssueCommentBudget) {
			errs = append(errs, cerr)
		}
	}
	return errors.Join(errs...)
}
