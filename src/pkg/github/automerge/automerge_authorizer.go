package automerge

import (
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// NewMergerAuthorizer resolves a GitHub login against the hive's
// authorized-users allowlist and reports whether it holds at least
// config.RoleMerger — the same bar requireMergerOrOwnerRole enforces on the
// dashboard queue endpoint (audit F3).
//
// Fails CLOSED: a nil config or a login absent from the allowlist is NOT
// trusted, so an unclassifiable actor can never merge. cfg is read on every
// call so a config reload that grants or revokes the merger tier takes effect
// without a restart.
//
// The constructor lives here, next to the MergerAuthorizer interface it
// builds, so every consumer of the bar shares one assembly instead of
// re-deriving it from pkg/config primitives (hivecommons/hive#28369).
func NewMergerAuthorizer(cfg *config.Config) MergerAuthorizer {
	return func(login string) bool {
		if cfg == nil || strings.TrimSpace(login) == "" {
			return false
		}
		role, ok := cfg.Dashboard.AuthorizedRole(login)
		if !ok {
			return false
		}
		return config.RoleAtLeast(role, config.RoleMerger)
	}
}

// NewTrustedAuthorizer resolves a GitHub login against the hive's
// authorized-users allowlist at the caller's required role, returning the
// matched role for audit comments. Fails CLOSED: a nil config, a login absent
// from the allowlist, or a role below requireRole is NOT trusted. cfg is read
// on every call so a config reload takes effect without a restart.
func NewTrustedAuthorizer(cfg *config.Config) TrustedAuthorizer {
	return func(login, requireRole string) TrustedAuthorDecision {
		if cfg == nil || strings.TrimSpace(login) == "" {
			return TrustedAuthorDecision{}
		}
		role, ok := cfg.Dashboard.AuthorizedRole(login)
		if !ok || !config.RoleAtLeast(role, requireRole) {
			return TrustedAuthorDecision{}
		}
		return TrustedAuthorDecision{Allowed: true, Role: role}
	}
}
