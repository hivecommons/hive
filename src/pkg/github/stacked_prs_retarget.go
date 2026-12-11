package github

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Active stacking: re-target the next layer when the bottom layer closes
// unmerged (hivecommons/hive#22847).
//
// When the lowest open layer of a native stack closes without merging, the
// layer above it still targets the closed layer's branch and can never land.
// With governor.stacked_prs.mode dependent or family the hive moves that
// layer's base to the stack's base branch, so it becomes a PR of its own.
//
// Checks that were green on the layer's head ran against the old base and say
// nothing about the new one. Until every latest check run and commit status
// on the layer's head started after the re-target and succeeded, every
// automerge lane refuses the layer (StackRetargetPending). A push to the
// layer resets nothing: its runs start after the re-target too, so they
// count.
//
// The wait survives a restart: the hive labels the layer StackRetargetLabel
// before it moves the base, every automerge lane refuses a PR carrying the
// label, and a pass that finds the label with nothing in memory rebuilds the
// wait from the PR's last base_ref_changed event. The label comes off only
// once the layer is green on the new base. A bottom layer that closed while
// the hive was down is found on the first pass after start
// (recoverClosedBottomLayers).
//
// Only a stack the hive built qualifies: the closed layer and the next one
// were both opened by the hive's App, the next one from a branch in the
// repository itself. A stack a person built is left to its author. A merged
// bottom layer needs nothing here: GitHub re-stacks the next layer itself and
// the ordinary bottom-up flow goes on.

// StackRetarget records a layer the hive moved to the stack's base branch
// after the layer below it closed without merging.
type StackRetarget struct {
	// ClosedLayer is the bottom layer that closed unmerged; 0 when the wait
	// was rebuilt from StackRetargetLabel after a restart.
	ClosedLayer int `json:"closed_layer"`
	// From is the closed layer's branch the PR used to target; Base is the
	// stack's base branch it targets now.
	From string `json:"from"`
	Base string `json:"base"`
	// At is when the base changed (GitHub's clock when it reported one): a
	// check that started before it ran against the old base.
	At time.Time `json:"at"`
}

// StackRetargetLabel marks a layer the hive re-targeted after the layer below
// it closed unmerged and that has not been green on its new base yet. It is
// the durable half of StackRetargetPending: every automerge lane refuses a PR
// that carries it, whether or not this process remembers the re-target.
const StackRetargetLabel = "hive/stack-retargeted"

// stackRetargetEventPages bounds the issue-event read that rebuilds a
// re-target's time after a restart.
const stackRetargetEventPages = 10

// stackRetargetChecksPerPage bounds the check-run read of one retargeted
// head; a head with more runs than this is judged on the first page and a
// missing run only delays the release.
const stackRetargetChecksPerPage = 100

// StackRetargetPending reports whether repo#number was re-targeted after its
// lower layer closed unmerged and has not yet been green on the new base.
func (c *Client) StackRetargetPending(repo string, number int) (StackRetarget, bool) {
	if c == nil || number <= 0 {
		return StackRetarget{}, false
	}
	key := c.stackRepoKey(repo)
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	r, ok := c.stacked.retargeted[key][number]
	return r, ok
}

// stackActiveMode reports whether a stacking mode that builds stacks is on.
func stackActiveMode(pol config.StackedPRsPolicy) bool {
	return pol.Enabled && (pol.Mode == config.StackModeDependent || pol.Mode == config.StackModeFamily)
}

// handleClosedBottomLayers re-targets the next layer of every native stack
// whose lowest open layer, open last pass, closed without merging.
func (c *Client) handleClosedBottomLayers(ctx context.Context, owner, name string, prev *stackRepoState, prs []*gh.PullRequest, pol config.StackedPRsPolicy) {
	if c == nil || c.client == nil || !stackActiveMode(pol) {
		return
	}
	if prev == nil {
		// First pass since start: the stack graph of the last pass is gone,
		// so a bottom layer that closed while the hive was down is found
		// from the open layers' bases instead.
		c.recoverClosedBottomLayers(ctx, owner, name, prs)
		return
	}
	if len(prev.native) == 0 {
		return
	}
	open := make(map[int]*gh.PullRequest, len(prs))
	for _, pr := range prs {
		if pr != nil {
			open[pr.GetNumber()] = pr
		}
	}
	var gone []int
	for n, e := range prev.native {
		if _, still := open[n]; !still && e.OpenPosition == 1 {
			gone = append(gone, n)
		}
	}
	sort.Ints(gone)
	repo := owner + "/" + name
	for _, b := range gone {
		e := prev.native[b]
		next := 0
		for n, ne := range prev.native {
			if n != b && ne.Stack == e.Stack && ne.OpenPosition == 2 {
				next = n
				break
			}
		}
		nextPR := open[next]
		if nextPR == nil {
			continue
		}
		bottom, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:stacked_prs"), owner, name, b)
		if err != nil {
			if c.logger != nil {
				c.logger.Warn("stacked PRs: could not read a bottom layer that left the open list", slog.String("repo", repo), slog.Int("pr", b), slog.String("error", err.Error()))
			}
			continue
		}
		if bottom.GetMerged() || !strings.EqualFold(bottom.GetState(), "closed") {
			// Merged: GitHub re-stacks the next layer. Still open (a race
			// with the enumeration): nothing closed.
			continue
		}
		c.retargetNextLayer(ctx, owner, name, bottom, nextPR, e.Trunk)
	}
}

// retargetNextLayer moves next's base from the closed bottom layer's branch
// to the stack's base branch, when both PRs are the hive's own.
func (c *Client) retargetNextLayer(ctx context.Context, owner, name string, bottom, next *gh.PullRequest, trunk string) {
	repo := owner + "/" + name
	app := c.AppBotLogin()
	if app == "" || !strings.EqualFold(safeGetLogin(bottom.GetUser()), app) || !strings.EqualFold(safeGetLogin(next.GetUser()), app) {
		// A stack a person built (or one layer of it) is left to its author.
		return
	}
	if _, _, fromFork := prHeadOrigin(next); fromFork {
		return
	}
	from := strings.TrimSpace(bottom.GetHead().GetRef())
	if from == "" || !strings.EqualFold(prBaseRef(next), from) {
		// Someone already moved the layer, or it never stacked on the
		// closed branch.
		return
	}
	base := strings.TrimSpace(bottom.GetBase().GetRef())
	if base == "" {
		base = strings.TrimSpace(trunk)
	}
	if base == "" || strings.EqualFold(base, from) {
		return
	}
	preview := fmt.Sprintf("re-target %s#%d from %s to %s: #%d, the layer below, closed without merging", repo, next.GetNumber(), from, base, bottom.GetNumber())
	if d := c.WritebackAllowed(repo, c.sentinelWritebackItem(next), writeback.KindStackRetarget, preview); !d.Allowed {
		return
	}
	rctx := WithRESTCaller(ctx, "hive:stacked_prs")
	// The label goes on first, so the automerge refusal never depends on
	// this process outliving the fresh CI run. No label, no move.
	_, resp, err := c.client.Issues.AddLabelsToIssue(rctx, owner, name, next.GetNumber(), []string{StackRetargetLabel}) // writeback:gated - WritebackAllowed(KindStackRetarget) consulted above
	c.noteWritebackOutcome(repo, resp, err)
	if err != nil {
		if c.logger != nil {
			c.logger.Warn("stacked PRs: could not label a layer before re-targeting it", slog.String("repo", repo), slog.Int("pr", next.GetNumber()), slog.String("error", err.Error()))
		}
		return
	}
	updated, resp, err := c.client.PullRequests.Edit(rctx, owner, name, next.GetNumber(), &gh.PullRequest{Base: &gh.PullRequestBranch{Ref: gh.Ptr(base)}}) // writeback:gated - WritebackAllowed(KindStackRetarget) consulted above
	c.noteWritebackOutcome(repo, resp, err)
	if err != nil {
		if c.logger != nil {
			c.logger.Warn("stacked PRs: re-target after a closed bottom layer failed", slog.String("repo", repo), slog.Int("pr", next.GetNumber()), slog.String("base", base), slog.String("error", err.Error()))
		}
		// The base did not move: take the label back off. If that fails
		// too, the label only holds automerge until the layer is green.
		_, _ = c.client.Issues.RemoveLabelForIssue(rctx, owner, name, next.GetNumber(), url.PathEscape(StackRetargetLabel)) // writeback:gated - WritebackAllowed(KindStackRetarget) consulted above
		return
	}
	at := time.Now()
	if updated != nil && !updated.GetUpdatedAt().Time.IsZero() {
		at = updated.GetUpdatedAt().Time
	}
	c.recordWriteAudit(AuditActionStackRetargeted, hiveWriteMeta(), WriteTarget{Repo: repo, Number: next.GetNumber()},
		"closed_layer", strconv.Itoa(bottom.GetNumber()), "from", from, "base", base)
	c.recordStackRetarget(repo, next.GetNumber(), StackRetarget{ClosedLayer: bottom.GetNumber(), From: from, Base: base, At: at})
	if c.logger != nil {
		c.logger.Info("stacked PRs: re-targeted the next layer after the bottom layer closed unmerged", slog.String("repo", repo), slog.Int("pr", next.GetNumber()), slog.Int("closed_layer", bottom.GetNumber()), slog.String("from", from), slog.String("base", base))
	}
}

// recoverClosedBottomLayers finds, on the first pass after start, a hive-built
// layer whose base is the branch of a hive PR that closed unmerged while the
// hive was down, and re-targets it as handleClosedBottomLayers would have.
// Only a layer whose base is neither the repository's default branch nor the
// head of another open PR costs a lookup.
func (c *Client) recoverClosedBottomLayers(ctx context.Context, owner, name string, prs []*gh.PullRequest) {
	app := c.AppBotLogin()
	if app == "" {
		return
	}
	openHeads := make(map[string]bool, len(prs))
	for _, pr := range prs {
		if pr != nil {
			openHeads[strings.ToLower(pr.GetHead().GetRef())] = true
		}
	}
	for _, next := range prs {
		if next == nil || !strings.EqualFold(safeGetLogin(next.GetUser()), app) {
			continue
		}
		if _, _, fromFork := prHeadOrigin(next); fromFork {
			continue
		}
		base := strings.TrimSpace(prBaseRef(next))
		if base == "" || openHeads[strings.ToLower(base)] || strings.EqualFold(base, next.GetBase().GetRepo().GetDefaultBranch()) {
			continue
		}
		closed, _, err := c.client.PullRequests.List(WithRESTCaller(ctx, "hive:stacked_prs"), owner, name, &gh.PullRequestListOptions{
			State: "closed", Head: owner + ":" + base, ListOptions: gh.ListOptions{PerPage: 10},
		})
		if err != nil {
			if c.logger != nil {
				c.logger.Warn("stacked PRs: could not look for a closed lower layer", slog.String("repo", owner+"/"+name), slog.Int("pr", next.GetNumber()), slog.String("error", err.Error()))
			}
			continue
		}
		for _, bottom := range closed {
			if bottom == nil || !strings.EqualFold(bottom.GetHead().GetRef(), base) {
				continue
			}
			if bottom.GetMerged() || bottom.MergedAt != nil || !strings.EqualFold(bottom.GetState(), "closed") {
				// Merged: GitHub re-stacks the next layer itself.
				break
			}
			c.retargetNextLayer(ctx, owner, name, bottom, next, "")
			break
		}
	}
}

// rehydrateStackRetarget rebuilds the wait of a layer that carries
// StackRetargetLabel when this process has no record of it (the hive
// restarted after the re-target). The re-target time is the PR's last
// base_ref_changed event; failing that, when the label was put on; failing
// both, now, so only a check that starts from here on counts. A read error
// records nothing: the label keeps automerge refused, and the next pass
// tries again.
func (c *Client) rehydrateStackRetarget(ctx context.Context, owner, name string, pr *gh.PullRequest) (StackRetarget, bool) {
	ctx = WithRESTCaller(ctx, "hive:stacked_prs")
	var baseChanged, labeled time.Time
	opts := &gh.ListOptions{PerPage: 100}
	for page := 0; page < stackRetargetEventPages; page++ {
		events, resp, err := c.client.Issues.ListIssueEvents(ctx, owner, name, pr.GetNumber(), opts)
		if err != nil {
			if c.logger != nil {
				c.logger.Warn("stacked PRs: could not read a re-targeted layer's events", slog.String("repo", owner+"/"+name), slog.Int("pr", pr.GetNumber()), slog.String("error", err.Error()))
			}
			return StackRetarget{}, false
		}
		for _, ev := range events {
			at := ev.GetCreatedAt().Time
			switch ev.GetEvent() {
			case "base_ref_changed":
				if at.After(baseChanged) {
					baseChanged = at
				}
			case "labeled":
				if strings.EqualFold(ev.GetLabel().GetName(), StackRetargetLabel) && at.After(labeled) {
					labeled = at
				}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	at := baseChanged
	if at.IsZero() {
		at = labeled
	}
	if at.IsZero() {
		at = time.Now()
	}
	return StackRetarget{Base: prBaseRef(pr), At: at}, true
}

func (c *Client) recordStackRetarget(repo string, number int, r StackRetarget) {
	key := c.stackRepoKey(repo)
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	if c.stacked.retargeted == nil {
		c.stacked.retargeted = map[string]map[int]StackRetarget{}
	}
	if c.stacked.retargeted[key] == nil {
		c.stacked.retargeted[key] = map[int]StackRetarget{}
	}
	c.stacked.retargeted[key][number] = r
}

// refreshStackRetargets releases every re-targeted layer of the repository
// whose head is green on the new base, and forgets layers that left the open
// list. A layer that carries StackRetargetLabel with no record in memory (the
// hive restarted) is put back on the wait first. It runs every pass, before
// the fingerprint short-cut, since a check finishing changes no PR field the
// fingerprint covers; it costs nothing while no layer is waiting.
func (c *Client) refreshStackRetargets(ctx context.Context, owner, name string, prs []*gh.PullRequest) {
	if c == nil || c.client == nil {
		return
	}
	key := canonicalPRDetailRepo(owner + "/" + name)
	open := make(map[int]*gh.PullRequest, len(prs))
	var labeled []*gh.PullRequest
	for _, pr := range prs {
		if pr == nil {
			continue
		}
		open[pr.GetNumber()] = pr
		if prHasLabel(pr, StackRetargetLabel) {
			labeled = append(labeled, pr)
		}
	}
	for _, pr := range labeled {
		if _, known := c.StackRetargetPending(owner+"/"+name, pr.GetNumber()); known {
			continue
		}
		if r, ok := c.rehydrateStackRetarget(ctx, owner, name, pr); ok {
			c.recordStackRetarget(owner+"/"+name, pr.GetNumber(), r)
		}
	}
	c.stacked.mu.Lock()
	pending := make(map[int]StackRetarget, len(c.stacked.retargeted[key]))
	for n, r := range c.stacked.retargeted[key] {
		pending[n] = r
	}
	c.stacked.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	var release []int
	for n, r := range pending {
		pr, isOpen := open[n]
		if !isOpen {
			release = append(release, n)
			continue
		}
		if !c.greenSince(ctx, owner, name, prHeadSHA(pr), r.At) {
			continue
		}
		if prHasLabel(pr, StackRetargetLabel) && !c.removeStackRetargetLabel(ctx, owner, name, pr) {
			// Keep the wait: the label would still refuse automerge, and
			// the next pass tries the removal again.
			continue
		}
		release = append(release, n)
		if c.logger != nil {
			c.logger.Info("stacked PRs: re-targeted layer is green on its new base", slog.String("repo", owner+"/"+name), slog.Int("pr", n), slog.String("base", r.Base))
		}
	}
	if len(release) == 0 {
		return
	}
	c.stacked.mu.Lock()
	for _, n := range release {
		delete(c.stacked.retargeted[key], n)
	}
	c.stacked.mu.Unlock()
}

// removeStackRetargetLabel takes StackRetargetLabel off a layer that is green
// on its new base. A label already gone counts as removed.
func (c *Client) removeStackRetargetLabel(ctx context.Context, owner, name string, pr *gh.PullRequest) bool {
	repo := owner + "/" + name
	preview := fmt.Sprintf("remove %s from %s#%d: green on its new base", StackRetargetLabel, repo, pr.GetNumber())
	if d := c.WritebackAllowed(repo, c.sentinelWritebackItem(pr), writeback.KindStackRetarget, preview); !d.Allowed {
		return false
	}
	resp, err := c.client.Issues.RemoveLabelForIssue(WithRESTCaller(ctx, "hive:stacked_prs"), owner, name, pr.GetNumber(), url.PathEscape(StackRetargetLabel)) // writeback:gated - WritebackAllowed(KindStackRetarget) consulted above
	if err != nil && githubStatusError(err, http.StatusNotFound) {
		return true
	}
	c.noteWritebackOutcome(repo, resp, err)
	if err != nil {
		if c.logger != nil {
			c.logger.Warn("stacked PRs: could not remove the re-target label", slog.String("repo", repo), slog.Int("pr", pr.GetNumber()), slog.String("error", err.Error()))
		}
		return false
	}
	return true
}

// greenSince reports whether head has at least one check, and every latest
// check run and commit status on it started at or after since and succeeded.
// A check older than since ran against the base the PR had before; a read
// error answers false, which keeps the automerge refusal.
func (c *Client) greenSince(ctx context.Context, owner, name, head string, since time.Time) bool {
	if strings.TrimSpace(head) == "" {
		return false
	}
	ctx = WithRESTCaller(ctx, "hive:stacked_prs")
	runs, _, err := c.client.Checks.ListCheckRunsForRef(ctx, owner, name, head, &gh.ListCheckRunsOptions{Filter: gh.Ptr("latest"), ListOptions: gh.ListOptions{PerPage: stackRetargetChecksPerPage}})
	if err != nil {
		return false
	}
	seen := 0
	for _, run := range runs.CheckRuns {
		seen++
		if run.GetStartedAt().Time.Before(since) || !strings.EqualFold(run.GetStatus(), "completed") {
			return false
		}
		switch strings.ToLower(run.GetConclusion()) {
		case "success", "neutral", "skipped":
		default:
			return false
		}
	}
	status, _, err := c.client.Repositories.GetCombinedStatus(ctx, owner, name, head, &gh.ListOptions{PerPage: stackRetargetChecksPerPage})
	if err != nil {
		return false
	}
	for _, st := range status.Statuses {
		seen++
		if st.GetUpdatedAt().Time.Before(since) || !strings.EqualFold(st.GetState(), "success") {
			return false
		}
	}
	return seen > 0
}
