package github

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// Queue-aware base sync (hivecommons/hive#22645).
//
// A PR that is only BEHIND its base is normally brought up to date with an
// update-branch or rebase, which pushes a new head and re-runs every check.
// On a base whose merge queue re-tests the merged result, that run buys
// nothing: the merge group tests the PR on the current base anyway. The
// probe below answers "is this base queue-gated?" before any merge is
// refused, and ShouldSkipBaseSync turns the answer into a per-PR verdict
// that writers, prompts and the relay consume (sibling issues).
//
// The probe runs whatever native_merge_queue.enabled says: it only reads.

// Queue-aware base sync modes, mirroring config.QueueAwareBaseSync*: the
// github package does not import config.
const (
	QueueAwareBaseSyncOff     = "off"
	QueueAwareBaseSyncShadow  = "shadow"
	QueueAwareBaseSyncEnforce = "enforce"
)

// queueGateMergeGroupRunsPage bounds how many recent merge_group workflow
// runs the probe reads to find the newest merge group of a base.
// DefaultNativeMergeQueueProbeTTL mirrors
// config.DefaultNativeMergeQueueProbeTTL (pkg/github cannot import config):
// how long a base's queue-gate answer is cached when no TTL was pushed.
const DefaultNativeMergeQueueProbeTTL = 30 * time.Minute

const queueGateMergeGroupRunsPage = 30

// queueGateCheckRunsPage bounds the check runs read on that merge group.
const queueGateCheckRunsPage = 100

// QueueGate is one base branch's probe answer.
type QueueGate struct {
	Repo string
	Base string
	// QueueRule is true when a merge_queue rule applies to the base.
	QueueRule bool
	// MergeGroupChecks is true when every required check was observed on
	// the base's newest merge group.
	MergeGroupChecks bool
	// Gated is QueueRule && MergeGroupChecks: the merge queue re-tests the
	// merged result with every required check, so a fresh PR head is not
	// needed before queueing.
	Gated bool
	// MissingOnMergeGroup lists required checks the newest merge group did
	// not run, sorted.
	MissingOnMergeGroup []string
	// RunnerMinutes estimates one full check run on this base: the summed
	// duration of the check runs on the newest merge group. 0 when unknown.
	RunnerMinutes float64
	// Reason says why the base is or is not gated.
	Reason   string
	ProbedAt time.Time
}

// QueueGateReader reads one base's QueueGate from the forge. A returned
// error is not cached: the next call reads again.
type QueueGateReader func(ctx context.Context, repo, base string) (QueueGate, error)

// evaluateQueueGate is the pure gating rule. requiredKnown false (the
// required set could not be read) or an empty required set never gates:
// "every required check runs on merge_group" cannot be shown. observed false
// means no merge group of this base was found to look at.
func evaluateQueueGate(repo, base string, queueRule bool, required map[string]bool, requiredKnown bool, mergeGroup map[string]bool, observed bool) QueueGate {
	g := QueueGate{Repo: repo, Base: base, QueueRule: queueRule}
	switch {
	case !queueRule:
		g.Reason = "no merge_queue rule on the base"
		return g
	case !requiredKnown || len(required) == 0:
		g.Reason = "merge queue present, but the required checks are unknown"
		return g
	case !observed:
		g.Reason = "merge queue present, but no merge_group run of this base was observed"
		return g
	}
	for name := range required {
		if !mergeGroup[name] {
			g.MissingOnMergeGroup = append(g.MissingOnMergeGroup, name)
		}
	}
	sort.Strings(g.MissingOnMergeGroup)
	if len(g.MissingOnMergeGroup) > 0 {
		g.Reason = "merge queue present, but required checks do not run on merge_group: " + strings.Join(g.MissingOnMergeGroup, ", ")
		return g
	}
	g.MergeGroupChecks = true
	g.Gated = true
	g.Reason = "merge queue re-tests every required check on merge_group"
	return g
}

// QueueAwareBaseSyncStats counts the probe's verdicts since start.
type QueueAwareBaseSyncStats struct {
	// WouldSkip counts shadow-mode base syncs that enforce would have skipped.
	WouldSkip int64
	// Skipped counts base syncs enforce mode skipped.
	Skipped int64
	// RunnerMinutes is the estimated runner minutes of those syncs.
	RunnerMinutes float64
}

// QueueGateProbe caches QueueGate per repo and base for TTL. The zero value
// is usable once Read is set; Client wires it to the forge.
type QueueGateProbe struct {
	mu    sync.Mutex
	mode  string
	ttl   time.Duration
	now   func() time.Time
	read  QueueGateReader
	log   *slog.Logger
	cache map[string]QueueGate
	stats QueueAwareBaseSyncStats
}

func (p *QueueGateProbe) configure(mode string, ttl time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mode = normalizeQueueAwareBaseSyncMode(mode)
	p.ttl = ttl
}

func normalizeQueueAwareBaseSyncMode(mode string) string {
	switch m := strings.ToLower(strings.TrimSpace(mode)); m {
	case QueueAwareBaseSyncOff, QueueAwareBaseSyncEnforce:
		return m
	}
	return QueueAwareBaseSyncShadow
}

func (p *QueueGateProbe) settings() (string, time.Duration, func() time.Time, QueueGateReader, *slog.Logger) {
	p.mu.Lock()
	defer p.mu.Unlock()
	mode := p.mode
	if mode == "" {
		mode = QueueAwareBaseSyncShadow
	}
	ttl := p.ttl
	if ttl <= 0 {
		ttl = DefaultNativeMergeQueueProbeTTL
	}
	now := p.now
	if now == nil {
		now = time.Now
	}
	log := p.log
	if log == nil {
		log = slog.Default()
	}
	return mode, ttl, now, p.read, log
}

func queueGateKey(repo, base string) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strings.TrimSpace(base)
}

// Probe answers whether base is queue-gated, from the cache while the
// answer is younger than the TTL.
func (p *QueueGateProbe) Probe(ctx context.Context, repo, base string) (QueueGate, error) {
	if p == nil {
		return QueueGate{Repo: repo, Base: base, Reason: "queue gate probe unavailable"}, fmt.Errorf("queue gate probe unavailable")
	}
	_, ttl, now, read, _ := p.settings()
	key := queueGateKey(repo, base)
	p.mu.Lock()
	cached, ok := p.cache[key]
	p.mu.Unlock()
	if ok && now().Sub(cached.ProbedAt) < ttl {
		return cached, nil
	}
	if read == nil {
		return QueueGate{Repo: repo, Base: base, Reason: "queue gate probe unavailable"}, fmt.Errorf("queue gate probe has no reader")
	}
	g, err := read(ctx, repo, base)
	if err != nil {
		return QueueGate{Repo: repo, Base: base, Reason: "queue gate unreadable: " + err.Error()}, err
	}
	g.Repo, g.Base, g.ProbedAt = repo, base, now()
	p.mu.Lock()
	if p.cache == nil {
		p.cache = map[string]QueueGate{}
	}
	p.cache[key] = g
	p.mu.Unlock()
	return g, nil
}

// Stats returns the shadow and enforce counters.
func (p *QueueGateProbe) Stats() QueueAwareBaseSyncStats {
	if p == nil {
		return QueueAwareBaseSyncStats{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stats
}

// BaseSyncCandidate is what ShouldSkipBaseSync needs to know about a PR.
type BaseSyncCandidate struct {
	Repo   string
	Base   string
	Number int
	// MergeState is GitHub's mergeStateStatus (BEHIND, DIRTY, …) or the REST
	// mergeable_state (behind, dirty, …); case does not matter.
	MergeState string
	// BaseCausedFailure is true when a failing check on the head is caused
	// by the base (a fix the PR needs from the base): a sync is then the cure.
	BaseCausedFailure bool
	// MissingRequiredChecks lists required checks absent on the current
	// head; the queue cannot admit a head that never ran them.
	MissingRequiredChecks []string
}

// BaseSyncDecision is ShouldSkipBaseSync's verdict.
type BaseSyncDecision struct {
	Mode string
	Gate QueueGate
	// WouldSkip is true when the PR meets every skip condition, whatever
	// the mode.
	WouldSkip bool
	// Skip is true only in enforce mode when WouldSkip: the caller then
	// leaves the base sync out. Shadow mode never sets it.
	Skip   bool
	Reason string
}

// Decide is ShouldSkipBaseSync on this probe.
func (p *QueueGateProbe) Decide(ctx context.Context, pr BaseSyncCandidate) BaseSyncDecision {
	if p == nil {
		return BaseSyncDecision{Mode: QueueAwareBaseSyncOff, Reason: "queue gate probe unavailable"}
	}
	mode, _, _, _, log := p.settings()
	d := BaseSyncDecision{Mode: mode}
	if mode == QueueAwareBaseSyncOff {
		d.Reason = "queue_aware_base_sync is off"
		return d
	}
	switch {
	case !strings.EqualFold(strings.TrimSpace(pr.MergeState), "behind"):
		d.Reason = "pull request is not BEHIND (" + pr.MergeState + ")"
		return d
	case pr.BaseCausedFailure:
		d.Reason = "a failing check is caused by the base: the sync is the fix"
		return d
	case len(pr.MissingRequiredChecks) > 0:
		missing := append([]string(nil), pr.MissingRequiredChecks...)
		sort.Strings(missing)
		d.Reason = "required checks missing on the current head: " + strings.Join(missing, ", ")
		return d
	}
	gate, err := p.Probe(ctx, pr.Repo, pr.Base)
	d.Gate = gate
	if err != nil || !gate.Gated {
		d.Reason = gate.Reason
		return d
	}
	d.WouldSkip = true
	p.mu.Lock()
	if mode == QueueAwareBaseSyncEnforce {
		d.Skip = true
		p.stats.Skipped++
	} else {
		p.stats.WouldSkip++
	}
	p.stats.RunnerMinutes += gate.RunnerMinutes
	p.mu.Unlock()
	if d.Skip {
		d.Reason = "base is queue-gated: the merge queue re-tests on the current base, base sync skipped"
	} else {
		d.Reason = "base is queue-gated: shadow mode would skip this base sync"
	}
	log.Info("queue-aware base sync", "mode", mode, "repo", pr.Repo, "base", pr.Base, "pr", pr.Number,
		"would_skip", d.WouldSkip, "skipped", d.Skip, "estimated_runner_minutes", gate.RunnerMinutes)
	return d
}

// SetQueueAwareBaseSync installs auto_merge.queue_aware_base_sync and the
// probe cache TTL (auto_merge.native_merge_queue.probe_ttl).
func (c *Client) SetQueueAwareBaseSync(mode string, ttl time.Duration) {
	if c == nil {
		return
	}
	c.queueGateProbe().configure(mode, ttl)
}

func (c *Client) queueGateProbe() *QueueGateProbe {
	c.queueGateOnce.Do(func() {
		c.queueGate = &QueueGateProbe{read: c.readQueueGate, log: c.logger}
	})
	return c.queueGate
}

// QueueGate reports whether base of repo (owner/repo) is queue-gated.
func (c *Client) QueueGate(ctx context.Context, repo, base string) (QueueGate, error) {
	if c == nil {
		return QueueGate{Repo: repo, Base: base}, fmt.Errorf("no client")
	}
	return c.queueGateProbe().Probe(ctx, repo, base)
}

// ShouldSkipBaseSync is the one helper writers consult before syncing a
// BEHIND PR with its base. Skip is true only in enforce mode, when the base
// is queue-gated, the PR is BEHIND, not DIRTY, has no base-caused failure
// and no required check is missing on its current head. Shadow mode logs
// and counts the would-skip and never sets Skip.
func (c *Client) ShouldSkipBaseSync(ctx context.Context, pr BaseSyncCandidate) BaseSyncDecision {
	if c == nil {
		return BaseSyncDecision{Mode: QueueAwareBaseSyncOff, Reason: "no client"}
	}
	return c.queueGateProbe().Decide(ctx, pr)
}

// QueueAwareBaseSyncStats returns the shadow and enforce counters.
func (c *Client) QueueAwareBaseSyncStats() QueueAwareBaseSyncStats {
	if c == nil {
		return QueueAwareBaseSyncStats{}
	}
	return c.queueGateProbe().Stats()
}

// readQueueGate reads the merge_queue rule and required checks from the
// branch rules (ReadBranchRules), then the check runs of the base's newest
// merge group: the merge_group workflow run whose head branch is
// gh-readonly-queue/<base>/….
func (c *Client) readQueueGate(ctx context.Context, repo, base string) (QueueGate, error) {
	owner, name, ok := strings.Cut(strings.TrimSpace(repo), "/")
	if !ok || owner == "" || name == "" || strings.TrimSpace(base) == "" {
		return QueueGate{}, fmt.Errorf("queue gate: want owner/repo and base, got %q %q", repo, base)
	}
	cfgSet, cfgKnown := c.configRequiredChecksForRepo(repo)
	rules := ReadBranchRules(ctx, c.client, owner, name, base, cfgSet, cfgKnown)
	if !rules.MergeQueueKnown {
		return QueueGate{}, fmt.Errorf("queue gate: branch rules unreadable: %s", rules.Reason)
	}
	if !rules.MergeQueue || !rules.Known {
		return evaluateQueueGate(repo, base, rules.MergeQueue, rules.Required, rules.Known, nil, false), nil
	}
	runs, _, err := c.client.Actions.ListRepositoryWorkflowRuns(ctx, owner, name, &gh.ListWorkflowRunsOptions{
		Event: "merge_group", ListOptions: gh.ListOptions{PerPage: queueGateMergeGroupRunsPage},
	})
	if err != nil {
		return QueueGate{}, fmt.Errorf("queue gate: merge_group runs unreadable: %w", err)
	}
	prefix := "gh-readonly-queue/" + base + "/"
	var sha string
	var newest time.Time
	for _, run := range runs.WorkflowRuns {
		if run == nil || !strings.HasPrefix(run.GetHeadBranch(), prefix) || run.GetHeadSHA() == "" {
			continue
		}
		if created := run.GetCreatedAt().Time; sha == "" || created.After(newest) {
			sha, newest = run.GetHeadSHA(), created
		}
	}
	if sha == "" {
		return evaluateQueueGate(repo, base, true, rules.Required, true, nil, false), nil
	}
	checks, _, err := c.client.Checks.ListCheckRunsForRef(ctx, owner, name, sha, &gh.ListCheckRunsOptions{
		ListOptions: gh.ListOptions{PerPage: queueGateCheckRunsPage},
	})
	if err != nil {
		return QueueGate{}, fmt.Errorf("queue gate: merge group check runs unreadable: %w", err)
	}
	seen := map[string]bool{}
	var minutes float64
	for _, run := range checks.CheckRuns {
		if run == nil {
			continue
		}
		seen[run.GetName()] = true
		if run.StartedAt != nil && run.CompletedAt != nil {
			if d := run.GetCompletedAt().Sub(run.GetStartedAt().Time); d > 0 {
				minutes += d.Minutes()
			}
		}
	}
	// Commit statuses (a non-Actions CI) count too.
	if status, _, err := c.client.Repositories.GetCombinedStatus(ctx, owner, name, sha, &gh.ListOptions{PerPage: queueGateCheckRunsPage}); err == nil && status != nil {
		for _, s := range status.Statuses {
			if s != nil {
				seen[s.GetContext()] = true
			}
		}
	}
	g := evaluateQueueGate(repo, base, true, rules.Required, true, seen, true)
	g.RunnerMinutes = minutes
	return g, nil
}

// QueueAwareBaseSyncEnforced reports whether auto_merge.queue_aware_base_sync
// is enforce, the only mode in which writers refuse a base sync.
func (c *Client) QueueAwareBaseSyncEnforced() bool {
	if c == nil {
		return false
	}
	mode, _, _, _, _ := c.queueGateProbe().settings()
	return mode == QueueAwareBaseSyncEnforce
}

// InstallQueueGateForTest swaps the client's queue-gate probe for one that
// answers gated (or not) for every repo and base in the given
// auto_merge.queue_aware_base_sync mode, and returns a restore func. Tests
// outside this package use it because the probe's read is otherwise the
// live GitHub API.
func (c *Client) InstallQueueGateForTest(mode string, gated bool) (restore func()) {
	old := c.queueGate
	// Mark the lazy init done (a no-op Do fires the once) so queueGateProbe()
	// keeps returning the installed probe instead of building the live-API
	// one. The once itself is never copied or reset: sync.Once is a lock.
	c.queueGateOnce.Do(func() {})
	c.queueGate = &QueueGateProbe{
		now: time.Now,
		log: slog.Default(),
		read: func(context.Context, string, string) (QueueGate, error) {
			return QueueGate{QueueRule: gated, MergeGroupChecks: gated, Gated: gated, Reason: "test probe"}, nil
		},
	}
	c.queueGate.configure(mode, DefaultNativeMergeQueueProbeTTL)
	return func() {
		if old != nil {
			c.queueGate = old
			return
		}
		// There was no probe yet: put back the live-API one the lazy init
		// would have built, so the client stays fully functional.
		c.queueGate = &QueueGateProbe{read: c.readQueueGate, log: c.logger}
	}
}
