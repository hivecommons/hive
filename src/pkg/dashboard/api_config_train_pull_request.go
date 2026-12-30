package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// The train_pull_request part of the auto-merge settings API
// (hivecommons/hive#26688): the seven auto_merge.train_pull_request.* keys,
// read and written like the merge train stack's in api_config_automerge.go.
// The merge engine reads the live config on every pass, so a saved change
// applies without a restart.

// trainPullRequestPatch is the train_pull_request part of an auto-merge PUT.
// Every field is nilable, so an absent key leaves that setting untouched.
// Repos and Bases are the FULL desired allow-lists; an empty (non-nil) list
// clears the restriction. ProofTTL and CheckEvery are Go durations; an empty
// string goes back to the default.
type trainPullRequestPatch struct {
	Enabled         *bool    `json:"enabled"`
	Repos           []string `json:"repos"`
	Bases           []string `json:"bases"`
	BatchSize       *int     `json:"batch_size"`
	MaxBuilds       *int     `json:"max_builds"`
	ProofTTL        *string  `json:"proof_ttl"`
	CheckEvery      *string  `json:"check_every"`
	MemberWait      *string  `json:"member_wait"`
	PartnerWait     *string  `json:"partner_wait"`
	OnlyWhenFaster  *bool    `json:"only_when_faster"`
	SingleMergeTime *string  `json:"single_merge_time"`
	MinSaving       *string  `json:"min_saving"`
}

// updateTrainPullRequestSettings applies patch to the live settings and
// returns the next value without changing anything. The ranges are the config
// package's own (TrainPullRequestAutoMergeConfig.Validate). queue is the
// native merge queue policy as this same request leaves it. A non-empty msg
// is the 400 to return.
func (s *Server) updateTrainPullRequestSettings(patch *trainPullRequestPatch, queue config.NativeMergeQueueAutoMergeConfig) (next config.TrainPullRequestAutoMergeConfig, msg string) {
	current := s.deps.Config.AutoMerge.TrainPullRequest
	if patch == nil {
		return current, ""
	}
	next = current
	if patch.Enabled != nil {
		next.Enabled = *patch.Enabled
	}
	if patch.OnlyWhenFaster != nil {
		next.OnlyWhenFaster = patch.OnlyWhenFaster
	}
	if patch.BatchSize != nil {
		next.BatchSize = *patch.BatchSize
	}
	if patch.MaxBuilds != nil {
		next.MaxBuilds = *patch.MaxBuilds
	}
	for _, d := range []struct {
		key   string
		value *string
		dst   *time.Duration
	}{
		{"proof_ttl", patch.ProofTTL, &next.ProofTTL},
		{"check_every", patch.CheckEvery, &next.CheckEvery},
		{"member_wait", patch.MemberWait, &next.MemberWait},
		{"partner_wait", patch.PartnerWait, &next.PartnerWait},
		{"single_merge_time", patch.SingleMergeTime, &next.SingleMergeTime},
		{"min_saving", patch.MinSaving, &next.MinSaving},
	} {
		if d.value == nil {
			continue
		}
		text := strings.TrimSpace(*d.value)
		if text == "" {
			*d.dst = 0
			continue
		}
		parsed, err := time.ParseDuration(text)
		if err != nil {
			return current, fmt.Sprintf("train_pull_request.%s must be a duration (for example \"90m\"), or empty for the default", d.key)
		}
		*d.dst = parsed
	}
	if patch.Repos != nil {
		repos, msg := s.autoMergeWatchedRepoList("train_pull_request.repos", patch.Repos)
		if msg != "" {
			return current, msg
		}
		next.Repos = repos
	}
	if patch.Bases != nil {
		bases, msg := s.trainPullRequestBases(patch.Bases)
		if msg != "" {
			return current, msg
		}
		next.Bases = bases
	}
	if err := next.Validate(); err != nil {
		return current, err.Error()
	}
	// Scopes are checked when the request sets them or turns the feature on.
	// Turning it off always stays possible, also with a scope that went stale
	// after it was saved.
	if patch.Repos != nil || patch.Bases != nil || (patch.Enabled != nil && *patch.Enabled) {
		if msg := trainPullRequestScopeProblem(next, queue); msg != "" {
			return current, msg
		}
	}
	return next, ""
}

// trainPullRequestBases validates an allow-list of exact owner/repo#base
// pairs, each in a repository from project.repos, and drops duplicates.
// Repository names ignore case; branch names keep theirs.
func (s *Server) trainPullRequestBases(scopes []string) ([]string, string) {
	const key = "train_pull_request.bases"
	seen := map[string]bool{}
	out := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		repo, base, err := splitMergeScope(scope)
		if err != nil {
			return nil, key + " " + err.Error()
		}
		full, msg := s.autoMergeWatchedRepo(key, repo)
		if msg != "" {
			return nil, msg
		}
		if k := strings.ToLower(full) + "#" + base; !seen[k] {
			seen[k] = true
			out = append(out, full+"#"+base)
		}
	}
	return out, ""
}

// trainPullRequestScopeProblem names a listed scope on which the merge engine
// would never open a train pull request: a base outside the repository
// allow-list, or one the native merge queue serves (the queue always wins).
func trainPullRequestScopeProblem(t config.TrainPullRequestAutoMergeConfig, queue config.NativeMergeQueueAutoMergeConfig) string {
	repos := t.RepoSet()
	queueBases := queue.BaseSet()
	for _, scope := range t.Bases {
		repo, base, _ := strings.Cut(scope, "#")
		if len(repos) > 0 && !repos[strings.ToLower(repo)] {
			return fmt.Sprintf("train_pull_request.bases: %s is in a repository that train_pull_request.repos does not list", scope)
		}
		if queue.EnabledFor(repo) && (queueBases == nil || queueBases[strings.ToLower(repo)+"#"+base]) {
			return fmt.Sprintf("train_pull_request.bases: %s is served by GitHub's native merge queue (native_merge_queue), so a train pull request would never run there; take it out of one of the two settings", scope)
		}
	}
	return ""
}

// autoMergeTrainPullRequestResponse renders auto_merge.train_pull_request
// with the defaults resolved.
func autoMergeTrainPullRequestResponse(t config.TrainPullRequestAutoMergeConfig) map[string]interface{} {
	return map[string]interface{}{
		"enabled":           t.Enabled,
		"repos":             emptyIfNilStrings(t.Repos),
		"bases":             emptyIfNilStrings(t.Bases),
		"batch_size":        t.EffectiveBatchSize(),
		"max_builds":        t.EffectiveMaxBuilds(),
		"proof_ttl":         t.EffectiveProofTTL().String(),
		"check_every":       t.EffectiveCheckEvery().String(),
		"member_wait":       t.EffectiveMemberWait().String(),
		"partner_wait":      t.EffectivePartnerWait().String(),
		"only_when_faster":  t.OpensOnlyWhenFaster(),
		"single_merge_time": t.EffectiveSingleMergeTime().String(),
		"min_saving":        t.EffectiveMinSaving().String(),
	}
}

// changedTrainPullRequestKeys lists the train_pull_request keys whose value in
// effect a save changed, for the audit detail (names only, never values).
func changedTrainPullRequestKeys(prev, next config.TrainPullRequestAutoMergeConfig) []string {
	var changed []string
	for _, k := range []struct {
		name string
		same bool
	}{
		{"enabled", prev.Enabled == next.Enabled},
		{"repos", slices.Equal(prev.Repos, next.Repos)},
		{"bases", slices.Equal(prev.Bases, next.Bases)},
		{"batch_size", prev.EffectiveBatchSize() == next.EffectiveBatchSize()},
		{"max_builds", prev.EffectiveMaxBuilds() == next.EffectiveMaxBuilds()},
		{"proof_ttl", prev.EffectiveProofTTL() == next.EffectiveProofTTL()},
		{"check_every", prev.EffectiveCheckEvery() == next.EffectiveCheckEvery()},
		{"member_wait", prev.EffectiveMemberWait() == next.EffectiveMemberWait()},
		{"partner_wait", prev.EffectivePartnerWait() == next.EffectivePartnerWait()},
		{"only_when_faster", prev.OpensOnlyWhenFaster() == next.OpensOnlyWhenFaster()},
		{"single_merge_time", prev.EffectiveSingleMergeTime() == next.EffectiveSingleMergeTime()},
		{"min_saving", prev.EffectiveMinSaving() == next.EffectiveMinSaving()},
	} {
		if !k.same {
			changed = append(changed, k.name)
		}
	}
	return changed
}

// splitMergeScope splits an exact owner/repo#base pair and checks both parts.
// The error completes a sentence that starts with the setting's name.
func splitMergeScope(scope string) (repo, base string, err error) {
	repo, base, ok := strings.Cut(strings.TrimSpace(scope), "#")
	if !ok || !nativeQueueRepoPattern.MatchString(repo) || !nativeQueueBasePattern.MatchString(base) ||
		strings.Contains(base, "..") || strings.Contains(base, "//") || strings.HasSuffix(base, "/") || strings.HasSuffix(base, ".") {
		return "", "", fmt.Errorf("must contain exact owner/repo#base pairs (no wildcards)")
	}
	for _, part := range strings.Split(base, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return "", "", fmt.Errorf("contains an invalid branch name")
		}
	}
	return repo, base, nil
}
