package main

import (
	"log/slog"
	"sync"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

var allowUnprotectedBaseDeprecatedLogOnce sync.Once

func logDeprecatedAllowUnprotectedBase(cfg *config.Config, logger *slog.Logger) {
	if cfg == nil || len(cfg.AutoMerge.AllowUnprotectedBase) == 0 {
		return
	}
	allowUnprotectedBaseDeprecatedLogOnce.Do(func() {
		if logger != nil {
			logger.Warn("auto_merge.allow_unprotected_base is deprecated and no longer needed; merge requests may target any protected or unprotected branch the GitHub App can write, while the CI-evidence gate still blocks red, pending, or unverified CI")
		}
	})
}

func syncAutoMergePolicyToGitHubClient(cfg *config.Config, ghClient *github.Client) (map[string]bool, bool) {
	if cfg == nil || ghClient == nil {
		return nil, false
	}
	set, ok := cfg.AutoMerge.RequiredCheckSet()
	// The merge-request watcher's pre-merge CI gate (#6173) names required
	// checks that have not reported yet, so it needs the same declared set the
	// sweep gates on. Passing nil clears stale values after config reload.
	ghClient.SetRequiredChecks(set)
	ghClient.SetRequiredChecksForRepo(cfg.AutoMerge.RequiredCheckSetForRepo)
	ghClient.SetMergeRequestAllowUnprotectedBaseRepos(cfg.AutoMerge.AllowUnprotectedBaseSet())
	ghClient.SetMergeRequestNoCIAllowedRepos(cfg.AutoMerge.NoCIOKSet())
	// The merge-request relay refuses PRs touching these paths (#11039).
	ghClient.SetHumanMergePaths(cfg.AutoMerge.HumanMergePaths)
	pinOnly := make(map[string]github.PinOnlySpec)
	for repo := range cfg.AutoMerge.HumanMergePinOnly {
		if ex, enabled := cfg.AutoMerge.HumanMergePinOnlyFor(repo); enabled {
			pinOnly[repo] = github.PinOnlySpec{Enabled: true, Paths: ex.Paths, Kinds: ex.Kinds, TrustedAuthors: ex.TrustedAuthors}
		}
	}
	ghClient.SetHumanMergePinOnly(pinOnly)
	ghClient.SetAutoMergeMinHeadAge(cfg.AutoMerge.EffectiveMinHeadAge())
	ghClient.SetQueueAwareBaseSync(cfg.AutoMerge.EffectiveQueueAwareBaseSync(), cfg.AutoMerge.NativeMergeQueue.EffectiveProbeTTL())
	ghClient.SetCIRerunRequestEnabled(cfg.AutoMerge.CIRerun.RequestsWorkflow())
	return set, ok
}
