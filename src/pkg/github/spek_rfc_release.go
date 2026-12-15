package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/spekmarker"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Releasing a Spek RFC (hivecommons/hive#23568, part of #23565).
//
// A session publish with a structured plan files only the RFC; the plan
// rides in its body as a `<!-- spek:plan … -->` block (#23567). The children
// are filed here, by the hive, once the RFC is released:
//
//   - Released means a maintainer recorded the decision. The hive's mirror of
//     that decision is `approved-direction` (HumanAckLabel), which `/hive
//     approve` and `/hive decision` apply. A held RFC is not released.
//   - Only an RFC the hive itself filed is released: the plan is a hidden
//     comment, so on a body anyone else can edit, the approved text and the
//     tasks filed could differ.
//   - Each task becomes a child issue in dependency order, the same way the
//     issue-request relay files a `hive-open-issue --parent --blocked-by`
//     child: parent marker in the body, native sub-issue of the RFC recorded
//     in the split-parents ledger, and native blocked-by links to the already
//     filed children of its depends_on. Each child carries the Spek child
//     marker (`task=<id>`), so the hive reads it as already specified.
//   - The RFC is stamped `<!-- hive:bundle separate -->` (every task its own
//     issue and PR; only independent tasks run in parallel), and its Children
//     checklist is rewritten from task ids to the filed issue numbers, so the
//     checklist ticker (parent_checklist_tick.go) can tick it.
//   - Idempotent: a task whose child is already a sub-issue (matched by task
//     id in the child marker) is never filed, edited or linked again. A child
//     filed before a restart that never got linked is found by its exact
//     title and adopted only when its marker names the same task.

// spekRFCReleaseAgent names the release in the split-parents ledger.
const spekRFCReleaseAgent = "spek-release"

// spekRFCReleaseState remembers, per RFC, the updated_at at which a release
// pass found nothing left to do, so an unchanged RFC costs no API call on
// the next sweep. Any edit to the RFC (a label, the body) moves updated_at
// and the RFC is looked at again.
var spekRFCReleaseState = struct {
	sync.Mutex
	settled map[string]time.Time
}{settled: map[string]time.Time{}}

// SpekRFCReleaseResult counts one release sweep.
type SpekRFCReleaseResult struct {
	// Checked is the number of released candidates read from GitHub.
	Checked int
	// Filed is the number of child issues filed (or adopted) this sweep.
	Filed int
	// Edited is the number of RFC bodies rewritten (checklist, bundle).
	Edited int
	// Errors is the number of RFCs whose pass stopped on an error.
	Errors int
}

// ReleaseSpekRFCs files the planned children of every released Spek RFC the
// enumeration cycle saw. Best-effort: an RFC whose pass fails is retried on
// the next sweep.
func ReleaseSpekRFCs(ctx context.Context, c *Client, result *ActionableResult, logger *slog.Logger) SpekRFCReleaseResult {
	var res SpekRFCReleaseResult
	if c == nil || c.client == nil || result == nil {
		return res
	}
	if logger == nil {
		logger = slog.Default()
	}
	seen := map[string]bool{}
	for _, in := range IssueStageInputs(result) {
		if ctx.Err() != nil {
			return res
		}
		if in.Held || !hasLabelFoldName(in.Labels, HumanAckLabel) || c.isHeld(in.Labels) {
			continue
		}
		// A body the enumeration carried rules a plain issue out without a read.
		if in.Body != "" && !spekmarker.IsUmbrella(in.Body) {
			continue
		}
		owner, name := c.splitRepo(in.Repo)
		repo := owner + "/" + name
		key := strings.ToLower(repo) + "#" + strconv.Itoa(in.Number)
		if seen[key] || spekRFCReleaseSettled(key, in.UpdatedAt) {
			continue
		}
		seen[key] = true
		res.Checked++
		out, err := c.releaseSpekRFC(ctx, repo, in.Number, logger)
		res.Filed += out.filed
		if out.edited {
			res.Edited++
		}
		if err != nil {
			res.Errors++
			logger.Warn("spek release: RFC not fully released; retrying next sweep", "repo", repo, "issue", in.Number, "filed", out.filed, "error", err)
			continue
		}
		if out.filed > 0 || out.edited {
			logger.Info("spek release: filed the RFC's planned children", "repo", repo, "issue", in.Number, "filed", out.filed, "rfc_edited", out.edited)
		}
		// Our own edit moved updated_at; the next sweep reads it once more,
		// finds nothing to do and settles at the new value.
		if out.settled && !in.UpdatedAt.IsZero() {
			spekRFCReleaseState.Lock()
			spekRFCReleaseState.settled[key] = in.UpdatedAt
			spekRFCReleaseState.Unlock()
		}
	}
	return res
}

func spekRFCReleaseSettled(key string, updatedAt time.Time) bool {
	if updatedAt.IsZero() {
		return false
	}
	spekRFCReleaseState.Lock()
	defer spekRFCReleaseState.Unlock()
	at, ok := spekRFCReleaseState.settled[key]
	return ok && at.Equal(updatedAt)
}

func hasLabelFoldName(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), want) {
			return true
		}
	}
	return false
}

// spekRFCReleaseOutcome is what one RFC's release pass did. settled is true
// when the pass found or left the RFC with nothing more to do (released and
// complete, or not a releasable RFC at all).
type spekRFCReleaseOutcome struct {
	filed   int
	edited  bool
	settled bool
}

// releaseSpekRFC runs one release pass over repo#number.
func (c *Client) releaseSpekRFC(ctx context.Context, repo string, number int, logger *slog.Logger) (spekRFCReleaseOutcome, error) {
	var out spekRFCReleaseOutcome
	owner, name := c.splitRepo(repo)
	rfc, _, err := c.client.Issues.Get(ctx, owner, name, number)
	if err != nil {
		return out, fmt.Errorf("reading the RFC: %w", err)
	}
	marker, plan, ok := c.releasableSpekRFC(rfc, logger)
	if !ok {
		out.settled = true
		return out, nil
	}
	order, err := spekPlanOrder(plan)
	if err != nil {
		logger.Warn("spek release: the RFC's plan is invalid; nothing filed", "repo", repo, "issue", number, "error", err)
		out.settled = true
		return out, nil
	}
	subs, err := c.listSubIssues(ctx, owner, name, number)
	if err != nil {
		return out, fmt.Errorf("listing the RFC's sub-issues: %w", err)
	}
	filed := spekFiledChildren(subs, strings.ToLower(repo), marker.ArtifactID)
	closed := map[int]bool{}
	for _, sub := range subs {
		if strings.EqualFold(sub.State, "closed") {
			closed[sub.Number] = true
		}
	}
	var childLabels []string
	labelsRead := false
	for _, task := range order {
		n, existed := filed[task.ID]
		if !existed {
			if d := c.WritebackAllowed(repo, writeback.Item{HiveAuthored: true}, writeback.KindIssueFile, task.Title); !d.Allowed {
				// The gate recorded the suppression; filing resumes when it allows.
				return out, nil
			}
			if !labelsRead {
				if childLabels, err = c.spekRFCChildLabels(ctx, repo, rfc.GetBody(), logger); err != nil {
					return out, err
				}
				labelsRead = true
			}
			if n, err = c.fileSpekRFCChild(ctx, repo, rfc, marker, task, childLabels, logger); err != nil {
				return out, fmt.Errorf("filing task %q: %w", task.ID, err)
			}
			filed[task.ID] = n
			out.filed++
		}
		pending, linkErr := c.linkSpekChildBlockers(ctx, repo, task, n, filed, closed, existed)
		if linkErr != nil {
			return out, fmt.Errorf("linking task %q to its blockers: %w", task.ID, linkErr)
		}
		if pending {
			// Not settled: the next sweep links it once the gate allows.
			return out, nil
		}
	}
	edited, pending, err := c.finishSpekRFCBody(ctx, repo, number, plan, filed)
	out.edited = edited
	if err != nil {
		return out, err
	}
	if pending {
		// The RFC still needs its edit but the write-back gate holds it.
		// Not settled, so a later sweep makes it once the gate allows, even
		// though nothing on GitHub changed (hivecommons/hive#23708).
		return out, nil
	}
	out.settled = true
	return out, nil
}

// releasableSpekRFC returns the umbrella marker and plan of rfc when it is a
// released, hive-filed GitHub Spek RFC carrying a plan.
func (c *Client) releasableSpekRFC(rfc *gh.Issue, logger *slog.Logger) (spekmarker.Marker, []spekmarker.PlanTask, bool) {
	if rfc == nil || rfc.IsPullRequest() || !strings.EqualFold(rfc.GetState(), "open") {
		return spekmarker.Marker{}, nil, false
	}
	labels := issueLabelNames(rfc.Labels)
	if !hasLabelFoldName(labels, HumanAckLabel) || c.isHeld(labels) {
		return spekmarker.Marker{}, nil, false
	}
	marker, ok := spekmarker.Parse(rfc.GetBody())
	if !ok || !marker.IsUmbrella() || marker.Target != spekmarker.TargetGitHub {
		return spekmarker.Marker{}, nil, false
	}
	plan, found, err := spekmarker.ParsePlan(rfc.GetBody())
	if !found {
		return spekmarker.Marker{}, nil, false
	}
	if err != nil {
		logger.Warn("spek release: the RFC's plan block is malformed; nothing filed", "issue", rfc.GetNumber(), "error", err)
		return spekmarker.Marker{}, nil, false
	}
	if !c.IsHiveAuthorLogin(safeGetLogin(rfc.GetUser())) {
		logger.Warn("spek release: the RFC was not filed by the hive; its plan is not filed", "issue", rfc.GetNumber(), "author", safeGetLogin(rfc.GetUser()))
		return spekmarker.Marker{}, nil, false
	}
	return marker, plan, true
}

// spekPlanOrder validates plan with the publish hand-over's own rules (unique
// ids, known dependencies, no cycle) and returns it in dependency order: a
// task comes after every task it depends on, and otherwise keeps its plan
// position.
func spekPlanOrder(plan []spekmarker.PlanTask) ([]spekmarker.PlanTask, error) {
	raw := make([]crux.UserSessionPublishPlanTask, len(plan))
	for i, t := range plan {
		raw[i] = crux.UserSessionPublishPlanTask{ID: t.ID, Title: t.Title, Body: t.Body, DependsOn: t.DependsOn, Acceptance: t.Acceptance}
	}
	if err := crux.ValidateUserSessionPublishPlan(raw); err != nil {
		return nil, err
	}
	placed := make(map[string]bool, len(plan))
	order := make([]spekmarker.PlanTask, 0, len(plan))
	for len(order) < len(plan) {
		progressed := false
		for _, t := range plan {
			if placed[t.ID] || !allPlaced(placed, t.DependsOn) {
				continue
			}
			placed[t.ID] = true
			order = append(order, t)
			progressed = true
		}
		if !progressed {
			return nil, errors.New("plan has a dependency cycle")
		}
	}
	return order, nil
}

func allPlaced(placed map[string]bool, ids []string) bool {
	for _, id := range ids {
		if !placed[id] {
			return false
		}
	}
	return true
}

// spekFiledChildren maps task id to issue number for every sub-issue of the
// RFC in its own repo whose Spek child marker names the RFC's artifact.
func spekFiledChildren(subs []subIssueRef, repo, artifactID string) map[string]int {
	out := map[string]int{}
	for _, s := range subs {
		if s.Number <= 0 || (s.repo() != "" && s.repo() != repo) {
			continue
		}
		m, ok := spekmarker.Parse(s.Body)
		if !ok || !m.IsChild() || m.ArtifactID != artifactID {
			continue
		}
		if _, dup := out[m.Task]; !dup {
			out[m.Task] = s.Number
		}
	}
	return out
}

// spekRFCChildLabels is the label set a released RFC's children are filed
// with: the labels its publish asked for (the spek:labels block), spelled as
// the repository spells them, less any the repository no longer has (so a
// deleted label is never created again) and any the hive owns. The RFC's
// live labels (approved-direction, holds, stage labels) are never copied
// (hivecommons/hive#23699). An RFC published without the block gets none,
// as before.
func (c *Client) spekRFCChildLabels(ctx context.Context, repo, body string, logger *slog.Logger) ([]string, error) {
	want, found, err := spekmarker.ParseLabels(body)
	if err != nil {
		logger.Warn("spek release: the RFC's labels block is malformed; its children are filed without labels", "repo", repo, "error", err)
		return nil, nil
	}
	if !found || len(want) == 0 {
		return nil, nil
	}
	have, err := c.RepoLabelNames(ctx, repo)
	if err != nil {
		return nil, fmt.Errorf("reading the repository's labels: %w", err)
	}
	spelled := make(map[string]string, len(have))
	for _, l := range have {
		spelled[strings.ToLower(strings.TrimSpace(l))] = l
	}
	c.holdLabelsMu.RLock()
	holds := append([]string(nil), c.holdLabels...)
	c.holdLabelsMu.RUnlock()
	var out []string
	seen := map[string]bool{}
	for _, l := range want {
		key := strings.ToLower(strings.TrimSpace(l))
		name, ok := spelled[key]
		if !ok || seen[key] || SessionPublishLabelReserved(name, c.AutoMergeLabel(), holds) {
			continue
		}
		seen[key] = true
		out = append(out, name)
	}
	return out, nil
}

// linkSpekChildBlockers makes child, task's issue, blocked by the issue of
// every task it depends on. It reads the edges child already has, so an
// edge is never posted twice and no other edge is touched, and it runs for
// a child an earlier pass filed as well as a new one: a pass that stopped
// after filing a child but before its edges, or an edge write that failed,
// is repaired by the next sweep instead of leaving the child offered as
// unblocked (hivecommons/hive#23695). A closed child or blocker needs no
// edge. An edge for a child an earlier pass filed passes the same
// write-back gate as filing; pending reports that the gate held it back.
func (c *Client) linkSpekChildBlockers(ctx context.Context, repo string, task spekmarker.PlanTask, child int, filed map[string]int, closed map[int]bool, existed bool) (pending bool, err error) {
	if child <= 0 || closed[child] {
		return false, nil
	}
	var want []int
	for _, dep := range task.DependsOn {
		if n := filed[dep]; n > 0 && !closed[n] {
			want = append(want, n)
		}
	}
	if len(want) == 0 {
		return false, nil
	}
	have, err := c.IssueBlockedByNumbers(ctx, repo, child)
	if err != nil {
		return false, err
	}
	linked := make(map[int]bool, len(have))
	for _, n := range have {
		linked[n] = true
	}
	var missing []int
	for _, n := range want {
		if !linked[n] {
			missing = append(missing, n)
		}
	}
	if len(missing) == 0 {
		return false, nil
	}
	if existed {
		if d := c.WritebackAllowed(repo, writeback.Item{HiveAuthored: true}, writeback.KindIssueFile, task.Title); !d.Allowed {
			return true, nil
		}
	}
	if _, errs := c.linkBlockedBy(ctx, repo, child, missing); len(errs) > 0 {
		return false, fmt.Errorf("linking #%d as blocked by %s", child, strings.Join(errs, "; "))
	}
	return false, nil
}

// fileSpekRFCChild files one task as a child of rfc (or adopts the open
// issue an earlier, interrupted pass filed for it), with labels, and links
// it as a sub-issue. It returns the child's number; linkSpekChildBlockers
// links its blockers.
func (c *Client) fileSpekRFCChild(ctx context.Context, repo string, rfc *gh.Issue, marker spekmarker.Marker, task spekmarker.PlanTask, labels []string, logger *slog.Logger) (int, error) {
	body, err := spekRFCChildBody(task, marker, rfc.GetNumber(), rfc.GetHTMLURL())
	if err != nil {
		return 0, err
	}
	res, err := c.createIssue(ctx, CreateIssueRequest{
		Repo:               repo,
		Title:              spekmarker.IssueTitle(task.Title, task.ID),
		Body:               body,
		Labels:             append([]string(nil), labels...),
		Origin:             config.OriginSourceDashboard,
		SkipSharedPathFold: true,
	})
	if err != nil {
		return 0, err
	}
	if res.RejectedTwin || res.Consolidated || res.Number <= 0 {
		return 0, fmt.Errorf("the create did not file a new issue (folded into or refused by #%d)", res.Number)
	}
	if res.AlreadyExisted {
		if err := c.adoptableSpekChild(ctx, repo, res.Number, marker.ArtifactID, task.ID); err != nil {
			return 0, err
		}
	}
	if err := c.AddSubIssue(ctx, repo, rfc.GetNumber(), res.ID); err != nil {
		// The child exists; the next pass finds it by title and links it.
		return 0, fmt.Errorf("linking #%d as a sub-issue: %w", res.Number, err)
	}
	if err := RecordSplitParentRef("", repo, res.Number, "", rfc.GetNumber(), spekRFCReleaseAgent); err != nil {
		logger.Warn("spek release: child linked but the split-parent ledger write failed", "repo", repo, "issue", res.Number, "error", err)
	}
	// Actor trail (hivecommons/hive#22377 follow-up): the RFC release filed
	// this child from the plan, so the record names the producing role and
	// its root alongside the later claim and consolidation.
	c.recordActorTrail(repo, res.Number, claims.TrailEntry{
		Stage: claims.TrailStageFiled, Role: claims.TrailRoleSpektacular, Actor: spekRFCReleaseAgent,
		At: time.Now(), RootRepo: repo, Root: rfc.GetNumber(),
	})
	return res.Number, nil
}

// adoptableSpekChild refuses to adopt an open issue that only shares the
// task's title: it must carry the Spek child marker for the same task.
func (c *Client) adoptableSpekChild(ctx context.Context, repo string, number int, artifactID, taskID string) error {
	owner, name := c.splitRepo(repo)
	existing, _, err := c.client.Issues.Get(ctx, owner, name, number)
	if err != nil {
		return fmt.Errorf("reading #%d, an open issue with the task's title: %w", number, err)
	}
	m, ok := spekmarker.Parse(existing.GetBody())
	if !ok || !m.IsChild() || m.ArtifactID != artifactID || m.Task != taskID {
		return fmt.Errorf("open issue #%d has the task's title but is not this task's child", number)
	}
	return nil
}

var spekAcceptanceHeadingRe = regexp.MustCompile(`(?im)^#{1,6}[ \t]+acceptance criteria[ \t]*$`)

// spekRFCChildBody is the child issue body: the task's body, its acceptance
// criteria when the body does not already list them, a link to the RFC, the
// Spek child marker and the hive parent marker.
func spekRFCChildBody(task spekmarker.PlanTask, umbrella spekmarker.Marker, rfcNumber int, rfcURL string) (string, error) {
	child := umbrella
	child.Task = task.ID
	child.RFC = rfcURL
	childMarker, ok := spekmarker.Format(child)
	if !ok {
		child.RFC = ""
		if childMarker, ok = spekmarker.Format(child); !ok {
			return "", fmt.Errorf("task id %q cannot be written into a spek:publish marker", task.ID)
		}
	}
	var b strings.Builder
	if body := strings.TrimSpace(task.Body); body != "" {
		b.WriteString(body)
		b.WriteString("\n\n")
	}
	if len(task.Acceptance) > 0 && !spekAcceptanceHeadingRe.MatchString(task.Body) {
		b.WriteString("## Acceptance criteria\n\n")
		for _, a := range task.Acceptance {
			fmt.Fprintf(&b, "- [ ] %s\n", a)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "Part of #%d.\n\n", rfcNumber)
	b.WriteString(childMarker)
	// spektacular produced the task, so the child it files is credited to
	// it (hivecommons/hive#23629).
	return WithCredit(withParentMarker(b.String(), "", rfcNumber), CreditSpektacular), nil
}

// finishSpekRFCBody rewrites the RFC's Children checklist to the filed issue
// numbers and stamps the separate bundle directive, against a fresh read of
// the RFC so a concurrent edit is not overwritten. It reports whether it
// edited the body, and pending when the body still needs the edit but the
// write-back gate refused it, which is not the same as nothing to edit
// (hivecommons/hive#23708).
func (c *Client) finishSpekRFCBody(ctx context.Context, repo string, number int, plan []spekmarker.PlanTask, filed map[string]int) (edited, pending bool, err error) {
	owner, name := c.splitRepo(repo)
	fresh, _, err := c.client.Issues.Get(ctx, owner, name, number)
	if err != nil {
		return false, false, fmt.Errorf("re-reading the RFC: %w", err)
	}
	newBody := spekRFCReleasedBody(fresh.GetBody(), plan, filed)
	if newBody == fresh.GetBody() {
		return false, false, nil
	}
	item := c.WritebackItemForIssue(Issue{Number: number, Author: safeGetLogin(fresh.GetUser()), Labels: issueLabelNames(fresh.Labels), CreatedAt: fresh.GetCreatedAt().Time})
	if d := c.WritebackAllowed(repo, item, writeback.KindParentIssueEdit, "list the filed children"); !d.Allowed {
		return false, true, nil
	}
	_, resp, err := c.client.Issues.Edit(ctx, owner, name, number, &gh.IssueRequest{Body: gh.Ptr(newBody)}) // writeback:gated
	c.noteWritebackOutcome(repo, resp, err)
	if err != nil {
		return false, false, fmt.Errorf("rewriting the RFC body: %w", err)
	}
	return true, false, nil
}

// spekChildrenLineRe matches a task-list item that names a plan task by its
// id in backticks, the way Spek writes the Children checklist before any
// child is filed: "- [ ] `task-id` — Title". Group 1 is the box, group 2 the
// id.
var spekChildrenLineRe = regexp.MustCompile("^([ \\t]*[-*+] \\[[ xX]\\][ \\t]+)`([^`\\s]+)`")

// spekRFCReleasedBody returns body with its Children checklist naming every
// filed task by issue number (SpekChildrenChecklist), and the separate bundle
// directive in force.
func spekRFCReleasedBody(body string, plan []spekmarker.PlanTask, filed map[string]int) string {
	out := SpekChildrenChecklist(body, plan, filed)
	if ParseBundleDirective(out) != BundleDirectiveSeparate {
		out = withBundleDirectiveMarker(out, BundleDirectiveSeparate)
	}
	return out
}

var (
	// spekChildrenHeadingRe matches a "Children" heading line.
	spekChildrenHeadingRe = regexp.MustCompile(`(?i)^#{1,6}[ \t]+children[ \t]*$`)
	// spekSectionEndRe matches a line that ends a body section: any heading,
	// a hidden marker or a horizontal rule.
	spekSectionEndRe = regexp.MustCompile(`^(#{1,6}[ \t]|<!--|---[ \t]*$)`)
	// spekChecklistIssueRe matches a ticked or unticked task-list item that
	// starts with an issue number; group 1 is the number.
	spekChecklistIssueRe = regexp.MustCompile(`^[ \t]*[-*+] \[[ xX]\][ \t]+#(\d+)\b`)
)

// SpekChildrenChecklist returns body with a Children checklist that names
// every filed task (task id to issue number) as `- [ ] #N — Title`, so the
// checklist ticker (parent_checklist_tick.go) can tick it as children
// complete (hivecommons/hive#23696). A checklist item naming a filed task by
// its id in backticks is rewritten in place; a filed task no item names yet
// is added to the body's Children section, or to a new one placed before the
// spek:plan block (at the end when there is none). Ticked items, items for
// unfiled tasks, the rest of the body and anything inside fenced code are
// left alone, and a second call with the same filed map changes nothing.
func SpekChildrenChecklist(body string, plan []spekmarker.PlanTask, filed map[string]int) string {
	known := make(map[string]bool, len(plan))
	for _, t := range plan {
		known[t.ID] = true
	}
	lines := strings.Split(body, "\n")
	listed := map[int]bool{}
	heading := -1
	inFence := false
	var fenceChar byte
	var fenceLen int
	for i, line := range lines {
		if m := fenceOpenRE.FindString(line); m != "" {
			trimmed := strings.TrimLeft(m, " \t")
			if !inFence {
				inFence, fenceChar, fenceLen = true, trimmed[0], len(trimmed)
			} else if trimmed[0] == fenceChar && len(trimmed) >= fenceLen {
				inFence = false
			}
			continue
		}
		if inFence {
			continue
		}
		if heading < 0 && spekChildrenHeadingRe.MatchString(line) {
			heading = i
		}
		if m := spekChildrenLineRe.FindStringSubmatchIndex(line); m != nil {
			id := line[m[4]:m[5]]
			if n, ok := filed[id]; ok && known[id] {
				// Drop the backticks around the id along with the id itself.
				lines[i] = line[:m[4]-1] + "#" + strconv.Itoa(n) + line[m[5]+1:]
			}
		}
		if m := spekChecklistIssueRe.FindStringSubmatch(lines[i]); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil {
				listed[n] = true
			}
		}
	}
	var missing []string
	for _, t := range plan {
		n, ok := filed[t.ID]
		if !ok || n <= 0 || listed[n] {
			continue
		}
		listed[n] = true
		// A plan title is session text: escape a comment opener so it cannot
		// become a hidden marker in a hive-authored body.
		title := strings.ReplaceAll(strings.TrimSpace(t.Title), "<!--", "&lt;!--")
		missing = append(missing, "- [ ] #"+strconv.Itoa(n)+" - "+title)
	}
	if len(missing) == 0 {
		return strings.Join(lines, "\n")
	}
	if heading >= 0 {
		insertAt := heading + 1
		for i := heading + 1; i < len(lines) && !spekSectionEndRe.MatchString(lines[i]); i++ {
			if strings.TrimSpace(lines[i]) != "" {
				insertAt = i + 1
			}
		}
		if insertAt == heading+1 {
			missing = append([]string{""}, missing...)
		}
		out := append(append(append([]string{}, lines[:insertAt]...), missing...), lines[insertAt:]...)
		return strings.Join(out, "\n")
	}
	out := strings.Join(lines, "\n")
	section := "## Children\n\n" + strings.Join(missing, "\n")
	if at := strings.Index(out, "<!-- spek:plan"); at >= 0 {
		return strings.TrimRight(out[:at], "\n") + "\n\n" + section + "\n\n" + out[at:]
	}
	return strings.TrimRight(out, "\n") + "\n\n" + section
}
