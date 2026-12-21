package dashboard

import (
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fleetreport"
)

// ownerLoginCheck is shared by the ownership pass and Server.isOwnerLogin: the
// explicit owner identities in dashboard.authorized_users, normalised and
// compared case-insensitively. It is never the trust tier or a merge right, so
// a merger who is not an owner stays subject to every self-approval rule.
// A nil config returns nil, which treats nobody as an owner.
func ownerLoginCheck(cfg *config.Config) func(string) bool {
	if cfg == nil {
		return nil
	}
	return ownerLoginMatcher(fleetreport.NormalizeLogins(cfg.Dashboard.OwnerLogins()))
}

// ownerLoginMatcher is ownerLoginCheck over an owner set already normalised
// by fleetreport.NormalizeLogins. An empty set returns nil.
func ownerLoginMatcher(owners []string) func(string) bool {
	if len(owners) == 0 {
		return nil
	}
	return func(login string) bool {
		want := fleetreport.NormalizeLogin(login)
		if want == "" {
			return false
		}
		for _, owner := range owners {
			if owner == want {
				return true
			}
		}
		return false
	}
}
