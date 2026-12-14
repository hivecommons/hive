package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forgestate"
	"github.com/hivecommons/hive/pkg/sentinel"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Sentinel sweep: evaluates open PRs in the watched repos with pkg/sentinel
// and, on a finding, posts one marker-stamped comment naming the finding(s)
// and reports the event for auditing. Untrusted authors also get the
// configured alert label, which is a hard hold for Hive approvals and
// auto-merge lanes. Trusted authors default to an informational notice without
// the label unless the operator opts into blocking them.
//
// Two entry points share the evaluation (#13379): SweepSentinelPR runs for
// one PR when a `pull_request` opened/synchronize/reopened webhook names it
// and fetches only that PR and its files; SweepSentinel is the reconcile
// cadence (SentinelReconcileInterval) that enumerates every open PR from the
// forgestate cache — or lists them when no cache is registered — and
// catches whatever a missed delivery left behind.
const (
	// SentinelReconcileInterval is the cadence of the full sweep. Webhook
	// deliveries carry the latency for new and updated PRs, so the full pass
	// only has to bound how long a PR whose delivery was lost sits
	// unevaluated.
	SentinelReconcileInterval = 15 * time.Minute

	// SentinelMarker stamps the alert comment so later ticks find it and do
	// not repost for the same head.
	SentinelMarker = "<!-- hive-sentinel -->"
	// SentinelConfigKey is the config block named in the comment.
	SentinelConfigKey = "sentinel"
	// sentinelAlertHeading opens a blocking alert comment; the trusted-author
	// notice uses sentinelNoticeHeading. The sweep reads the heading back to
	// tell "a maintainer cleared this alert" from "this head only ever got a
	// notice" (see sentinelClearedByMaintainer).
	sentinelAlertHeading  = "## ⚠️ Sentinel alert — maintainer review required"
	sentinelNoticeHeading = "## ℹ️ Sentinel notice — informational; author is trusted"
)

// SentinelSweepOptions parameterizes one pass.
type SentinelSweepOptions struct {
	Label            string
	LabelColor       string
	LabelDescription string
	Evaluator        sentinel.Config
	// SensitivePathsForRepo, when set, returns the sensitive-path globs for
	// one "owner/repo" (project.repo_policies[].sentinel_sensitive_paths over
	// sentinel.sensitive_paths); its result replaces Evaluator.SensitivePaths
	// for that repository's pull requests. nil means every repository uses
	// Evaluator.SensitivePaths.
	SensitivePathsForRepo func(repo string) []string
	// TrustedAuthor classifies authors with the same predicate used by the
	// auto-merge exception lanes: the Hive App, trusted bots and owner-tier
	// authorized users. nil means no author is trusted.
	TrustedAuthor       func(repo, author string) SentinelAuthorTrust
	TrustedAuthorsBlock bool
	// RepoAllowed restricts the sweep; nil means every watched repo.
	RepoAllowed func(repo string) bool
	MaxActions  int
	// Audit receives one event per PR with a finding this pass.
	Audit func(SentinelSweepEvent)
	// PRCache enumerates open PRs for the full sweep. nil uses the
	// process-wide cache from SetSentinelPRCache; with neither, or for a
	// repo the cache has not reconciled yet, the sweep lists the repo.
	PRCache SentinelPRCache
	// PatchObserver, when non-nil, receives one observation per successful
	// patch fetch, before evaluation. It must return quickly and not block:
	// the sweep waits at most sentinelPatchObserverTimeout for it, recovers a
	// panic and logs it, and never lets it change the sweep's result. nil is a
	// strict no-op. PRs the sentinel skips (unchanged heads, exempt authors)
	// are not observed.
	PatchObserver func(SentinelPatchObservation)
	// PromotionsForRepo returns the auto_merge.promotions rules for one
	// "owner/repo" (config.Config.PromotionRulesFor), and nil where the
	// promotion merge lane does not run, so nothing is exempted where a
	// person merges. A pull request one of them names whose source branch is
	// protected and whose head tree is, read live, exactly the source
	// branch's current tree (VerifyPromotion) is not flagged sensitive_path
	// again (sentinel.PromotionExemptRules); every other rule still applies.
	// Each exemption is logged and audited as a promotion_decision
	// (decision=sentinel-exempt) with the head, source tip and tree, and the
	// head is not remembered as evaluated, so the next pass checks it again.
	// nil means no repository has a promotion rule.
	PromotionsForRepo func(repo string) []config.PromotionRule
	// AutoRefine is sentinel.auto_refine (#22248); the zero value is off.
	AutoRefine config.SentinelAutoRefine
}

// sentinelEvaluatorForRepo is the evaluator config for one "owner/repo":
// Evaluator with SensitivePaths taken from SensitivePathsForRepo when that is
// set. A non-nil empty result is kept as-is, so it matches nothing.
func (opts SentinelSweepOptions) sentinelEvaluatorForRepo(repo string) sentinel.Config {
	cfg := opts.Evaluator
	if opts.SensitivePathsForRepo != nil {
		cfg.SensitivePaths = opts.SensitivePathsForRepo(repo)
	}
	return cfg
}

// SentinelPatchObservation is what PatchObserver sees: the pushed head's
// patch files exactly as the sentinel fetched them. HiveIdentified is true
// only when the hive can name its own accounts and the author is one of them.
type SentinelPatchObservation struct {
	Repo           string
	Number         int
	HeadSHA        string
	Author         string
	HiveIdentified bool
	Private        bool
	Files          []sentinel.File
	At             time.Time
}

// sentinelPatchObserverTimeout bounds how long the sweep waits for an observer.
var sentinelPatchObserverTimeout = 2 * time.Second

// sentinelRepoPrivate reports whether the PR's repository is private. The PR
// payload's base.repo can be absent, which would read as public, so a missing
// one is resolved from the repository record; if that fails, assume private.
func (c *Client) sentinelRepoPrivate(ctx context.Context, owner, name string, pr *gh.PullRequest) bool {
	if repo := pr.GetBase().GetRepo(); repo != nil && repo.Private != nil {
		return repo.GetPrivate()
	}
	if owner == "" || name == "" || c.client == nil {
		return true
	}
	r, _, err := c.client.Repositories.Get(ctx, owner, name)
	if err != nil || r == nil || r.Private == nil {
		c.logger.Warn("sentinel repo privacy lookup failed; treating as private", "repo", owner+"/"+name)
		return true
	}
	return r.GetPrivate()
}

// observeSentinelPatch hands the fetched patch to the observer. The
// observation names the repository as owner/name, never the configured slug:
// the slug is a bare name once config loading strips the org, and the
// observer's allowlist (dashboard.matrix.repos) holds owner/name entries.
func (c *Client) observeSentinelPatch(ctx context.Context, owner, name string, pr *gh.PullRequest, files []sentinel.File, observe func(SentinelPatchObservation)) {
	fullRepo := owner + "/" + name
	obs := SentinelPatchObservation{
		Repo:           fullRepo,
		Number:         pr.GetNumber(),
		HeadSHA:        pr.GetHead().GetSHA(),
		Author:         pr.GetUser().GetLogin(),
		HiveIdentified: c.knowsOwnAccounts() && c.isHiveAccount(pr.GetUser()),
		Private:        c.sentinelRepoPrivate(ctx, owner, name, pr),
		Files:          append([]sentinel.File(nil), files...),
		At:             time.Now(),
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				c.logger.Warn("sentinel patch observer panicked", "repo", fullRepo, "number", obs.Number, "panic", fmt.Sprint(r))
			}
		}()
		observe(obs)
	}()
	timer := time.NewTimer(sentinelPatchObserverTimeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		c.logger.Warn("sentinel patch observer exceeded its time bound", "repo", fullRepo, "number", obs.Number)
	}
}

// SentinelPRCache is the forgestate view the full sweep enumerates from.
// *forgestate.Store satisfies it.
type SentinelPRCache interface {
	Snapshot(repo string) (forgestate.Snapshot, bool)
}

var (
	sentinelPRCacheMu sync.RWMutex
	sentinelPRCache   SentinelPRCache
)

// SetSentinelPRCache installs (or, with nil, removes) the process-wide
// forgestate cache the sentinel sweep enumerates open PRs from. It is the
// composition root's one line of wiring once a forgestate.Store runs.
func SetSentinelPRCache(c SentinelPRCache) {
	sentinelPRCacheMu.Lock()
	sentinelPRCache = c
	sentinelPRCacheMu.Unlock()
}

func (opts SentinelSweepOptions) prCache() SentinelPRCache {
	if opts.PRCache != nil {
		return opts.PRCache
	}
	sentinelPRCacheMu.RLock()
	defer sentinelPRCacheMu.RUnlock()
	return sentinelPRCache
}

// SentinelPREventActions are the `pull_request` webhook actions that run
// SweepSentinelPR: the PR is new or its head moved, so its files need
// evaluating. Every other action leaves the head as it was.
var SentinelPREventActions = map[string]bool{"opened": true, "synchronize": true, "reopened": true}

// SentinelPREventWanted reports whether a `pull_request` delivery with
// action should run the per-PR sentinel evaluation.
func SentinelPREventWanted(event, action string) bool {
	return event == "pull_request" && SentinelPREventActions[strings.ToLower(strings.TrimSpace(action))]
}

// SentinelAuthorTrust records whether the PR author is in a trusted lane and
// the human-readable reason included in the informational notice.
type SentinelAuthorTrust struct {
	Trusted bool
	Reason  string
}

// SentinelDecision is the single block-vs-notify decision for a finding.
type SentinelDecision struct {
	Label         string
	Block         bool
	TrustedReason string
}

// DecideSentinelAction resolves whether a finding should add the alert label
// (block) or only notify. Trusted authors default to notify-only; setting
// trustedAuthorsBlock opts them back into the blocking label.
func DecideSentinelAction(label string, trust SentinelAuthorTrust, trustedAuthorsBlock bool) SentinelDecision {
	label = strings.TrimSpace(label)
	if label == "" {
		label = "sentinel-alert"
	}
	reason := strings.TrimSpace(trust.Reason)
	return SentinelDecision{
		Label:         label,
		Block:         !trust.Trusted || trustedAuthorsBlock,
		TrustedReason: reason,
	}
}

// SentinelSweepEvent is one PR with a sentinel finding.
type SentinelSweepEvent struct {
	Repo          string
	Number        int
	Author        string
	Title         string
	HeadSHA       string
	Findings      []sentinel.Finding
	Blocked       bool
	TrustedReason string
	// Suppressed is set when the write-back gate refused the comment and
	// label: the finding is real and is recorded for the dashboard and
	// /api/sentinel, but nothing was written to GitHub.
	Suppressed bool
	// SuppressedReason is the gate's reason when Suppressed.
	SuppressedReason string
	// Cleared is set when HeadSHA matched no rule and the sweep removed the
	// alert label the hive itself added for an earlier head's finding
	// (hivecommons/hive#19262). Findings is empty; ClearedHead names the
	// earlier head, whose finding stays recorded for audit.
	Cleared     bool
	ClearedHead string
	// Released is set when a maintainer release of a sentinel hold was
	// observed this pass (hivecommons/hive#22246): the label was removed
	// after review (directly, or through a dashboard approval bound to the
	// head) and the sweep honoured it. ReleasedBy names the releasing
	// maintainer when the sweep could read it, and ReleaseRecords carries
	// one (path, shape) entry per refinable flagged path for the Security
	// tab's refinement proposals. Findings is empty and nothing was written
	// to GitHub for the release itself.
	Released       bool
	ReleasedBy     string
	ReleaseRecords []SentinelReleaseRecord
	// AutoRefined lists the (path, shape) pairs opt-in auto-refinement
	// (sentinel.auto_refine, #22248) refined because of this release, each
	// journaled with its supporting releases. Empty unless enabled.
	AutoRefined []SentinelAutoRefinement
}

// Rules lists the triggered rule names.
func (e SentinelSweepEvent) Rules() []string { return sentinel.Rules(e.Findings) }

// ReleaseRecordSummary renders the recorded (path, shape) pairs on one
// line, "path (shape), …", or "none" for a release with no refinable path.
func (e SentinelSweepEvent) ReleaseRecordSummary() string {
	if len(e.ReleaseRecords) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(e.ReleaseRecords))
	for _, r := range e.ReleaseRecords {
		parts = append(parts, r.Path+" ("+r.Shape+")")
	}
	return strings.Join(parts, ", ")
}

// SentinelSweepResult summarizes one pass.
type SentinelSweepResult struct {
	Seen       int
	Flagged    []SentinelSweepEvent
	Notified   []SentinelSweepEvent
	Remediated []SentinelSweepEvent
	// Cleared lists PRs whose hive-added alert label was removed because
	// the current head is clean (SentinelSweepEvent.Cleared).
	Cleared []SentinelSweepEvent
	// Released lists maintainer releases of sentinel holds the sweep
	// observed and honoured this pass (SentinelSweepEvent.Released,
	// hivecommons/hive#22246): the (path, shape) pairs they recorded feed
	// the Security tab's refinement proposals.
	Released []SentinelSweepEvent
	// Suppressed lists findings the write-back gate kept off GitHub
	// (dashboard/API only).
	Suppressed []SentinelSweepEvent
	Skipped    int
	Errors     []string
	ReposHit   map[string]int
	// CachedRepos counts repos enumerated from the forgestate cache rather
	// than listed; ListedRepos counts the fallback.
	CachedRepos int
	ListedRepos int
	// Fetched counts PRs whose head was new to the heads map and so was
	// read and had its files fetched this pass (SweepSentinelNewHeads).
	Fetched int
}

func (r *SentinelSweepResult) actions() int {
	return len(r.Flagged) + len(r.Notified) + len(r.Remediated) + len(r.Cleared) + len(r.Released)
}

// sentinelHeadsSeen remembers the head SHA each PR was last evaluated at so
// an unchanged PR costs nothing on the cadence pass (no PR read, no files
// fetch). It is a cost optimisation, not the record of a maintainer's
// clearance — that lives on GitHub (sentinelClearedByMaintainer). With no
// path it is in-memory only and a restart re-evaluates every open PR once;
// SetSentinelHeadsPath persists it so a restart neither re-diffs every head
// nor leaves the Matrix line source blind until it has (#16276).
type sentinelHeadsSeen struct {
	mu     sync.Mutex
	seen   map[string]string
	path   string
	logger *slog.Logger
	// promoted remembers, per pull request, the head the promotion
	// exemption last applied to and the source tip it matched
	// (sentinelPromotionExemption). In memory only: after a restart a head
	// is judged against the current source again.
	promoted map[string]sentinelPromotionMark
}

// sentinelPromotionMark is one exempted promotion head and the source tip
// it matched.
type sentinelPromotionMark struct {
	head, source, sourceSHA string
}

func (s *sentinelHeadsSeen) rememberPromotion(key string, mark sentinelPromotionMark) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.promoted == nil {
		s.promoted = map[string]sentinelPromotionMark{}
	}
	s.promoted[key] = mark
}

func (s *sentinelHeadsSeen) promotion(key string) (sentinelPromotionMark, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.promoted[key]
	return m, ok
}

func (s *sentinelHeadsSeen) forgetPromotion(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.promoted, key)
}

// isSeen reports whether key was last evaluated at head without recording
// anything; unchanged records.
func (s *sentinelHeadsSeen) isSeen(key, head string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.seen[key]
	return ok && prev == head && head != ""
}

// forget drops key so its head is evaluated again on the next pass: a
// labelled PR whose evaluation failed must not stay judged on a head the
// sweep never finished reading.
func (s *sentinelHeadsSeen) forget(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.seen[key]; !ok {
		return
	}
	delete(s.seen, key)
	s.saveLocked()
}

func (s *sentinelHeadsSeen) unchanged(key, head string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]string{}
	}
	if prev, ok := s.seen[key]; ok && prev == head && head != "" {
		return true
	}
	s.seen[key] = head
	s.saveLocked()
	return false
}

// retain drops the remembered heads of PRs in owner/repo that are no longer
// in the cached open set, so the persisted map does not grow with every PR
// the repo ever had.
func (s *sentinelHeadsSeen) retain(owner, repo string, open map[int]forgestate.Item) {
	prefix := strings.ToLower(owner+"/"+repo) + "#"
	s.mu.Lock()
	defer s.mu.Unlock()
	dropped := false
	for key := range s.seen {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		n, err := strconv.Atoi(strings.TrimPrefix(key, prefix))
		if err != nil {
			continue
		}
		if _, ok := open[n]; !ok {
			delete(s.seen, key)
			dropped = true
		}
	}
	if dropped {
		s.saveLocked()
	}
}

// setPath installs the persistence path and loads whatever it holds. An
// unreadable or malformed file is logged and treated as empty.
func (s *sentinelHeadsSeen) setPath(path string, logger *slog.Logger) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.path = strings.TrimSpace(path)
	s.logger = logger
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && logger != nil {
			logger.Warn("sentinel heads: state file unreadable; starting empty", "path", s.path, "error", err)
		}
		return
	}
	var loaded map[string]string
	if err := json.Unmarshal(raw, &loaded); err != nil {
		if logger != nil {
			logger.Warn("sentinel heads: state file malformed; starting empty", "path", s.path, "error", err)
		}
		return
	}
	if s.seen == nil {
		s.seen = map[string]string{}
	}
	for k, v := range loaded {
		if k != "" && v != "" {
			s.seen[k] = v
		}
	}
}

// saveLocked writes the map to path atomically; no path is a no-op.
func (s *sentinelHeadsSeen) saveLocked() {
	if s.path == "" {
		return
	}
	raw, err := json.Marshal(s.seen)
	if err != nil {
		return
	}
	tmp := s.path + ".tmp"
	err = os.WriteFile(tmp, raw, 0o644)
	if err == nil {
		err = os.Rename(tmp, s.path)
	}
	if err != nil && s.logger != nil {
		s.logger.Warn("sentinel heads: state file write failed", "path", s.path, "error", err)
	}
}

// SetSentinelHeadsPath persists the sentinel's evaluated-head map at path
// (loaded now, written on every change) so a restart or client rebuild
// neither re-diffs every open PR nor blanks the Matrix line source until
// the next full sweep (#16276). Empty disables persistence.
func (c *Client) SetSentinelHeadsPath(path string) {
	if c == nil {
		return
	}
	c.sentinelHeads.setPath(path, c.logger)
}

func sentinelKey(owner, repo string, number int) string {
	return strings.ToLower(owner+"/"+repo) + "#" + fmt.Sprint(number)
}

// sentinelSweepPrepared validates opts and returns the label, action cap and
// an empty result.
func (c *Client) sentinelSweepPrepared(opts SentinelSweepOptions) (string, int, *SentinelSweepResult, error) {
	if c == nil {
		return "", 0, nil, ErrNoGitHubClient
	}
	label := strings.TrimSpace(opts.Label)
	if label == "" {
		return "", 0, nil, fmt.Errorf("sentinel sweep: label is required")
	}
	maxActions := opts.MaxActions
	if maxActions <= 0 {
		maxActions = 20
	}
	return label, maxActions, &SentinelSweepResult{ReposHit: map[string]int{}}, nil
}

// SweepSentinel runs one full sentinel pass over the watched repos: the
// reconcile cadence. Open PRs come from the forgestate cache when one is
// registered and has reconciled the repo; a PR whose head the sweep already
// evaluated and that carries no alert label is skipped without any GitHub
// call, and every other candidate is read once and evaluated. Without a
// cache the repo is listed, as before.
func (c *Client) SweepSentinel(ctx context.Context, opts SentinelSweepOptions) (*SentinelSweepResult, error) {
	label, maxActions, result, err := c.sentinelSweepPrepared(opts)
	if err != nil {
		return nil, err
	}
	cache := opts.prCache()
	for _, repo := range c.getRepos() {
		if opts.RepoAllowed != nil && !opts.RepoAllowed(repo) {
			continue
		}
		if result.actions() >= maxActions {
			break
		}
		owner, repoName := c.splitRepo(repo)
		if cache != nil {
			if snap, ok := cache.Snapshot(repo); ok && snap.Ready {
				result.CachedRepos++
				c.sweepSentinelCached(ctx, result, repo, owner, repoName, snap, label, maxActions, opts)
				c.sentinelHeads.retain(owner, repoName, snap.PRs)
				c.writebackSweepSummary(repo)
				continue
			}
		}
		result.ListedRepos++
		prs, err := c.listOpenPRsForSupersessionSweep(ctx, owner, repoName)
		if err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("%s: list PRs: %v", repo, err))
			continue
		}
		for _, pr := range prs {
			if result.actions() >= maxActions {
				break
			}
			if pr == nil {
				continue
			}
			result.Seen++
			c.sentinelEvaluatePR(ctx, result, repo, owner, repoName, pr, label, opts)
		}
		c.writebackSweepSummary(repo)
	}
	return result, nil
}

// sweepSentinelCached evaluates the cached open PRs of one repo. Cached items
// carry number, head SHA and labels but not author, title or file count, so
// a candidate the heads map does not rule out is read once (GET pull) before
// trySentinelPR runs on it exactly as on a listed PR. A snapshot marked stale
// is still the right enumeration: it is the last good list, and the per-PR
// read confirms each candidate is still open.
func (c *Client) sweepSentinelCached(ctx context.Context, result *SentinelSweepResult, repo, owner, repoName string, snap forgestate.Snapshot, label string, maxActions int, opts SentinelSweepOptions) {
	numbers := make([]int, 0, len(snap.PRs))
	for n := range snap.PRs {
		numbers = append(numbers, n)
	}
	sort.Ints(numbers)
	for _, n := range numbers {
		if result.actions() >= maxActions {
			return
		}
		item := snap.PRs[n]
		result.Seen++
		if !item.HasLabel(label) && c.sentinelHeads.isSeen(sentinelKey(owner, repoName, n), item.HeadSHA) {
			result.Skipped++
			continue
		}
		pr, open, err := c.sentinelReadPR(ctx, owner, repoName, n)
		if err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("%s#%d: %v", repo, n, err))
			continue
		}
		if !open {
			result.Skipped++
			continue
		}
		c.sentinelEvaluatePR(ctx, result, repo, owner, repoName, pr, label, opts)
	}
}

// SweepSentinelNewHeads is the incremental pass between reconciles: it walks
// the forgestate cache for the repos opts.RepoAllowed admits and evaluates
// only the open PRs whose head the heads map has not seen, reading each such
// PR and its files exactly once. Unchanged heads cost no GitHub call, and
// repos the cache has not reconciled are left to the full sweep rather than
// listed. It exists so the Matrix line source (PatchObserver) sees a push
// within minutes of it landing instead of waiting for the next full
// SweepSentinel, whose cadence is bounded below by the governor tick (#16276);
// because the heads map is shared, the full sweep then skips those heads.
func (c *Client) SweepSentinelNewHeads(ctx context.Context, opts SentinelSweepOptions) (*SentinelSweepResult, error) {
	label, maxActions, result, err := c.sentinelSweepPrepared(opts)
	if err != nil {
		return nil, err
	}
	cache := opts.prCache()
	if cache == nil {
		return result, nil
	}
	for _, repo := range c.getRepos() {
		if opts.RepoAllowed != nil && !opts.RepoAllowed(repo) {
			continue
		}
		if result.actions() >= maxActions {
			break
		}
		snap, ok := cache.Snapshot(repo)
		if !ok || !snap.Ready {
			continue
		}
		result.CachedRepos++
		owner, repoName := c.splitRepo(repo)
		numbers := make([]int, 0, len(snap.PRs))
		for n := range snap.PRs {
			numbers = append(numbers, n)
		}
		sort.Ints(numbers)
		for _, n := range numbers {
			if result.actions() >= maxActions {
				break
			}
			item := snap.PRs[n]
			result.Seen++
			if item.HeadSHA == "" || c.sentinelHeads.isSeen(sentinelKey(owner, repoName, n), item.HeadSHA) {
				result.Skipped++
				continue
			}
			pr, open, err := c.sentinelReadPR(ctx, owner, repoName, n)
			if err != nil {
				result.Errors = append(result.Errors, fmt.Sprintf("%s#%d: %v", repo, n, err))
				continue
			}
			if !open {
				result.Skipped++
				continue
			}
			result.Fetched++
			c.sentinelEvaluatePR(ctx, result, repo, owner, repoName, pr, label, opts)
		}
	}
	return result, nil
}

// SweepSentinelPR evaluates one PR: the `pull_request` opened/synchronize/
// reopened webhook path. It reads that PR and, if its head is new, its
// files; nothing is listed. repo may be the configured slug or the
// delivery's full_name. A PR that is not open, or a repo the sweep does not
// cover, is skipped and reported in the result rather than as an error.
func (c *Client) SweepSentinelPR(ctx context.Context, repo string, number int, opts SentinelSweepOptions) (*SentinelSweepResult, error) {
	label, _, result, err := c.sentinelSweepPrepared(opts)
	if err != nil {
		return nil, err
	}
	if number <= 0 {
		return nil, fmt.Errorf("sentinel sweep: PR number is required")
	}
	configured, ok := c.webhookConfiguredRepo(repo)
	if !ok {
		result.Skipped++
		return result, nil
	}
	if opts.RepoAllowed != nil && !opts.RepoAllowed(configured) {
		result.Skipped++
		return result, nil
	}
	owner, repoName := c.splitRepo(configured)
	pr, open, err := c.sentinelReadPR(ctx, owner, repoName, number)
	if err != nil {
		result.Errors = append(result.Errors, fmt.Sprintf("%s#%d: %v", configured, number, err))
		return result, nil
	}
	result.Seen++
	if !open {
		result.Skipped++
		return result, nil
	}
	c.sentinelEvaluatePR(ctx, result, configured, owner, repoName, pr, label, opts)
	return result, nil
}

// sentinelReadPR is the one targeted read both cached paths make. open is
// false for a closed or merged PR.
func (c *Client) sentinelReadPR(ctx context.Context, owner, repo string, number int) (*gh.PullRequest, bool, error) {
	pr, _, err := c.client.PullRequests.Get(ctx, owner, repo, number)
	if err != nil {
		return nil, false, fmt.Errorf("reading PR: %w", err)
	}
	if pr == nil {
		return nil, false, fmt.Errorf("reading PR: empty response")
	}
	if pr.GetMerged() || (pr.State != nil && !strings.EqualFold(pr.GetState(), "open")) {
		return pr, false, nil
	}
	return pr, true, nil
}

// sentinelEvaluatePR runs trySentinelPR on one open PR and files the outcome
// into result; the caller has already counted the PR as seen. The detection
// and labelling logic is trySentinelPR's alone; every entry point ends here.
func (c *Client) sentinelEvaluatePR(ctx context.Context, result *SentinelSweepResult, repo, owner, repoName string, pr *gh.PullRequest, label string, opts SentinelSweepOptions) {
	event, acted, err := c.trySentinelPR(ctx, repo, owner, repoName, pr, label, opts)
	if err != nil {
		result.Errors = append(result.Errors, fmt.Sprintf("%s#%d: %v", repo, pr.GetNumber(), err))
		return
	}
	if !acted {
		result.Skipped++
		return
	}
	event.Repo = repo
	if event.Cleared {
		result.Cleared = append(result.Cleared, event)
		result.ReposHit[repo]++
		if opts.Audit != nil {
			opts.Audit(event)
		}
		return
	}
	if event.Released {
		result.Released = append(result.Released, event)
		result.ReposHit[repo]++
		if opts.Audit != nil {
			opts.Audit(event)
		}
		return
	}
	c.recordReviewEvidenceSentinel(repo, pr, event.Findings, event.Blocked, time.Now())
	if event.Suppressed {
		result.Suppressed = append(result.Suppressed, event)
	} else if event.Blocked {
		result.Flagged = append(result.Flagged, event)
	} else if prHasLabel(pr, label) {
		result.Remediated = append(result.Remediated, event)
	} else {
		result.Notified = append(result.Notified, event)
	}
	result.ReposHit[repo]++
	if opts.Audit != nil {
		opts.Audit(event)
	}
}

func (c *Client) trySentinelPR(ctx context.Context, displayRepo, owner, repo string, pr *gh.PullRequest, label string, opts SentinelSweepOptions) (SentinelSweepEvent, bool, error) {
	number := pr.GetNumber()
	head := pr.GetHead().GetSHA()
	author := pr.GetUser().GetLogin()
	codeAuthor, origin := c.sentinelCodeAuthor(pr)
	trust := SentinelAuthorTrust{}
	if opts.TrustedAuthor != nil {
		trust = opts.TrustedAuthor(displayRepo, codeAuthor)
	}
	decision := DecideSentinelAction(label, trust, opts.TrustedAuthorsBlock)
	hasAlertLabel := prHasLabel(pr, label)
	key := sentinelKey(owner, repo, number)
	if !hasAlertLabel && c.sentinelHeads.unchanged(key, head) {
		return SentinelSweepEvent{}, false, nil
	}
	if opts.Evaluator.Exempt(author) {
		return SentinelSweepEvent{}, false, nil
	}
	if hasAlertLabel && decision.Block {
		// The label is on. It used to end the evaluation here for good, so
		// a finding on an early head kept the label on every later head
		// (hivecommons/hive#19262). Now only a head this sweep already
		// evaluated is skipped; a new head is judged on its own files.
		if c.sentinelHeads.unchanged(key, head) {
			return SentinelSweepEvent{}, false, nil
		}
		event, acted, err := c.trySentinelLabelledHead(ctx, displayRepo, owner, repo, pr, label, decision, opts)
		if err != nil {
			c.sentinelHeads.forget(key)
		}
		return event, acted, err
	}
	files, err := listPRFilesWithPatch(ctx, c.client, owner, repo, pr)
	if err != nil {
		return SentinelSweepEvent{}, false, err
	}
	if opts.PatchObserver != nil {
		c.observeSentinelPatch(ctx, owner, repo, pr, files, opts.PatchObserver)
	}
	findings := sentinel.Evaluate(sentinel.PR{Author: author, Title: pr.GetTitle(), Files: files}, opts.sentinelEvaluatorForRepo(owner+"/"+repo))
	if len(findings) > 0 {
		var exempted bool
		findings, exempted = c.sentinelPromotionExemption(ctx, displayRepo, owner, repo, key, pr, findings, opts)
		if exempted {
			// Not a verdict on this head for good: the source branch can move
			// on, a rule can be removed, the pull request can be retargeted.
			// The next pass evaluates the head again.
			c.sentinelHeads.forget(key)
		}
	}
	// No findings: v5's clean-head path below clears a label the hive added
	// for an earlier head (a trusted author's PR) before returning.
	if len(findings) == 0 {
		if hasAlertLabel {
			// A trusted author's PR still wearing a label the hive added
			// for an earlier head (before the author was trusted, say).
			// Judged once per head, like the blocking path.
			if c.sentinelHeads.unchanged(key, head) {
				return SentinelSweepEvent{}, false, nil
			}
			event, acted, err := c.clearStaleSentinelAlert(ctx, displayRepo, owner, repo, pr, label)
			if err != nil {
				c.sentinelHeads.forget(key)
			}
			return event, acted, err
		}
		if !decision.Block {
			// Only a trusted author's finding is folded into the status
			// card, so only their PRs can carry a section naming an older
			// head.
			c.markSentinelNoticeSectionClean(ctx, displayRepo, number, head)
		}
		return SentinelSweepEvent{}, false, nil
	}
	event := SentinelSweepEvent{Number: number, Author: author, Title: pr.GetTitle(), HeadSHA: head, Findings: findings, Blocked: decision.Block, TrustedReason: decision.TrustedReason}
	digest := sentinelFlaggedDigest(findings, files)
	markerBody := SentinelComment(decision, head, author, findings)
	if origin > 0 {
		markerBody += sentinelAdoptedNote(origin, codeAuthor)
	}
	markerBody = sentinelWithDigest(markerBody, digest)
	// The write-back gate: a finding on a PR nobody opted in, below the
	// level the sentinel kind needs, is recorded (dashboard, /api/sentinel,
	// review evidence) but never commented or labelled (torch-spyre,
	// 2026-10-28). The marker-comment read is skipped too — no GitHub call.
	if d := c.WritebackAllowed(displayRepo, c.sentinelWritebackItem(pr), writeback.KindSentinel, markerBody); !d.Allowed {
		event.Suppressed = true
		event.SuppressedReason = d.Reason
		return event, true, nil
	}
	marker := SentinelMarker + " " + head
	comment, posted, err := c.findOwnMarkerComment(ctx, owner, repo, number, marker)
	if err != nil {
		return SentinelSweepEvent{}, false, err
	}
	// The hive's sentinel comment for an EARLIER head, if this head has
	// none yet. A new push rewrites it for the new head rather than
	// stamping the PR a second time (hivecommons/hive#16433): the label is
	// what blocks, the comment is the explanation, and one explanation per
	// PR is enough. Only a comment the hive can verify as its own is
	// reused — a hive that cannot name its accounts never rewrites a
	// comment the PR author may have forged. findOwnMarkerComment keeps
	// its exact-head read for the clearance logic below.
	var prior *gh.IssueComment
	if !posted && c.knowsOwnAccounts() {
		if prior, _, err = c.findOwnMarkerComment(ctx, owner, repo, number, SentinelMarker); err != nil {
			return SentinelSweepEvent{}, false, err
		}
	}
	writeSentinelComment := func(body, what string) error {
		target := comment
		if !posted {
			target = prior
		}
		if target != nil {
			if _, _, err := c.client.Issues.EditComment(ctx, owner, repo, target.GetID(), &gh.IssueComment{Body: gh.Ptr(body)}); err != nil { // writeback:gated
				return fmt.Errorf("updating sentinel %s: %w", what, err)
			}
			c.noteCommentEdited()
			return nil
		}
		_, resp, err := c.client.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(body)}) // writeback:gated
		c.noteWritebackOutcome(displayRepo, resp, err)
		if err != nil {
			return fmt.Errorf("posting sentinel %s: %w", what, err)
		}
		return nil
	}
	if decision.Block && !hasAlertLabel && sentinelClearedByMaintainer(comment, posted) {
		// The alert for this exact head is on the PR but the label is not:
		// only a maintainer removes it, and the comment promised "Hive will
		// not re-apply it unless new commits are pushed". The in-memory
		// heads map honoured that until a hub restart emptied it, after
		// which the first pass re-evaluated the unchanged head and
		// re-labelled the cleared PR (#11686, seen on #11614). The clearance is remembered
		// where it is durable: the marker comment itself.
		//
		// The release is also what the feedback loop learns from
		// (#22246): the (path, shape) pairs of this head's findings are
		// recorded, observe-only, for the Security tab's refinement
		// proposals. Naming the releaser costs a timeline read, made once
		// per head per process; a failure records without the login.
		releaser := c.resolveSentinelReleaser(ctx, owner, repo, number, head, label)
		records := c.noteSentinelRelease(displayRepo, pr, findings, files, head, releaser, time.Now())
		return SentinelSweepEvent{
			Number: number, Author: author, Title: pr.GetTitle(), HeadSHA: head,
			Released: true, ReleasedBy: releaser, ReleaseRecords: records,
			AutoRefined: c.sentinelAutoRefineAfterRelease(records, opts),
		}, true, nil
	}
	if decision.Block && !hasAlertLabel && origin > 0 && c.sentinelOriginCleared(ctx, owner, repo, origin, head, label) {
		// The App's copy of a head a maintainer already cleared on the
		// adopted PR: that review covers this head too. It also replaces a
		// trusted-author notice an older hive left for this head.
		if err := c.recordSentinelClearance(ctx, owner, repo, number, fmt.Sprintf(sentinelOriginClearedNote, label, origin), markerBody); err != nil {
			return SentinelSweepEvent{}, false, err
		}
		return SentinelSweepEvent{}, false, nil
	}
	if decision.Block && !hasAlertLabel && !posted {
		// No marker for this head: either it is new and owes an alert, or
		// the head moved (a Renovate rebase, say) between the alert and the
		// maintainer's review, and the maintainer removed the label with
		// this head already in place. The second case is a clearance of
		// this head, not of the one the marker names (#13602); re-alerting
		// would make the maintainer remove the same label twice. A
		// dashboard Approve bound to this head is the same clearance made
		// through the hive, which took the label off as itself.
		cleared, clearedBy, err := c.sentinelClearedAfterLatestPush(ctx, owner, repo, number, head, label)
		if err != nil {
			return SentinelSweepEvent{}, false, err
		}
		note := fmt.Sprintf(sentinelClearedNote, clearedBy, label)
		releaser := clearedBy
		if !cleared {
			// The removal came before this head, but a push that leaves
			// every flagged change as reviewed (a merge of the base branch,
			// typically the hive's own keep-mergeable step or "Update
			// branch") gives the maintainer nothing new to review.
			cleared, clearedBy, err = c.sentinelClearanceCarriesOver(ctx, owner, repo, number, head, label, digest)
			if err != nil {
				return SentinelSweepEvent{}, false, err
			}
			note = fmt.Sprintf(sentinelCarriedNote, clearedBy, label)
		}
		if !cleared {
			releasedBy, err := c.sentinelReleasedByDashboardApproval(ctx, owner, repo, number, head)
			if err != nil {
				return SentinelSweepEvent{}, false, err
			}
			cleared, note = releasedBy != "", fmt.Sprintf(sentinelReleasedNote, releasedBy, label)
			releaser = releasedBy
		}
		if cleared {
			if err := c.recordSentinelClearance(ctx, owner, repo, number, note, markerBody); err != nil {
				return SentinelSweepEvent{}, false, err
			}
			// The release feeds the feedback loop (#22246): observe-only,
			// after the durable clearance record, so a recording failure
			// can never cost the head its clearance.
			records := c.noteSentinelRelease(displayRepo, pr, findings, files, head, releaser, time.Now())
			return SentinelSweepEvent{
				Number: number, Author: author, Title: pr.GetTitle(), HeadSHA: head,
				Released: true, ReleasedBy: releaser, ReleaseRecords: records,
				AutoRefined: c.sentinelAutoRefineAfterRelease(records, opts),
			}, true, nil
		}
	}
	if !decision.Block {
		body := markerBody
		if hasAlertLabel {
			if !posted {
				return SentinelSweepEvent{}, false, nil
			}
			resp, err := c.client.Issues.RemoveLabelForIssue(ctx, owner, repo, number, label) // writeback:gated
			c.noteWritebackOutcome(displayRepo, resp, err)
			if err != nil {
				return SentinelSweepEvent{}, false, fmt.Errorf("removing %s label from trusted author PR: %w", label, err)
			}
			if err := writeSentinelComment(body, "notice"); err != nil {
				return SentinelSweepEvent{}, false, err
			}
			return event, true, nil
		}
		if !posted {
			// Informational: nobody has to act, so in quiet mode the notice
			// is a status-card section edited in place (#18453).
			if c.sentinelFoldsNotice(prior != nil) {
				if err := c.foldSentinelNotice(ctx, displayRepo, number, head, decision, findings); err != nil {
					return SentinelSweepEvent{}, false, err
				}
				return event, true, nil
			}
			if err := writeSentinelComment(body, "notice"); err != nil {
				return SentinelSweepEvent{}, false, err
			}
		}
		return event, true, nil
	}
	if err := c.EnsureIssueLabel(ctx, owner+"/"+repo, label, opts.LabelColor, opts.LabelDescription); err != nil {
		return SentinelSweepEvent{}, false, fmt.Errorf("ensuring %s label: %w", label, err)
	}
	c.resyncSentinelLabelDescription(ctx, owner, repo, label, opts.LabelDescription)
	_, resp, err := c.client.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{label}) // writeback:gated
	c.noteWritebackOutcome(displayRepo, resp, err)
	if err != nil {
		return SentinelSweepEvent{}, false, fmt.Errorf("adding %s label: %w", label, err)
	}
	// Actionable: the alert always gets its own comment, in every
	// notification mode, because only a new comment notifies (#18453).
	if err := writeSentinelComment(markerBody, "alert"); err != nil {
		return SentinelSweepEvent{}, false, err
	}
	c.clearSentinelNoticeSection(ctx, displayRepo, number)
	return event, true, nil
}

// sentinelPromotionExemption sets aside the sensitive_path finding
// (sentinel.PromotionExemptRules) on a branch-promotion pull request: one an
// auto_merge.promotions rule names (base, author, head ref) whose source
// branch takes changes only through pull requests and whose head tree is,
// read from GitHub now, exactly the source branch's current tree, in one of
// the two accepted head shapes (VerifyPromotion).
// A promotion carries every sensitive file the source changed, so the
// finding would hold every promote. Every other finding is kept. Any
// mismatch or read error keeps every finding: the pull request takes
// today's path. The bool reports that the exemption applied, so the caller
// does not remember the head as evaluated.
//
// The live check runs only for a pull request a rule names and only when
// sensitive_path fired, so every other pull request costs nothing. The pull
// request is read again after its files were listed (they are listed by
// number): a head that moved in between keeps every finding.
//
// A head the exemption already applied to keeps it when the only change is
// that the source branch moved on: the source tip it matched then is
// remembered, and if that commit is still on the source (an ancestor of, or
// equal to, the current tip; one compare), the head is an earlier reviewed
// state of the source. Without this the flag a race put on the head would
// outlive every later matching head, since only a person removes it. A
// removed rule, a retarget, an unprotected source, a changed head or a
// remembered tip no longer on the source (a rewrite) still flags.
func (c *Client) sentinelPromotionExemption(ctx context.Context, displayRepo, owner, repo, key string, pr *gh.PullRequest, findings []sentinel.Finding, opts SentinelSweepOptions) ([]sentinel.Finding, bool) {
	if opts.PromotionsForRepo == nil {
		c.sentinelHeads.forgetPromotion(key)
		return findings, false
	}
	if _, ok := PromotionRuleFor(opts.PromotionsForRepo(owner+"/"+repo), owner, repo, pr); !ok {
		c.sentinelHeads.forgetPromotion(key)
		return findings, false
	}
	kept, dropped := sentinel.WithoutPromotionExempt(findings)
	if len(dropped) == 0 {
		return findings, false
	}
	current, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:promotion_check"), owner, repo, pr.GetNumber())
	if err != nil || current == nil || current.GetHead().GetSHA() != pr.GetHead().GetSHA() {
		if c.logger != nil {
			c.logger.Info("sentinel: promotion head moved or unreadable after its files were listed; findings stand", "repo", displayRepo, "pr", pr.GetNumber(), "head", pr.GetHead().GetSHA(), "error", err)
		}
		return findings, false
	}
	rule, ok := PromotionRuleFor(opts.PromotionsForRepo(owner+"/"+repo), owner, repo, current)
	if !ok {
		c.sentinelHeads.forgetPromotion(key)
		return findings, false
	}
	check, err := VerifyPromotion(ctx, c.client, owner, repo, current, rule)
	if !check.Matched && c.sentinelPromotionStillOnSource(ctx, owner, repo, key, rule, check) {
		if c.logger != nil {
			c.logger.Info("sentinel: the source moved on from the tip this head matched, which is still on the source; keeping the exemption", "repo", displayRepo, "pr", pr.GetNumber(), "head", check.HeadSHA, "source", rule.Source, "source_sha", check.SourceSHA, "reason", check.Reason)
		}
		c.RecordPromotionDecision(owner+"/"+repo, pr.GetNumber(), "sentinel-exempt-earlier-source", check)
		return kept, true
	}
	if !check.Matched {
		c.sentinelHeads.forgetPromotion(key)
		if c.logger != nil {
			c.logger.Info("sentinel: promotion check did not match; findings stand", "repo", displayRepo, "pr", pr.GetNumber(), "head", check.HeadSHA, "source", rule.Source, "source_sha", check.SourceSHA, "tree", check.TreeSHA, "head_tree", check.HeadTreeSHA, "reason", check.Reason, "error", err)
		}
		return findings, false
	}
	c.sentinelHeads.rememberPromotion(key, sentinelPromotionMark{head: check.HeadSHA, source: rule.Source, sourceSHA: check.SourceSHA})
	exempt := sentinel.Rules(dropped)
	remains := sentinel.Rules(kept)
	if c.logger != nil {
		c.logger.Info("sentinel: "+check.Summary(), "repo", displayRepo, "pr", pr.GetNumber(), "author", SafeGetLogin(pr.GetUser()), "head", check.HeadSHA, "source", rule.Source, "source_sha", check.SourceSHA, "tree", check.TreeSHA, "exempt_rules", strings.Join(exempt, ","), "remaining_rules", strings.Join(remains, ","))
	}
	c.RecordPromotionDecision(owner+"/"+repo, pr.GetNumber(), "sentinel-exempt", check)
	return kept, true
}

// sentinelPromotionStillOnSource reports whether a head the exemption
// already applied to failed this check only because a branch moved: the
// same head, the same source, a check that read the protected source and
// found a different tree or shape (not an unprotected source or a read
// error), and either the source tip it matched then still an ancestor of,
// or equal to, the current tip, or an unmoved source with a head that still
// carries its tree (the target moved under a commit-tree head).
func (c *Client) sentinelPromotionStillOnSource(ctx context.Context, owner, repo, key string, rule config.PromotionRule, check PromotionCheck) bool {
	mark, ok := c.sentinelHeads.promotion(key)
	if !ok || mark.head != check.HeadSHA || mark.source != rule.Source || check.SourceSHA == "" || check.Protection == "" {
		return false
	}
	switch check.Reason {
	case PromotionReasonTreeMismatch, PromotionReasonNotOnSource, PromotionReasonHeadShape:
	default:
		return false
	}
	if mark.sourceSHA == check.SourceSHA {
		// The source has not moved. A commit-tree head that still carries
		// the source tree fails only because the target moved under it (a
		// hotfix landed while the promotion was open): its content is still
		// exactly the reviewed source.
		return check.Reason == PromotionReasonHeadShape && check.HeadTreeSHA != "" && check.HeadTreeSHA == check.TreeSHA
	}
	cmp, _, err := c.client.Repositories.CompareCommits(WithRESTCaller(ctx, "hive:promotion_check"), owner, repo, mark.sourceSHA, check.SourceSHA, &gh.ListOptions{PerPage: 1})
	if err != nil {
		return false
	}
	status := strings.ToLower(strings.TrimSpace(cmp.GetStatus()))
	return cmp.GetBehindBy() == 0 && (status == "ahead" || status == "identical")
}

// sentinelWritebackItem is the gate's view of a PR read from GitHub.
func (c *Client) sentinelWritebackItem(pr *gh.PullRequest) writeback.Item {
	author := pr.GetUser().GetLogin()
	labels := make([]string, 0, len(pr.Labels))
	for _, l := range pr.Labels {
		labels = append(labels, l.GetName())
	}
	hive := c.IsHiveAuthorLogin(author)
	return writeback.Item{Number: pr.GetNumber(), IsPR: true, Author: author, HiveAuthored: hive, Labels: labels, CreatedAt: pr.GetCreatedAt().Time}
}

// sentinelClearedByMaintainer reports whether the marker comment found for
// the PR's current head is a blocking alert. The sweep adds the label before
// it posts that comment and never removes the label itself on the blocking
// path, so "alert comment for this head present, label absent" can only mean a
// human removed it. A trusted-author notice for the same head does not count:
// if the operator later turns on trusted_authors_block the head still owes a
// label. The caller must have found the comment with findOwnMarkerComment:
// only a comment the hive itself wrote carries that meaning, since anyone
// who can comment on the PR can type the marker and the heading.
func sentinelClearedByMaintainer(comment *gh.IssueComment, posted bool) bool {
	if !posted || comment == nil {
		return false
	}
	return strings.Contains(comment.GetBody(), sentinelAlertHeading)
}

func prHasLabel(pr *gh.PullRequest, label string) bool {
	for _, l := range pr.Labels {
		if strings.EqualFold(l.GetName(), label) {
			return true
		}
	}
	return false
}

// listPRFilesWithPatch is ListPRChangedFiles plus the unified-diff patch the
// content rules inspect. It fails closed on an incomplete list for the same
// reason: a rule evaluated on a partial file set could miss the one file
// that matters.
func listPRFilesWithPatch(ctx context.Context, client *gh.Client, owner, repo string, pr *gh.PullRequest) ([]sentinel.File, error) {
	if client == nil || pr == nil {
		return nil, fmt.Errorf("listing PR files: no client or PR")
	}
	var files []sentinel.File
	fileOpts := &gh.ListOptions{PerPage: 100}
	for {
		page, resp, err := client.PullRequests.ListFiles(ctx, owner, repo, pr.GetNumber(), fileOpts)
		if err != nil {
			return nil, fmt.Errorf("listing PR files: %w", err)
		}
		for _, f := range page {
			files = append(files, sentinel.File{
				Path:      f.GetFilename(),
				Status:    f.GetStatus(),
				Additions: f.GetAdditions(),
				Deletions: f.GetDeletions(),
				Patch:     f.GetPatch(),
				// The old path of a rename, so the path-keyed rules see a
				// protected file renamed away (GHSA-g7f3-mc7r-ffvm).
				PreviousPath: f.GetPreviousFilename(),
			})
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		fileOpts.Page = resp.NextPage
	}
	if reported := pr.GetChangedFiles(); reported > len(files) {
		return nil, fmt.Errorf("incomplete PR file list: GitHub reported %d changed files but API returned %d", reported, len(files))
	}
	return files, nil
}

func findMarkerComment(ctx context.Context, client *gh.Client, owner, repo string, number int, marker string) (*gh.IssueComment, bool, error) {
	return findMarkerCommentWhere(ctx, client, owner, repo, number, marker, nil)
}

// findOwnMarkerComment is findMarkerComment restricted to comments one of
// the hive's own accounts wrote. The sentinel reads state back from its
// marker comment (which head was alerted on, whether a maintainer cleared
// it), and any PR author can post a comment containing the marker text, so
// a comment of unverified authorship must not be read as the hive's. A hive
// that cannot name its own accounts keeps the legacy any-author rule, the
// same fallback markerAuthorTrusted applies to the label-approval markers.
func (c *Client) findOwnMarkerComment(ctx context.Context, owner, repo string, number int, marker string) (*gh.IssueComment, bool, error) {
	return findMarkerCommentWhere(ctx, c.client, owner, repo, number, marker, func(comment *gh.IssueComment) bool {
		return c.markerAuthorTrusted(comment.GetUser())
	})
}

func findMarkerCommentWhere(ctx context.Context, client *gh.Client, owner, repo string, number int, marker string, accept func(*gh.IssueComment) bool) (*gh.IssueComment, bool, error) {
	opts := &gh.IssueListCommentsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	for {
		comments, resp, err := client.Issues.ListComments(ctx, owner, repo, number, opts)
		if err != nil {
			return nil, false, fmt.Errorf("listing comments for sentinel marker: %w", err)
		}
		for _, comment := range comments {
			if !strings.Contains(comment.GetBody(), marker) {
				continue
			}
			if accept != nil && !accept(comment) {
				continue
			}
			return comment, true, nil
		}
		if resp == nil || resp.NextPage == 0 {
			return nil, false, nil
		}
		opts.Page = resp.NextPage
	}
}

func hasMarkerComment(ctx context.Context, client *gh.Client, owner, repo string, number int, marker string) (bool, error) {
	_, found, err := findMarkerComment(ctx, client, owner, repo, number, marker)
	return found, err
}

// SentinelComment is the body of the alert/notice comment. The marker carries
// the head SHA so a new push gets a fresh comment while an unchanged head never
// gets a duplicate.
func SentinelComment(decision SentinelDecision, head, author string, findings []sentinel.Finding) string {
	var b strings.Builder
	b.WriteString(SentinelMarker + " " + head + "\n")
	if decision.Block {
		b.WriteString(sentinelAlertHeading + "\n\n")
	} else {
		reason := decision.TrustedReason
		if strings.TrimSpace(reason) == "" {
			reason = "trusted author"
		}
		fmt.Fprintf(&b, "%s (%s), merge is not blocked\n\n", sentinelNoticeHeading, reason)
	}
	fmt.Fprintf(&b, "Hive flagged this PR (author @%s, head `%s`) because it matches behaviors that can override security controls, escalate privileges or damage the codebase. This is a heuristic, not an accusation — a maintainer should confirm the change is intended before it merges.\n\n", author, shortSHA(head))
	for _, f := range findings {
		fmt.Fprintf(&b, "- **%s** — %s", f.Rule, f.Summary)
		if desc := sentinel.RuleDescriptions[f.Rule]; desc != "" {
			fmt.Fprintf(&b, " _(%s)_", desc)
		}
		b.WriteString("\n")
		paths := append([]string(nil), f.Paths...)
		sort.Strings(paths)
		for _, p := range paths {
			fmt.Fprintf(&b, "  - `%s`\n", p)
		}
	}
	if decision.Block {
		fmt.Fprintf(&b, "\nHive added the `%s` label. While it is present, Hive will not approve this PR, apply LGTM/approval labels, or merge it through any auto-merge lane. Remove the label once reviewed; Hive will not re-apply it unless new commits are pushed. Tune paths and behaviors under `%s` in hive.yaml or the dashboard Security tab.\n", decision.Label, SentinelConfigKey)
	} else {
		fmt.Fprintf(&b, "\nHive did not add the `%s` label because this author is trusted. The finding remains recorded for audit and the dashboard Security tab; set `%s.trusted_authors_block: true` to require the blocking label for trusted authors too.\n", decision.Label, SentinelConfigKey)
	}
	return b.String()
}

// resyncSentinelLabelDescription moves a repo's sentinel label off the
// pre-fix default description, which was over GitHub's 100-character cap and
// made Prow label_sync abort. EnsureIssueLabel only creates, so without this
// every repo that already carries the label would keep the long text. Only
// the exact legacy default is rewritten; a description a maintainer chose is
// left alone. Best effort: a failure never blocks the alert.
func (c *Client) resyncSentinelLabelDescription(ctx context.Context, owner, repo, label, want string) {
	want = clampLabelDescription(want)
	if want == "" || want == clampLabelDescription(config.LegacySentinelLabelDescription) {
		return
	}
	cur, _, err := c.client.Issues.GetLabel(ctx, owner, repo, label)
	if err != nil || cur == nil || cur.GetDescription() != config.LegacySentinelLabelDescription {
		return
	}
	_, _, _ = c.client.Issues.EditLabel(ctx, owner, repo, label, &gh.Label{
		Name:        gh.Ptr(label),
		Color:       cur.Color,
		Description: gh.Ptr(want),
	})
}
