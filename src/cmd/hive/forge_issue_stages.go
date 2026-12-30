package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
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
		if ref.Kind != stagelabels.IssueItem || !cfg.IsManagedRepo(repo) || cfg.IsRepoPaused(repo) || ref.Source != cfg.ForgeKindForRepo(repo) {
			return nil, fmt.Errorf("forge issue stages: not an active issue on %s: %s", ref.Source, ref)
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
	return l.gated(l.Labeler.AddLabels(ctx, owner, repo, number, labels)) // writeback:gated — the resolved labeler (OpenIssueLabeler or OpenChangeRequestLabeler) consults the gate after the fresh read
}

func (l *forgeStageIO) RemoveLabel(ctx context.Context, owner, repo string, number int, label string) error {
	if l.Labeler == nil {
		return fmt.Errorf("forge issue stages: write before read on %s", l.ref)
	}
	return l.gated(l.Labeler.RemoveLabel(ctx, owner, repo, number, label)) // writeback:gated — the resolved labeler (OpenIssueLabeler or OpenChangeRequestLabeler) consults the gate after the fresh read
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

// forgeStageSelector routes every non-GitHub ref to its forge, by kind:
// issues to the issue labeler, change requests to the change-request
// labeler (the two are separate adapters with separate reads and gates,
// per IssueStageLabels' contract). GitHub refs answer nil and keep the
// client's own labeler.
func forgeStageSelector(cfg *config.Config, gate *writeback.Gate) github.StageLabelerSelector {
	issueFor := forgeStageLabelerFor(cfg, gate)
	prFor := forgePRStageLabelerFor(cfg, gate)
	return func(ref stageengine.Ref) stagelabels.Labeler {
		if ref.IsDefaultSource() {
			return nil
		}
		resolve := issueFor
		if ref.Kind == stagelabels.PRItem {
			resolve = prFor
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
// through 100 merge-queue) to the forge change requests the enumeration
// saw, from the facts the hive already holds: the CI status the
// enumeration read, the reviewer's recorded verdicts, and the
// merge-eligible list the sweep published. The label is what the HAM
// renders; the GitHub client's PR stage machinery does not run on a
// forge-only hive (#25723), so without this every forge PR sits at stage 0
// forever. A PR advances as its facts settle (verdicts, CI, admission) and
// walks back when a fact it rested on changes for good (a new head owes CI
// and verdicts again, CI turns red), the hops the transition table allows;
// a snapshot gap (unreadable verdicts, no CI status yet, an eligible list
// not republished) never reads as a regression.
func syncForgePRStages(ctx context.Context, cfg *config.Config, result *github.ActionableResult, gate *writeback.Gate, logger *slog.Logger) {
	if result == nil || cfg == nil || gate == nil || !cfg.Governor.Labels.Stage.IsEnabled() {
		return
	}
	if !cfg.AllReposOffGitHub() && !hiveMixesForges(cfg) {
		return
	}
	// shadow is the operator's dry run: the issue pass honours it through
	// the reconciler, and this pass writes through the stage writer
	// directly, so it must honour it here.
	if stageEngineConfiguredMode(cfg) == stageengine.ModeShadow {
		return
	}
	verdicts, err := review.LoadArtifact("")
	// An absent file is a settled "no verdicts"; an unreadable one is a gap,
	// so the pass may advance on it but must not walk a PR back.
	verdictsKnown := err == nil || errors.Is(err, os.ErrNotExist)
	if !verdictsKnown {
		logger.Warn("forge PR stages: review verdicts unreadable; no PR advances past CI this cycle", "error", err)
	}
	writer := github.NewForgeStageWriter(forgeStageSelector(cfg, gate))
	writes := 0
	// Only Items: a PR in Held is parked (hold labels, needs-decision), and
	// this projection has no parked rung, so labelling it 050-100 would
	// misdescribe who must act.
	for _, pr := range result.PRs.Items {
		if !forgePRStageEligible(cfg, pr.Repo) {
			continue
		}
		if stage, ok := forgePRAdvancement(verdicts, verdictsKnown, pr); ok {
			writes += forgePRStageEnforce(ctx, writer, cfg, pr, stage, logger)
		}
	}
	if writes > 0 {
		logger.Info("forge PR stages: labels applied", "writes", writes)
	}
}

// forgePRStageEligible reports whether this pass may stage a PR of repo: it
// must live on a forge whose adapter labels change requests (Forgejo). A
// GitHub PR on a mixed hive belongs to the client's own stage engine, and a
// Gitea or GitLab PR has no change-request labeler, so those are skipped up
// front rather than failing (and warning) per PR per cycle.
func forgePRStageEligible(cfg *config.Config, repo string) bool {
	return !cfg.RepoOnGitHub(repo) && cfg.ForgeKindForRepo(repo) == config.ForgeForgejo && !cfg.IsRepoPaused(repo)
}

// forgePRAdvancement reports the rung the pass would move a change request
// to, and whether it should move at all: the facts are keyed by repo,
// number and head SHA the way the merge relay keys eligibility, so a PR
// never inherits another repo's or another head's review. A forward move is
// always taken. A backward one is taken only when the facts are settled: a
// new head (no verdict for it, CI owed again) or red CI is a permanent
// change the transition table walks back on, but unreadable verdicts, a CI
// status the forge has not reported yet, or a merge-eligible list read
// before the sweep republished it are snapshot gaps, and those leave the
// label alone.
func forgePRAdvancement(verdicts review.Artifact, verdictsKnown bool, pr github.PullRequest) (stagelabels.Stage, bool) {
	// Red CI is 070 only for a PR the hive itself authored; a person's PR
	// is 071 (the person must act), the split the GitHub derivation makes.
	kind := authorkind.Human
	if pr.AppAuthored {
		kind = authorkind.Hive
	}
	stage := forgePRStage(
		mergeTargetEligible(pr.Repo, pr.Number, pr.HeadSHA),
		forgePRReviewVerdict(verdicts, pr.Repo, pr.Number, pr.HeadSHA),
		pr.CIStatus,
		stagelabels.FixingStageFor(pr.AppAuthored, kind),
	)
	cur := stagelabels.Current(pr.Labels)
	switch {
	case cur == stage:
		return stage, false
	case cur.Before(stage):
		return stage, true
	}
	// Backward: only from a rung of this ladder, on settled facts.
	if !verdictsKnown || strings.TrimSpace(pr.CIStatus) == "" || cur.Before(stagelabels.ReviewPending) || stagelabels.MergeQueue.Before(cur) {
		return stage, false
	}
	// A CI re-run on an unchanged head reads "pending" while the verdict
	// still stands: that is a transient CI snapshot, not a settled fact, so
	// an admitted PR is not walked back to Reviewed and forward again. A new
	// head has no verdict, so it still walks back to review-pending.
	if stage == stagelabels.Reviewed && strings.EqualFold(strings.TrimSpace(pr.CIStatus), "pending") {
		return stage, false
	}
	// Leaving the merge queue for admission is the eligible list's gap
	// shape; it only walks back further (red CI, a new head).
	if cur == stagelabels.MergeQueue && stage == stagelabels.AwaitingMergeAdmission {
		return stage, false
	}
	return stage, true
}

// forgePRStageEnforce lands the stage label through the shared stage
// writer (ADR-0025: every stage label goes through Apply, never a direct
// Enforce), which re-reads the PR through the change-request labeler the
// selector resolves, drops the stage label it carries and lands the new
// one in its place. The write-back gate's refusal comes back as a
// suppressed outcome, not an error. Failures are logged, not swallowed: a
// persistent one (missing forge credentials, an adapter that cannot
// label) must be distinguishable from no work to do. A change request the
// fresh read reports as closed or merged joins the quiet cases — there is
// no open ladder to place it on, and the next enumeration no longer lists
// it — so it is skipped, not warned about on every cycle the snapshot
// still carries it (hivecommons/hive#28032).
func forgePRStageEnforce(ctx context.Context, writer stageengine.StageWriter, cfg *config.Config, pr github.PullRequest, stage stagelabels.Stage, logger *slog.Logger) int {
	owner, name, ok := strings.Cut(pr.Repo, "/")
	if !ok {
		owner, name = cfg.Project.Org, pr.Repo
	}
	ref := stageengine.Ref{Source: cfg.ForgeKindForRepo(pr.Repo), Owner: owner, Repo: name, Number: pr.Number, Kind: stagelabels.PRItem}
	// Plan removes every owned label the Desired does not name, so carry the
	// tier and the health marker the PR already has over: a stage write
	// moves the stage and nothing else.
	want := stagelabels.Desired{Stage: stage, Role: stagelabels.RoleOf(pr.Labels), Stalled: slices.Contains(pr.Labels, stagelabels.StalledLabel)}
	out, err := writer.Apply(ctx, ref, pr.Labels, want)
	if err != nil {
		if errors.Is(err, forge.ErrChangeRequestNotOpen) {
			logger.Debug("forge PR stages: change request no longer open; nothing to stage",
				"repo", pr.Repo, "number", pr.Number, "error", err)
			return 0
		}
		logger.Warn("forge PR stages: label not applied", "repo", pr.Repo, "number", pr.Number, "error", err)
		return 0
	}
	if out.Suppressed || len(out.Added)+len(out.Removed) == 0 {
		return 0
	}
	return 1
}

// The reviewer's standing for one change request, as forgePRReviewVerdict
// reports it.
const (
	// forgePRVerdictApproved: the latest recorded verdict for exactly this
	// repo, number and head is approve.
	forgePRVerdictApproved = "approved"
	// forgePRVerdictAdmitted: that approve also says the reviewer deems the
	// change request merge eligible.
	forgePRVerdictAdmitted = "admitted"
)

// forgePRStage is the rung the pass projects for a forge change request
// from the facts the hive holds. A pure function so the mapping is pinned
// by TestForgePRStageLabel.
func forgePRStage(eligible bool, verdict string, ciState string, fixing stagelabels.Stage) stagelabels.Stage {
	switch {
	case eligible:
		return stagelabels.MergeQueue
	case verdict == forgePRVerdictAdmitted && ciState == "success":
		return stagelabels.AwaitingMergeAdmission
	case ciState == "failure":
		return fixing
	case verdict != "":
		return stagelabels.Reviewed
	default:
		return stagelabels.ReviewPending
	}
}

// forgePRReviewVerdict reports the reviewer's standing for exactly this
// change request: forgePRVerdictApproved when the latest verdict recorded
// for its repo, number and head SHA is approve, forgePRVerdictAdmitted
// when that verdict also says merge eligible, and "" otherwise (no verdict
// for this head, or a stricter one). Repo forms are compared by
// sameForgeRepo: owner and name when both sides are qualified, the bare
// name when either side is bare (as mergeTargetEligible does).
func forgePRReviewVerdict(a review.Artifact, repo string, number int, headSHA string) string {
	wantSHA := strings.TrimSpace(headSHA)
	if wantSHA == "" {
		// An unobserved head must not match a blank-head entry: no verdict
		// was ever recorded for a head nobody saw.
		return ""
	}
	var match review.Aggregate
	found := false
	for _, item := range a.Items {
		if item.Number != number || !sameForgeRepo(item.Repo, repo) || !review.SameHeadSHA(item.HeadSHA, wantSHA) {
			continue
		}
		if !found || item.RecordedAt.After(match.RecordedAt) {
			match, found = item, true
		}
	}
	if !found || match.Verdict != review.VerdictApprove {
		return ""
	}
	if match.MergeEligible {
		return forgePRVerdictAdmitted
	}
	return forgePRVerdictApproved
}

// sameForgeRepo compares two repo names: fully qualified on both sides it
// must match on owner too, so two orgs' same-named repos never share a
// verdict; a bare side falls back to the bare-name match the rest of the
// hive uses.
func sameForgeRepo(a, b string) bool {
	if strings.Contains(a, "/") && strings.Contains(b, "/") {
		return strings.EqualFold(a, b)
	}
	return bareRepoName(a) == bareRepoName(b)
}

// forgePRStageLabelerFor resolves the labeler one PR stage write is
// enforced through: the change-request labeler of the repo's forge, with
// the write-back gate deciding per write on the fresh read's facts. The
// issue labeler must not be used here — its contract rejects change
// requests, and on GitLab issue and merge-request numbers are separate
// namespaces — so a forge without ChangeRequestStageLabels (GitLab and Gitea today) is an error the caller
// logs and skips, never a silent fallback onto the issue path.
func forgePRStageLabelerFor(cfg *config.Config, gate *writeback.Gate) func(stageengine.Ref) (stagelabels.Labeler, error) {
	return func(ref stageengine.Ref) (stagelabels.Labeler, error) {
		if gate == nil {
			return nil, fmt.Errorf("forge PR stages: no write-back gate")
		}
		repo := ref.FullRepo()
		if ref.Kind != stagelabels.PRItem || !cfg.IsManagedRepo(repo) || cfg.IsRepoPaused(repo) || ref.Source != cfg.ForgeKindForRepo(repo) {
			return nil, fmt.Errorf("forge PR stages: not an active change request on %s: %s", ref.Source, ref)
		}
		f, err := nonGitHubForgeForRepo(cfg, repo)
		if err != nil {
			return nil, err
		}
		w, ok := f.(forge.ChangeRequestStageLabels)
		if !ok {
			return nil, fmt.Errorf("forge %s cannot label change requests", ref.Source)
		}
		return w.OpenChangeRequestLabeler(func(pf forge.PullFacts) error {
			if pf.CreatedAt.IsZero() {
				return fmt.Errorf("missing creation time for write-back backfill check on %s#%d", repo, pf.Number)
			}
			item := writeback.Item{Number: pf.Number, IsPR: true, Author: pf.Author, Labels: pf.Labels, CreatedAt: pf.CreatedAt}
			d := gate.AllowedPreview(repo, item, writeback.KindStageLabel, "reconcile change request stage labels")
			if !d.Allowed {
				return fmt.Errorf("%w: %s", writeback.ErrSuppressed, d.Reason)
			}
			return nil
		}), nil
	}
}

// forgeStageGate returns the write-back gate the stage writers consult,
// or nil when boot has not bound one yet.
func forgeStageGate() *writeback.Gate {
	forgeIssueStages.Lock()
	defer forgeIssueStages.Unlock()
	return forgeIssueStages.gate
}
