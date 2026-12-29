package dashboard

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// A red head no worker could change is offered again once its base has moved
// (hivecommons/hive#27998).
//
// "Nothing to change, the failed jobs only need a re-run" used to withhold a
// head until somebody re-ran CI by hand, because the hive's App may not start a
// re-run. Merging the base in starts CI again without that permission, and
// brings in a fix the base got meanwhile.
//
// Who may do it: the pull request author's own relay, and nobody else. Every
// other worker still finds the head withheld. An author with no relay online is
// not offered anything here; the adoption clock takes such a pull request over,
// and the hive's copy is on a branch of its own.
//
// Bounded: one offer per report, baseMergeTurns hand-outs per offer, open for
// contributor_grace_online, and baseMergeMaxPerDay offers per pull request in
// 24 hours, so a check that keeps failing costs a few CI runs and then asks a
// person. A report after an offer stands as before.

const (
	// baseMergeReason is the reason a relay is given for the job.
	baseMergeReason = "base-moved"
	// baseMergeTurns is how often one offer is handed out: once, and once more
	// when the first relay went away.
	baseMergeTurns = 2
	// baseMergeMaxPerDay bounds the offers per pull request in baseMergeDay.
	baseMergeMaxPerDay = 3
	baseMergeDay       = 24 * time.Hour
)

// baseMergeOffer is an open offer to merge the base into a pull request.
type baseMergeOffer struct {
	Author, Base string
	// Turns is how often it was handed out already.
	Turns int
}

// ask is the whole job, as the relay's prompt lists it.
func (o baseMergeOffer) ask() string {
	return "Base merge only: merge " + o.Base + " into this branch, resolve conflicts, push, and change nothing else. " +
		"The last worker found nothing to change on this head; the merge starts CI again on the current base."
}

// detail is what the row and a withheld worker are told.
func (o baseMergeOffer) detail() string {
	return "Offered to " + o.Author + "'s own relay: merge " + o.Base + " in, so CI runs again."
}

// baseTipSHA is the last read tip of repo's baseRef, "" when none was read.
func baseTipSHA(repo, baseRef string) string {
	tip, _ := ghpkg.BaseTipOf(repo, baseRef)
	return tip.SHA
}

// baseMergeOffered returns the open offer on repo#number at head, and opens one
// when the base moved since the worker's report.
func (s *Server) baseMergeOffered(claims *clankerLaneClaimStore, repo string, number int, head string) (baseMergeOffer, bool) {
	if s == nil || s.contributeHub == nil || !s.simpleWorkflow() || claims == nil || head == "" {
		return baseMergeOffer{}, false
	}
	repo = s.canonicalLaneRepo(repo)
	rec, standing := s.standingNoWork(claims, repo, number, head)
	if !standing || rec.Outcome != clankerLaneOutcomeNoWorkNeeded || rec.BaseOfferSpent {
		return baseMergeOffer{}, false
	}
	pr, listed := s.listedPR(repo, number)
	if !listed || !strings.EqualFold(pr.HeadSHA, rec.HeadSHA) || pr.Draft || pr.Author == "" || pr.BaseRef == "" ||
		ghpkg.HasHoldLabel(pr.Labels) || ghpkg.HasExemptLabel(pr.Labels, nil) {
		return baseMergeOffer{}, false
	}
	sig := clankerLaneHeadSignalsOf(pr)
	if red := len(sig.Checks) > 0 && sig.Checks[0] == "failure"; pr.CIChecksRunning || !red && len(sig.CutOff) == 0 {
		return baseMergeOffer{}, false
	}
	tip, known := ghpkg.BaseTipOf(repo, pr.BaseRef)
	if !known {
		return baseMergeOffer{}, false
	}
	if rec.BaseTip == "" {
		// No tip was known when the report was made: the first one read after
		// it is what "moved" is measured from.
		claims.changeNoWork(repo, number, rec, func(key string, cur clankerLaneNoWork) {
			cur.BaseTip = tip.SHA
			claims.noWork[key] = cur
		})
		return baseMergeOffer{}, false
	}
	if slices.ContainsFunc(pr.WithoutNeedsHumanRed().FailingChecks, func(name string) bool { return tip.Red[name] }) {
		return baseMergeOffer{}, false // the merge would only bring the same red in
	}
	if !s.contributeHub.Presence(context.Background(), pr.Author).Online {
		return baseMergeOffer{}, false
	}
	now, offer := claims.now(), baseMergeOffer{Author: pr.Author, Base: pr.BaseRef, Turns: rec.BaseOfferTurns}
	if !rec.BaseOfferedAt.IsZero() {
		return offer, now.Sub(rec.BaseOfferedAt) < s.stageTrackerAdoptionClock().GraceOnline
	}
	if strings.EqualFold(rec.BaseTip, tip.SHA) || !claims.openBaseMergeOffer(repo, number, rec, now) {
		return baseMergeOffer{}, false
	}
	slog.Info("lane: the base moved, the head is offered to its author for a base merge", "repo", repo, "pr", number, "head", rec.HeadSHA, "base", pr.BaseRef, "base_sha", tip.SHA, "author", pr.Author)
	return offer, true
}

// openBaseMergeOffer opens the offer on rec, unless the pull request had its
// offers for the day.
func (st *clankerLaneClaimStore) openBaseMergeOffer(repo string, number int, rec clankerLaneNoWork, now time.Time) bool {
	opened := false
	st.changeNoWork(repo, number, rec, func(key string, cur clankerLaneNoWork) {
		for k, at := range st.baseOffers {
			if at = slices.DeleteFunc(at, func(t time.Time) bool { return now.Sub(t) >= baseMergeDay }); len(at) == 0 {
				delete(st.baseOffers, k)
			} else {
				st.baseOffers[k] = at
			}
		}
		if !cur.BaseOfferedAt.IsZero() || len(st.baseOffers[key]) >= baseMergeMaxPerDay {
			return
		}
		if st.baseOffers == nil {
			st.baseOffers = map[string][]time.Time{}
		}
		st.baseOffers[key] = append(st.baseOffers[key], now)
		cur.BaseOfferedAt = now
		st.noWork[key] = cur
		opened = true
	})
	return opened
}

// baseMergeFor returns the open offer on the pull request when it is login's to
// take: the author's, with a hand-out left.
func (h *ContributeWSHub) baseMergeFor(login, repo string, number int, head string) (baseMergeOffer, bool) {
	if h == nil || h.server == nil || strings.TrimSpace(login) == "" {
		return baseMergeOffer{}, false
	}
	offer, open := h.server.baseMergeOffered(h.server.clankerLaneClaims(), repo, number, head)
	return offer, open && offer.Turns < baseMergeTurns && strings.EqualFold(offer.Author, strings.TrimSpace(login))
}

// takeBaseMerge makes a fix handed to login the base merge it was offered for,
// and counts the hand-out. Any other fix is left as it is.
func (h *ContributeWSHub) takeBaseMerge(login string, it fixqueue.Item, pr *WSFixPR) {
	offer, open := h.baseMergeFor(login, it.Repo, it.Number, pr.HeadSHA)
	if !open || it.Rerouted() || it.ReleasedToQueue {
		return
	}
	pr.Reason, pr.FailingChecks, pr.ReviewAsks = baseMergeReason, nil, []string{offer.ask()}
	claims, repo := h.server.clankerLaneClaims(), h.server.canonicalLaneRepo(it.Repo)
	if rec, ok := claims.noWorkAtHead(repo, it.Number, pr.HeadSHA); ok {
		claims.changeNoWork(repo, it.Number, rec, func(key string, cur clankerLaneNoWork) {
			cur.BaseOfferTurns++
			claims.noWork[key] = cur
		})
	}
}
