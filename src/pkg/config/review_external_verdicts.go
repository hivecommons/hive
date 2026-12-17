package config

import (
	"fmt"
	"strings"
)

// External review verdicts (hivecommons/hive: a ClankeR on an operator's
// laptop delivering a review verdict to the hive).
//
// The review swarm's per-PR perspective counter ("Review n/5") advances only
// when a verdict reaches review.Collect. A reviewer outside the hive could
// post a GitHub comment but had no way to record the verdict, so the counter
// stayed at zero. This block is the server-side grant for that route: it is
// empty and disabled by default, and naming a login authorises exactly that
// login to submit review verdicts for this hive.
//
// The shape deliberately mirrors the ClankeR role grant vocabulary
// (hub.clanker_agent_grants): one explicit login, one role, exact match on
// both. It stays a separate block because the verdict route is a narrower
// power than running a hive agent, and because it must remain fail-closed
// even when no contributor profile exists for the login.

// ExternalVerdictRoleReviewer is the only role an external verdict grant may
// name. A verdict is a reviewer artifact; no other role confers it.
const ExternalVerdictRoleReviewer = "reviewer"

// ExternalVerdictGrant grants one GitHub login the reviewer role for the
// external verdict route. Login is matched case-insensitively; Role must be
// exactly reviewer.
type ExternalVerdictGrant struct {
	Login string `yaml:"login" json:"login"`
	Role  string `yaml:"role" json:"role"`
}

// ExternalVerdictsConfig is review.external_verdicts.
type ExternalVerdictsConfig struct {
	// Enabled turns the route on. False (the zero value) refuses every
	// external verdict, whatever grants are listed.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Grants names the identities allowed to submit a verdict. An empty list
	// with Enabled true still admits nobody: the role must be granted, not
	// merely switched on.
	Grants []ExternalVerdictGrant `yaml:"grants,omitempty" json:"grants,omitempty"`
}

// IsZero lets yaml omitempty drop the block while it is disabled and empty,
// so the zero value serialises exactly as it loads: off.
func (c ExternalVerdictsConfig) IsZero() bool {
	return !c.Enabled && len(c.Grants) == 0
}

func normalizeExternalVerdictLogin(login string) string {
	return strings.ToLower(strings.TrimSpace(login))
}

func normalizeExternalVerdictRole(role string) string {
	return strings.ToLower(strings.TrimSpace(role))
}

// Allowed reports whether login holds the reviewer role under this grant.
// It fails closed on every unknown: no login, the feature off, an empty
// grant list, a grant for another role, or a grant for another login all
// answer false with a reason the caller can return to the client.
func (c ExternalVerdictsConfig) Allowed(login string) (bool, string) {
	login = normalizeExternalVerdictLogin(login)
	if login == "" {
		return false, "caller identity unknown: sign in or present a GitHub token; refusing"
	}
	if !c.Enabled {
		return false, "external review verdicts are disabled on this hive; set review.external_verdicts.enabled"
	}
	for _, grant := range c.Grants {
		if normalizeExternalVerdictLogin(grant.Login) != login {
			continue
		}
		if normalizeExternalVerdictRole(grant.Role) != ExternalVerdictRoleReviewer {
			return false, fmt.Sprintf("grant for %q names role %q, not %q", login, strings.TrimSpace(grant.Role), ExternalVerdictRoleReviewer)
		}
		return true, ""
	}
	return false, fmt.Sprintf("contributor %q has no external review verdict grant; add review.external_verdicts.grants login=%q role=%q", login, login, ExternalVerdictRoleReviewer)
}

// Validate refuses a grant list that could never authorise anything, or that
// names a role this route does not understand. It runs at config load so a
// typo is reported where it is written rather than as a refused review.
func (c ExternalVerdictsConfig) Validate() error {
	if !c.Enabled {
		return nil
	}
	if len(c.Grants) == 0 {
		return fmt.Errorf("review.external_verdicts.enabled is on but no grants are listed; the route would refuse every verdict")
	}
	seen := map[string]bool{}
	for i, grant := range c.Grants {
		login := normalizeExternalVerdictLogin(grant.Login)
		if login == "" {
			return fmt.Errorf("review.external_verdicts.grants[%d]: login is required", i)
		}
		if seen[login] {
			return fmt.Errorf("review.external_verdicts.grants[%d]: duplicate grant for %q", i, login)
		}
		seen[login] = true
		if role := normalizeExternalVerdictRole(grant.Role); role != ExternalVerdictRoleReviewer {
			return fmt.Errorf("review.external_verdicts.grants[%d]: role must be %q, got %q", i, ExternalVerdictRoleReviewer, strings.TrimSpace(grant.Role))
		}
	}
	return nil
}
