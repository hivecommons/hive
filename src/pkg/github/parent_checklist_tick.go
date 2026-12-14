package github

import (
	"context"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Ticking a parent's checklist as its children complete
// (hivecommons/hive#23562).
//
// A published spek RFC lists its children as a task list (`- [ ] #N title`)
// and so do other split-up parents, but nothing ticked a box when the child
// it names closed: GitHub only moves the native sub-issue bar. The issue
// stage sweep already resolves a parent's children (childrenOf, and the live
// re-read decomposedChildren does before a close), so it now also ticks the
// boxes:
//
//   - Only parents the sweep tracks (a non-nil Children row: native
//     sub-issues, the split-parents ledger or the `hive:parent` marker,
//     spek RFCs included) and only lines whose leading `#N` or
//     `owner/repo#N` names one of that parent's own children.
//   - Only a child closed with state_reason=completed is ticked. A child
//     closed as not planned (or as a duplicate) stays unticked, so the list
//     remains an honest record.
//   - The edit rewrites `[ ]` to `[x]` on those lines and nothing else; it
//     never unticks, and boxes inside fenced code are left alone.
//   - Each child the hive ticked is remembered in a hidden body marker
//     (checklistTickedMarker). A box a person unticks afterwards is never
//     ticked again.
//
// The task-list sweep closes a hive-filed issue whose boxes are all ticked;
// it now leaves alone an issue with an open native sub-issue
// (task_list_sweep.go), so ticking cannot close a parent with open work.
// Parents are closed by closeDecomposedParent only.

// checklistTickedPrefix opens the hidden marker naming every child whose
// box the hive ticked, for example `<!-- hive:checklist-ticked #3 o/r#5 -->`.
const checklistTickedPrefix = "<!-- hive:checklist-ticked"

var (
	// checklistChildLineRe matches an unticked task-list item whose text
	// starts with an issue reference. Group 1 is everything before the box,
	// group 2 the optional "owner/repo", group 3 the number.
	checklistChildLineRe = regexp.MustCompile(`^([ \t]*[-*+] )\[ \][ \t]+(?:([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+))?#(\d+)\b`)
	checklistTickedRe    = regexp.MustCompile(`<!--\s*hive:checklist-ticked\b([^>]*?)-->`)
	checklistTickedRefRe = regexp.MustCompile(`(?:([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+))?#(\d+)`)
)

// checklistRef normalizes a reference written in parentRepo's body to the
// ChildRef form childrenOf uses: Repo "" for the parent's own repo.
func checklistRef(repo, num, parentRepo string) (ChildRef, bool) {
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 {
		return ChildRef{}, false
	}
	repo = strings.ToLower(strings.TrimSpace(repo))
	if repo == strings.ToLower(parentRepo) {
		repo = ""
	}
	return ChildRef{Repo: repo, Number: n}, true
}

// parseChecklistTicked returns the children the body's marker records as
// ticked by the hive.
func parseChecklistTicked(body, parentRepo string) map[ChildRef]bool {
	out := map[ChildRef]bool{}
	m := checklistTickedRe.FindStringSubmatch(body)
	if m == nil {
		return out
	}
	for _, r := range checklistTickedRefRe.FindAllStringSubmatch(m[1], -1) {
		if ref, ok := checklistRef(r[1], r[2], parentRepo); ok {
			out[ref] = true
		}
	}
	return out
}

// uncheckedChecklistRefs returns every reference that leads an unticked
// task-list item outside fenced code, keyed by line index.
func uncheckedChecklistRefs(lines []string, parentRepo string) map[int]ChildRef {
	out := map[int]ChildRef{}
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
		if m := checklistChildLineRe.FindStringSubmatch(line); m != nil {
			if ref, ok := checklistRef(m[2], m[3], parentRepo); ok {
				out[i] = ref
			}
		}
	}
	return out
}

// checklistCandidates is the set of references uncheckedChecklistRefs finds
// in body.
func checklistCandidates(body, parentRepo string) map[ChildRef]bool {
	out := map[ChildRef]bool{}
	for _, ref := range uncheckedChecklistRefs(strings.Split(body, "\n"), parentRepo) {
		out[ref] = true
	}
	return out
}

// tickCompletedChildLines ticks every unticked item whose leading reference
// is in completed and was not ticked by the hive before (the marker), then
// records the newly ticked children in the marker. It returns the new body
// and the children it ticked, sorted; the body is unchanged when none were.
func tickCompletedChildLines(body, parentRepo string, completed map[ChildRef]bool) (string, []ChildRef) {
	if len(completed) == 0 {
		return body, nil
	}
	remembered := parseChecklistTicked(body, parentRepo)
	lines := strings.Split(body, "\n")
	seen := map[ChildRef]bool{}
	var ticked []ChildRef
	for i, ref := range uncheckedChecklistRefs(lines, parentRepo) {
		if !completed[ref] || remembered[ref] {
			continue
		}
		m := checklistChildLineRe.FindStringSubmatchIndex(lines[i])
		// m[3] is the end of group 1: the box starts right after it.
		lines[i] = lines[i][:m[3]] + "[x]" + lines[i][m[3]+len("[ ]"):]
		if !seen[ref] {
			seen[ref] = true
			ticked = append(ticked, ref)
		}
	}
	if len(ticked) == 0 {
		return body, nil
	}
	sortChildRefs(ticked)
	all := make([]ChildRef, 0, len(remembered)+len(ticked))
	for ref := range remembered {
		all = append(all, ref)
	}
	all = append(all, ticked...)
	sortChildRefs(all)
	names := make([]string, 0, len(all))
	for _, ref := range all {
		names = append(names, ref.String())
	}
	marker := checklistTickedPrefix + " " + strings.Join(names, " ") + " -->"
	out := strings.Join(lines, "\n")
	if loc := checklistTickedRe.FindStringIndex(out); loc != nil {
		out = out[:loc[0]] + marker + out[loc[1]:]
	} else {
		out = strings.TrimRight(out, "\n") + "\n\n" + marker
	}
	return out, ticked
}

// completedChildren returns which of a parent's children named in
// candidates are closed as completed: the native sub-issue list when it has
// entries, otherwise each ledger-recorded child, read from its own repo.
func (c *Client) completedChildren(ctx context.Context, owner, repoName string, parent int, candidates map[ChildRef]bool) (map[ChildRef]bool, error) {
	parentFull := strings.ToLower(owner + "/" + repoName)
	out := map[ChildRef]bool{}
	refs, err := c.listSubIssues(ctx, owner, repoName, parent)
	if err != nil {
		return nil, err
	}
	if len(refs) > 0 {
		for _, r := range refs {
			ref := ChildRef{Number: r.Number}
			if childRepo := r.repo(); childRepo != "" && childRepo != parentFull {
				ref.Repo = childRepo
			}
			if candidates[ref] && strings.EqualFold(r.State, "closed") && r.StateReason == IssueStateReasonCompleted {
				out[ref] = true
			}
		}
		return out, nil
	}
	ledger, lerr := LoadSplitParents("")
	if lerr != nil {
		return out, nil
	}
	for _, ref := range splitChildrenOf(ledger, parentFull, parent) {
		if !candidates[ref] {
			continue
		}
		childOwner, childName := owner, repoName
		if ref.Repo != "" {
			childOwner, childName = c.splitRepo(ref.Repo)
		}
		child, _, gerr := c.client.Issues.Get(ctx, childOwner, childName, ref.Number)
		if gerr != nil {
			return nil, gerr
		}
		if strings.EqualFold(child.GetState(), "closed") && child.GetStateReason() == IssueStateReasonCompleted {
			out[ref] = true
		}
	}
	return out, nil
}

// checklistTickState is what the sweep last settled for a parent: its
// completed-children count and the parent's updated_at at the time. A parent
// costs reads only when either moves, so a checklist a person adds or edits
// after a child closed is still ticked (hivecommons/hive#23704). A zero
// updated_at (a row that does not carry it) keys on the count alone.
type checklistTickState struct {
	completed int
	updatedAt time.Time
}

// checklistTickSeen remembers, per parent key, the state the sweep last
// settled.
var (
	checklistTickMu   sync.Mutex
	checklistTickSeen = map[string]checklistTickState{}
)

// tickParentChecklist ticks the boxes of a tracked parent's children that
// closed as completed. Best effort: a failure is logged and retried when
// the parent's completed count or updated_at next changes or the process
// restarts. Returns true when the body was edited.
func (c *Client) tickParentChecklist(ctx context.Context, in IssueStageInput, key string, logger *slog.Logger) bool {
	if c == nil || c.client == nil || in.Children == nil || in.Children.Completed <= 0 {
		return false
	}
	state := checklistTickState{completed: in.Children.Completed, updatedAt: in.UpdatedAt}
	checklistTickMu.Lock()
	settled, ok := checklistTickSeen[key]
	checklistTickMu.Unlock()
	if ok && settled.completed == state.completed && settled.updatedAt.Equal(state.updatedAt) {
		return false
	}
	settle := func() {
		checklistTickMu.Lock()
		checklistTickSeen[key] = state
		checklistTickMu.Unlock()
	}
	warn := func(msg string, err error) {
		if logger != nil {
			logger.Warn(msg, "repo", in.Repo, "issue", in.Number, "error", err)
		}
	}
	owner, name := c.splitRepo(in.Repo)
	parentRepo := strings.ToLower(owner + "/" + name)

	// The enumerated body (when the row has one) rules out a parent with no
	// child checklist without a read; the edit itself is made against a
	// fresh read so a concurrent edit is not overwritten.
	var fresh *gh.Issue
	body := in.Body
	if body == "" {
		issue, _, err := c.client.Issues.Get(ctx, owner, name, in.Number)
		if err != nil {
			warn("parent checklist: reading the parent failed", err)
			return false
		}
		fresh, body = issue, issue.GetBody()
	}
	candidates := checklistCandidates(body, parentRepo)
	if len(candidates) == 0 {
		settle()
		return false
	}
	completed, err := c.completedChildren(ctx, owner, name, in.Number, candidates)
	if err != nil {
		warn("parent checklist: reading the children failed", err)
		return false
	}
	if _, ticked := tickCompletedChildLines(body, parentRepo, completed); len(ticked) == 0 {
		settle()
		return false
	}
	if fresh == nil {
		issue, _, err := c.client.Issues.Get(ctx, owner, name, in.Number)
		if err != nil {
			warn("parent checklist: reading the parent failed", err)
			return false
		}
		fresh = issue
	}
	newBody, ticked := tickCompletedChildLines(fresh.GetBody(), parentRepo, completed)
	if len(ticked) == 0 {
		settle()
		return false
	}
	item := c.WritebackItemForIssue(Issue{Number: in.Number, Author: safeGetLogin(fresh.GetUser()), Labels: issueLabelNames(fresh.Labels), CreatedAt: fresh.GetCreatedAt().Time})
	if d := c.WritebackAllowed(parentRepo, item, writeback.KindParentIssueEdit, "tick completed children"); !d.Allowed {
		settle()
		return false
	}
	if _, _, err := c.client.Issues.Edit(ctx, owner, name, in.Number, &gh.IssueRequest{Body: gh.Ptr(newBody)}); err != nil { // writeback:gated
		warn("parent checklist: ticking completed children failed", err)
		return false
	}
	settle()
	if logger != nil {
		names := make([]string, 0, len(ticked))
		for _, ref := range ticked {
			names = append(names, ref.String())
		}
		logger.Info("parent checklist: ticked completed children", "repo", in.Repo, "issue", in.Number, "children", names)
	}
	return true
}
