package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// Changes addressed, re-approve (hivecommons/hive#19538).
//
// A person's CHANGES_REQUESTED review keeps GitHub's review decision at
// "changes requested" until that person reviews again. Once the hive has
// addressed every point, the review-feedback sweep re-requests their review
// (github.RerequestReview); a reviewer who requested changes and is again a
// requested reviewer is therefore waiting to re-review addressed work, not
// a decision nobody has framed. The row says so, and an owner can approve
// the head. A human review is never dismissed.

const (
	// changesAddressedWord is the short state the row, the next-move line
	// and the review signal read.
	changesAddressedWord = "changes addressed, re-approve"
)

// stageTrackerChangesAddressedBy returns the logins whose change request
// stands on pr while their review is requested again, in the order GitHub
// listed the change requests. It is nil unless every person who requested
// changes has been re-requested: one outstanding change request is still
// a change request.
func stageTrackerChangesAddressedBy(pr github.PullRequest) []string {
	if pr.Protection == nil || len(pr.Protection.ChangesRequestedBy) == 0 || len(pr.RequestedReviewers) == 0 {
		return nil
	}
	requested := make(map[string]bool, len(pr.RequestedReviewers))
	for _, login := range pr.RequestedReviewers {
		requested[strings.ToLower(strings.TrimPrefix(strings.TrimSpace(login), "@"))] = true
	}
	var out []string
	for _, login := range pr.Protection.ChangesRequestedBy {
		login = strings.TrimPrefix(strings.TrimSpace(login), "@")
		if login == "" {
			continue
		}
		if !requested[strings.ToLower(login)] {
			return nil
		}
		out = append(out, login)
	}
	return out
}

// stageTrackerChangesRequestedBy returns the logins whose change request
// GitHub counts against pr: its review decision is changes requested, and
// only reviewers whose association with the repository is OWNER, MEMBER or
// COLLABORATOR are kept (ProtectionFacts.ChangesRequestedByWriters), since
// GitHub's decision counts only reviews from people with write access. In
// the order GitHub listed them; nil otherwise.
func stageTrackerChangesRequestedBy(pr github.PullRequest) []string {
	if pr.Protection == nil || pr.Protection.ReviewDecision != github.ReviewDecisionChangesRequested {
		return nil
	}
	var out []string
	for _, login := range pr.Protection.ChangesRequestedByWriters {
		if login = strings.TrimPrefix(strings.TrimSpace(login), "\x40"); login != "" {
			out = append(out, login)
		}
	}
	return out
}

// prChangeRequestOnOlderCommit reports that GitHub's review decision for pr
// is changes requested while the newest trusted human change request was
// submitted against an older commit than the head: the author pushed past
// the review and GitHub still counts it against the PR
// (hivecommons/hive#26394). The inverse of prChangeRequestOnCurrentHead: a
// review on the current head is the author's to answer, an older one waits
// on its reviewer. False when the latest human review is not the change
// request (an approval outranks it) or its commit is unknown, where the
// older-commit claim cannot be proven.
func prChangeRequestOnOlderCommit(pr github.PullRequest) bool {
	f := pr.Protection
	if f == nil || f.ReviewDecision != github.ReviewDecisionChangesRequested {
		return false
	}
	if f.LatestHumanReviewState != github.ReviewDecisionChangesRequested || f.LatestHumanReviewAddressed {
		return false
	}
	head, commit := strings.TrimSpace(pr.HeadSHA), strings.TrimSpace(f.LatestHumanReviewCommit)
	return head != "" && commit != "" && !strings.EqualFold(head, commit)
}

// changesAddressedQuestion is the decision popover's question for a PR
// whose change requests are addressed and re-requested.
func changesAddressedQuestion(reviewers []string, sha string) string {
	who := make([]string, 0, len(reviewers))
	for _, login := range reviewers {
		who = append(who, "@"+login)
	}
	on := ""
	if sha != "" {
		on = " on " + sha
	}
	return "Changes addressed, re-approve: every point " + strings.Join(who, ", ") + " asked for has been addressed" + on + " and their review was re-requested. Approve this head to merge it, or wait for the reviewer?"
}
