package github

// Self-clearing waits (hivecommons/hive#23073).
//
// An issue parked only by `blocked` plus a `<!-- hive:blocked-on
// pr=owner/repo#N -->` marker whose PR is still open waits on nothing a
// person owes: the blocked sweep lifts the label itself when the PR merges or
// closes. Posting the "What to reply" maintainer menu on such an issue told
// maintainers to intervene where nothing was needed (projectbluefin/media-writer
// #441, #446, #460). The sweep posts no notice there, and an earlier notice
// is edited in place to say no action is needed. Every other park, a blocked
// issue without a marker or with a settled PR included, keeps the menu.

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/writeback"
)

// selfClearingWaitMarker finds the PR a self-clearing wait names: the
// newest text carrying a blocked-on marker (comments newest first, then the
// body) must name exactly one PR and no issue, owner action, outside event
// or artifact.
func selfClearingWaitMarker(body string, comments []*gh.IssueComment) (repo string, pr int, ok bool) {
	texts := make([]string, 0, len(comments)+1)
	for i := len(comments) - 1; i >= 0; i-- {
		if comments[i] != nil {
			texts = append(texts, comments[i].GetBody())
		}
	}
	texts = append(texts, body)
	for _, text := range texts {
		if !strings.Contains(text, "hive:blocked-on") {
			continue
		}
		if _, owner := ParseBlockedOwnerMarker(text); owner {
			return "", 0, false
		}
		if _, _, outside := ParseBlockedOutsideEventMarker(text); outside {
			return "", 0, false
		}
		if _, artifact := ParseBlockedArtifactMarker(text); artifact {
			return "", 0, false
		}
		refs := parseBlockedOnRefs(text)
		if len(refs) != 1 || refs[0].issue {
			return "", 0, false
		}
		return refs[0].repo, refs[0].number, true
	}
	return "", 0, false
}

// onlyBlockedParked reports whether `blocked` is the issue's one parking
// label: a needs-human, needs-decision or needs-direction label beside it
// still asks a person to act.
func (c *Client) onlyBlockedParked(labels []string) bool {
	parking := c.parkingLabelsPresent(labels)
	return len(parking) == 1 && strings.EqualFold(strings.TrimSpace(parking[0]), issueBlockedLabel)
}

// selfClearingPRWait reports the PR an issue waits on when the wait clears
// itself: `blocked` is its only parking label, nothing proposes an owner
// step, and its newest blocked-on marker names one PR that is still open.
// A lookup failure, a 404 or a settled PR is not a self-clearing wait, so
// the issue keeps today's notice.
func (c *Client) selfClearingPRWait(ctx context.Context, issue *gh.Issue, comments []*gh.IssueComment, menu unparkMenu) (repo string, pr int, ok bool) {
	if c == nil || c.client == nil || issue == nil {
		return "", 0, false
	}
	if !c.onlyBlockedParked(issueLabelNames(issue.Labels)) || menu.ownerStep || menu.releaseStep != nil {
		return "", 0, false
	}
	repo, pr, ok = selfClearingWaitMarker(issue.GetBody(), comments)
	if !ok {
		return "", 0, false
	}
	settled, _, err := c.pullRequestSettledDetails(ctx, repo, pr)
	if err != nil || settled {
		return "", 0, false
	}
	return repo, pr, true
}

// selfClearingWaitRef spells the PR the way the issue's own thread links it:
// "#N" in the same repository, "owner/repo#N" across repositories.
func selfClearingWaitRef(issueRepo, prRepo string, pr int) string {
	if strings.EqualFold(strings.TrimSpace(issueRepo), strings.TrimSpace(prRepo)) {
		return "#" + strconv.Itoa(pr)
	}
	return prRepo + "#" + strconv.Itoa(pr)
}

// selfClearingWaitNotice replaces the "What to reply" notice on a
// self-clearing wait. It keeps the notice marker, so the notice returns to
// the maintainer menu if the issue later parks on a person.
func selfClearingWaitNotice(issueRepo, prRepo string, pr int) string {
	ref := selfClearingWaitRef(issueRepo, prRepo, pr)
	return unparkNoticeMarker + "\n" + fmt.Sprintf("**No action needed.** This waits on %s. The hive clears the block when %s merges or closes.", ref, ref)
}

// settleSelfClearingWaitNotice posts nothing on a self-clearing wait and
// edits an existing notice in place to the no-action text. The edit consults
// the write-back gate (KindNeedsDecisionComment, as the notice move does); a
// refusal leaves the notice as it is.
func (c *Client) settleSelfClearingWaitNotice(ctx context.Context, owner, repo string, issue *gh.Issue, comments []*gh.IssueComment, desired string) error {
	var keep *gh.IssueComment
	for _, cm := range comments {
		if cm != nil && strings.Contains(cm.GetBody(), unparkNoticeMarker) {
			keep = cm
		}
	}
	if keep == nil || keep.GetBody() == desired {
		return nil
	}
	number := issue.GetNumber()
	item := c.WritebackItemForIssue(Issue{Number: number, Author: safeGetLogin(issue.GetUser()), Labels: issueLabelNames(issue.Labels), CreatedAt: issue.GetCreatedAt().Time})
	if d := c.WritebackAllowed(owner+"/"+repo, item, writeback.KindNeedsDecisionComment, desired); !d.Allowed {
		return nil
	}
	defer c.forgetUnparkRead(ctx, owner, repo, number)
	if _, _, err := c.client.Issues.EditComment(ctx, owner, repo, keep.GetID(), &gh.IssueComment{Body: gh.Ptr(desired)}); err != nil { // writeback:gated
		return fmt.Errorf("editing unpark notice on self-clearing wait %s/%s#%d: %w", owner, repo, number, err)
	}
	return nil
}
