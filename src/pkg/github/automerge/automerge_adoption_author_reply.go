package automerge

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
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
// adopt. A maintainer's approval of the parked head answers the review for
// that head (authorReplyAnswerFor): the contributor lane and the stage pass
// both read the head's changes_requested verdict as approved, and it goes
// on to the normal merge gates. The hold, and the answer, follow the head
// across the hive's own merge of the base branch into it.

// authorReplyReviewsReread is how long a "no reply" read of the PR's reviews
// stands for a head whose due adoption keeps deferring further down: the
// reviews API cannot list "since", so they are read in full again only this
// often. The PR's comments and review-thread comments are re-read on every
// such pass, but only from the last read on. It also spaces the stage
// pass's reads of a held head's reviews for a maintainer's approval.
const authorReplyReviewsReread = 10 * time.Minute

// authorReplyReadSkew is subtracted from the last read time when asking
// GitHub for comments since then, so a comment GitHub stamped a moment
// before the hive's clock read is not missed.
const authorReplyReadSkew = time.Minute

// authorReplyChangesRequested reports whether the swarm's verdict in d is
// exactly changes_requested: the review asked the author for changes. A
// reject (or any other blocking form) is not a review an author's reply or
// a maintainer's approval answers, so it never enters or leaves the hold.
func authorReplyChangesRequested(d stageDetail) bool {
	d = stageengine.NormalizeStageDetail(d)
	return d.VerdictKnown && !d.Verdict.Approved && strings.EqualFold(strings.TrimSpace(d.Verdict.Verdict), "changes_requested")
}

// adoptionAwaitsAuthorReply reports whether the automatic adoption due at
// obs's head is left for a person because the PR's author replied on the PR
// after the nudge, and whether this pass skipped reading the PR's reviews
// (read recently and found nothing): the caller reads them once more right
// before it adopts (authorReviewBeforeAdoption). Only a head sent back for
// the review's requested changes is checked: the swarm's verdict on the
// head is exactly changes_requested. When no verdict was noted this pass
// (the lane stopped early on a conflict, or a restart drained the detail)
// it is read from the reviewer directly; only when that has none either
// does the 072's own reason stand in for it (the changes-requested reason).
// A 072 for red CI, a conflict or DCO, or an approved or rejected verdict,
// adopts as before; with no verdict anywhere and an author reply, the
// adoption waits (one log line per head) for a pass that has one.
//
// A held head (Record.AuthorReplied) stays held until a person answers on
// it (authorReplyAnswerFor). A direction lets the adoption go ahead. An
// approval answers the review: the head is read as approved, so what keeps
// it at 072 then is CI, a conflict or DCO, which the hive adopts as before;
// while the 072 is still the review's own (a lane reason from before the
// approval), it waits. A "no reply" result is kept per head with its read
// time (Record.AuthorReplyChecked), so a due adoption that keeps deferring
// further down re-reads only what can be new. An unreadable reply list
// holds the adoption too (it cannot be undone), with one log line per head.
func (c *Engine) adoptionAwaitsAuthorReply(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, rec stagelabels.Record, reason string, now time.Time) (hold, reviewsSkipped bool) {
	if rec.AuthorReplied(obs.HeadSHA) {
		ans := c.authorReplyAnswerFor(ctx, obs.Owner, obs.Repo, obs.Number, obs.BaseRef, obs.HeadSHA, obs.Author, obs.Detail, rec)
		switch {
		case ans.direction:
			return false, false
		case !ans.answered:
			return true, false
		case ans.fromReview && !c.authorReplyReviewApprovalConfirmed(ctx, store, key, obs.Owner, obs.Repo, obs.Number, obs.HeadSHA, ans.approver, true):
			// The GitHub approval was dismissed (or cannot be confirmed):
			// nothing answered the hold, so the park returns.
			return true, false
		}
		return authorReplyChangesRequested(obs.Detail) || authorReplyReviewAsks(obs), false
	}
	d := obs.Detail
	if !d.VerdictKnown {
		if v := c.contributorLaneVerdictFor(obs.Owner+"/"+obs.Repo, obs.Number, obs.HeadSHA); strings.TrimSpace(v.Verdict) != "" || v.Approved {
			d.Verdict, d.VerdictKnown = v, true
		}
	}
	asks := authorReplyChangesRequested(d)
	if !d.VerdictKnown {
		asks = authorReplyReviewAsks(obs)
	} else if !asks {
		return false, false
	}
	if strings.TrimSpace(obs.Author) == "" || rec.TakeoverClock().Since.IsZero() {
		// Nothing to read against: no record of the read either.
		return false, false
	}
	from, reviews := time.Time{}, true
	if commentsAt, reviewsAt, ok := rec.AuthorReplyChecked(obs.HeadSHA); ok {
		from, reviews = commentsAt, now.Sub(reviewsAt) >= authorReplyReviewsReread
	}
	at, where, replied, err := c.authorReplyAfter(ctx, obs, rec.TakeoverClock().Since, from, reviews)
	if err != nil {
		if c.markAuthorReplyHoldLogged(obs, "unreadable", now) {
			c.info("stage labels: adoption due but held, the author's replies on the PR are unreadable", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "reason", reason, "error", err)
		}
		return true, false
	}
	if !replied {
		store.MarkAuthorReplyChecked(key, obs.HeadSHA, now, reviews)
		return false, !reviews
	}
	if !asks {
		// The author replied, but nothing says whether the 072 is the
		// review's: wait for a pass that has the verdict. The reply is found
		// again then (nothing is recorded).
		if c.markAuthorReplyHoldLogged(obs, "verdict-unknown", now) {
			c.info("stage labels: adoption due but deferred, the author replied and the review verdict on the head is not known yet", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "reason", reason, "replied_at", at, "replied_in", where)
		}
		return true, false
	}
	c.markAuthorReplied(store, key, obs, rec, reason, at, where, now)
	return true, false
}

// markAuthorReplied records the hold on obs's head, with the person whose
// change request stood on it, if any.
func (c *Engine) markAuthorReplied(store *stagelabels.Store, key string, obs stageObservation, rec stagelabels.Record, reason string, at time.Time, where string, now time.Time) {
	changesBy := ""
	if stageengine.TrustedHumanChangeRequested(obs.Detail, obs.HeadSHA) {
		changesBy = strings.TrimSpace(stageengine.NormalizeStageDetail(obs.Detail).HumanChangeRequester)
	}
	store.MarkAuthorReplied(key, obs.HeadSHA, changesBy, now)
	c.info("stage labels: adoption due but the author replied on the PR after the nudge; a person decides", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "reason", reason, "replied_at", at, "replied_in", where, "nudged_at", rec.TakeoverClock().Since, "person_changes_by", changesBy)
}

// authorReviewBeforeAdoption is the last look before an automatic adoption
// that cannot be undone, when this pass skipped the PR's reviews
// (adoptionAwaitsAuthorReply): a reply left only as a review is read now,
// whatever authorReplyReviewsReread says. It reports whether the adoption is
// held (the author reviewed after the nudge, or the reviews are unreadable).
func (c *Engine) authorReviewBeforeAdoption(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, rec stagelabels.Record, reason string, now time.Time) bool {
	since := rec.TakeoverClock().Since
	author := strings.TrimSpace(obs.Author)
	if author == "" || since.IsZero() {
		return false
	}
	at, found, err := c.authorReviewAfter(ctx, obs, since)
	if err != nil {
		if c.markAuthorReplyHoldLogged(obs, "unreadable", now) {
			c.info("stage labels: adoption due but held, the author's replies on the PR are unreadable", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "reason", reason, "error", err)
		}
		return true
	}
	if !found {
		store.MarkAuthorReplyChecked(key, obs.HeadSHA, now, true)
		return false
	}
	c.markAuthorReplied(store, key, obs, rec, reason, at, "review", now)
	return true
}

// authorReplyReviewAsks reports whether obs's 072 is itself the review's
// requested changes, by its reason: what a pass with no verdict at all
// still knows about the head. Only read when no verdict is known: the same
// reason also stands for any reviewer's change request.
func authorReplyReviewAsks(obs stageObservation) bool {
	for _, r := range []string{obs.Reason, obs.LaneReason} {
		switch strings.TrimSpace(r) {
		case contributorLaneReasonChangesRequested, stagelabels.LaneReasonChangesRequested:
			return true
		}
	}
	return false
}

// markAuthorReplyHoldLogged reports whether this is the first time the
// author-reply check held obs's head for why (one log line per head).
func (c *Engine) markAuthorReplyHoldLogged(obs stageObservation, why string, now time.Time) bool {
	key := c.evaluatedHeadKey(obs.Owner, obs.Repo, obs.Number) + "@" + strings.ToLower(obs.HeadSHA) + "#adopt-author-reply-" + why
	return c.memory().markHoldLogged(key, now)
}

// authorReplyByAuthor reports whether u is the PR's author, as a person: a
// bot and the hive App never count, whatever login they post as.
func (c *Engine) authorReplyByAuthor(u *gh.User, author string) bool {
	app := ""
	if c.transport != nil {
		app = c.transport.AppBotLogin()
	}
	return hgithub.IsPersonLogin(u, app) && strings.EqualFold(strings.TrimSpace(u.GetLogin()), strings.TrimSpace(author))
}

// authorReplyAfter reports the PR author's newest reply on the PR strictly
// after since, where it was ("comment", "review" or "review-comment"), and
// whether there is one. The PR's comments are read first; its reviews and
// then its review-thread comments are read only while no reply has been
// found, so a reply in a comment costs one call. A non-zero from reads the
// comments and review-thread comments only from then on (an earlier read
// found nothing before it), and reviews false skips the reviews (read
// recently). Only the author's own login (any case) counts, and only as a
// person's: a bot's reply and the hive App's own never count.
func (c *Engine) authorReplyAfter(ctx context.Context, obs stageObservation, since, from time.Time, reviews bool) (time.Time, string, bool, error) {
	author := strings.TrimSpace(obs.Author)
	if author == "" || since.IsZero() {
		return time.Time{}, "", false, nil
	}
	var newest time.Time
	note := func(at time.Time) {
		if at.After(since) && at.After(newest) {
			newest = at
		}
	}
	var updatedSince *time.Time
	if !from.IsZero() {
		at := from.Add(-authorReplyReadSkew)
		updatedSince = &at
	}
	commentOpts := &gh.IssueListCommentsOptions{Since: updatedSince, ListOptions: gh.ListOptions{PerPage: 100}}
	for {
		comments, resp, err := c.gh.Issues.ListComments(ctx, obs.Owner, obs.Repo, obs.Number, commentOpts)
		if err != nil {
			return time.Time{}, "", false, fmt.Errorf("listing comments for %s/%s#%d: %w", obs.Owner, obs.Repo, obs.Number, err)
		}
		for _, cm := range comments {
			if cm != nil && c.authorReplyByAuthor(cm.GetUser(), author) {
				note(cm.GetCreatedAt().Time)
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		commentOpts.Page = resp.NextPage
	}
	if !newest.IsZero() {
		return newest, "comment", true, nil
	}
	if reviews {
		at, found, err := c.authorReviewAfter(ctx, obs, since)
		if err != nil {
			return time.Time{}, "", false, err
		}
		if found {
			return at, "review", true, nil
		}
	}
	threadOpts := &gh.PullRequestListCommentsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	if updatedSince != nil {
		threadOpts.Since = *updatedSince
	}
	for {
		threads, resp, err := c.gh.PullRequests.ListComments(ctx, obs.Owner, obs.Repo, obs.Number, threadOpts)
		if err != nil {
			return time.Time{}, "", false, fmt.Errorf("listing review comments for %s/%s#%d: %w", obs.Owner, obs.Repo, obs.Number, err)
		}
		for _, cm := range threads {
			if cm != nil && c.authorReplyByAuthor(cm.GetUser(), author) {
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

// authorReviewAfter reports the PR author's newest review on the PR (any
// state) submitted strictly after since, and whether there is one.
func (c *Engine) authorReviewAfter(ctx context.Context, obs stageObservation, since time.Time) (time.Time, bool, error) {
	var newest time.Time
	opts := &gh.ListOptions{PerPage: 100}
	for {
		list, resp, err := c.gh.PullRequests.ListReviews(ctx, obs.Owner, obs.Repo, obs.Number, opts)
		if err != nil {
			return time.Time{}, false, fmt.Errorf("listing reviews for %s/%s#%d: %w", obs.Owner, obs.Repo, obs.Number, err)
		}
		for _, rv := range list {
			if rv == nil || !c.authorReplyByAuthor(rv.GetUser(), obs.Author) {
				continue
			}
			if at := rv.GetSubmittedAt().Time; at.After(since) && at.After(newest) {
				newest = at
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return newest, !newest.IsZero(), nil
}

// authorReplyHeld returns the stage record for head with the author-replied
// hold on it. A hold on an earlier head follows the PR onto head when head
// is nothing but the hive's own merge of the base branch into it
// (BaseRefreshChecker, as approvals are carried over the hive's base
// refresh, projectbluefin/utah#1111): the change the author replied about
// and the maintainer answered is the same, and the lane's own update-branch
// must not send the PR back to 072 and re-nudge it. Any other head change
// (the author pushed) ends the hold for good.
func (c *Engine) authorReplyHeld(ctx context.Context, store *stagelabels.Store, key, owner, repo string, number int, baseRef, head string) (stagelabels.Record, bool) {
	rec, ok := store.Get(key)
	if !ok || strings.TrimSpace(head) == "" || rec.AuthorRepliedHead == "" {
		return rec, false
	}
	if rec.AuthorReplied(head) {
		return rec, true
	}
	if c.gh == nil || c.transport == nil || strings.TrimSpace(baseRef) == "" {
		return rec, false
	}
	from := rec.AuthorRepliedHead
	refresh, definite := c.baseRefresh.CheckBaseRefresh(ctx, c.gh.Repositories, owner, repo, number, baseRef, from, head, c.transport.AppBotLogin())
	if !refresh {
		if definite {
			// The head moved for something else (the author pushed): the
			// hold was about the old head and is over.
			store.ClearAuthorReplied(key, from)
		}
		return rec, false
	}
	store.CarryAuthorReplied(key, from, head)
	c.info("stage labels: author-replied hold carried over the hive's base refresh", "repo", owner+"/"+repo, "pr", number, "from_head", from, "head", head)
	rec, _ = store.Get(key)
	return rec, rec.AuthorReplied(head)
}

// authorReplyAnswer is a person's answer on a held head.
type authorReplyAnswer struct {
	// answered: a person answered the hold; direction: the answer asks for
	// changes (the adoption may go ahead); approver: the trusted merger
	// whose approval answered it ("" for a direction or no answer).
	answered, direction bool
	approver            string
	// fromReview: the approval is a GitHub review recorded on the hold
	// (Record.AuthorRepliedApprovedBy), which its author can dismiss: it is
	// confirmed against the PR's reviews before it is acted on.
	fromReview bool
}

// authorReplyAnswered reports whether a person answered the 085 park the
// author's reply put obs's head in: the park then lifts and the lanes place
// the head again.
func (c *Engine) authorReplyAnswered(ctx context.Context, obs stageObservation, rec stagelabels.Record) bool {
	return c.authorReplyAnswerFor(ctx, obs.Owner, obs.Repo, obs.Number, obs.BaseRef, obs.HeadSHA, obs.Author, obs.Detail, rec).answered
}

// authorReplyAnswerFor is a person's answer on the held head, from what is
// recorded, so every lane and pass reads the same answer:
//
//   - a trusted person's change request on the head that was not standing
//     when the hive held it (a new GitHub changes-requested review the lane
//     noted on d) is a direction;
//   - otherwise the newest of the decision recorded on the head after the
//     hold (carried over the hive's base refresh, recordedDecisionFor) and
//     the GitHub approval recorded on the hold (Record.AuthorRepliedApprovedBy)
//     answers: an approval, or else a direction.
//
// An approval answers only from a trusted merger (authorReplyTrustedApprover:
// a person, configured and trusted, not the PR's author) and never from the
// hive's delegate ("Let hive decide", review.HumanChangeRequest.Delegated):
// it is what lets the head merge over the review's changes request. While a
// person's change request stood when the hive held the head, only that
// person's own approval answers (it replaces their request). A decision
// typed as a comment counts from when it was posted (CommentedAt), not when
// the sweep recorded it. A GitHub review, recorded on the hold or as a
// review-backed decision, is marked fromReview: it can be dismissed, so it
// is confirmed against the PR's reviews before it is acted on.
func (c *Engine) authorReplyAnswerFor(ctx context.Context, owner, repo string, number int, baseRef, head, author string, d stageDetail, rec stagelabels.Record) authorReplyAnswer {
	if strings.TrimSpace(head) == "" {
		return authorReplyAnswer{}
	}
	notAuthor := func(login string) bool {
		login = strings.TrimSpace(login)
		return login != "" && !strings.EqualFold(login, strings.TrimSpace(author))
	}
	approves := func(login string) bool {
		if !c.authorReplyTrustedApprover(login, author) {
			return false
		}
		return rec.AuthorRepliedChangesBy == "" || strings.EqualFold(strings.TrimSpace(login), rec.AuthorRepliedChangesBy)
	}
	if stageengine.TrustedHumanChangeRequested(d, head) {
		by := strings.TrimSpace(stageengine.NormalizeStageDetail(d).HumanChangeRequester)
		if notAuthor(by) && (rec.AuthorRepliedChangesBy == "" || !strings.EqualFold(by, rec.AuthorRepliedChangesBy)) {
			return authorReplyAnswer{answered: true, direction: true}
		}
	}
	var out authorReplyAnswer
	var at time.Time
	if by := rec.AuthorRepliedApprovedBy; approves(by) && rec.AuthorRepliedApprovedAt.After(rec.AuthorRepliedAt) {
		out, at = authorReplyAnswer{answered: true, approver: by, fromReview: true}, rec.AuthorRepliedApprovedAt
	}
	if c == nil || c.humanChangeRequests == nil {
		return out
	}
	req, ok := c.recordedDecisionFor(ctx, owner, repo, number, baseRef, head)
	if !ok || req.Delegated || !notAuthor(req.Actor) {
		return out
	}
	given := req.RecordedAt
	if !req.CommentedAt.IsZero() {
		given = req.CommentedAt
	}
	if !given.After(rec.AuthorRepliedAt) || given.Before(at) {
		return out
	}
	if !req.IsApproval() {
		return authorReplyAnswer{answered: true, direction: true}
	}
	if !approves(req.Actor) {
		return out
	}
	return authorReplyAnswer{answered: true, approver: strings.ToLower(strings.TrimSpace(req.Actor)), fromReview: req.Source == review.HumanChangeRequestSourceReview}
}

// authorReplyTrustedApprover reports whether login may answer a held head
// with an approval: a person (not a bot, not the hive's App), not the PR's
// author, and a trusted merger on a hive that configures them. A write
// collaborator who is not a trusted merger cannot merge over the review.
func (c *Engine) authorReplyTrustedApprover(login, author string) bool {
	login = strings.TrimSpace(login)
	if c == nil || login == "" || strings.EqualFold(login, strings.TrimSpace(author)) || strings.HasSuffix(strings.ToLower(login), "[bot]") {
		return false
	}
	if c.transport != nil && normalizeBotLogin(login) == normalizeBotLogin(c.transport.AppBotLogin()) {
		return false
	}
	trusted, configured := c.isTrustedMerger(login)
	return trusted && configured
}

// authorReplyApproval reports the trusted merger whose approval answers the
// swarm's changes_requested verdict on head because the author-replied hold
// stood on that head when they approved it: a decision approve recorded on
// the head after the hold (typed `/hive decision approve`, or Approve on the
// dashboard, which records one), or a trusted merger's GitHub APPROVED
// review that reaches the head, submitted after the hold (recorded on the
// hold the first time it is read; readReviews, when it allows, gates that
// read). The PR's author never approves it. The
// general rule (an approval does not override changes_requested) stays for
// every other PR and head, for a verdict other than changes_requested (a
// reject), for an approver who is not a trusted merger or is the hive's
// delegate, for a head a person's change request stood on when it was held
// unless that person approves it themselves, and for a head the hive has
// adopted. The lane and the stage pass then read the verdict as approved
// for this head (authorReplyApproved). A recorded GitHub approval is
// confirmed against the PR's reviews whenever they are read here, and
// always when strict (the contributor lane, on the evaluation it merges
// from): one its author dismissed, or that is no longer their latest
// review, is cleared from the hold and answers nothing, so the park returns.
func (c *Engine) authorReplyApproval(ctx context.Context, owner, repo string, number int, baseRef, head, author string, d stageDetail, readReviews func() bool, strict bool) (string, bool) {
	if c == nil || strings.TrimSpace(head) == "" || !authorReplyChangesRequested(d) {
		return "", false
	}
	store := c.stageStoreOrShared()
	key := stageKey(owner, repo, number)
	rec, held := c.authorReplyHeld(ctx, store, key, owner, repo, number, baseRef, head)
	if !held || rec.AdoptionLive(head) {
		return "", false
	}
	ans := c.authorReplyAnswerFor(ctx, owner, repo, number, baseRef, head, author, d, rec)
	if ans.direction {
		return "", false
	}
	if ans.approver != "" && !ans.fromReview {
		return ans.approver, true
	}
	read := readReviews != nil && readReviews()
	if ans.approver != "" {
		if !read && !strict {
			return ans.approver, true
		}
		if c.authorReplyReviewApprovalConfirmed(ctx, store, key, owner, repo, number, head, ans.approver, strict) {
			return ans.approver, true
		}
		return "", false
	}
	if !read {
		return "", false
	}
	rv, ok := c.laterTrustedApproval(ctx, owner, repo, number, head, rec.AuthorRepliedAt)
	if !ok {
		return "", false
	}
	login := strings.TrimSpace(hgithub.SafeGetLogin(rv.GetUser()))
	if !c.authorReplyTrustedApprover(login, author) || (rec.AuthorRepliedChangesBy != "" && !strings.EqualFold(login, rec.AuthorRepliedChangesBy)) {
		return "", false
	}
	store.MarkAuthorRepliedApproved(key, head, login, rv.GetSubmittedAt().Time)
	return login, true
}

// foldAuthorReplyApproval reads each observed head the author-replied hold
// stands on (carried over the hive's base refresh) the way the contributor
// lane does, before the pass resolves the stage: a maintainer's approval
// that answered the review makes the head's changes_requested verdict read
// as approved, whichever lane noted the raw verdict, so the head goes to
// the merge gates and the park lifts (authorReplyAnswered). A held head's
// reviews are read for a GitHub approval at most once per
// authorReplyReviewsReread. A hold an earlier release recorded as
// approved-as-is is cleared when seen.
func (c *Engine) foldAuthorReplyApproval(ctx context.Context, store *stagelabels.Store, list []stageObservation) {
	if c == nil || store == nil {
		return
	}
	now := c.now()
	for i := range list {
		o := &list[i]
		if o.HeadSHA == "" || o.Lane == stageLaneSelf {
			continue
		}
		key := stageKey(o.Owner, o.Repo, o.Number)
		if r, ok := store.Get(key); ok && r.AdoptBlockedBy == stagelabels.AdoptBlockedLegacyApprovedAsIs {
			store.ClearAdoptionBlocked(key)
		}
		// The hold follows the head over the hive's base refresh, or ends,
		// whatever verdict this pass noted.
		if _, held := c.authorReplyHeld(ctx, store, key, o.Owner, o.Repo, o.Number, o.BaseRef, o.HeadSHA); !held || !authorReplyChangesRequested(o.Detail) {
			continue
		}
		readKey := key + "@" + strings.ToLower(o.HeadSHA) + "#author-reply-approval@" + strconv.FormatInt(now.Truncate(authorReplyReviewsReread).Unix(), 10)
		readReviews := func() bool { return c.memory().markOnce(readKey, now) }
		// strict: a GitHub-review approval is confirmed on this pass before
		// the verdict is rewritten, so a dismissal is never read as approved.
		login, ok := c.authorReplyApproval(ctx, o.Owner, o.Repo, o.Number, o.BaseRef, o.HeadSHA, o.Author, o.Detail, readReviews, true)
		if !ok {
			continue
		}
		o.Detail.Verdict = authorReplyApproved(o.Detail.Verdict, login, o.HeadSHA)
		o.Detail = stageengine.NormalizeStageDetail(o.Detail)
	}
}

// authorReplyReviewApprovalConfirmed reports whether by's GitHub approval
// recorded on head's hold still stands: by's latest opinionated review on
// the PR is APPROVED (not DISMISSED, not a later change request) and reaches
// head. One that does not is cleared from the hold. A review list that
// cannot be read confirms nothing when strict and keeps the record
// otherwise.
func (c *Engine) authorReplyReviewApprovalConfirmed(ctx context.Context, store *stagelabels.Store, key, owner, repo string, number int, head, by string, strict bool) bool {
	reviews, read := c.standingTrustedHumanReviewsRead(ctx, owner, repo, number)
	if !read {
		return !strict
	}
	for _, rv := range reviews {
		if strings.EqualFold(strings.TrimSpace(hgithub.SafeGetLogin(rv.GetUser())), by) && strings.EqualFold(rv.GetState(), "APPROVED") && c.reviewReachesHead(ctx, owner, repo, number, head, rv).ok {
			return true
		}
	}
	store.ClearAuthorRepliedApproved(key, head)
	c.info("stage labels: the GitHub approval of an author-replied head no longer stands; the hold returns", "repo", owner+"/"+repo, "pr", number, "head", head, "approver", by)
	return false
}

// authorReplyApproved is verdict once authorReplyApproval answered it for
// head: approved, with login's approve recorded as the decision answer, so
// no rule sends the head back to its author for the review and every
// summary names who approved it (authorReplyApprovedBy).
func authorReplyApproved(verdict ContributorLaneVerdict, login, head string) ContributorLaneVerdict {
	verdict = verdict.WithDecisionAnswer(login, head, prstage.DecisionDirectiveApprove)
	verdict.Approved = true
	return verdict
}

// authorReplyApprovedBy is the trusted merger whose approval answered a
// changes_requested verdict after the author's reply (authorReplyApproved),
// or "" for any other verdict.
func authorReplyApprovedBy(v ContributorLaneVerdict) string {
	if !v.Approved || !strings.EqualFold(strings.TrimSpace(v.Verdict), "changes_requested") || !v.DecisionAnswered || v.DecisionDirective != prstage.DecisionDirectiveApprove {
		return ""
	}
	return strings.TrimSpace(v.DecisionAnsweredBy)
}
