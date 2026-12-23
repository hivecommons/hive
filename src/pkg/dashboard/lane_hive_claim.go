package dashboard

import (
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/claims"
)

// The hive claim of a lane worker (hivecommons/hive#26367).
//
// The claims ledger is the hive's one record of who is working an issue. A
// hive agent's kick filter, its start gate and its PR gate read it, and so
// does task selection. A worker on the role-work lane read it through the
// admission ladder but never wrote it: its claim lived in the lane's own
// store, which only task selection was taught to read (#26157), so a hive
// agent saw a free issue and opened a second pull request.
//
// A granted lane claim on an ISSUE is therefore also a ledger claim, recorded
// like a relay's: contributor kind, under the worker's login, with the
// instance as its session, so two workers of one login are two holders. The
// ledger's admission check runs on it, so a person's claim refuses it. It is
// renewed, released and reaped with the lane claim. The lane store stays the
// authority inside the lane (capacity, rotation, outcomes).

// laneHiveClaimPrefix marks the HolderID of a lane worker's ledger claim.
const laneHiveClaimPrefix = "lane:"

const (
	laneHiveClaimReleased = "released by the lane worker"
	laneHiveClaimUnread   = "the hive claim could not be checked, so the issue was not handed out; try another item"
)

func laneHiveClaimID(role, holder string) string { return laneHiveClaimPrefix + role + ":" + holder }

func isLaneHiveClaim(holderID string) bool { return strings.HasPrefix(holderID, laneHiveClaimPrefix) }

// takeLaneHiveClaim records the hive claim behind a lane claim that was just
// granted. ok=false means the worker must not start: someone else holds the
// issue, a person's claim refused it, or the check could not be made. An
// unknown verdict is no permission, as for a relay (hivecommons/hive#22749). A
// hive with no ledger has no hive claim to take.
func (s *Server) takeLaneHiveClaim(role, repo string, number int, login, holder string, readmit bool) (reason string, ok bool) {
	l := s.claimsLedger()
	if l == nil || number <= 0 {
		return "", true
	}
	res, err := l.Claim(claims.Request{
		Repo: s.laneHiveClaimRepo(repo), Issue: number,
		Holder: login, HolderID: laneHiveClaimID(role, holder), Kind: claims.KindContributor,
		Session: holder, TTL: s.clankerLaneClaims().claimTTL(), Readmit: readmit,
	})
	switch {
	case err != nil:
		if s.logger != nil {
			s.logger.Warn("[role-work] hive claim not recorded", "role", role, "repo", repo, "number", number, "holder", holder, "error", err)
		}
		return laneHiveClaimUnread, false
	case res.Outcome.Changed():
		return "", true
	}
	return claimRefusalText(res), false
}

// laneHiveClaimRepo is the ledger's spelling of a lane repo, the one selection
// keys its own claims by.
func (s *Server) laneHiveClaimRepo(repo string) string {
	if s.contributeHub != nil {
		return s.contributeHub.canonicalRepoKey(repo)
	}
	return repo
}

// renewLaneHiveClaim keeps the hive claim alive with the lane claim. The
// extension reads no forge, so a heartbeat costs nothing; a claim that lapsed
// is taken again as a renewal. A claim that ended because a person took the
// issue is refused there and stays ended.
func (s *Server) renewLaneHiveClaim(role, repo string, number int, login, holder string) {
	l := s.claimsLedger()
	if l == nil || !s.laneItemIsActionableIssue(repo, number) && !s.laneHiveClaimHeld(role, repo, number, holder) {
		return
	}
	if _, held := l.ExtendHeld(claims.Key(s.laneHiveClaimRepo(repo), number), laneHiveClaimID(role, holder)); !held {
		s.takeLaneHiveClaim(role, repo, number, login, holder, true)
	}
}

func (s *Server) laneHiveClaimHeld(role, repo string, number int, holder string) bool {
	c, ok := s.claimsLedger().Lookup(s.laneHiveClaimRepo(repo), number)
	return ok && c.HolderID == laneHiveClaimID(role, holder)
}

func (s *Server) releaseLaneHiveClaim(role, repo string, number int, holder string) {
	s.claimsLedger().ReleaseByHolderID(laneHiveClaimID(role, holder), laneHiveClaimReleased, claims.Key(s.laneHiveClaimRepo(repo), number))
}

// laneHiveClaimWorking reports whether the lane worker behind a mirrored claim
// still holds its lane claim. The reaper asks it: the worker has no socket.
func (h *ContributeWSHub) laneHiveClaimWorking(c claims.Claim) bool {
	if h == nil || h.server == nil {
		return false
	}
	for _, live := range h.liveLaneFixClaims() {
		if live.Number == c.Issue && laneHiveClaimID(live.Role, live.Holder) == c.HolderID {
			return true
		}
	}
	return false
}

// refuseLaneHiveClaim gives a lane claim back when the hive claim behind it
// was refused, and answers like any other issue the lane withholds.
func (s *Server) refuseLaneHiveClaim(w http.ResponseWriter, role, repo string, number int, holder, reason string) {
	s.clankerLaneClaims().Release(role, repo, number, holder)
	writeClaimResult(w, "not_in_lane", clankerLaneClaim{}, nil, map[string]any{
		"role": role, "repo": repo, "number": number,
		"withheld_reason": withheldReasonLiveGate,
		"reason":          "item is withheld from the " + role + " lane: " + reason,
	})
}
