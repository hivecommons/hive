package automerge

import (
	"context"
	"fmt"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// An author who answers the review in writing is not an absent author.
// Automatic adoption reads only the author's relay presence and the head: a
// contributor who replied on the PR that the review was wrong, and asked for
// it to merge as it was, had the PR taken over anyway, and the hive's fixer
// then worked against what the author had asked until it ran out of attempts
// and asked a maintainer the question the author had already raised. So
// when adoption comes due on its own for a PR sent back for the review's
// requested changes, and the PR's author replied on the PR after the nudge
// (a comment, a review, or a comment in a review thread) with no new commit,
// the hive does not adopt: the PR parks at 085 (stagelabels.AuthorRepliedReason)
// and a maintainer decides (merge as is, give direction, or Adopt now). The
// reply's words are not read: any reply from the author after the nudge is
// enough. An operator's Adopt now and an owner-delegated supersede still
// adopt.

// adoptionAwaitsAuthorReply reports whether the automatic adoption due at
// obs's head is left for a person because the PR's author replied on the PR
// after the nudge. Only a head sent back for the review swarm's requested
// changes is checked: a 072 for red CI, a conflict or DCO is not a review
// the author could answer, and adopts as before. The replies are read once
// per head: the result is kept on the record (Record.AuthorReplied), and a
// head already held stays held until a person gives a direction on it
// (authorReplyAnswer). No answer keeps it held; so does an approval while
// the swarm's verdict on the head still asks for changes (the approval asks
// for the PR as it is, not for the hive's fixer), recorded as
// AdoptBlockedApprovedAsIs for the tracker row. Once the verdict no longer
// blocks, the 072 left (red CI, a conflict, DCO) adopts as before. An
// unreadable reply list holds the adoption too (it cannot be undone), with
// one log line per head; nothing is recorded, so a later sweep reads again.
func (c *Engine) adoptionAwaitsAuthorReply(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, rec stagelabels.Record, reason string, now time.Time) bool {
	if rec.AuthorReplied(obs.HeadSHA) {
		answered, direction := c.authorReplyAnswer(obs, rec)
		switch {
		case direction:
			return false
		case !answered:
			return true
		case !verdictBlocks(obs.Detail):
			// The approval answered the review and the swarm no longer
			// asks for changes: what keeps the head at 072 is CI, a
			// conflict or DCO, which the fixer works on as before.
			return false
		}
		// A recorded approval leaves the swarm's changes_requested
		// verdict as it was (it folds in as an answered decision and a
		// human approver, not as an approve verdict), so the review's
		// asks still stand. Recorded as the hold, so the tracker row says
		// why nothing adopts this head.
		if rec.AdoptionBlocked(obs.HeadSHA) != stagelabels.AdoptBlockedApprovedAsIs {
			store.NoteAdoptionBlocked(key, obs.HeadSHA, stagelabels.AdoptBlockedApprovedAsIs, now)
			c.info("stage labels: adoption due but a maintainer approved the PR as is while the review still asks for changes; held", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "reason", reason)
		}
		return true
	}
	if !verdictBlocks(obs.Detail) {
		return false
	}
	at, where, replied, err := c.authorReplyAfter(ctx, obs, rec.NudgeStart())
	if err != nil {
		if c.markAuthorReplyUnreadableLogged(obs, now) {
			c.info("stage labels: adoption due but held, the author's replies on the PR are unreadable", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "reason", reason, "error", err)
		}
		return true
	}
	if !replied {
		return false
	}
	changesBy := ""
	if stageengine.TrustedHumanChangeRequested(obs.Detail, obs.HeadSHA) {
		changesBy = strings.TrimSpace(obs.Detail.HumanChangeRequester)
	}
	store.MarkAuthorReplied(key, obs.HeadSHA, changesBy, now)
	c.info("stage labels: adoption due but the author replied on the PR after the nudge; a person decides", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "reason", reason, "replied_at", at, "replied_in", where, "nudged_at", rec.NudgeStart(), "person_changes_by", changesBy)
	return true
}

// markAuthorReplyUnreadableLogged reports whether this is the first time
// the unreadable reply list held obs's head (one log line per head).
func (c *Engine) markAuthorReplyUnreadableLogged(obs stageObservation, now time.Time) bool {
	key := c.evaluatedHeadKey(obs.Owner, obs.Repo, obs.Number) + "@" + strings.ToLower(obs.HeadSHA) + "#adopt-author-reply-unreadable"
	return c.memory().markHoldLogged(key, now)
}

// authorReplyAfter reports the PR author's newest reply on the PR strictly
// after since, where it was ("comment", "review" or "review-comment"), and
// whether there is one. The PR's comments are read first; its reviews and
// then its review-thread comments are read only while no reply has been
// found, so a reply in a comment costs one call. Only the author's own
// login (any case) counts, and only as a person's: a bot's reply and the
// hive App's own never count.
func (c *Engine) authorReplyAfter(ctx context.Context, obs stageObservation, since time.Time) (time.Time, string, bool, error) {
	author := strings.TrimSpace(obs.Author)
	if author == "" || since.IsZero() {
		return time.Time{}, "", false, nil
	}
	app := c.transport.AppBotLogin()
	byAuthor := func(u *gh.User) bool {
		return hgithub.IsPersonLogin(u, app) && strings.EqualFold(strings.TrimSpace(u.GetLogin()), author)
	}
	var newest time.Time
	note := func(at time.Time) {
		if at.After(since) && at.After(newest) {
			newest = at
		}
	}
	comments, err := c.listIssueComments(ctx, obs.Owner, obs.Repo, obs.Number)
	if err != nil {
		return time.Time{}, "", false, err
	}
	for _, cm := range comments {
		if cm != nil && byAuthor(cm.GetUser()) {
			note(cm.GetCreatedAt().Time)
		}
	}
	if !newest.IsZero() {
		return newest, "comment", true, nil
	}
	reviewOpts := &gh.ListOptions{PerPage: 100}
	for {
		reviews, resp, err := c.gh.PullRequests.ListReviews(ctx, obs.Owner, obs.Repo, obs.Number, reviewOpts)
		if err != nil {
			return time.Time{}, "", false, fmt.Errorf("listing reviews for %s/%s#%d: %w", obs.Owner, obs.Repo, obs.Number, err)
		}
		for _, rv := range reviews {
			if rv != nil && byAuthor(rv.GetUser()) {
				note(rv.GetSubmittedAt().Time)
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		reviewOpts.Page = resp.NextPage
	}
	if !newest.IsZero() {
		return newest, "review", true, nil
	}
	threadOpts := &gh.PullRequestListCommentsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	for {
		threads, resp, err := c.gh.PullRequests.ListComments(ctx, obs.Owner, obs.Repo, obs.Number, threadOpts)
		if err != nil {
			return time.Time{}, "", false, fmt.Errorf("listing review comments for %s/%s#%d: %w", obs.Owner, obs.Repo, obs.Number, err)
		}
		for _, cm := range threads {
			if cm != nil && byAuthor(cm.GetUser()) {
				note(cm.GetCreatedAt().Time)
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		threadOpts.Page = resp.NextPage
	}
	return newest, "review-comment", !newest.IsZero(), nil
}

// authorReplyAnswered reports whether a person answered the 085 park the
// author's reply put obs's head in (authorReplyAnswer): the park then lifts
// and the lanes place the head again.
func (c *Engine) authorReplyAnswered(obs stageObservation, rec stagelabels.Record) bool {
	answered, _ := c.authorReplyAnswer(obs, rec)
	return answered
}

// authorReplyAnswer reports whether a person answered the park on obs's
// head, and whether the newest answer is a direction (anything but an
// approval). An approval is the head admitted (Record.AdmittedHead) or a
// decision approve recorded on it; a direction is a decision recorded on
// the head after the hive held it. Only a direction lets the automatic
// adoption go ahead. Adopt now needs no answer here: it takes the forced
// path, which never reads the reply.
func (c *Engine) authorReplyAnswer(obs stageObservation, rec stagelabels.Record) (answered, direction bool) {
	if obs.HeadSHA == "" {
		return false, false
	}
	var approvedAt time.Time
	if rec.AdmittedHead == obs.HeadSHA {
		answered, approvedAt = true, rec.AdmittedAt
	}
	if c == nil || c.humanChangeRequests == nil {
		return answered, false
	}
	req, ok := review.DecisionAnswerFor(c.humanChangeRequests, obs.Owner+"/"+obs.Repo, obs.Number, obs.HeadSHA)
	if !ok || !req.RecordedAt.After(rec.AuthorRepliedAt) || req.RecordedAt.Before(approvedAt) {
		return answered, false
	}
	return true, !req.IsApproval()
}
