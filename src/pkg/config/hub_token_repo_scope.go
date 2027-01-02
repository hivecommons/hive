package config

import (
	"fmt"
	"slices"
	"strings"
)

// Per-task push-token repository-scope modes (hivecommons/hive#29468
// follow-on). The default keeps the C4 single-repo contract; the other two
// are explicit, audited widenings an operator opts into.
const (
	// TokenRepoScopeTask is the default: one repository per token — the
	// task's own, or its declared fix repository.
	TokenRepoScopeTask = "task"
	// TokenRepoScopeTaskAndFixRepo mints for the issue's repository and the
	// declared fix repository together.
	TokenRepoScopeTaskAndFixRepo = "task_and_fix_repo" // #nosec G101 -- configuration mode label, not a credential
	// TokenRepoScopeAllManaged mints for every GitHub repository in the
	// hive's contribution-eligible managed set, intersected with the
	// relay's acknowledged repository scope (repo_scope_v1, #12805) — a
	// narrowed relay is never handed more than it acknowledged, plus
	// always the task's own repository. Temporary operator-selected
	// test mode: it re-widens what C4 narrowed, so it must not outlive the
	// "Fix repository:" declaration rollout.
	TokenRepoScopeAllManaged = "all_managed"

	DefaultTokenRepoScope = TokenRepoScopeTask
)

// TokenRepoScopes are the accepted values of hub.contribute_token_repo_scope,
// in order.
var TokenRepoScopes = []string{TokenRepoScopeTask, TokenRepoScopeTaskAndFixRepo, TokenRepoScopeAllManaged}

// TokenRepoScopeMode resolves hub.contribute_token_repo_scope: trimmed and
// lower-cased; empty or unknown is task (the C4 default). Unknown values are
// ALSO refused at load and by the settings editor, so this fallback only
// covers a hub whose config predates the key.
func (h HubConfig) TokenRepoScopeMode() string {
	if v := strings.ToLower(strings.TrimSpace(h.ContributeTokenRepoScope)); slices.Contains(TokenRepoScopes, v) {
		return v
	}
	return DefaultTokenRepoScope
}

// ValidateTokenRepoScope refuses a hub.contribute_token_repo_scope that is
// neither empty nor one of TokenRepoScopes. It is the single shape rule
// shared by Config.Validate (boot and reload) and ValidateHubSettings (the
// settings editor), so the two can never disagree about what the key accepts.
func (h HubConfig) ValidateTokenRepoScope() error {
	if v := strings.ToLower(strings.TrimSpace(h.ContributeTokenRepoScope)); v != "" && !slices.Contains(TokenRepoScopes, v) {
		return fmt.Errorf("hub.contribute_token_repo_scope must be one of %s", strings.Join(TokenRepoScopes, ", "))
	}
	return nil
}
