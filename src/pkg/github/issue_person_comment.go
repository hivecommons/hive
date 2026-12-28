package github

import (
	"context"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	gh "github.com/google/go-github/v72/github"
)

// The newest comment a person left on an untrusted reporter's issue (the
// reporter_triage bucket), read for the dashboard's your-turn decision only:
// a maintainer's reply that is still the newest word from a person shows the
// issue as waiting on someone else instead of Admit. Display only: nothing
// that admits, filters, queues, labels or routes an issue reads it.
//
// Cost: when the reporter-trust wait notice scan already listed the issue's
// comments this pass (markReporterTrustAwaiting), the comment is taken from
// that list and costs nothing. Otherwise no call when the issue listing says
// the issue has no comments, and one ListComments call (the last page, where
// the newest comments are) on first sight, then none until the issue's
// updated_at or comment count moves. At most issuePersonCommentReadsPerRepo
// such reads run per repository per pass; a row past the budget keeps its
// cached comment.

// IssuePersonComment is the newest comment by a person on an issue: who
// wrote it, their GitHub association with the repository, when, and the
// logins it @-mentions. The body itself is never kept.
type IssuePersonComment struct {
	Login             string    `json:"login"`
	AuthorAssociation string    `json:"author_association,omitempty"`
	CreatedAt         time.Time `json:"created_at,omitzero"`
	// Mentions are the distinct @-mentioned logins (or org/team slugs),
	// lower-cased, in order of first appearance, outside code and quotes
	// and without bots (personCommentMentions).
	Mentions []string `json:"mentions,omitempty"`
}

// issuePersonCommentPageSize is the page size of the one comments read; the
// page asked for is the last one, so the newest comments are on it.
const issuePersonCommentPageSize = 100

// issuePersonCommentReadsPerRepo caps the comment reads one enumeration pass
// spends per repository, like citedMaxChecksPerRepo. Lists the wait notice
// scan already made do not count.
const issuePersonCommentReadsPerRepo = 10

// issuePersonCommentCacheMax bounds the cache. Past it the cache is dropped
// wholesale, as issueClaimCache is: the next enumeration refills it for the
// live reporter_triage set, the only set it serves.
const issuePersonCommentCacheMax = 4096

type issuePersonCommentCacheEntry struct {
	updatedAt time.Time
	count     int
	comment   *IssuePersonComment
	// waitDecidedAt is closesOnNextRunComments' standing wait decision,
	// kept beside the author comment under the "author:" key.
	waitDecidedAt time.Time
	// unparkDecision is standingUnparkDecision's accepted un-park decision,
	// kept under the "decision:" key (hivecommons/hive#23238).
	unparkDecision string
	// unparkDecisionAt is when that reply was posted: the instant the
	// direction dates from (hivecommons/hive#25980).
	unparkDecisionAt time.Time
}

// issuePersonComments is the client's cache of latestPersonComment reads,
// keyed "owner/repo#number".
type issuePersonComments struct {
	mu      sync.Mutex
	entries map[string]issuePersonCommentCacheEntry
}

// personCommentPass is one repository's share of an enumeration pass: the
// reads left and whether a read failure was already logged.
type personCommentPass struct {
	reads  int
	warned bool
}

func newPersonCommentPass() *personCommentPass {
	return &personCommentPass{reads: issuePersonCommentReadsPerRepo}
}

// latestPersonComment returns the newest comment a person left on issue, or
// nil when there is none or it could not be read. listed is the issue's
// full comment list when the wait notice scan read it this pass (ok true);
// it is used instead of a read. A failed or over-budget read keeps the
// cached comment, if any: a stale answer beats flipping the row to Admit.
func (c *Client) latestPersonComment(ctx context.Context, owner, repo string, issue *gh.Issue, listed []*gh.IssueComment, ok bool, pass *personCommentPass) *IssuePersonComment {
	if c == nil || issue == nil {
		return nil
	}
	key := owner + "/" + repo + "#" + strconv.Itoa(issue.GetNumber())
	updatedAt := issue.GetUpdatedAt().Time
	count := issue.GetComments()
	if ok {
		comment := c.newestPersonComment(listed)
		c.storePersonComment(key, issuePersonCommentCacheEntry{updatedAt: updatedAt, count: count, comment: comment})
		return comment
	}
	if count <= 0 || c.client == nil {
		return nil
	}
	c.personComments.mu.Lock()
	entry, hit := c.personComments.entries[key]
	c.personComments.mu.Unlock()
	if hit && !updatedAt.IsZero() && entry.updatedAt.Equal(updatedAt) && entry.count == count {
		return entry.comment
	}
	if pass != nil {
		if pass.reads <= 0 {
			return entry.comment
		}
		pass.reads--
	}

	comments, cacheable, err := c.lastCommentPage(ctx, owner, repo, issue.GetNumber(), count)
	if err != nil {
		if c.logger != nil && (pass == nil || !pass.warned) {
			c.logger.Warn("reporter triage: comment read failed; the issue keeps its last known comment this cycle",
				slog.String("repo", owner+"/"+repo), slog.Int("number", issue.GetNumber()), slog.String("error", err.Error()))
		}
		if pass != nil {
			pass.warned = true
		}
		return entry.comment
	}
	comment := c.newestPersonComment(comments)
	if cacheable {
		c.storePersonComment(key, issuePersonCommentCacheEntry{updatedAt: updatedAt, count: count, comment: comment})
	}
	return comment
}

// lastCommentPage reads the page the issue's newest comments are on. The
// page is worked out from the listed count; when the count is stale the
// response says so: a later LastPage is read instead, and an empty page
// past the first restarts from page 1 and its LastPage. cacheable is false
// when the result is still an empty page past the first, so a count that
// ran ahead of GitHub never caches as "no person comment".
func (c *Client) lastCommentPage(ctx context.Context, owner, repo string, number, count int) ([]*gh.IssueComment, bool, error) {
	ctx = WithRESTCaller(ctx, "hive:reporter_triage_comment")
	list := func(page int) ([]*gh.IssueComment, *gh.Response, error) {
		return c.client.Issues.ListComments(ctx, owner, repo, number,
			&gh.IssueListCommentsOptions{ListOptions: gh.ListOptions{Page: page, PerPage: issuePersonCommentPageSize}})
	}
	page := (count-1)/issuePersonCommentPageSize + 1
	comments, resp, err := list(page)
	if err != nil {
		return nil, false, err
	}
	switch {
	case resp != nil && resp.LastPage > page:
		page = resp.LastPage
		comments, _, err = list(page)
	case len(comments) == 0 && page > 1:
		page = 1
		comments, resp, err = list(page)
		if err == nil && resp != nil && resp.LastPage > page {
			page = resp.LastPage
			comments, _, err = list(page)
		}
	}
	if err != nil {
		return nil, false, err
	}
	return comments, len(comments) > 0 || page == 1, nil
}

func (c *Client) storePersonComment(key string, entry issuePersonCommentCacheEntry) {
	c.personComments.mu.Lock()
	defer c.personComments.mu.Unlock()
	if c.personComments.entries == nil || len(c.personComments.entries) >= issuePersonCommentCacheMax {
		c.personComments.entries = make(map[string]issuePersonCommentCacheEntry)
	}
	c.personComments.entries[key] = entry
}

// newestPersonComment picks the newest comment a person wrote as a reply:
// isHumanAuthor skips bots, logins ending in [bot] and this hive's own
// accounts, and a comment that is a slash command (its first non-blank line
// starts with "/", e.g. /assign or /hive decision) or carries a hive marker
// (the hive's own notes under a PAT identity) is skipped too, so the next
// newest one decides. The newest creation time wins; the order comments
// arrive in is not relied on.
func (c *Client) newestPersonComment(comments []*gh.IssueComment) *IssuePersonComment {
	var newest *gh.IssueComment
	for _, comment := range comments {
		if comment == nil || !c.isHumanAuthor(comment.GetUser()) || !personCommentIsReply(comment.GetBody()) {
			continue
		}
		if newest == nil || !comment.GetCreatedAt().Time.Before(newest.GetCreatedAt().Time) {
			newest = comment
		}
	}
	if newest == nil {
		return nil
	}
	return &IssuePersonComment{
		Login:             strings.TrimSpace(newest.GetUser().GetLogin()),
		AuthorAssociation: strings.ToUpper(strings.TrimSpace(newest.GetAuthorAssociation())),
		CreatedAt:         newest.GetCreatedAt().Time,
		Mentions:          c.personCommentMentions(newest.GetBody()),
	}
}

// personCommentHiveMarker opens every hive marker comment.
const personCommentHiveMarker = "<!-- hive:"

// personCommentIsReply reports whether body reads as a person's reply: not
// a slash command and not a hive marker comment.
func personCommentIsReply(body string) bool {
	if strings.Contains(body, personCommentHiveMarker) {
		return false
	}
	for _, line := range strings.Split(body, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return !strings.HasPrefix(line, "/")
		}
	}
	return true
}

// personCommentInlineCode matches an inline code span.
var personCommentInlineCode = regexp.MustCompile("`[^`\n]*`")

// personCommentBotMentions are bot accounts people @-mention without the
// [bot] suffix; asking one is not waiting on a person.
var personCommentBotMentions = map[string]bool{
	"dependabot": true, "renovate": true, "copilot": true, "github-actions": true,
	"codecov": true, "coderabbitai": true, "mergify": true, "mergeraptor": true,
}

// personCommentMentions are the logins body @-mentions outside fenced code
// blocks, inline code and quoted (">") lines, without bots: a "[bot]" login,
// a known bot name or one of this hive's accounts.
func (c *Client) personCommentMentions(body string) []string {
	var kept []string
	fenced := false
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
			continue
		}
		if fenced || strings.HasPrefix(trimmed, ">") {
			continue
		}
		kept = append(kept, personCommentInlineCode.ReplaceAllString(line, " "))
	}
	var out []string
	for _, login := range extractMentionLogins(strings.Join(kept, "\n")) {
		if personCommentBotMentions[login] || c.isBotLogin(login) {
			continue
		}
		out = append(out, login)
	}
	return out
}

// closesOnNextRunAuthorAssociations are the comment author associations of
// a maintainer whose new comment ends a recorded wait-for-run decision.
var closesOnNextRunAuthorAssociations = map[string]bool{"OWNER": true, "MEMBER": true, "COLLABORATOR": true}

// closesOnNextRunComments reads, for a self-closing workflow issue
// (gfi.ClosesOnNextRun), when the issue's own author last commented
// (hivecommons/hive#21670: the workflow's "failed again" comment), and when
// the hive recorded a maintainer's decision to leave the issue for its
// workflow's next run (ClosesOnNextRunWaitMarker, hivecommons/hive#22381).
// waitDecidedAt is zero when there is no such reply on the page or a
// maintainer (a person whose association is OWNER, MEMBER or COLLABORATOR)
// commented after it: their new comment puts the issue back in the queue.
// The workflow's own comments do not end the wait; the owner chose to wait
// through them. It shares the person-comment cache (under its own key) and
// the per-repository read budget, and reads only the page the newest
// comments are on. Both are zero when there is none or it could not be
// read; a failed or over-budget read keeps the cached answer.
func (c *Client) closesOnNextRunComments(ctx context.Context, owner, repo string, issue *gh.Issue, pass *personCommentPass) (authorAt, waitDecidedAt time.Time) {
	if c == nil || issue == nil {
		return time.Time{}, time.Time{}
	}
	author := safeGetLogin(issue.GetUser())
	count := issue.GetComments()
	if author == "" || count <= 0 || c.client == nil {
		return time.Time{}, time.Time{}
	}
	key := "author:" + owner + "/" + repo + "#" + strconv.Itoa(issue.GetNumber())
	updatedAt := issue.GetUpdatedAt().Time
	c.personComments.mu.Lock()
	entry, hit := c.personComments.entries[key]
	c.personComments.mu.Unlock()
	cached := time.Time{}
	if entry.comment != nil {
		cached = entry.comment.CreatedAt
	}
	if hit && !updatedAt.IsZero() && entry.updatedAt.Equal(updatedAt) && entry.count == count {
		return cached, entry.waitDecidedAt
	}
	if pass != nil {
		if pass.reads <= 0 {
			return cached, entry.waitDecidedAt
		}
		pass.reads--
	}
	comments, cacheable, err := c.lastCommentPage(ctx, owner, repo, issue.GetNumber(), count)
	if err != nil {
		if c.logger != nil {
			c.logger.Warn("closes-on-next-run: comment read failed; the issue keeps its last known author comment this cycle",
				slog.String("repo", owner+"/"+repo), slog.Int("number", issue.GetNumber()), slog.String("error", err.Error()))
		}
		return cached, entry.waitDecidedAt
	}
	var maintainerAt time.Time
	for _, comment := range comments {
		if comment == nil {
			continue
		}
		at := comment.GetCreatedAt().Time
		user := comment.GetUser()
		switch {
		case strings.EqualFold(safeGetLogin(user), author):
			if at.After(authorAt) {
				authorAt = at
			}
		case strings.Contains(comment.GetBody(), ClosesOnNextRunWaitMarker) && c.markerAuthorTrusted(user):
			if at.After(waitDecidedAt) {
				waitDecidedAt = at
			}
		case c.humanMaintainerComment(user, comment.GetAuthorAssociation()):
			if at.After(maintainerAt) {
				maintainerAt = at
			}
		}
	}
	if maintainerAt.After(waitDecidedAt) {
		waitDecidedAt = time.Time{}
	}
	if cacheable {
		c.storePersonComment(key, issuePersonCommentCacheEntry{updatedAt: updatedAt, count: count, comment: &IssuePersonComment{Login: author, CreatedAt: authorAt}, waitDecidedAt: waitDecidedAt})
	}
	return authorAt, waitDecidedAt
}

// extractUnparkAcceptedDecision reads the decision text out of an accepted
// un-park reply (unparkAcceptedMarker + "Decision: <text>"), returning "" when
// the body is not one or carries ClosesOnNextRunWaitMarker (which has its own
// wait-for-run handling).
func extractUnparkAcceptedDecision(body string) string {
	if strings.Contains(body, ClosesOnNextRunWaitMarker) {
		return ""
	}
	seenMarker := false
	for _, line := range strings.Split(body, "\n") {
		if !seenMarker {
			if strings.Contains(line, unparkAcceptedMarker) {
				seenMarker = true
			} else {
				continue
			}
		}
		if idx := strings.Index(line, unparkDecisionLinePrefix); idx >= 0 {
			return strings.TrimSpace(line[idx+len(unparkDecisionLinePrefix):])
		}
	}
	return ""
}

// standingUnparkDecisionRecordFromComments returns the decision recorded in
// the newest trusted accepted un-park reply (unparkAcceptedMarker) when no
// maintainer (OWNER, MEMBER or COLLABORATOR) commented a change to it after
// that reply (hivecommons/hive#23238), with the instant that reply was
// posted, which is when the direction dates from: evidence older than it (a
// merged pull request, a no_work_needed verdict, a tracker's covered
// remainder) was known when the owner gave the direction and does not answer
// it (hivecommons/hive#25980). A maintainer comment ends the direction only
// by changing it — a new decision command, or an explicit withdrawal
// (maintainerCommentChangesDirection, hivecommons/hive#26503); a plain
// comment, including one confirming the direction, leaves it standing.
// Returns "" and the zero time when there is no such reply or a maintainer
// changed it later.
func (c *Client) standingUnparkDecisionRecordFromComments(comments []*gh.IssueComment) (string, time.Time) {
	var decided string
	var decidedAt time.Time
	var decidedID int64
	var changedAt time.Time
	var changedID int64
	for _, comment := range comments {
		if comment == nil {
			continue
		}
		at := comment.GetCreatedAt().Time
		id := comment.GetID()
		user := comment.GetUser()
		switch {
		case c.markerAuthorTrusted(user) && strings.Contains(comment.GetBody(), unparkAcceptedMarker):
			if d := extractUnparkAcceptedDecision(comment.GetBody()); d != "" {
				if decided == "" || at.After(decidedAt) || (at.Equal(decidedAt) && id > decidedID) {
					decided = d
					decidedAt = at
					decidedID = id
				}
			}
		case c.humanMaintainerComment(user, comment.GetAuthorAssociation()) && maintainerCommentChangesDirection(comment.GetBody()):
			if changedAt.IsZero() || at.After(changedAt) || (at.Equal(changedAt) && id > changedID) {
				changedAt = at
				changedID = id
			}
		}
	}
	if decided == "" {
		return "", time.Time{}
	}
	if !changedAt.IsZero() && (changedAt.After(decidedAt) || (changedAt.Equal(decidedAt) && changedID > decidedID)) {
		return "", time.Time{}
	}
	return decided, decidedAt
}

// humanMaintainerComment reports whether a comment's author is a human
// whose association marks them a maintainer. The standing-direction reader
// and the re-park refusal both use it, so they agree on who counts.
func (c *Client) humanMaintainerComment(user *gh.User, association string) bool {
	return c.isHumanAuthor(user) && closesOnNextRunAuthorAssociations[strings.ToUpper(strings.TrimSpace(association))]
}

// directionWithdrawalPhrases are the ways a maintainer explicitly takes a
// recorded direction back without giving a new one. Like the prose decision
// forms, the phrase is read off the comment's first non-empty line, never
// inside a quote or a fence (hivecommons/hive#26503).
var directionWithdrawalPhrases = []string{
	"withdraw the direction", "withdraw that direction", "withdraw the decision", "withdraw that decision",
	"direction withdrawn", "decision withdrawn", "direction is withdrawn", "decision is withdrawn",
	"cancel the direction", "cancel that direction", "cancel the decision", "cancel that decision",
	"revoke the direction", "revoke that direction", "revoke the decision", "revoke that decision",
	"the direction no longer stands", "that direction no longer stands",
	"the decision no longer stands", "that decision no longer stands",
}

// directionWithdrawalHedges are words that, ahead of a withdrawal phrase,
// make it a negation, a question or a hypothetical rather than a withdrawal
// ("do not withdraw the direction", "should we cancel the decision").
var directionWithdrawalHedges = []string{
	"not", "never", "no", "dont", "don't", "doesnt", "doesn't", "shouldnt", "shouldn't",
	"wont", "won't", "cant", "can't", "cannot", "without", "if", "whether", "should", "shall",
	"could", "would", "can", "may", "might", "maybe", "perhaps", "why", "when", "unless", "or",
}

// directionWithdrawalComment reports whether a comment explicitly withdraws
// a recorded direction (hivecommons/hive#26503). It reads the first
// non-empty line only, and treats a question, or a phrase preceded by a
// negation or hedge word, as talk about withdrawing rather than a
// withdrawal.
func directionWithdrawalComment(body string) bool {
	line := strings.ToLower(firstNonEmptyLine(body))
	if line == "" || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
		return false
	}
	if strings.Contains(line, "?") {
		return false
	}
	for _, phrase := range directionWithdrawalPhrases {
		idx := strings.Index(line, phrase)
		if idx < 0 {
			continue
		}
		hedged := false
		for _, word := range strings.FieldsFunc(line[:idx], func(r rune) bool {
			return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '\'' || r == '\u2019')
		}) {
			word = strings.ReplaceAll(word, "\u2019", "'")
			for _, hedge := range directionWithdrawalHedges {
				if word == hedge {
					hedged = true
				}
			}
		}
		if !hedged {
			return true
		}
	}
	return false
}

// maintainerCommentChangesDirection reports whether a maintainer's comment
// changes a recorded direction rather than merely talking about it
// (hivecommons/hive#26503): it is a new decision command the un-park sweep
// honours — `/hive decision` (including `/hive note` and `/hive
// wait-for-run`), `/hive approve`, `/hive done`, `/fixed` (alias `/close`),
// `/hive close`, or a prose `Decision: <text>` first line — which ends the
// old text whether or not a newer accepted reply carries a replacement (an
// accepted `/hive decision`, `/hive approve` or `/hive done` answered by the
// sweep does; `/fixed`, `/hive close` and `/hive wait-for-run` leave no new
// direction behind), or it explicitly withdraws the direction. Any other
// maintainer comment — confirming the direction, asking about it, musing
// about another option — changes nothing, so the direction stands until one
// of these does. `/hive hold` holds the item without touching the recorded
// direction, so it is deliberately absent.
func maintainerCommentChangesDirection(body string) bool {
	if cmd, ok := parseUnparkCommand(body); ok {
		switch cmd.Kind {
		case unparkCommandDecision, unparkCommandApprove, unparkCommandDone, unparkCommandFixed, unparkCommandClose:
			return true
		}
		return false
	}
	if _, ok := parseUnparkProseDecision(body); ok {
		return true
	}
	return directionWithdrawalComment(body)
}

// issueUnparkDecision resolves the enumeration's decision fields for one
// actionable issue (Issue.UnparkDecision, UnparkDecisionAt,
// UnparkDecisionRead). Without `approved-direction` the issue carries no
// direction, which is known without a read; with it the comments decide
// (standingUnparkDecisionRecord), and an over-budget or failed read leaves
// the direction unknown this cycle (hivecommons/hive#25980).
func (c *Client) issueUnparkDecision(ctx context.Context, owner, repo string, issue *gh.Issue, labels []string, pass *personCommentPass) (decision string, at time.Time, read bool) {
	if !labelPresent(labels, HumanAckLabel) {
		return "", time.Time{}, true
	}
	return c.standingUnparkDecisionRecord(ctx, owner, repo, issue, pass)
}

// standingUnparkDecisionRecord reads an actionable issue's standing accepted
// un-park decision from its newest comment page (hivecommons/hive#23238),
// using the same cache and per-repository read budget as
// closesOnNextRunComments, together with the instant the direction dates
// from (standingUnparkDecisionRecordFromComments); the two are read and
// cached together so they never disagree. A failed or over-budget read keeps
// the cached decision and reports read=false: the answer is the last known
// one, not what the issue says now, so a caller that books the direction
// (withStandingDirection) must not take an empty answer for "the issue
// carries none" (hivecommons/hive#25980). read is true for a fresh cache
// hit, a completed read, and an issue with no comments at all.
func (c *Client) standingUnparkDecisionRecord(ctx context.Context, owner, repo string, issue *gh.Issue, pass *personCommentPass) (decision string, at time.Time, read bool) {
	if c == nil || issue == nil {
		return "", time.Time{}, false
	}
	count := issue.GetComments()
	if count <= 0 {
		return "", time.Time{}, true
	}
	if c.client == nil {
		return "", time.Time{}, false
	}
	key := "decision:" + owner + "/" + repo + "#" + strconv.Itoa(issue.GetNumber())
	updatedAt := issue.GetUpdatedAt().Time
	c.personComments.mu.Lock()
	entry, hit := c.personComments.entries[key]
	c.personComments.mu.Unlock()
	if hit && !updatedAt.IsZero() && entry.updatedAt.Equal(updatedAt) && entry.count == count {
		return entry.unparkDecision, entry.unparkDecisionAt, true
	}
	if pass != nil {
		if pass.reads <= 0 {
			return entry.unparkDecision, entry.unparkDecisionAt, false
		}
		pass.reads--
	}
	comments, cacheable, err := c.lastCommentPage(ctx, owner, repo, issue.GetNumber(), count)
	if err != nil {
		if c.logger != nil {
			c.logger.Warn("unpark decision: comment read failed; the issue keeps its last known decision this cycle",
				slog.String("repo", owner+"/"+repo), slog.Int("number", issue.GetNumber()), slog.String("error", err.Error()))
		}
		return entry.unparkDecision, entry.unparkDecisionAt, false
	}
	decision, at = c.standingUnparkDecisionRecordFromComments(comments)
	if cacheable {
		c.storePersonComment(key, issuePersonCommentCacheEntry{updatedAt: updatedAt, count: count, unparkDecision: decision, unparkDecisionAt: at})
	}
	return decision, at, true
}
