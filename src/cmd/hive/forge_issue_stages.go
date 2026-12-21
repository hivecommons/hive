package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Keep the GitHub client's journal, write-back gate and timeline lookups
// on GitHub. Forge issues share the process store (under source-qualified
// keys), workflow bindings and counters, but have no GitHub client.
var forgeIssueStages struct {
	sync.Mutex
	cfg  *config.Config
	gate *writeback.Gate
	r    stageengine.Reconciler
}

func bindForgeStageGate(cfg *config.Config, gate *writeback.Gate) {
	forgeIssueStages.Lock()
	defer forgeIssueStages.Unlock()
	forgeIssueStages.cfg, forgeIssueStages.gate, forgeIssueStages.r = cfg, gate, nil
}

func forgeStageLabelerFor(cfg *config.Config, gate *writeback.Gate) func(stageengine.Ref) (stagelabels.Labeler, error) {
	return func(ref stageengine.Ref) (stagelabels.Labeler, error) {
		if gate == nil {
			return nil, fmt.Errorf("forge issue stages: no write-back gate")
		}
		repo := ref.FullRepo()
		if (ref.Kind != stagelabels.IssueItem && ref.Kind != stagelabels.PRItem) || !cfg.IsManagedRepo(repo) || cfg.IsRepoPaused(repo) || ref.Source != cfg.ForgeKindForRepo(repo) {
			return nil, fmt.Errorf("forge issue stages: not an active item on %s: %s", ref.Source, ref)
		}
		f, err := nonGitHubForgeForRepo(cfg, repo)
		if err != nil {
			return nil, err
		}
		w, ok := f.(forge.IssueStageLabels)
		if !ok {
			return nil, fmt.Errorf("forge %s cannot label issues", ref.Source)
		}
		return w.OpenIssueLabeler(func(is forge.Issue) error {
			if is.CreatedAt.IsZero() {
				return fmt.Errorf("missing creation time for write-back backfill check on %s#%d", is.Repo, is.Number)
			}
			item := writeback.Item{Number: is.Number, Author: is.Author, Labels: is.Labels, CreatedAt: is.CreatedAt}
			d := gate.AllowedPreview(is.Repo, item, writeback.KindStageLabel, "reconcile issue stage labels")
			if !d.Allowed {
				return fmt.Errorf("%w: %s", writeback.ErrSuppressed, d.Reason)
			}
			return nil
		}), nil
	}
}

// forgeStageIO is the labeler the selector hands the stage writer for one
// write on a non-GitHub ref. Enforce reads before either mutation and skips
// even the read on a settled item, so credentials are resolved and the forge
// adapter built only when that read is due. A write the write-back gate
// refuses is reported through Suppressed, not as an error.
type forgeStageIO struct {
	stagelabels.Labeler
	ref        stageengine.Ref
	resolve    func(stageengine.Ref) (stagelabels.Labeler, error)
	suppressed bool
}

func (l *forgeStageIO) Labels(ctx context.Context, owner, repo string, number int) ([]string, error) {
	writer, err := l.resolve(l.ref)
	if err != nil {
		return nil, err
	}
	l.Labeler = writer
	return writer.Labels(ctx, owner, repo, number)
}

func (l *forgeStageIO) AddLabels(ctx context.Context, owner, repo string, number int, labels []string) error {
	if l.Labeler == nil {
		return fmt.Errorf("forge issue stages: write before read on %s", l.ref)
	}
	return l.gated(l.Labeler.AddLabels(ctx, owner, repo, number, labels)) // writeback:gated — OpenIssueLabeler consults the gate after the fresh read
}

func (l *forgeStageIO) RemoveLabel(ctx context.Context, owner, repo string, number int, label string) error {
	if l.Labeler == nil {
		return fmt.Errorf("forge issue stages: write before read on %s", l.ref)
	}
	return l.gated(l.Labeler.RemoveLabel(ctx, owner, repo, number, label)) // writeback:gated — OpenIssueLabeler consults the gate after the fresh read
}

func (l *forgeStageIO) gated(err error) error {
	if errors.Is(err, writeback.ErrSuppressed) {
		l.suppressed = true
		return nil
	}
	return err
}

// Suppressed reports the write-back gate's refusal to the stage writer.
func (l *forgeStageIO) Suppressed() bool { return l.suppressed }

// forgeStageSelector routes every non-GitHub ref to its forge; GitHub refs
// answer nil and keep the client's own labeler.
func forgeStageSelector(cfg *config.Config, gate *writeback.Gate) github.StageLabelerSelector {
	resolve := forgeStageLabelerFor(cfg, gate)
	return func(ref stageengine.Ref) stagelabels.Labeler {
		if ref.IsDefaultSource() {
			return nil
		}
		return &forgeStageIO{ref: ref, resolve: resolve}
	}
}

func forgeOnlyStageReconciler(cfg *config.Config, logger *slog.Logger) stageengine.Reconciler {
	forgeIssueStages.Lock()
	defer forgeIssueStages.Unlock()
	if forgeIssueStages.cfg != cfg || forgeIssueStages.gate == nil {
		return nil
	}
	if forgeIssueStages.r == nil {
		o := *stageEngineOptions(cfg, logger)
		o.Mode = stageEngineConfiguredMode(cfg)
		o.Writer = github.NewForgeStageWriter(forgeStageSelector(cfg, forgeIssueStages.gate))
		forgeIssueStages.r = stageengine.New(o)
	}
	return forgeIssueStages.r
}

func syncForgeIssueStages(ctx context.Context, cfg *config.Config, client *github.Client, result *github.ActionableResult, logger *slog.Logger) {
	if result == nil || cfg == nil || (!cfg.AllReposOffGitHub() && !hiveMixesForges(cfg)) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, issueStageSyncTimeout)
	defer cancel()
	r := stageEngineReconciler(cfg, client, logger)
	if r == nil {
		return
	}
	if err := reconcileForgeIssueStages(ctx, cfg, result, r, stagelabels.Shared()); err != nil && ctx.Err() == nil {
		logger.Warn("forge issue stages: reconciliation failed; retrying next cycle", "error", err)
	}
}

func reconcileForgeIssueStages(ctx context.Context, cfg *config.Config, result *github.ActionableResult, r stageengine.Reconciler, store *stagelabels.Store) error {
	if !cfg.Governor.Labels.Stage.IsEnabled() {
		return nil
	}
	now := time.Now()
	dwell := cfg.Governor.Labels.Stage.DwellOverrides()
	var batch []stageengine.Facts
	seen := map[string]bool{}
	// External work sources can project a GitHub Projects issue number
	// into a repo that lives on another forge. Only the forge's own list
	// identifies an issue there. Work-detail buckets lack source identity.
	view := result
	if workSourceOverlayEnabled(cfg.Governor.WorkSource) {
		view = &github.ActionableResult{Hold: result.Hold}
		if workSourcePrimaryIsGitHub(cfg.Governor.WorkSource) {
			for _, is := range result.Issues.Items {
				if is.SourceType == "" {
					view.Issues.Items = append(view.Issues.Items, is)
				}
			}
		}
	}
	for _, in := range github.IssueStageInputs(view) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if cfg.RepoOnGitHub(in.Repo) || cfg.IsRepoPaused(in.Repo) || result.RepoStale(in.Repo) {
			continue
		}
		owner, name, ok := strings.Cut(in.Repo, "/")
		if !ok {
			owner, name = cfg.Project.Org, in.Repo
		}
		ref := stageengine.Ref{Source: cfg.ForgeKindForRepo(in.Repo), Owner: owner, Repo: name, Number: in.Number, Kind: stagelabels.IssueItem}
		if !cfg.IsManagedRepo(ref.FullRepo()) || seen[ref.Key()] {
			continue
		}
		seen[ref.Key()] = true
		batch = append(batch, github.ForgeIssueStageFacts(in, ref, store, dwell, now))
	}
	if len(batch) == 0 {
		return nil
	}
	r.(stageengine.ModeSwitch).SetMode(stageEngineConfiguredMode(cfg))
	_, err := r.ReconcileBatch(ctx, batch)
	return errors.Join(err, store.Save())
}

// syncForgePRStages applies the PR stage vocabulary (050 review-pending
// through 100 merge-queue) to the forge change requests the enumeration saw,
// from the facts the hive already holds: the CI status the enumeration read,
// the review verdicts on disk, and the merge-eligible list the sweep
// published. The label is what the HAM renders; the GitHub client's PR
// stage machinery does not run on a forge-only hive (#25723), so without
// this every forge PR sits at stage 0 forever. A PR advances one rung at a
// time as its facts settle (verdicts, CI, admission) and never walks back:
// the pass reconciles from snapshots, and a transient gap in one must not
// read as a regression.
func syncForgePRStages(ctx context.Context, cfg *config.Config, result *github.ActionableResult, gate *writeback.Gate, logger *slog.Logger) {
	if result == nil || cfg == nil || gate == nil || !cfg.Governor.Labels.Stage.IsEnabled() {
		return
	}
	approved := forgeApprovedVerdicts()
	eligible := forgeMergeEligibleNumbers()
	writes := 0

	sync := func(repo string, number int, author string, labels []string, ciState string) {
		owner, name, _ := strings.Cut(repo, "/")
		if owner == "" || name == "" {
			owner, name = cfg.Project.Org, repo
		}
		ref := stageengine.Ref{Source: cfg.ForgeKindForRepo(repo), Owner: owner, Repo: name, Number: number, Kind: stagelabels.PRItem}
		if !cfg.IsManagedRepo(ref.FullRepo()) {
			return
		}
		// The stage from the facts the hive holds.
		var stage stagelabels.Stage
		switch {
		case eligible[number]:
			stage = stagelabels.MergeQueue
		case approved[number] && ciState == "success":
			stage = stagelabels.AwaitingMergeAdmission
		case approved[number]:
			stage = stagelabels.Reviewed
		case ciState == "failure":
			stage = stagelabels.Fixing
		default:
			stage = stagelabels.ReviewPending
		}
		want := stage.Label()
		if want == "" {
			return
		}
		// Advance only. The pass reconciles from snapshot facts, so a PR
		// must never walk backwards on a transient one: a merge-eligible
		// list read before the sweep republished it, or a CI status the
		// forge has not reported yet. The store and the HAM keep the
		// forward history; a real regression shows as a new fixing cycle
		// on the next PR head.
		if !stagelabels.Current(labels).Before(stage) {
			return
		}
		w, err := forgeStageLabelerFor(cfg, gate)(ref)
		if err != nil {
			return
		}
		// EnforceStage re-reads the PR, drops the stage label it carries
		// and lands the new one in its place. The forgeStageIO labeler it
		// resolves consults the write-back gate on both mutations, same
		// as the issue-stage path above.
		if _, err := stagelabels.EnforceStage(ctx, w, stagelabels.PRItem, owner, name, number, stage); err == nil {
			writes++
		}
	}

	for _, pr := range result.PRs.Items {
		sync(pr.Repo, pr.Number, pr.Author, pr.Labels, pr.CIStatus)
	}
	for _, pr := range result.PRs.Held {
		sync(pr.Repo, pr.Number, pr.Author, pr.Labels, pr.CIStatus)
	}
	if writes > 0 {
		logger.Info("forge PR stages: labels applied", "writes", writes)
	}
}

// forgeApprovedVerdicts reports the PR numbers with all five review
// perspectives recorded, from the review-report files the reviewer wrote.
func forgeApprovedVerdicts() map[int]bool {
	out := map[int]bool{}
	entries, err := os.ReadDir("/data/review-reports")
	if err != nil {
		return out
	}
	counts := map[int]int{}
	for _, e := range entries {
		m := strings.Split(e.Name(), "-")
		if len(m) < 2 {
			continue
		}
		num, err := strconv.Atoi(m[len(m)-2])
		if err != nil || num <= 0 {
			continue
		}
		counts[num]++
	}
	for num, count := range counts {
		if count >= 5 {
			out[num] = true
		}
	}
	return out
}

// forgeMergeEligibleNumbers reads the merge-eligible list the sweep published.
func forgeMergeEligibleNumbers() map[int]bool {
	out := map[int]bool{}
	data, err := os.ReadFile("/var/run/hive-metrics/merge-eligible.json")
	if err != nil {
		return out
	}
	var payload struct {
		MergeEligible []struct {
			Number int `json:"number"`
		} `json:"merge_eligible"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return out
	}
	for _, e := range payload.MergeEligible {
		out[e.Number] = true
	}
	return out
}

// forgeStageGate returns the write-back gate the stage writers consult,
// or nil when boot has not bound one yet.
func forgeStageGate() *writeback.Gate {
	forgeIssueStages.Lock()
	defer forgeIssueStages.Unlock()
	return forgeIssueStages.gate
}
