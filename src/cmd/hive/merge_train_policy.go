package main

import (
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github/automerge"
)

// mergeTrainPolicyFrom reads auto_merge.merge_train.* for the sweeps.
func mergeTrainPolicyFrom(cfg *config.Config) automerge.MergeTrainPolicy {
	if cfg == nil {
		return automerge.DefaultMergeTrainPolicy
	}
	train := cfg.AutoMerge.MergeTrain
	return automerge.MergeTrainPolicy{
		Enabled:                    train.IsEnabled(),
		MaxRebaseAttempts:          train.EffectiveMaxRebaseAttempts(),
		FrontGreenWithin:           train.EffectiveFrontGreenWithin(),
		MaxConcurrentRefreshes:     train.EffectiveMaxConcurrentRefreshes(),
		RefreshedSeatWindow:        train.EffectiveRefreshedSeatWindow(),
		SkipDisjointRefresh:        train.SkipDisjointRefreshEnabled(),
		SkipDisjointMaxBaseCommits: train.EffectiveSkipDisjointMaxBaseCommits(),
		FrontMaxPasses:             train.EffectiveFrontMaxPasses(),
		Handout:                    mergeTrainHandoutPolicy(cfg),
		Stack:                      &mergeTrainStackSource{cfg: train.Stack},
	}
}

// mergeTrainStackSource resolves auto_merge.merge_train.stack per repository.
type mergeTrainStackSource struct{ cfg config.MergeTrainStackConfig }

func (s *mergeTrainStackSource) MergeTrainStack(repo string) automerge.MergeTrainStackPolicy {
	stack := s.cfg
	entry, ok := stack.Find(repo)
	if !ok {
		return automerge.MergeTrainStackPolicy{}
	}
	return automerge.MergeTrainStackPolicy{
		Enabled:        true,
		RequiredChecks: entry.RequiredChecks,
		Depth:          stack.EffectiveDepth(entry),
		MaxPerRepo:     stack.EffectiveMaxPerRepo(),
		RerunFailed:    stack.RerunFailed,
		ProofTimeout:   stack.EffectiveProofTimeout(),
		CheckEvery:     stack.EffectiveCheckEvery(),
	}
}
