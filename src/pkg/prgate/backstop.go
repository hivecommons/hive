package prgate

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"
)

// The backstop sweep re-posts the gate on open PR heads the webhook path
// missed: a delivery lost while the hive restarted, a burst dropped by the
// in-flight bound, a write that timed out, a github.token autofix push. It
// works from the open PR list; the only memory it keeps between sweeps is
// which heads it already tried, so a head that keeps failing cannot hold the
// front of the line (hivecommons/hive#26208).
const (
	// MaxBackstopPRsPerRepo bounds the open PRs one sweep lists per
	// repository (three pages).
	MaxBackstopPRsPerRepo = 300
	// MaxBackstopPostsPerSweep bounds the heads one sweep hands to the
	// poster across all repositories; the rest wait for the next sweep.
	MaxBackstopPostsPerSweep = 60
	// BackstopHeadTimeout bounds the work on ONE head: a status read, a PR
	// re-read and at most three status writes. Each head gets its own, so a
	// slow head costs the sweep this much and nothing more.
	BackstopHeadTimeout = 45 * time.Second
	// DefaultBackstopWorkers is how many heads a sweep works at once.
	DefaultBackstopWorkers = 4
	// MaxEscalationHeads bounds the recent open heads one sweep reads, per
	// repository, to decide whether a missing grant has started to stall merges.
	MaxEscalationHeads = 3

	// GrantMissingEscalationMsg is the WARN the sweep logs after Cutoff when
	// the grant is still missing and the required `verify PR contents` context
	// is absent on the recent heads of a repository. Its text carries the
	// github_app_statuses_permission_missing self-report keyword
	// (pkg/fleetreport/runtime.go), so the condition is filed, not just shown.
	GrantMissingEscalationMsg = "pr-gate: verify PR contents is missing on recent heads: the GitHub App lacks the statuses: write permission"
)

// OpenPR is one open pull request as the backstop lists it.
type OpenPR struct {
	Number  int
	HeadSHA string
	Title   string
	Draft   bool
}

// BackstopAPI is what the sweep needs from GitHub beyond API.
type BackstopAPI interface {
	// ListOpenPRs lists at most limit open PRs of repo, most recently
	// updated first.
	ListOpenPRs(ctx context.Context, repo string, limit int) ([]OpenPR, error)
	// HeadStatuses returns the latest commit status of each gate context on
	// sha, keyed by context. Other contexts may be omitted.
	HeadStatuses(ctx context.Context, repo, sha string) (map[string]Status, error)
}

// RequiredContextReader is optionally implemented by a BackstopAPI: it reports
// whether sha carries a check run or a commit status named name. Without it
// the sweep never escalates a missing grant.
type RequiredContextReader interface {
	HeadHasContext(ctx context.Context, repo, sha, name string) (bool, error)
}

// SweepResult counts one backstop sweep.
type SweepResult struct {
	Repos int
	// Listed is the open PRs listed; Drafts of them were skipped.
	Listed, Drafts int
	// Known heads needed no request: this process already posted the gate.
	Known int
	// Present heads already carried the planned statuses (read from GitHub).
	Present int
	// Missed heads were handed to the poster; Posted of them got a status.
	Missed, Posted int
	// Deferred heads were left for the next sweep by the per-sweep bound.
	Deferred int
	Errors   int
	// Escalated repositories had the grant missing after Cutoff and no
	// required gate context on their recent heads.
	Escalated int
}

// sweepItem is one open, non-draft head a sweep has to look at.
type sweepItem struct {
	repo string
	pr   OpenPR
	mode Mode
	plan []Status
	// tried is when an earlier sweep last worked this head (zero: never).
	tried time.Time
}

// Sweep posts the gate on every open, non-draft head of repos that does not
// already carry it. Each missed head goes through HandleEvent with the listed
// head pinned, so the PR is re-read and a head that moved, a draft or a closed
// PR is skipped exactly as for a webhook event. A repository in off mode, with
// the grant missing or in its 403 cooldown costs no request, and neither does
// a head this process already posted or found complete.
//
// Order: heads no sweep has tried come first, as listed (most recently
// updated first); then the heads tried before, the longest-ago first. A head
// that fails every time therefore goes to the back, and a sweep that ran out
// of time or of its post bound resumes with the heads it did not reach.
//
// ctx bounds the sweep; every head gets its own BackstopHeadTimeout inside
// it. A head is never started once ctx is done: it is counted Deferred and
// costs no request; a head whose status read fails because ctx expired is
// counted Deferred too, with no WARN (#26184). SweepWorkers heads are worked at once.
func (g *Gate) Sweep(ctx context.Context, b BackstopAPI, repos []string) SweepResult {
	var res SweepResult
	if g == nil || b == nil {
		return res
	}
	var heads []sweepItem
	for _, repo := range repos {
		if ctx.Err() != nil {
			break
		}
		if Effective(g.ConfiguredMode(repo)) == ModeOff || g.RepoForbidden(repo) {
			continue
		}
		g.RefreshGrant(ctx)
		mode := g.mode(repo)
		if mode == ModeOff {
			if g.GrantMissing() && !g.Now().Before(Cutoff) && g.escalateMissingGrant(ctx, b, repo) {
				res.Escalated++
			}
			continue
		}
		res.Repos++
		prs, err := b.ListOpenPRs(ctx, repo, MaxBackstopPRsPerRepo)
		if err != nil {
			res.Errors++
			g.Log.Warn("pr-gate: backstop could not list open PRs", "repo", repo, "error", err)
			continue
		}
		for _, pr := range prs {
			res.Listed++
			if pr.Draft {
				res.Drafts++
				continue
			}
			if !headSHARe.MatchString(pr.HeadSHA) || pr.Number <= 0 {
				continue
			}
			plan := Plan(mode, pr.Title)
			if g.allSent(repo, pr.HeadSHA, plan) {
				res.Known++
				continue
			}
			heads = append(heads, sweepItem{repo: repo, pr: pr, mode: mode, plan: plan, tried: g.lastTried(repo, pr.HeadSHA)})
		}
	}
	sort.SliceStable(heads, func(i, j int) bool { return heads[i].tried.Before(heads[j].tried) })

	var (
		mu     sync.Mutex
		next   int
		budget = MaxBackstopPostsPerSweep
		wg     sync.WaitGroup
	)
	// take hands out the next head with one unit of the post bound reserved,
	// or reports that the sweep is over for this worker.
	take := func() (sweepItem, bool) {
		mu.Lock()
		defer mu.Unlock()
		for next < len(heads) {
			h := heads[next]
			next++
			if ctx.Err() != nil || budget == 0 {
				res.Deferred++
				continue
			}
			if g.RepoForbidden(h.repo) {
				continue
			}
			budget--
			return h, true
		}
		return sweepItem{}, false
	}
	work := func() {
		defer wg.Done()
		for {
			h, ok := take()
			if !ok {
				return
			}
			out := g.sweepOne(ctx, b, h)
			mu.Lock()
			if out.present || out.deferred {
				budget++
			}
			if out.present {
				res.Present++
			}
			if out.deferred {
				res.Deferred++
			}
			if out.missed {
				res.Missed++
			}
			if out.posted {
				res.Posted++
			}
			if out.failed {
				res.Errors++
			}
			mu.Unlock()
		}
	}
	workers := g.SweepWorkers
	if workers <= 0 {
		workers = DefaultBackstopWorkers
	}
	if workers > len(heads) {
		workers = len(heads)
	}
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go work()
	}
	wg.Wait()
	if res.Missed > 0 || res.Errors > 0 || res.Deferred > 0 {
		g.Log.Info("pr-gate: backstop sweep", "repos", res.Repos, "listed", res.Listed, "known", res.Known, "present", res.Present,
			"missed", res.Missed, "posted", res.Posted, "deferred", res.Deferred, "errors", res.Errors)
	}
	return res
}

type sweepOutcome struct{ present, deferred, missed, posted, failed bool }

// sweepOne works one head under its own deadline: one read of the statuses
// the head carries, then the gate pass when any planned one is missing.
func (g *Gate) sweepOne(ctx context.Context, b BackstopAPI, h sweepItem) sweepOutcome {
	timeout := g.SweepHeadTimeout
	if timeout <= 0 {
		timeout = BackstopHeadTimeout
	}
	headCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	g.noteTried(h.repo, h.pr.HeadSHA)
	have, err := b.HeadStatuses(headCtx, h.repo, h.pr.HeadSHA)
	if err != nil {
		if ctx.Err() != nil {
			// The sweep's own deadline (or shutdown) expired during the read:
			// the head is work the next sweep picks up, not a WARN and an
			// error each (#26184).
			return sweepOutcome{deferred: true}
		}
		g.Log.Warn("pr-gate: backstop could not read the head's statuses", "repo", h.repo, "number", h.pr.Number, "head", h.pr.HeadSHA, "error", err)
		return sweepOutcome{failed: true}
	}
	if carries(have, h.plan) {
		g.markSent(h.repo, h.pr.HeadSHA, h.plan)
		return sweepOutcome{present: true}
	}
	if headCtx.Err() != nil {
		// The time ran out during the read: the gate pass is not started on
		// an expired context, the next sweep takes the head.
		return sweepOutcome{deferred: true}
	}
	out := g.HandleEvent(headCtx, h.repo, h.pr.Number, h.pr.HeadSHA)
	res := sweepOutcome{missed: true, posted: len(out.Posted) > 0, failed: out.Err != nil}
	if res.posted {
		g.Log.Info("pr-gate: backstop posted the gate on a head the hive had missed", "repo", h.repo, "number", h.pr.Number, "head", h.pr.HeadSHA, "contexts", strings.Join(out.Posted, ","))
	}
	return res
}

func triedKey(repo, sha string) string { return strings.ToLower(repo) + "@" + sha }

// lastTried is when a sweep last worked sha (zero when none has).
func (g *Gate) lastTried(repo, sha string) time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.tried[triedKey(repo, sha)]
}

// noteTried records that a sweep is working sha now. The memory is bounded
// like the posted one: past the bound it restarts empty, and the worst case is
// one sweep in listed order.
func (g *Gate) noteTried(repo, sha string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.tried == nil || len(g.tried) >= maxSentEntries {
		g.tried = map[string]time.Time{}
	}
	g.tried[triedKey(repo, sha)] = g.Now()
}

// escalateMissingGrant reads the most recent open, non-draft heads of repo and
// logs GrantMissingEscalationMsg when none of them carries the required
// `verify PR contents` context: the workflow no longer supplies it (blocked
// since Cutoff) and the hive cannot post it, so merges stall. A head that still
// carries it (a repository whose Actions policy allows pull_request_target)
// means nothing depends on the gate yet. It reports whether it escalated.
func (g *Gate) escalateMissingGrant(ctx context.Context, b BackstopAPI, repo string) bool {
	reader, ok := b.(RequiredContextReader)
	if !ok {
		return false
	}
	prs, err := b.ListOpenPRs(ctx, repo, MaxBackstopPRsPerRepo)
	if err != nil {
		g.Log.Warn("pr-gate: backstop could not list open PRs", "repo", repo, "error", err)
		return false
	}
	var missing []string
	for _, pr := range prs {
		if len(missing) == MaxEscalationHeads {
			break
		}
		if pr.Draft || !headSHARe.MatchString(pr.HeadSHA) {
			continue
		}
		has, err := reader.HeadHasContext(ctx, repo, pr.HeadSHA, ContextVerify)
		if err != nil {
			g.Log.Warn("pr-gate: backstop could not read the head's checks", "repo", repo, "number", pr.Number, "head", pr.HeadSHA, "error", err)
			return false
		}
		if has {
			return false
		}
		missing = append(missing, pr.HeadSHA)
	}
	if len(missing) == 0 {
		return false
	}
	// A missing grant is a configuration state (hivecommons/hive#22303):
	// the escalation is logged once per repository per missing-grant episode,
	// not every sweep (RefreshGrant clears the memo when the grant returns).
	g.mu.Lock()
	key := strings.ToLower(repo)
	first := !g.escalated[key]
	if g.escalated == nil {
		g.escalated = map[string]bool{}
	}
	g.escalated[key] = true
	g.mu.Unlock()
	if first {
		h := g.HealthFor([]string{repo})
		g.Log.Warn(GrantMissingEscalationMsg, "repo", repo, "installation", h.Installation, "granted", h.Granted,
			"heads", strings.Join(missing, ","), "hint", MissingGrantHint)
	}
	return true
}

func sentKey(repo, sha, statusContext string) string {
	return strings.ToLower(repo) + "@" + sha + "|" + statusContext
}

// allSent reports whether this process already posted every planned status on
// sha with the same state and description.
func (g *Gate) allSent(repo, sha string, plan []Status) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, st := range plan {
		if prev, ok := g.sent[sentKey(repo, sha, st.Context)]; !ok || prev != (posted{st.State, st.Description}) {
			return false
		}
	}
	return len(plan) > 0
}

// markSent records statuses found on GitHub as posted, so the next sweep and
// the next identical event cost no request.
func (g *Gate) markSent(repo, sha string, plan []Status) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.sent)+len(plan) > maxSentEntries {
		g.sent = map[string]posted{}
	}
	for _, st := range plan {
		g.sent[sentKey(repo, sha, st.Context)] = posted{st.State, st.Description}
	}
}

// carries reports whether have holds every planned status with the planned
// state and description: a head whose title changed since the last post (a
// missed `edited` event) does not.
func carries(have map[string]Status, plan []Status) bool {
	if len(plan) == 0 {
		return true
	}
	for _, st := range plan {
		h, ok := have[st.Context]
		if !ok || h.State != st.State || h.Description != st.Description {
			return false
		}
	}
	return true
}
