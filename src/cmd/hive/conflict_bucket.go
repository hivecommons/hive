// conflict_bucket.go — the fix lane's conflict bucket: whose rebase a
// conflicted pull request is, the loop guard that bounds fixer rebases, the
// routing onto a push-capable fixer, and the mechanical derived-file merge
// that resolves a conflict without an agent (hivecommons/hive#28957) before
// any of it is handed out. Moved out of merge_eligibility.go; the classifier
// itself stays there.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux/gitidentity"
	"github.com/hivecommons/hive/crux/sandbox"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/derivedconflict"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/rebasemerge"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// rebaseAttempts is the conflict loop-guard ledger; tests swap it.
var rebaseAttempts = rebasemerge.SharedAttempts

// rebaseAttemptNow is the clock for the rebase episode; tests swap it.
var rebaseAttemptNow = time.Now

// rebaseAttemptTimeout is how long one fixer rebase attempt may wait for a
// push before it counts as failed
// (governor.labels.stage.adoption.rebase_attempt_timeout, default 15m).
func rebaseAttemptTimeout(cfg *config.Config) time.Duration {
	if cfg == nil {
		return config.DefaultAdoptRebaseAttemptTimeout
	}
	return cfg.Governor.Labels.Stage.Adoption.EffectiveRebaseAttemptTimeout()
}

// mergeTrainRebaseRequester is the RequestedBy the merge train writes on a
// rebase episode it opens for a member it could not update-branch
// (hivecommons/hive#15117 → #15104).
const mergeTrainRebaseRequester = "merge-train"

// trustedAuthorRebasePR: a PR by a trusted author (auto_merge.trusted_authors
// would merge it unattended) whose head the hive can push to. Its rebase is
// the hive's: the trusted-author lane never rebases, and the author is a
// person who opened it through the hive and expects the hive to carry it.
// A dependency bot's branch never is: the bot resolves its own conflicts,
// and a fixer push would stop it rebasing the branch for good
// (github.DependencyBotBranch).
func trustedAuthorRebasePR(cfg *config.Config, fullRepo string, pr github.PullRequest) bool {
	if cfg == nil || github.ReachableAction(pr) != github.ReachableActionPush || github.DependencyBotBranch(pr.HeadRef, pr.Author) {
		return false
	}
	policy := trustedAuthorPolicyFunc(cfg)()
	if !policy.Enabled {
		return false
	}
	if len(policy.Repos) > 0 && !policy.Repos[strings.ToLower(strings.TrimSpace(fullRepo))] {
		return false
	}
	for _, l := range pr.Labels {
		if policy.ExcludeLabels[strings.ToLower(strings.TrimSpace(l))] {
			return false
		}
	}
	return automerge.NewTrustedAuthorizer(cfg)(pr.Author, policy.RequireRole).Allowed
}

func conflictMergeState(pr github.PullRequest) bool {
	if hasLabel(pr.Labels, "needs-rebase") {
		return true
	}
	state := strings.ToLower(strings.TrimSpace(pr.MergeableState))
	return state == "dirty" || state == "conflicting"
}

// mergeTrainHandoutPolicy is the live auto_merge.pr_overlap hand-out mode
// (hivecommons/hive#26263): the same resolved policy the dashboard's lanes
// and relay read (#26363). A nil config, like the dashboard's nil lane
// config, keeps it off.
func mergeTrainHandoutPolicy(cfg *config.Config) github.MergeTrainHandoutPolicy {
	if cfg == nil {
		return github.MergeTrainHandoutPolicy{}
	}
	p := cfg.AutoMerge.PROverlap
	return github.MergeTrainHandoutPolicy{
		Enabled:          p.OutsideTrainsFirstEnabled(),
		OutsideThreshold: p.EffectiveOutsideTrainsThreshold(),
		MaxWait:          p.EffectiveTrainMemberMaxWait(),
	}
}

// waitingTrainMemberRebase reports whether repo#number is a merge-train
// member whose rebase the hand-out rule withholds from the fixer
// (hivecommons/hive#26263): seated behind a front (queued-behind, or
// admitted to join at the back) and not the front itself. The rule is
// github.DecideMergeTrainHandout (#26363), the one the lanes and the relay
// follow, read here from the stage record's seat rather than the tracker's
// facts: a waiting member's base rework is the train's, which rebases the
// member when it reaches the front, so an independent dispatch would only
// go stale on the next sibling merge. A seat that waited past
// auto_merge.pr_overlap.train_member_max_wait_minutes is released, and a
// pull request no train seats (an ejection, a dissolved train) is the
// fixer's exactly as today.
func waitingTrainMemberRebase(cfg *config.Config, store *stagelabels.Store, repo string, number int, now time.Time) bool {
	if store == nil {
		return false
	}
	rec, ok := store.Get(stagelabels.Key(repo, number))
	if !ok {
		return false
	}
	mt, seated := prstage.ParseMergeTrain(rec.Reason)
	if !seated {
		return false
	}
	switch mt.State {
	case prstage.MergeTrainStateQueuedBehind, prstage.MergeTrainStateAdmitted:
	default:
		return false
	}
	// BaseOnly is true because this is the conflict bucket: a pull request
	// with a failing check of its own classifies into the failing bucket
	// before the conflict one (classifyMergeEligibility), so a member that
	// reaches this gate has no failing check of its own.
	d := github.DecideMergeTrainHandout(github.MergeTrainHandoutFacts{
		InTrain:      true,
		Front:        mt.Position == 1,
		Position:     mt.Position,
		Size:         mt.Size,
		BaseOnly:     true,
		WaitingSince: rec.EnteredAt,
	}, mergeTrainHandoutPolicy(cfg), now)
	return d.Withhold || d.NoRebase
}

func prFixAgent(pr github.PullRequest, audited string) string {
	if agent := strings.TrimSpace(audited); agent != "" {
		return agent
	}
	if agent := strings.TrimSpace(pr.HiveAgent); agent != "" {
		return agent
	}
	for _, label := range pr.Labels {
		if agent, ok := strings.CutPrefix(strings.TrimSpace(label), "agent/"); ok && agent != "" {
			return agent
		}
	}
	if head := strings.TrimSpace(pr.HeadRef); head != "" {
		// A sandboxed kick's work branch is hive/<agent>/<stamp>: its
		// first segment names no agent (hivecommons/hive#18575).
		if agent, ok := sandbox.WorkBranchAgentSlug(head); ok {
			return agent
		}
		if agent, _, ok := strings.Cut(head, "/"); ok && agent != "" {
			return agent
		}
	}
	return ""
}

func routeConflictFixAgent(agent string, cfg *config.Config) (string, string) {
	routed, from := routeConflictFixAgentLane(agent, cfg)
	return routePushCapableRepair(routed, from, cfg)
}

func routeConflictFixAgentLane(agent string, cfg *config.Config) (string, string) {
	owner := strings.TrimSpace(agent)
	if owner == "" {
		return github.FallbackFixAgent, ""
	}
	if strings.EqualFold(owner, github.FallbackFixAgent) || cfg == nil {
		return owner, ""
	}
	base := cfg.BaseAgentName(owner)
	ac, ok := cfg.Agents[base]
	if !ok || ac.Paused || !cfg.HasAnyCadence(base) || allConfiguredCadencesPaused(cfg, base) {
		return github.FallbackFixAgent, owner
	}
	return owner, ""
}

// markAdoptedFixerQueued records that an adopted PR sits in the fixer queue
// so the 074 dwell can wait for a fixer that has not reached it
// (hivecommons/hive#15036). An unavailable fixer is not recorded: its rows
// must still escalate at the dwell.
func markAdoptedFixerQueued(repo string, number int, head, agent string, cfg *config.Config) {
	if head == "" || !fixerAvailable(agent, cfg) {
		return
	}
	stagelabels.Shared().MarkFixerQueued(stagelabels.Key(repo, number), head)
}

func fixerAvailable(agent string, cfg *config.Config) bool {
	if cfg == nil {
		return true
	}
	base := cfg.BaseAgentName(agent)
	ac, ok := cfg.Agents[base]
	return ok && !ac.Paused && cfg.HasAnyCadence(base) && !allConfiguredCadencesPaused(cfg, base)
}

// noPusherConflictLog dedupes the no-push-capable base-repair warning per PR
// head, so a conflict that persists does not warn on every sweep.
var noPusherConflictLog = &onceSet{seen: map[string]bool{}}

// onceSet reports the first sighting of a key. It is bounded: past
// onceSetMax keys it starts over, which at worst repeats a warning.
type onceSet struct {
	mu   sync.Mutex
	seen map[string]bool
}

const onceSetMax = 4096

func (o *onceSet) first(key string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.seen[key] {
		return false
	}
	if len(o.seen) >= onceSetMax {
		o.seen = map[string]bool{}
	}
	o.seen[key] = true
	return true
}

// routePushCapableRepair moves a PR-branch repair (base repair or a red PR's
// fix) off an agent whose mode cannot push to the branch, onto the first
// push-capable fixer (hivecommons/hive#20677). from is the lane the row was
// already rerouted from, if any. When nobody can push the repair it returns
// "" and the lane it would have gone to: the caller leaves the row to a
// person (the escalation sweep labels a red one) rather than listing it for
// an agent whose push would be refused.
func routePushCapableRepair(agent, from string, cfg *config.Config) (string, string) {
	if cfg == nil || !cfg.AgentPushBlocked(agent) {
		return agent, from
	}
	if from == "" {
		from = agent
	}
	return resolvePushCapableRedPRFixer(cfg, agent), from
}

func allConfiguredCadencesPaused(cfg *config.Config, agent string) bool {
	if cfg == nil {
		return false
	}
	seen := false
	base := cfg.BaseAgentName(agent)
	for _, mode := range cfg.Governor.Modes {
		cad, ok := mode.Cadences[agent]
		if !ok && base != agent {
			cad, ok = mode.Cadences[base]
		}
		if !ok {
			continue
		}
		seen = true
		if !cad.IsPaused() {
			return false
		}
	}
	return seen
}

func hasLabel(labels []string, want string) bool {
	for _, label := range labels {
		if strings.EqualFold(strings.TrimSpace(label), want) {
			return true
		}
	}
	return false
}

// --- The mechanical derived-conflict merge (hivecommons/hive#28957) ---

// derivedConflictResolver is the installed mechanical-merge executor: it
// fetches the PR head and the base tip into a local mirror, runs the base
// branch's own derived-conflict-merge.sh (resolver step, #29021) in a step
// with no credential, and commits and pushes the resolved merge. It is
// installed at boot with the relay generation's client
// (derivedConflictResolverFor); nil — the zero value, and every test that
// does not install one — keeps the conflict bucket exactly as it was.
type derivedConflictResolveFunc func(ctx context.Context, cfg *config.Config, logger *slog.Logger, pr github.PullRequest, fullRepo string) (derivedconflict.Outcome, bool)

var (
	derivedConflictResolverMu sync.RWMutex
	derivedConflictResolver   derivedConflictResolveFunc
)

// setDerivedConflictResolver installs the executor; a nil f restores the
// agent-only conflict bucket.
func setDerivedConflictResolver(f derivedConflictResolveFunc) {
	derivedConflictResolverMu.Lock()
	derivedConflictResolver = f
	derivedConflictResolverMu.Unlock()
}

// derivedConflictBudget bounds one writeMergeEligible pass to one mechanical
// merge attempt: the attempt can run git and the Go generator for minutes,
// and the pass must not stall behind a queue of them. A conflict the attempt
// declines is retried on a later pass only as a new head.
type derivedConflictBudget struct{ spent bool }

// derivedConflictLedgerFor is the ledger tryDerivedConflictMerge reads;
// tests swap it for one at a temporary path.
var derivedConflictLedgerFor = sharedDerivedConflictLedger

// derivedConflictRetryAfter is how long an attempt that errored (a failed
// fetch, a resolver that could not run) waits before the same head is tried
// again. A decline is permanent for its head: the resolver looked at the
// conflict and refused it, and re-running the same deterministic step on the
// same inputs cannot answer differently.
const derivedConflictRetryAfter = time.Hour

// derivedConflictLedgerPath is where the per-head attempt ledger lives in
// the pod; tests swap it.
var derivedConflictLedgerPath = "/data/derived-conflict-merges.json"

// derivedConflictLedgerCap bounds the ledger; past it the oldest entries are
// dropped, which at worst repeats one attempt per pruning.
const derivedConflictLedgerCap = 4096

// derivedConflictRecord is one attempted head.
type derivedConflictRecord struct {
	Outcome string    `json:"outcome"`
	Reason  string    `json:"reason,omitempty"`
	At      time.Time `json:"at"`
}

type derivedConflictLedger struct {
	mu      sync.Mutex
	path    string
	loaded  bool
	entries map[string]derivedConflictRecord
}

var (
	derivedConflictLedgerOnce sync.Once
	derivedConflictLedgerInst *derivedConflictLedger
)

// sharedDerivedConflictLedger is the process-wide ledger at
// derivedConflictLedgerPath.
func sharedDerivedConflictLedger() *derivedConflictLedger {
	derivedConflictLedgerOnce.Do(func() {
		derivedConflictLedgerInst = &derivedConflictLedger{path: derivedConflictLedgerPath, entries: map[string]derivedConflictRecord{}}
	})
	return derivedConflictLedgerInst
}

func (s *derivedConflictLedger) load() {
	if s.loaded {
		return
	}
	s.loaded = true
	if s.path == "" {
		return
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var entries map[string]derivedConflictRecord
	if json.Unmarshal(data, &entries) == nil && entries != nil {
		s.entries = entries
	}
}

func (s *derivedConflictLedger) persist() {
	if s.path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return
	}
	data, err := json.MarshalIndent(s.entries, "", "  ")
	if err != nil {
		return
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, s.path)
}

// known reports whether key's head was already attempted and the outcome
// still stands: a resolved or declined head is settled for good, an errored
// one only until derivedConflictRetryAfter has passed.
func (s *derivedConflictLedger) known(key string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	rec, ok := s.entries[key]
	if !ok {
		return false
	}
	if rec.Outcome == derivedconflict.StatusError && now.Sub(rec.At) >= derivedConflictRetryAfter {
		return false
	}
	return true
}

// record writes one attempt's outcome.
func (s *derivedConflictLedger) record(key, outcome, reason string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	if len(s.entries) >= derivedConflictLedgerCap {
		// Drop the oldest half rather than clearing outright, so a burst of
		// conflicts cannot un-settle every other head at once.
		type aged struct {
			key string
			at  time.Time
		}
		all := make([]aged, 0, len(s.entries))
		for k, rec := range s.entries {
			all = append(all, aged{k, rec.At})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
		for _, a := range all[:len(all)/2] {
			delete(s.entries, a.key)
		}
	}
	s.entries[key] = derivedConflictRecord{Outcome: outcome, Reason: reason, At: now}
	s.persist()
}

// tryDerivedConflictMerge runs the mechanical derived-file merge for one
// conflicted PR the fix lane owns, before the conflict is handed out. It
// reports whether the conflict was resolved and pushed: the caller then
// lists no row, and the pushed head — on which the required checks run as
// for any push — is classified fresh on the next pass. Every other outcome
// (no executor installed, a gate refused, a decline, an error) reports false
// and the dispatch below proceeds exactly as it would have without this
// step. One attempt per pass (budget), once per head (the ledger).
func tryDerivedConflictMerge(ctx context.Context, cfg *config.Config, logger *slog.Logger, pr github.PullRequest, fullRepo string, budget *derivedConflictBudget) bool {
	derivedConflictResolverMu.RLock()
	resolve := derivedConflictResolver
	derivedConflictResolverMu.RUnlock()
	if resolve == nil || budget == nil || budget.spent {
		return false
	}
	// Only a head branch in the PR's own repository: the push goes through
	// the base repository's remote, so a fork's branch (even one that allows
	// maintainer edits) is not reachable that way, and a dependency bot's
	// branch is the bot's alone.
	if pr.FromFork || strings.TrimSpace(pr.HeadSHA) == "" || strings.TrimSpace(pr.BaseRef) == "" ||
		!github.ValidPushBranchName(pr.HeadRef) || github.DependencyBotBranch(pr.HeadRef, pr.Author) {
		return false
	}
	key := fmt.Sprintf("%s#%d@%s", fullRepo, pr.Number, pr.HeadSHA)
	now := time.Now()
	if derivedConflictLedgerFor().known(key, now) {
		return false
	}
	outcome, attempted := resolve(ctx, cfg, logger, pr, fullRepo)
	if attempted {
		// The pass's one merge slot is spent only once the attempt has
		// actually run. A pre-check refusal (no resolver on the base
		// branch is the common one) is settled per head by the ledger
		// below, and a transient pre-check failure — a failed script
		// existence read, a failed credential lookup — costs one REST
		// read: neither may consume the whole pass's budget in
		// milliseconds.
		budget.spent = true
	}
	if !attempted {
		// A refused pre-condition (no resolver on the base branch is the
		// common one on repositories without the script): record it so the
		// same head costs no further attempts, and dispatch as today.
		if outcome.Status != "" {
			derivedConflictLedgerFor().record(key, outcome.Status, outcome.Reason, now)
			logger.Info("derived conflict: resolver declined the conflict; handing it to a fixer",
				"repo", fullRepo, "number", pr.Number, "head", pr.HeadSHA, "reason", outcome.Reason)
		}
		return false
	}
	derivedConflictLedgerFor().record(key, outcome.Status, outcome.Reason, now)
	if outcome.Status == derivedconflict.StatusResolved {
		logger.Info("derived conflict: resolved without an agent; required checks run on the new head",
			"repo", fullRepo, "number", pr.Number, "head", pr.HeadSHA, "new_head", outcome.NewHead, "base_tip", outcome.BaseTip)
		return true
	}
	logger.Info("derived conflict: mechanical merge did not resolve the conflict; handing it to a fixer",
		"repo", fullRepo, "number", pr.Number, "head", pr.HeadSHA, "outcome", outcome.String())
	return false
}

// derivedConflictLane is the commit identity's lane name for the merge
// commits this step pushes.
const derivedConflictLane = "derived-conflict"

// derivedConflictResolverFor builds the real executor over client: the
// cheap existence check for the resolver script on the PR's base branch (one
// REST read, no clone), the credentialed git environment for the fetch and
// the push only, the App-bot-linked commit identity, and — after a resolved
// push — the review carry, which re-stamps an approving verdict onto the new
// head only when GitHub reports back exactly the merge the hive produced.
func derivedConflictResolverFor(client *github.Client) derivedConflictResolveFunc {
	return func(ctx context.Context, cfg *config.Config, logger *slog.Logger, pr github.PullRequest, fullRepo string) (derivedconflict.Outcome, bool) {
		if client == nil || cfg == nil || logger == nil {
			return derivedconflict.Outcome{}, false
		}
		owner, name := client.SplitRepo(fullRepo)
		has, err := client.PathExistsAtRef(ctx, owner, name, derivedconflict.DefaultScriptPath, pr.BaseRef)
		if err != nil {
			// The read failed: not attempted, retried next pass.
			logger.Info("derived conflict: could not read the base branch for the resolver script", "repo", fullRepo, "error", err)
			return derivedconflict.Outcome{}, false
		}
		if !has {
			return derivedconflict.Outcome{Status: derivedconflict.StatusDeclined, Reason: "the base branch carries no derived-conflict resolver"}, false
		}
		remote, _, err := client.GitReadEnv(ctx, fullRepo, string(os.PathSeparator))
		if err != nil {
			logger.Info("derived conflict: no git credential for the repository; not attempted", "repo", fullRepo, "error", err)
			return derivedconflict.Outcome{}, false
		}
		// The merge commit's identity: the App bot's noreply address where
		// one is linked (CheckHiveBaseMerge reads such commits as the
		// hive's), else the lane's own address. Either way it is signed off
		// by its own committer, so the DCO checks pass it as they pass any
		// self-signed merge.
		cname, cemail, ok := gitidentity.AppLinkedAgentIdentity(derivedConflictLane, client.AppBotUserID(ctx), client.AppBotLogin())
		if !ok {
			cname, cemail, _ = gitidentity.AgentIdentity(derivedConflictLane)
		}
		attemptCtx, cancel := context.WithTimeout(ctx, derivedconflict.AttemptTimeout)
		defer cancel()
		credEnv := func(dir string) []string {
			_, env, err := client.GitReadEnv(ctx, fullRepo, dir)
			if err != nil {
				return nil
			}
			return env
		}
		outcome := (&derivedconflict.Runner{Log: logger.Debug}).Attempt(attemptCtx, derivedconflict.Request{
			Repo:      fullRepo,
			Number:    pr.Number,
			HeadRef:   pr.HeadRef,
			HeadSHA:   pr.HeadSHA,
			BaseRef:   pr.BaseRef,
			Remote:    remote,
			CredEnv:   credEnv,
			Committer: derivedconflict.Signature{Name: cname, Email: cemail},
		})
		if outcome.Status != derivedconflict.StatusResolved {
			return outcome, true
		}
		if _, carried, cerr := client.CarryApprovedReviewAcrossDerivedConflictMerge(ctx, owner, name, pr.Number, pr.HeadSHA, outcome.NewHead, outcome.BaseTip, outcome.TreeSHA, "", time.Now().UTC()); cerr != nil {
			logger.Warn("derived conflict: carrying the approving verdict onto the merged head failed", "repo", fullRepo, "number", pr.Number, "error", cerr)
		} else if carried {
			logger.Info("derived conflict: approving verdict carried across the hive's own merge", "repo", fullRepo, "number", pr.Number, "head", outcome.NewHead)
		}
		return outcome, true
	}
}
