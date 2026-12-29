package dashboard

import (
	"context"
	"strconv"
)

// A pull request an open stack pull request carries at its current head lands
// through that stack, so no worker is given it as rework. The fix queue asked
// this before a hand-out (hivecommons/hive#22615); the issue lane's listing and
// claim ask the same lookup here (hivecommons/hive#28122).

// stackCarriedIn reports the open stack pull request that carries repo#number
// at head, as of the governor's last enumeration. No client means "not
// carried".
func (h *ContributeWSHub) stackCarriedIn(repo string, number int, head string) (int, bool) {
	repo = h.canonicalRepoKey(repo)
	if h.fixCarriedHook != nil {
		return h.fixCarriedHook(repo, number, head)
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return 0, false
	}
	cp, ok := h.server.deps.GHClient.CarriedIn(repo, number, head)
	return cp.Stack, ok
}

// stackCarriedHold is stackCarriedIn for the issue lane, with the sentence a
// withheld row and a refused claim answer with.
func (s *Server) stackCarriedHold(repo string, number int, head string) (string, bool) {
	stack, carried := s.laneAdmissionHub().stackCarriedIn(s.canonicalLaneRepo(repo), number, head)
	if !carried {
		return "", false
	}
	return "it lands through the open stack pull request #" + strconv.Itoa(stack) + ", which carries it", true
}

// stackCarriedClaimHold is stackCarriedHold at the head the listing shows for
// repo#number: the board's, else the fix queue's.
func (s *Server) stackCarriedClaimHold(ctx context.Context, repo string, number int) (string, bool) {
	want := normalizeClankerLaneRepo(s.canonicalLaneRepo(repo))
	if trackerItems, ok := s.contributeTrackerItems(ctx); ok {
		for _, it := range trackerItems {
			if it.Kind == "pr" && it.Number == number && normalizeClankerLaneRepo(s.canonicalLaneRepo(it.Repo)) == want {
				return s.stackCarriedHold(it.Repo, number, it.Head)
			}
		}
	}
	return s.stackCarriedHold(repo, number, s.lanePRHead(ctx, repo, number))
}

// withholdStackCarried moves the carried pull requests out of the offered
// items, whichever source listed them.
func (s *Server) withholdStackCarried(items []clankerRoleWorkItem, withheld []clankerRoleWorkWithheld) ([]clankerRoleWorkItem, []clankerRoleWorkWithheld) {
	offered := make([]clankerRoleWorkItem, 0, len(items))
	for _, it := range items {
		detail, carried := s.stackCarriedHold(it.Repo, it.Number, it.HeadSHA)
		if !carried {
			offered = append(offered, it)
			continue
		}
		withheld = append(withheld, clankerWithheldRow(AdmissionWithheldItem{
			Repo: it.Repo, Number: it.Number, Title: it.Title, URL: it.URL,
			Reason: withheldReasonInFlight, Detail: detail,
		}))
	}
	return offered, withheld
}
