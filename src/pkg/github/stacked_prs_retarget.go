package github

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Active stacking: re-target the next layer when the bottom layer closes
// unmerged (hivecommons/hive#22847, part of #22840).
//
// Under governor.stacked_prs.mode dependent / family the hive opens a layer
// with the prerequisite PR's head branch as its base and `Stacked on #N` in
// the body (pkg/scheduler/stack_dependent.go, #22846). When #N merges,
// GitHub re-stacks the next layer itself and nothing here runs. When #N is
// closed without merging, the next layer is left targeting a branch nobody
// will merge; the hive then
//   - labels the layer hive/stack-retargeted, which every automerge lane
//     refuses (stack-retargeted), BEFORE it touches the base, so a failed
//     edit can never leave a re-targeted layer mergeable on an old green;
//   - edits the layer's base to #N's own base (the stack's base branch, or
//     the layer below #N when #N sat mid-stack);
//   - posts one note saying why, with the time of the edit in its marker.
// Each pass it then reads the label's PRs' check runs and removes the label
// only when every latest check run on the head started after the re-target
// and passed: a green from the old base never counts.
//
// It acts only when the layer AND #N are the hive's own PRs from branches in
// the repository, and #N's head branch is the layer's base: a stack a person
// built is left to its author. "The hive's own" is the App author or a PR
// the relay's ownership record names (#22914 trusted relay PRs as
// prerequisites; #22911 extends the same proof to re-targeting). Every write
// goes through the write-back gate (stack_retarget). An error leaves the PR
// as it is and is retried next pass.

// StackRetargetedLabel marks a layer the hive re-targeted after the layer
// below it closed unmerged; the automerge lanes refuse a PR that carries it.
const StackRetargetedLabel = "hive/stack-retargeted"

const (
	stackRetargetLabelColor       = "d93f0b"
	stackRetargetLabelDescription = "The hive re-targeted this stack layer; auto-merge waits for CI at the new base"
	stackRetargetMarkerPrefix     = "<!-- hive:stack-retarget "
)

var stackRetargetAtRE = regexp.MustCompile(`<!-- hive:stack-retarget [^>]*\bat=(\S+)`)

// sweepStackRetargets runs the re-target and the release for one
// repository's open PRs.
func (c *Client) sweepStackRetargets(ctx context.Context, owner, name string, prs []*gh.PullRequest, pol config.StackedPRsPolicy) {
	if c == nil || c.client == nil || c.appBotLogin == "" {
		return
	}
	// A layer the CI re-trigger closed and could not reopen yet is not in
	// the open list: reopen it first (stacked_prs_retarget_reopen.go),
	// whatever the stacking mode, so a restart never leaves it closed.
	c.reopenPendingLayers(ctx, owner, name)
	openHeads := make(map[string]bool, len(prs))
	for _, pr := range prs {
		if pr == nil {
			continue
		}
		if ref, _, fork := prHeadOrigin(pr); ref != "" && !fork {
			openHeads[ref] = true
		}
	}
	repo := owner + "/" + name
	for _, pr := range prs {
		if pr == nil {
			continue
		}
		// The fork check runs first: a fork head never qualifies, relay
		// record or not (#22911).
		if _, _, fork := prHeadOrigin(pr); fork {
			continue
		}
		if !c.stackPRHiveOwned(repo, pr.GetNumber(), safeGetLogin(pr.GetUser())) {
			continue
		}
		retargeted := false
		if pol.ActiveStacking() {
			retargeted = c.retargetOrphanLayer(ctx, owner, name, pr, openHeads)
		}
		if !retargeted && prHasLabel(pr, StackRetargetedLabel) {
			c.releaseRetargetedLayer(ctx, owner, name, pr)
		}
	}
}

func (c *Client) isAppLogin(login string) bool {
	return c.appBotLogin != "" && strings.EqualFold(strings.TrimSpace(login), c.appBotLogin)
}

// stackPRHiveOwned reports whether repo#number, authored by login, counts
// as the hive's own stack PR: the App author, or a PR the relay's ownership
// record says the relay opened for a lane — the same proof that trusts it
// as a prerequisite (#22914).
//
// The helper knows nothing about forks — its inputs carry no head
// repository — so the fork rule (a fork head never qualifies, record or
// not, #22911) is applied per caller, not here:
//   - sweepStackRetargets checks prHeadOrigin on the layer before calling;
//   - retargetOrphanLayer's switch takes the prereqFork case before the
//     stackPRHiveOwned case for the prerequisite;
//   - stackRetargetWritebackItem checks prHeadOrigin itself before marking
//     an item hive-authored (below), so no caller — including the
//     restart-recovery chain reopenPendingLayers -> reopenLayer ->
//     finishRetargetReopen, which reaches it with a fetched PR — can widen
//     the OwnOnly stack_retarget gate to a fork head;
//   - recoverPendingReopens cannot check: it iterates Issue objects from
//     the closed-issue listing, which carry no head info. It is bounded by
//     the re-target label, the recovery window, this ownership check, and
//     findOwnMarkerComment — a hive-account `reopen=pending` note, which
//     in the normal flow only retargetLayer posts, and only after
//     sweepStackRetargets' fork check. It only queues the number; the
//     fork rule is enforced downstream when the fetched PR's write-back
//     item is built. The reopen edit itself stays ungated by design: it
//     undoes a close the gate admitted.
func (c *Client) stackPRHiveOwned(repo string, number int, login string) bool {
	return c.isAppLogin(login) || c.RelayOpenedPR(repo, number)
}

// stackRetargetWritebackItem is sentinelWritebackItem with the relay record
// honoured. stack_retarget is OwnOnly, so a relay layer — authored on the
// contributor's credentials — would be refused as foreign unless the record
// marks it hive-authored, as stackPRHiveOwned does. A fork head is never
// marked hive-authored here, record or App author notwithstanding
// (#22911): this is the one place HiveAuthored is decided for the gate,
// and not every caller chain passes sweepStackRetargets' fork check first.
func (c *Client) stackRetargetWritebackItem(owner, name string, pr *gh.PullRequest) writeback.Item {
	item := c.sentinelWritebackItem(pr)
	if _, _, fork := prHeadOrigin(pr); fork {
		item.HiveAuthored = false
		return item
	}
	if c.stackPRHiveOwned(owner+"/"+name, pr.GetNumber(), safeGetLogin(pr.GetUser())) {
		item.HiveAuthored = true
	}
	return item
}

// retargetOrphanLayer re-targets pr when it is an orphaned hive layer. It
// reports whether it changed the base this pass.
func (c *Client) retargetOrphanLayer(ctx context.Context, owner, name string, pr *gh.PullRequest, openHeads map[string]bool) bool {
	base := prBaseRef(pr)
	if base == "" || openHeads[base] {
		// Still stacked on an open layer (or an abbreviated payload).
		return false
	}
	if def := pr.GetBase().GetRepo().GetDefaultBranch(); def != "" && base == def {
		return false
	}
	on := ParseStackedOn(pr.GetBody())
	if len(on) != 1 {
		return false
	}
	repo := owner + "/" + name
	skipKey := fmt.Sprintf("%s#%d@%s", c.stackRepoKey(repo), pr.GetNumber(), base)
	c.stacked.mu.Lock()
	skip := c.stacked.retargetSkip[skipKey]
	c.stacked.mu.Unlock()
	if skip {
		return false
	}
	ctx = WithRESTCaller(ctx, "hive:stacked_prs")
	prereq, _, err := c.client.PullRequests.Get(ctx, owner, name, on[0])
	if err != nil || prereq == nil {
		if c.logger != nil && err != nil {
			c.logger.Warn("stack re-target: could not read the layer below", slog.String("repo", repo), slog.Int("pr", pr.GetNumber()), slog.Int("below", on[0]), slog.String("error", err.Error()))
		}
		return false
	}
	if !strings.EqualFold(prereq.GetState(), "closed") {
		return false
	}
	newBase := prBaseRef(prereq)
	prereqHead, _, prereqFork := prHeadOrigin(prereq)
	switch {
	case prereq.GetMerged():
		// GitHub re-stacks after a merge; the bottom-up flow is untouched.
	case prereqFork || prereqHead != base:
		// #N is not the layer this PR is built on.
	case !c.stackPRHiveOwned(repo, prereq.GetNumber(), safeGetLogin(prereq.GetUser())):
		// A stack a person built: left to its author.
	case newBase == "" || newBase == base:
	default:
		return c.retargetLayer(ctx, owner, name, pr, prereq.GetNumber(), base, newBase)
	}
	c.stacked.mu.Lock()
	if c.stacked.retargetSkip == nil || len(c.stacked.retargetSkip) > stackCacheMax {
		c.stacked.retargetSkip = map[string]bool{}
	}
	c.stacked.retargetSkip[skipKey] = true
	c.stacked.mu.Unlock()
	return false
}

func (c *Client) retargetLayer(ctx context.Context, owner, name string, pr *gh.PullRequest, below int, oldBase, newBase string) bool {
	repo := owner + "/" + name
	number := pr.GetNumber()
	item := c.stackRetargetWritebackItem(owner, name, pr)
	preview := fmt.Sprintf("re-target #%d from %s to %s: #%d closed without merging", number, oldBase, newBase, below)
	if d := c.WritebackAllowed(repo, item, writeback.KindStackRetarget, preview); !d.Allowed {
		return false
	}
	// Label first: the automerge lanes refuse the layer before its base
	// moves, so no failure below leaves it mergeable on an old-base green.
	if !prHasLabel(pr, StackRetargetedLabel) {
		if err := c.EnsureIssueLabel(ctx, repo, StackRetargetedLabel, stackRetargetLabelColor, stackRetargetLabelDescription); err != nil && c.logger != nil {
			c.logger.Warn("stack re-target: could not ensure label", slog.String("repo", repo), slog.String("error", err.Error()))
		}
		if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, name, number, []string{StackRetargetedLabel}); err != nil { // writeback:gated: WritebackAllowed(KindStackRetarget) consulted above
			if c.logger != nil {
				c.logger.Warn("stack re-target: label failed; base left as is", slog.String("repo", repo), slog.Int("pr", number), slog.String("error", err.Error()))
			}
			return false
		}
	}
	edited, _, err := c.client.PullRequests.Edit(ctx, owner, name, number, &gh.PullRequest{Base: &gh.PullRequestBranch{Ref: gh.Ptr(newBase)}}) // writeback:gated: WritebackAllowed(KindStackRetarget) consulted above
	if err != nil {
		if c.logger != nil {
			c.logger.Warn("stack re-target: base edit failed", slog.String("repo", repo), slog.Int("pr", number), slog.String("error", err.Error()))
		}
		return false
	}
	// GitHub's own time of the edit: every check run of the new base starts
	// after it, every run of the old base before it.
	at := edited.GetUpdatedAt().Time
	if at.IsZero() {
		at = time.Now()
	}
	at = at.UTC().Truncate(time.Second)
	c.stacked.mu.Lock()
	if c.stacked.retargetAt == nil || len(c.stacked.retargetAt) > stackCacheMax {
		c.stacked.retargetAt = map[string]time.Time{}
	}
	c.stacked.retargetAt[fmt.Sprintf("%s#%d", c.stackRepoKey(repo), number)] = at
	c.stacked.mu.Unlock()
	body := fmt.Sprintf("%s#%d base=%s at=%s -->\nRe-targeted this PR from `%s` to `%s`: #%d, the stack layer it was built on, was closed without merging. "+
		"This branch still contains #%d's commits, so review the diff against `%s`. "+
		"Auto-merge waits (label `%s`) until every check on this head has run again at the new base and passed; a green result from `%s` does not count.",
		stackRetargetMarkerPrefix, below, newBase, at.Format(time.RFC3339), oldBase, newBase, below, below, newBase, StackRetargetedLabel, oldBase)
	if _, _, err := c.client.Issues.CreateComment(ctx, owner, name, number, &gh.IssueComment{Body: &body}); err != nil && c.logger != nil { // writeback:gated: WritebackAllowed(KindStackRetarget) consulted above
		c.logger.Warn("stack re-target: note failed", slog.String("repo", repo), slog.Int("pr", number), slog.String("error", err.Error()))
	}
	if c.logger != nil {
		c.logger.Info("stack re-target: layer re-targeted after the layer below closed unmerged",
			slog.String("repo", repo), slog.Int("pr", number), slog.Int("below", below), slog.String("from", oldBase), slog.String("to", newBase))
	}
	return true
}

// retargetTime is when repo#number was re-targeted: this process's record,
// else the hive's own marker comment. ok is false when neither says.
func (c *Client) retargetTime(ctx context.Context, owner, name string, number int) (time.Time, bool) {
	key := fmt.Sprintf("%s#%d", c.stackRepoKey(owner+"/"+name), number)
	c.stacked.mu.Lock()
	at, ok := c.stacked.retargetAt[key]
	c.stacked.mu.Unlock()
	if ok {
		return at, true
	}
	comment, found, err := c.findOwnMarkerComment(ctx, owner, name, number, stackRetargetMarkerPrefix)
	if err != nil || !found {
		return time.Time{}, false
	}
	m := stackRetargetAtRE.FindStringSubmatch(comment.GetBody())
	if m == nil {
		return time.Time{}, false
	}
	at, err = time.Parse(time.RFC3339, m[1])
	if err != nil {
		return time.Time{}, false
	}
	return at, true
}

// releaseRetargetedLayer removes the re-target label once CI is green at
// the new base. It fails closed: no record of the re-target, a read error,
// no check run, a run still going, a failed run, or a latest run that
// started before the re-target all keep the label.
func (c *Client) releaseRetargetedLayer(ctx context.Context, owner, name string, pr *gh.PullRequest) {
	repo := owner + "/" + name
	number := pr.GetNumber()
	sha := prHeadSHA(pr)
	if sha == "" {
		return
	}
	ctx = WithRESTCaller(ctx, "hive:stacked_prs")
	at, ok := c.retargetTime(ctx, owner, name, number)
	if !ok {
		return
	}
	fresh, started, reason := c.checksGreenSince(ctx, owner, name, sha, at)
	if !fresh {
		if c.logger != nil {
			c.logger.Debug("stack re-target: layer still waits for CI at the new base", slog.String("repo", repo), slog.Int("pr", number), slog.String("reason", reason))
		}
		if !started && stackRetargetNow().Sub(at) >= stackRetargetKickAfter {
			c.kickRetargetedLayerCI(ctx, owner, name, pr)
		}
		return
	}
	if d := c.WritebackAllowed(repo, c.stackRetargetWritebackItem(owner, name, pr), writeback.KindStackRetarget, "release re-targeted stack layer"); !d.Allowed {
		return
	}
	if _, err := c.client.Issues.RemoveLabelForIssue(ctx, owner, name, number, url.PathEscape(StackRetargetedLabel)); err != nil && !githubStatusError(err, 404) { // writeback:gated: WritebackAllowed(KindStackRetarget) consulted above
		if c.logger != nil {
			c.logger.Warn("stack re-target: label removal failed", slog.String("repo", repo), slog.Int("pr", number), slog.String("error", err.Error()))
		}
		return
	}
	if c.logger != nil {
		c.logger.Info("stack re-target: CI green at the new base; layer released to the merge lanes", slog.String("repo", repo), slog.Int("pr", number))
	}
}

// checksGreenSince reports whether every latest check run on sha started
// at or after since and passed, with at least one run. started reports
// whether CI has started at the new base at all: some run started at or
// after since, or is still queued. A read error reports started, so no
// caller acts on a lookup that failed.
func (c *Client) checksGreenSince(ctx context.Context, owner, name, sha string, since time.Time) (green, started bool, reason string) {
	opts := &gh.ListCheckRunsOptions{Filter: gh.Ptr("latest"), ListOptions: gh.ListOptions{PerPage: 100}}
	total := 0
	for page := 0; page < 10; page++ {
		res, resp, err := c.client.Checks.ListCheckRunsForRef(ctx, owner, name, sha, opts)
		if err != nil {
			return false, true, "check runs: " + err.Error()
		}
		for _, run := range res.CheckRuns {
			total++
			label := run.GetName()
			done := strings.EqualFold(run.GetStatus(), "completed")
			startedAt := run.GetStartedAt().Time
			switch {
			case !startedAt.Before(since):
				started = true
			case startedAt.IsZero() && !done:
				started = true
				if reason == "" {
					reason = label + " is queued"
				}
				continue
			default:
				if reason == "" {
					reason = label + " last ran before the re-target"
				}
				continue
			}
			if reason != "" {
				continue
			}
			if !done {
				reason = label + " is still running"
				continue
			}
			switch strings.ToLower(run.GetConclusion()) {
			case "success", "neutral", "skipped":
			default:
				reason = label + " concluded " + strconv.Quote(run.GetConclusion())
			}
		}
		if resp == nil || resp.NextPage == 0 {
			if total == 0 {
				return false, false, "no check run yet"
			}
			return reason == "", started, reason
		}
		opts.Page = resp.NextPage
	}
	return false, true, "too many check runs"
}
