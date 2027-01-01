package main

import (
	"log/slog"
	"sync"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	wfstore "github.com/hivecommons/hive/pkg/workflowmodel/store"
)

// Review-perspective resolution (#28661): which perspectives a repository is
// reviewed with is its bound workflow's choice, falling back to the hive's own
// review.perspectives setting. These helpers live in their own file because
// main_sweeps.go is pinned by the file-size ratchet and may not grow.

// reviewPerspectiveSet resolves the hive's configured review perspectives: the
// set linked from review.perspectives_source when one has resolved, otherwise
// the inline review.perspectives (ReviewConfig.EffectivePerspectives).
//
// A bad configuration falls back to the built-in set and says so, rather than
// disabling review. Silently reviewing nothing would look identical to a healthy
// hive with an empty queue; reviewing with the defaults while logging the error
// keeps coverage up and makes the mistake findable.
func reviewPerspectiveSet(cfg *config.Config, logger *slog.Logger) review.PerspectiveSet {
	if cfg == nil {
		return review.PerspectiveSet{}
	}
	set, err := review.NewPerspectiveSet(cfg.Review.EffectivePerspectives())
	if err != nil {
		if logger != nil {
			logger.Warn("review.perspectives is invalid; reviewing with the built-in set until it is fixed",
				"error", err)
		}
		set = review.PerspectiveSet{}
	}
	// plan_match (#8317) is a separate switch from the selection so turning
	// it on never requires spelling out the whole set. Applied on the
	// fallback path too: a typo elsewhere in the selection must not silently
	// turn plan matching off.
	if cfg.Review.PlanMatch.Enabled {
		set = set.WithPlanMatch()
	}
	// final_review (#21582) is applied last, on the fallback path too: it is
	// a merge gate, and a typo elsewhere must not quietly lift it.
	if cfg.Review.FinalReview.Enabled {
		set = set.WithFinalReview()
	}
	return set
}

// reviewPerspectiveSetForRepo resolves the review perspectives for each
// repository from its bound workflow (#28661). Repositories on hive-default,
// unbound repositories, and workflows with an empty perspective list use the
// hive's own review.perspectives setting.
func reviewPerspectiveSetForRepo(cfg *config.Config, logger *slog.Logger) func(repo string) review.PerspectiveSet {
	base := reviewPerspectiveSet(cfg, logger)
	if cfg == nil || !cfg.Workflow.IsEnabled() {
		return func(string) review.PerspectiveSet { return base }
	}
	st := wfstore.Open(wfstore.Root(cfg.Data.WorkflowsDir))
	var warned sync.Map
	return func(repo string) review.PerspectiveSet {
		full := fullRepoName(repo, cfg.Project.Org)
		b, ok := cfg.WorkflowBindingFor(full)
		if !ok || wfstore.IsBuiltin(b.Name) {
			return base
		}
		p, err := st.Profile(b.Name, b.Version)
		if err != nil {
			if _, dup := warned.LoadOrStore(b.Key()+"|"+full, true); !dup && logger != nil {
				logger.Warn("workflow binding unusable; falling back to hive review.perspectives",
					"repo", full, "workflow", b.Key(), "error", err)
			}
			return base
		}
		return reviewPerspectiveSetForProfile(p, base, cfg, logger, &warned, full)
	}
}

// reviewPerspectiveSetForProfile resolves one workflow's declared perspectives
// against the perspective rules, layering the plan_match and final_review
// switches on top exactly as the hive-wide setting does. An invalid list falls
// back to the hive setting and warns once per workflow, version and repository,
// rather than disabling review for that repository.
func reviewPerspectiveSetForProfile(p *workflowmodel.Profile, base review.PerspectiveSet, cfg *config.Config, logger *slog.Logger, warned *sync.Map, repo string) review.PerspectiveSet {
	// The built-in workflow is recognised by its BuiltIn flag, never by
	// name: non-test code outside pkg/workflowmodel must not ask for
	// hivedefault.Name (TestNoCodeAsksForHiveDefaultName, #28655).
	if p == nil || p.BuiltIn {
		return base
	}
	names, focus, ok := p.ReviewPerspectives()
	if !ok {
		return base
	}
	set, err := review.NewPerspectiveSet(names, focus)
	if err != nil {
		if warned != nil {
			if _, dup := warned.LoadOrStore(p.Name+"@"+p.Version+"|"+repo, true); !dup && logger != nil {
				logger.Warn("workflow review.perspectives is invalid; falling back to hive setting",
					"repo", repo, "workflow", p.Name+"@"+p.Version, "error", err)
			}
		}
		return base
	}
	if cfg != nil && cfg.Review.PlanMatch.Enabled {
		set = set.WithPlanMatch()
	}
	if cfg != nil && cfg.Review.FinalReview.Enabled {
		set = set.WithFinalReview()
	}
	return set
}
