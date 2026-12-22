package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/effects"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/forgesweep"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// forgejoSweepInterval is how often the Forgejo automerge and close-on-merge
// sweeps run.
const forgejoSweepInterval = 2 * time.Minute

// forgejoHoldLabel is the forge-neutral hold gate (forge.SetHold).
const forgejoHoldLabel = "hold"

// newForgejoSweepAPI builds the Forgejo client a sweep uses. It is a variable
// so tests can substitute a fake.
var newForgejoSweepAPI = forge.NewForgejoSweepAPI

// forgejoSweepDeps are the process-wide pieces every pass shares.
type forgejoSweepDeps struct {
	// Mutation is the boundary merges and comments go through.
	Mutation effects.Boundary
	// OnMerged records a sweep merge as the pr_merged audit event the merged
	// ledger and the dashboard's merge feed observe; the GitHub merge paths
	// write the same event (client.RecordPRMergedAudit). Nil skips it.
	OnMerged func(repo string, number int, method, sha string)
	// Gate is the unsolicited write-back gate; nil allows.
	Gate   *writeback.Gate
	Logger *slog.Logger
}

// forgejoSweepAPIForRepo returns the Forgejo client for repo, refusing when
// the forgejo token would go to another host (CheckForgeTokenHost) or no
// token is configured: both sweeps write.
func forgejoSweepAPIForRepo(cfg *config.Config, repo string) (forge.SweepAPI, error) {
	if cfg.ForgeKindForRepo(repo) != config.ForgeForgejo {
		return nil, fmt.Errorf("repo %q is not on forgejo", repo)
	}
	if err := cfg.CheckForgeTokenHost(repo); err != nil {
		return nil, err
	}
	token, source, err := forgejoRESTToken(cfg)
	if err != nil {
		return nil, fmt.Errorf("forgejo token: %w", err)
	}
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("%s is empty", source)
	}
	return newForgejoSweepAPI(token, forge.Options{
		BaseURL: cfg.ForgeURLForRepo(repo),
		Org:     cfg.Project.Org,
		Login:   cfg.Forgejo.Login,
	})
}

// forgejoSweeperFor builds one pass's sweeper from cfg. Only repos whose kind
// has the sweeps (config.ForgeSweepsFor) are included; GitLab repos get their
// own sweeper (gitLabSweeperFor), Gitea repos none, and GitHub repos keep the
// GitHub sweeps.
func forgejoSweeperFor(cfg *config.Config, deps forgejoSweepDeps) *forgesweep.Sweeper {
	if cfg == nil {
		return nil
	}
	repos := cfg.ForgejoSweepRepos()
	if len(repos) == 0 {
		return nil
	}
	var contributorLogins []string
	if in := cfg.Forgejo.Integration; in != nil {
		if shared := strings.TrimSpace(in.ContributorLogin); shared != "" {
			contributorLogins = append(contributorLogins, shared)
		}
		// A per-contributor Forgejo user identifies one person for claims and
		// assignment (#21125), but it is still a relay account here: its
		// automerge label, approval or authored PR is never a release or
		// close-on-merge trust, exactly like the shared user (#20827).
		contributorLogins = append(contributorLogins, in.ContributorIdentityLogins()...)
	}
	s := &forgesweep.Sweeper{
		ContributorLogins: contributorLogins,
		Repos:             repos,
		Org:               cfg.Project.Org,
		OnMerged:          deps.OnMerged,
		API:               func(repo string) (forge.SweepAPI, error) { return forgejoSweepAPIForRepo(cfg, repo) },
		AutoMergeEnabled:  cfg.RepoAutoMergeEnabled,
		AutoMergeLabel:    cfg.Governor.Labels.AutoMerge,
		BlockingLabels:    forgeSweepBlockingLabels(cfg),
		MaxMerges:         cfg.AutoMerge.MaxMerges,
		Mutation:          deps.Mutation,
		Logger:            deps.Logger,
		// The recorded review verdict is the queue pass's approval
		// evidence: an approving aggregate the swarm wrote releases the
		// automerge label on a forge where no DCO bot or queue action
		// applies it (#25939). GitLab's sweeper installs no resolver, so
		// its queue stays human-driven.
		Verdict: forgeQueueVerdictFunc(),
	}
	s.Gate = forgeSweepGate(cfg, deps.Gate)
	return s
}

// forgeSweepBlockingLabels are the labels that keep a pull request from
// merging in a forge sweep (Forgejo and GitLab alike).
func forgeSweepBlockingLabels(cfg *config.Config) []string {
	blocking := []string{forgejoHoldLabel, github.CanonicalHiveHoldLabel(cfg.HiveID), cfg.Sentinel.LabelOrDefault(), cfg.Governor.Labels.DecisionNeededLabelOrDefault()}
	// The hive gate labels block as on GitHub (github.IsHiveGateLabel): the
	// PR relay holds every PR it opens with ready-for-review, and a person
	// releases it by removing the label (#19912) — or an approving verdict
	// does (forge_verdict_gate_release.go, #25938). The defaults stay in the
	// list after a rename, so a label applied under the old name still holds.
	// The configured names are read from cfg too: on a forge-only hive no
	// GitHub client installs them into pkg/github.
	blocking = append(blocking, github.HiveGateLabels()...)
	blocking = append(blocking, cfg.Governor.Labels.ReadyForReviewLabelOrDefault())
	blocking = append(blocking, github.DefaultReadyForReviewLabel, github.DefaultDecisionNeededLabel)
	return append(blocking, cfg.Governor.Labels.Exempt...)
}

// forgeSweepGate adapts the write-back gate to a forge sweeper; a nil gate
// leaves the sweeper's Gate nil (allow).
func forgeSweepGate(cfg *config.Config, gate *writeback.Gate) func(repo string, item writeback.Item, kind writeback.Kind, preview string) writeback.Decision {
	if gate == nil {
		return nil
	}
	return func(repo string, item writeback.Item, kind writeback.Kind, preview string) writeback.Decision {
		full, _ := config.NormalizeRepoForOrg(cfg.Project.Org, repo)
		return gate.AllowedPreview(full, item, kind, preview)
	}
}

// runForgejoSweepPass runs one automerge pass and, when issues.close_on_merge
// is on, one close-on-merge pass over the Forgejo repos. The queue pass
// (QueueApproved) runs first, so a change request whose recorded verdict
// approves its head is labelled for the automerge sweep of the same pass.
func runForgejoSweepPass(ctx context.Context, cfg *config.Config, deps forgejoSweepDeps) (merges []forgesweep.MergeOutcome, closes []forgesweep.CloseOutcome) {
	s := forgejoSweeperFor(cfg, deps)
	if s == nil {
		return nil, nil
	}
	if config.ForgeSweepsFor(config.ForgeForgejo).AutoMerge {
		s.QueueApproved(ctx)
		merges = s.AutoMerge(ctx)
	}
	if config.ForgeSweepsFor(config.ForgeForgejo).CloseOnMerge && cfg.Issues.CloseOnMergeEnabled() {
		closes = s.CloseOnMerge(ctx)
	}
	return merges, closes
}

// forgeQueueVerdictFunc is the forge queue pass's view of the recorded
// review verdict: the same durable review-verdicts.json every merge gate
// reads, resolved through the self-satisfy resolver's selection rules (the
// newest aggregate for the head, an approve never winning over a withholding
// one), so a verdict that arrived through the external route reaches this
// decision exactly as a resident verdict does. The body digest is
// deliberately empty — the sweep's list payload carries no reliable body,
// and the resolver then returns the newest same-head aggregate, substituting
// a withholding one when the newest approves while another withholds. A
// unanimous set of unidentified same-head approves is therefore trusted, which
// is safe because every candidate judged the exact head and the queue pass
// re-checks that head (and refuses a verdict naming none) before it labels.
func forgeQueueVerdictFunc() func(string, int, string) (forgesweep.QueueVerdict, bool) {
	return func(repo string, number int, head string) (forgesweep.QueueVerdict, bool) {
		artifact, err := loadSelfSatisfyVerdictArtifact(time.Now())
		if err != nil {
			return forgesweep.QueueVerdict{}, false
		}
		v, ok := selfSatisfyVerdictFor(artifact, repo, number, head, "")
		if !ok {
			return forgesweep.QueueVerdict{}, false
		}
		return forgesweep.QueueVerdict{Approved: v.Approved, Verdict: v.Verdict, HeadSHA: v.HeadSHA}, true
	}
}

// startForgejoSweeps runs the Forgejo sweeps, then the GitLab ones
// (runGitLabSweepPass), every interval until ctx ends. cfgFn is read on every
// pass so a reload takes effect without a restart. A hive with no Forgejo or
// GitLab repo does no work on a pass. The returned channel
// closes once the loop has exited.
func startForgejoSweeps(ctx context.Context, cfgFn func() *config.Config, deps forgejoSweepDeps, interval time.Duration) <-chan struct{} {
	done := make(chan struct{})
	if interval <= 0 {
		interval = forgejoSweepInterval
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cfg := cfgFn()
				if _, _, err := safeForgejoSweepPass(ctx, cfg, deps); err != nil && deps.Logger != nil {
					deps.Logger.Error("forgejo sweeps: pass panicked", "error", err)
				}
				if _, _, err := safeGitLabSweepPass(ctx, cfg, deps); err != nil && deps.Logger != nil {
					deps.Logger.Error("gitlab sweeps: pass panicked", "error", err)
				}
			}
		}
	}()
	return done
}

// safeForgejoSweepPass is runForgejoSweepPass with a panic turned into an
// error, so one bad pass never ends the loop.
func safeForgejoSweepPass(ctx context.Context, cfg *config.Config, deps forgejoSweepDeps) (merges []forgesweep.MergeOutcome, closes []forgesweep.CloseOutcome, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errors.New(fmt.Sprint(r))
		}
	}()
	merges, closes = runForgejoSweepPass(ctx, cfg, deps)
	return merges, closes, nil
}
