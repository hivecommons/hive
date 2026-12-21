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
	return ownerLoginCheckFor(fleetreport.NormalizeLogins(cfg.Dashboard.OwnerLogins()))
}

// ownerLoginCheckFor is ownerLoginCheck over an owner set already normalised
// the way reviewDeciderLoginsFor returns it, so the ownership pass can derive
// the set once and feed both readers from it instead of re-deriving it per
// call site. An empty set returns nil, which treats nobody as an owner.
func ownerLoginCheckFor(owners []string) func(string) bool {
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

// sameNormalizedLogin reports whether a and b are two spellings of one GitHub
// login, compared with the same normalization ownerLoginCheck uses (case, a
// leading "@", the hub's "github:" wire prefix). A login that does not
// normalize — empty, or not a plausible GitHub username — never matches, so
// an unknown author or an anonymous actor is never reported as a self-answer.
func sameNormalizedLogin(a, b string) bool {
	na, nb := fleetreport.NormalizeLogin(a), fleetreport.NormalizeLogin(b)
	return na != "" && na == nb
}
