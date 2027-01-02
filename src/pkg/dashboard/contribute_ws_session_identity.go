package dashboard

import "strings"

// This file holds ContributorConnection's identity helpers — sanitizeSessionLabel,
// accountOf and identityOf, which together key leases, cooldowns, failure
// streaks and ownership on one contributor's session-scoped identity. They
// lived in contribute_ws.go until that file hit its go-file-size-ratchet
// baseline; they stay here so it does not grow with them
// (hivecommons/hive#29542).

// identityOf returns the stable key that groups a contributor's live
// connections for per-identity concurrency accounting (#2436 finding 3). The
// registered ContributorID is preferred; GitHubUsername is the fallback for
// connections whose profile predates or lacks an ID. Two WebSocket connections
// opened by the same registered contributor therefore share one identity.
// sanitizeSessionLabel bounds and cleans a client-declared session label before
// it becomes part of a map key, log field, and UI string. Multi-session-per-
// account: the label distinguishes concurrent relays under one GitHub account.
// Only [A-Za-z0-9._-] survive (so the ContributorID#session key stays a single
// clean token and cannot smuggle path/format characters); the result is capped
// at 32 bytes. An empty or all-stripped label returns "", which identityOf
// treats as the historical single-session case.
func sanitizeSessionLabel(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
			b.WriteRune(r)
		}
		if b.Len() >= 32 {
			break
		}
	}
	return b.String()
}

// accountOf returns the bare per-account identity (the ContributorID, or the
// GitHub username when no ID is recorded) WITHOUT the session suffix. The
// tier-limit accounting in selection — concurrent holds and the hourly/daily
// assignment windows — keys on the account, so distinct HIVE_SESSION relays
// under one account share one allowance instead of multiplying it per relay
// (#23486). Leases, cooldowns, failure streaks and ownership stay keyed on
// the session-scoped identityOf, so concurrent relays still hold independent
// task slots.
func accountOf(c *ContributorConnection) string {
	if c == nil || c.profile == nil {
		return ""
	}
	if c.profile.ContributorID != "" {
		return c.profile.ContributorID
	}
	return c.profile.GitHubUsername
}

func identityOf(c *ContributorConnection) string {
	base := accountOf(c)
	// Session-scoped identity (multi-session-per-account): a distinct session
	// label lets concurrent relays under one account hold independent task
	// leases/cooldowns/ownership. Empty session preserves the historical bare
	// ContributorID key, so existing single-session contributors are unchanged.
	if base != "" && c.session != "" {
		return base + "#" + c.session
	}
	return base
}
