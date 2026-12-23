package github

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/writeback"
)

// The dedupe-action sweep (hivecommons/hive#26376). The dedupe agent's policy
// forbids it to close, label or comment on anything: it writes one checklist
// per repository and its findings wait for a person — also when they are
// mechanical. With scanner.act_on_dedupe_findings on, this sweep reads each
// open checklist the hive's own App wrote, re-verifies every finding itself,
// and performs the write the checklist asks for.
//
// The re-verification is the whole point: the agent's judgement is never
// trusted, only its row format is. A row is PARSED against one fixed grammar
// per kind and never interpreted; a row that does not parse, or whose
// verification fails, is left for a person exactly as before.
//
//   - A pull-request row ("PR #N — close as superseded by PR #M") acts only
//     when both PRs are open on the same base branch and #N adds nothing #M
//     does not have (duplicateFixAddsNothing). The close-or-hold decision is
//     then the duplicate-fix sweep's own path (resolveDuplicateFixPair) with
//     the same author rules, so twins that name no common issue — which that
//     sweep cannot pair by itself — get the same treatment as twins that do.
//   - An issue row ("#N — close as superseded by #M") acts only on issues the
//     hive's App filed. A person's issue is never closed. An issue with a
//     claim, an open pull request, a hold label, or a comment by a person
//     newer than the checklist is left alone.

const (
	// DedupeActionSweepAuditPrefix prefixes the dashboard audit action for
	// every write the sweep takes.
	DedupeActionSweepAuditPrefix = "dedupe-action-"
	// DefaultDedupeActionSweepMaxActions bounds writes per sweep, mirroring
	// DefaultDuplicateFixSweepMaxActions: a first pass over a large backlog
	// drains over several cadences instead of all at once.
	DefaultDedupeActionSweepMaxActions = 10
	// dedupeActionCloseMarker tags the hive's closing comment on an issue
	// row's subject. A reopened issue that already carries it was reopened
	// by a person after the hive closed it, and is left alone.
	dedupeActionCloseMarker = "<!-- hive:dedupe-action-close -->"
	// dedupeActionChecklistPageSize bounds the checklist search per repo.
	// The policy allows one open checklist per repository, so one page is
	// far more than can legitimately exist.
	dedupeActionChecklistPageSize = 20
)

// DedupeActionRowKind is which fixed row format a checklist row matched.
type DedupeActionRowKind string

const (
	// DedupeActionRowIssue is "- [ ] #N — close as superseded by #M".
	DedupeActionRowIssue DedupeActionRowKind = "issue"
	// DedupeActionRowPull is "- [ ] PR #N — close as superseded by PR #M".
	DedupeActionRowPull DedupeActionRowKind = "pull_request"
)

// DedupeActionRow is one parsed close-as-superseded row of a dedupe
// checklist: the item to close (Subject) and the item that survives
// (Survivor), both in the checklist's own repository.
type DedupeActionRow struct {
	Kind     DedupeActionRowKind
	Line     int
	Subject  int
	Survivor int
}

// The two fixed row formats. Deliberately strict: the subject's kind is part
// of the grammar (a bare #N is an issue row, a "PR #N" prefix is a
// pull-request row), the verb phrase is literal, and the separator is a dash
// (the policy's em dash, an en dash or "--"/"-" all match). Anything else a
// checklist line might say — merge-order notes, missing-link asks, prose —
// does not match and stays a recommendation for a person. The em and en dash
// are spelled \x{2014} and \x{2013} so this file keeps zero literal
// non-hyphen dashes (TestNoNewDashesInEmittedText).
var (
	dedupeActionIssueRowRe = regexp.MustCompile(`(?i)^\s*[-*]\s+\[ \]\s*#([0-9]+)\s*[\x{2014}\x{2013}-]{1,2}\s*close as superseded by #([0-9]+)\s*$`)
	dedupeActionPRRowRe    = regexp.MustCompile(`(?i)^\s*[-*]\s+\[ \]\s*PR\s+#([0-9]+)\s*[\x{2014}\x{2013}-]{1,2}\s*close as superseded by PR\s+#([0-9]+)\s*$`)
)

// ParseDedupeActionRows reads the unticked close-as-superseded task lines of
// a checklist body. Ticked lines are done and cost nothing; every other line
// is not this sweep's business.
func ParseDedupeActionRows(body string) []DedupeActionRow {
	var out []DedupeActionRow
	for i, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		if m := dedupeActionPRRowRe.FindStringSubmatch(line); m != nil {
			if subject, survivor, ok := dedupeActionRowRefs(m[1], m[2]); ok {
				out = append(out, DedupeActionRow{Kind: DedupeActionRowPull, Line: i, Subject: subject, Survivor: survivor})
			}
			continue
		}
		if m := dedupeActionIssueRowRe.FindStringSubmatch(line); m != nil {
			if subject, survivor, ok := dedupeActionRowRefs(m[1], m[2]); ok {
				out = append(out, DedupeActionRow{Kind: DedupeActionRowIssue, Line: i, Subject: subject, Survivor: survivor})
			}
		}
	}
	return out
}

func dedupeActionRowRefs(subject, survivor string) (int, int, bool) {
	s, err1 := strconv.Atoi(subject)
	v, err2 := strconv.Atoi(survivor)
	if err1 != nil || err2 != nil || s <= 0 || v <= 0 || s == v {
		return 0, 0, false
	}
	return s, v, true
}

// duplicateFixAddsNothing reports whether every change dup makes is also in
// survivor: each file dup touches is touched by survivor with a
// byte-identical patch, while survivor may change more. An unreadable patch
// ("" — GitHub withholds patches that are too large) on any of dup's files
// is incomplete evidence and fails closed: "could not compare" must never
// read as "compared and contained".
func duplicateFixAddsNothing(dup, survivor map[string]string) bool {
	if len(dup) == 0 || len(survivor) == 0 {
		return false
	}
	for path, patch := range dup {
		if patch == "" {
			return false
		}
		if s, ok := survivor[path]; !ok || s != patch {
			return false
		}
	}
	return true
}

// completePRFilePatches resolves a PR's complete (path, patch) map with the same
// fail-closed truncation guards as prChangedFiles: a head SHA is required,
// the file walk is bounded, a list that ended mid-page or that reports fewer
// files than the PR's own changed-files count is refused rather than
// partially read, because a truncated map could make a real difference
// disappear and manufacture an "adds nothing" verdict.
func (c *Client) completePRFilePatches(ctx context.Context, owner, repo string, pr *gh.PullRequest) (map[string]string, bool) {
	headSHA := ""
	if pr.GetHead() != nil {
		headSHA = pr.GetHead().GetSHA()
	}
	if headSHA == "" || pr.GetNumber() <= 0 {
		return nil, false
	}
	patches := map[string]string{}
	opts := &gh.ListOptions{PerPage: duplicateSweepPerPage}
	for page := 0; page < duplicateSweepFilesMaxPages; page++ {
		list, resp, err := c.client.PullRequests.ListFiles(WithRESTCaller(ctx, "hive:dedupe_action"), owner, repo, pr.GetNumber(), opts)
		if err != nil {
			return nil, false
		}
		for _, f := range list {
			if f == nil {
				continue
			}
			patches[f.GetFilename()] = f.GetPatch()
		}
		if resp == nil || resp.NextPage == 0 {
			if reported := pr.GetChangedFiles(); reported > len(patches) {
				return nil, false
			}
			return patches, len(patches) > 0
		}
		opts.Page = resp.NextPage
	}
	return nil, false
}

// DedupeActionEvent is one write (or refused write) the sweep took on one
// row. Action reuses the duplicate-fix sweep's action words for pull-request
// rows plus "closed" for issue rows; Reason records the disposition.
type DedupeActionEvent struct {
	Repo      string
	Checklist int
	RowKind   DedupeActionRowKind
	// Number is the row's subject; Survivor the item it is superseded by.
	Number   int
	Survivor int
	Action   string
	Reason   string
}

// DedupeActionSkipped records a row the sweep verified and left for a person.
const DedupeActionSkipped = "skipped"

// DedupeActionSweepOptions configures SweepDedupeChecklistActions.
type DedupeActionSweepOptions struct {
	// MaxActions caps writes per sweep. Zero means
	// DefaultDedupeActionSweepMaxActions.
	MaxActions int
	// Audit receives one event per action and per gate suppression.
	Audit func(DedupeActionEvent)
	// Now overrides the clock (tests).
	Now func() time.Time
}

// DedupeActionSweepResult summarises one sweep.
type DedupeActionSweepResult struct {
	// Checklists counts open hive-authored checklists read.
	Checklists int
	// Rows counts parsed close-as-superseded rows across those checklists.
	Rows int
	// Actions is the writes taken plus gate suppressions, against MaxActions.
	Actions    int
	Closed     int
	Commented  int
	Escalated  int
	Suppressed int
	// Skipped counts rows verified and left for a person.
	Skipped int
}

// SweepDedupeChecklistActions reads every open dedupe checklist the hive's
// own App wrote in the client's active repos and acts on the rows it can
// verify itself. A repo whose checklist search fails is skipped and the
// remaining repos are still swept; the first failure is returned.
func (c *Client) SweepDedupeChecklistActions(ctx context.Context, opts DedupeActionSweepOptions) (*DedupeActionSweepResult, error) {
	if c == nil || c.client == nil {
		return nil, ErrNoGitHubClient
	}
	maxActions := opts.MaxActions
	if maxActions <= 0 {
		maxActions = DefaultDedupeActionSweepMaxActions
	}
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}
	result := &DedupeActionSweepResult{}
	var firstErr error
	for _, repo := range c.activeRepos() {
		if result.Actions >= maxActions {
			break
		}
		checklists, err := c.listDedupeActionChecklists(ctx, repo)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			if c.logger != nil {
				c.logger.Warn("dedupe-action sweep: listing checklists failed", "repo", repo, "error", err.Error())
			}
			continue
		}
		for _, checklist := range checklists {
			if result.Actions >= maxActions {
				break
			}
			result.Checklists++
			rows := ParseDedupeActionRows(checklist.GetBody())
			result.Rows += len(rows)
			for _, row := range rows {
				if result.Actions >= maxActions {
					break
				}
				var event DedupeActionEvent
				var err error
				if row.Kind == DedupeActionRowPull {
					event, err = c.actOnDedupePRRow(ctx, repo, checklist, row, now())
				} else {
					event, err = c.actOnDedupeIssueRow(ctx, repo, checklist, row)
				}
				if err != nil {
					if firstErr == nil {
						firstErr = err
					}
					if c.logger != nil {
						c.logger.Warn("dedupe-action sweep: row failed", "repo", repo, "checklist", checklist.GetNumber(), "row", row.Line, "error", err.Error())
					}
					continue
				}
				switch event.Action {
				case DedupeActionSkipped, "":
					if event.Action == DedupeActionSkipped {
						result.Skipped++
					}
				case DuplicateFixActionSuppressed:
					result.Suppressed++
					result.Actions++
				case DuplicateFixActionClosed:
					result.Closed++
					result.Actions++
				case DuplicateFixActionCommented:
					result.Commented++
					result.Actions++
				case DuplicateFixActionEscalated:
					result.Escalated++
					result.Actions++
				}
				if event.Action != DedupeActionSkipped && event.Action != "" && opts.Audit != nil {
					opts.Audit(event)
				}
			}
		}
	}
	return result, firstErr
}

// listDedupeActionChecklists finds repo's open dedupe checklists that the
// hive's own App wrote. The search matches the marker anywhere in a body, so
// every hit is re-read and re-parsed (the marker must be the first line) and
// re-checked for state: search lag must not act on a checklist a person
// already closed, and a person or another bot who pasted the marker wrote a
// note, not a hive checklist.
func (c *Client) listDedupeActionChecklists(ctx context.Context, repo string) ([]*gh.Issue, error) {
	owner, repoName := c.splitRepo(repo)
	full := owner + "/" + repoName
	query := fmt.Sprintf(`repo:%s is:issue is:open "%s" in:body`, full, "hive:dedupe-checklist")
	found, _, err := c.client.Search.Issues(WithRESTCaller(ctx, "hive:dedupe_action"), query, &gh.SearchOptions{
		ListOptions: gh.ListOptions{PerPage: dedupeActionChecklistPageSize},
	})
	if err != nil {
		return nil, fmt.Errorf("searching dedupe checklists in %s: %w", full, err)
	}
	var out []*gh.Issue
	for _, hit := range found.Issues {
		if hit == nil || hit.GetNumber() <= 0 {
			continue
		}
		issue, _, err := c.client.Issues.Get(WithRESTCaller(ctx, "hive:dedupe_action"), owner, repoName, hit.GetNumber())
		if err != nil {
			return nil, fmt.Errorf("reading dedupe checklist %s#%d: %w", full, hit.GetNumber(), err)
		}
		if !strings.EqualFold(issue.GetState(), "open") {
			continue
		}
		refRepo, _, ok := parseDedupeChecklist(issue.GetBody())
		if !ok {
			continue
		}
		if refRepo == "" {
			refRepo = full
		}
		if !strings.EqualFold(refRepo, full) {
			// A checklist filed in one repo naming another's items is
			// malformed; its rows are not this repo's to act on.
			continue
		}
		if !c.IsHiveAuthorLogin(safeGetLogin(issue.GetUser())) {
			continue
		}
		out = append(out, issue)
	}
	return out, nil
}

// RenderChecklistDuplicateFixComment is the one comment a pull-request row's
// subject receives from the duplicate-fix path, naming the checklist that
// verified the pair instead of a shared issue: the close flavour when the
// path closes the PR, the leaving-open flavour when its author is a person.
func RenderChecklistDuplicateFixComment(survivor, checklist int, human bool) string {
	if human {
		return fmt.Sprintf("%s\nSuperseded by #%d (dedupe checklist #%d verified this PR adds nothing #%d does not have). Leaving open because a person authored this PR; close it if #%d covers your change, or comment why both should land.",
			duplicateFixMarker, survivor, checklist, survivor, survivor)
	}
	return fmt.Sprintf("%s\nSuperseded by #%d (dedupe checklist #%d verified this PR adds nothing #%d does not have). Closing as duplicate.",
		duplicateFixMarker, survivor, checklist, survivor)
}

// RenderChecklistDuplicateFixRelayComment is the one comment a registered
// relay contributor's pull-request row subject receives: held out of the
// merge queue and returned to its author, never closed by the sweep.
func RenderChecklistDuplicateFixRelayComment(survivor, checklist int) string {
	return fmt.Sprintf("%s\nSuperseded by #%d (dedupe checklist #%d verified this PR adds nothing #%d does not have). The merge queue carries one PR per issue, so this PR is held out of it and returned to its author; close it if #%d covers the change, or let the delegate decide.",
		duplicateFixMarker, survivor, checklist, survivor, survivor)
}

// renderChecklistDuplicateFixEscalationComment is the body of the one comment
// an escalated pull-request row subject receives: the checklist's survivor
// is red or stale while this PR is green, so the owner picks. "#<survivor>
// is the survivor" is the phrase duplicateFixEscalationKeeper matches to
// lift the park once the survivor dissolves.
func renderChecklistDuplicateFixEscalationComment(survivor, checklist int, checks DuplicateFixCheckState, stale bool) string {
	return fmt.Sprintf("Both this PR and #%d were named as duplicates by dedupe checklist #%d. #%d is the survivor, but its checks are %s%s while this PR is green, so the hive is asking the owner to pick rather than closing either.",
		survivor, checklist, survivor, checks, duplicateFixStaleNote(stale))
}

// actOnDedupePRRow verifies one pull-request row and, when it holds, hands
// the pair to the duplicate-fix sweep's own resolution path.
func (c *Client) actOnDedupePRRow(ctx context.Context, repo string, checklist *gh.Issue, row DedupeActionRow, now time.Time) (DedupeActionEvent, error) {
	owner, repoName := c.splitRepo(repo)
	event := DedupeActionEvent{Repo: repo, Checklist: checklist.GetNumber(), RowKind: row.Kind, Number: row.Subject, Survivor: row.Survivor, Action: DedupeActionSkipped}
	skip := func(reason string) (DedupeActionEvent, error) {
		event.Reason = reason
		return event, nil
	}
	later, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:dedupe_action"), owner, repoName, row.Subject)
	if err != nil {
		return skip("pr_read_failed")
	}
	survivor, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:dedupe_action"), owner, repoName, row.Survivor)
	if err != nil {
		return skip("survivor_read_failed")
	}
	if !strings.EqualFold(later.GetState(), "open") || !strings.EqualFold(survivor.GetState(), "open") {
		return skip("pair_not_open")
	}
	// Same base branch: the same fix on two release lines is a port, not a
	// duplicate (hivecommons/hive#26367).
	laterBase, survivorBase := later.GetBase().GetRef(), survivor.GetBase().GetRef()
	if laterBase == "" || !strings.EqualFold(laterBase, survivorBase) {
		return skip("different_base_branch")
	}
	dupFiles, ok := c.completePRFilePatches(ctx, owner, repoName, later)
	if !ok {
		return skip("pr_diff_unreadable")
	}
	survivorFiles, ok := c.completePRFilePatches(ctx, owner, repoName, survivor)
	if !ok {
		return skip("survivor_diff_unreadable")
	}
	if !duplicateFixAddsNothing(dupFiles, survivorFiles) {
		return skip("pr_adds_own_content")
	}
	// The duplicate-fix sweep's own path, with the same author rules. The
	// checklist's survivor stands in for the keeper; its checks decide
	// between closing and holding for the owner.
	earlierChecks, err := c.duplicateFixCheckState(ctx, owner, repoName, survivor)
	if err != nil {
		return event, err
	}
	earlierStale := now.Sub(survivor.GetUpdatedAt().Time) > DuplicateFixStaleAfter
	fixEvent, err := c.resolveDuplicateFixPair(ctx, repo, survivor, later, 0, repo, earlierChecks, earlierStale, now, duplicateFixCommentSet{
		close:    RenderChecklistDuplicateFixComment(row.Survivor, checklist.GetNumber(), false),
		human:    RenderChecklistDuplicateFixComment(row.Survivor, checklist.GetNumber(), true),
		relay:    RenderChecklistDuplicateFixRelayComment(row.Survivor, checklist.GetNumber()),
		escalate: duplicateFixMarker + "\n" + renderChecklistDuplicateFixEscalationComment(row.Survivor, checklist.GetNumber(), earlierChecks, earlierStale),
	})
	if err != nil {
		return event, err
	}
	if fixEvent == nil {
		// The shared path found nothing to do: held or exempt, an adoption
		// pair, or a marker comment from an earlier pass.
		return skip("duplicate_fix_noop")
	}
	event.Action = fixEvent.Action
	event.Reason = fixEvent.Reason
	return event, nil
}

// actOnDedupeIssueRow verifies one issue row and, when every guard holds,
// closes the subject as not planned with a comment linking its survivor.
// Only issues the hive's App filed are ever closed; every other case — a
// person's issue, a claim, an open pull request, a hold label, a person's
// comment newer than the checklist, a closed or wrong-kind subject, a
// survivor that is no longer open — is left for a person.
func (c *Client) actOnDedupeIssueRow(ctx context.Context, repo string, checklist *gh.Issue, row DedupeActionRow) (DedupeActionEvent, error) {
	owner, repoName := c.splitRepo(repo)
	number := row.Subject
	event := DedupeActionEvent{Repo: repo, Checklist: checklist.GetNumber(), RowKind: row.Kind, Number: number, Survivor: row.Survivor, Action: DedupeActionSkipped}
	skip := func(reason string) (DedupeActionEvent, error) {
		event.Reason = reason
		return event, nil
	}
	issue, _, err := c.client.Issues.Get(WithRESTCaller(ctx, "hive:dedupe_action"), owner, repoName, number)
	if err != nil {
		return skip("issue_read_failed")
	}
	if issue.IsPullRequest() {
		return skip("row_names_a_pull_request")
	}
	if !strings.EqualFold(issue.GetState(), "open") {
		return skip("issue_not_open")
	}
	if !c.IsHiveAuthorLogin(safeGetLogin(issue.GetUser())) {
		return skip("issue_not_hive_filed")
	}
	labels := issueLabelNames(issue.Labels)
	if c.isHeld(labels) {
		return skip("held")
	}
	if reason, claimed := c.dedupeActionIssueClaimed(owner, repoName, issue, labels); claimed {
		return skip(reason)
	}
	link, linked, err := c.OpenPRLinkingIssue(ctx, repo, number)
	if err != nil {
		return skip("open_pr_check_failed")
	}
	if linked {
		return skip(fmt.Sprintf("open_pr_%d", link.PRNumber))
	}
	comments, err := c.listIssueComments(ctx, owner, repoName, number)
	if err != nil {
		return skip("comments_read_failed")
	}
	checklistCreated := checklist.GetCreatedAt().Time
	for _, cm := range comments {
		if cm == nil {
			continue
		}
		if strings.Contains(cm.GetBody(), dedupeActionCloseMarker) {
			// The hive closed it before and a person reopened it.
			return skip("reopened_after_close")
		}
		if !cm.GetCreatedAt().Time.After(checklistCreated) {
			continue
		}
		login := safeGetLogin(cm.GetUser())
		if login == "" || c.isBotLogin(login) || c.IsHiveAuthorLogin(login) {
			continue
		}
		return skip("person_commented_since_checklist")
	}
	survivor, _, err := c.client.Issues.Get(WithRESTCaller(ctx, "hive:dedupe_action"), owner, repoName, row.Survivor)
	if err != nil {
		return skip("survivor_read_failed")
	}
	if !strings.EqualFold(survivor.GetState(), "open") {
		return skip("survivor_not_open")
	}

	body := fmt.Sprintf("%s\nClosing as not planned: superseded by #%d (dedupe checklist #%d).", dedupeActionCloseMarker, row.Survivor, checklist.GetNumber())
	gateItem := writeback.Item{Number: number, Author: safeGetLogin(issue.GetUser()), Labels: labels, CreatedAt: issue.GetCreatedAt().Time, HiveAuthored: true}
	if d := c.WritebackAllowed(repo, gateItem, writeback.KindIssueClose, body); !d.Allowed {
		event.Action = DuplicateFixActionSuppressed
		event.Reason = "write-back gate: " + d.Reason
		return event, nil
	}
	if _, _, err := c.client.Issues.CreateComment(WithRESTCaller(ctx, "hive:dedupe_action"), owner, repoName, number, &gh.IssueComment{Body: gh.Ptr(body)}); err != nil { // writeback:gated
		return event, fmt.Errorf("commenting on superseded issue %s#%d: %w", repo, number, err)
	}
	if err := c.CloseIssue(ctx, repo, number, IssueCloseOptions{ // writeback:gated
		OverrideReason:          fmt.Sprintf("dedupe checklist #%d: superseded by #%d", checklist.GetNumber(), row.Survivor),
		SuppressOverrideComment: true,
		StateReason:             IssueStateReasonNotPlanned,
	}); err != nil {
		return event, fmt.Errorf("closing superseded issue %s#%d: %w", repo, number, err)
	}
	event.Action = DuplicateFixActionClosed
	event.Reason = fmt.Sprintf("superseded-by:%d", row.Survivor)
	return event, nil
}

// dedupeActionIssueClaimed reports whether any claim holds on the issue: an
// assignee, the hive's claimed-by-human label, or a ledger claim (a person's
// or one of the hive's own agents'). A claimed issue is being worked; the
// row is left for a person.
func (c *Client) dedupeActionIssueClaimed(owner, repo string, issue *gh.Issue, labels []string) (string, bool) {
	if assignees := extractAssignees(issue.Assignees); len(assignees) > 0 {
		return "claimed_assigned", true
	}
	if labelPresent(labels, claimedByHumanLabel) {
		return "claimed_by_label", true
	}
	if _, ok := c.ledgerClaimFor(owner, repo, issue.GetNumber(), time.Now()); ok {
		return "claimed_in_ledger", true
	}
	return "", false
}
