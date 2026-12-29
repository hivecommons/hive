package dashboard

import (
	"context"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A trust gate is a person's to clear, so a fix task never lists it as work
// (hivecommons/hive#28149). The task names what is wrong with the head, and
// with nothing wrong and no base merge offered there is no task. The gate
// itself is unchanged.

// fixRemoveOnlyTrustGate is the removal cause of a queued fix left with no
// work once its trust gate is set aside.
const fixRemoveOnlyTrustGate = "only-a-trust-gate"

// fixReasonIsTrustGate reports a stage reason that waits for a person to trust
// who is behind the pull request.
func fixReasonIsTrustGate(reason string) bool {
	reason, _ = stagelabels.HumanApprovedReason(strings.TrimSpace(reason))
	return askpolicy.ReasonUntrustedAuthor(reason) || strings.EqualFold(reason, humanNeedReasonUntrustedMerger)
}

// laneReworkAskText reports text laneReworkAsk wrote: the head's defects as
// they read when it was built.
func laneReworkAskText(text string) bool {
	for _, lead := range []string{laneReworkChecksLead, laneReworkCheckAsk, laneReworkReviewLead, laneReworkConflictAsk} {
		if strings.HasPrefix(text, lead) {
			return true
		}
	}
	return false
}

// withoutTrustAsks is summary without the asks that are only a trust gate, and
// whether it held one.
func withoutTrustAsks(summary string) (rest string, named bool) {
	var kept []string
	for _, ask := range strings.Split(summary, "; ") {
		if fixReasonIsTrustGate(ask) {
			named = true
			continue
		}
		kept = append(kept, ask)
	}
	return strings.Join(kept, "; "), named
}

// fixHeadDefects is what the tracker shows wrong with repo#number's head now.
// listed is false when the tracker cannot be read or has no such pull request.
func (h *ContributeWSHub) fixHeadDefects(repo string, number int) (defects string, listed bool) {
	ctx, cancel := context.WithTimeout(context.Background(), fixPRStateTimeout)
	defer cancel()
	rows, _ := h.server.contributeTrackerItems(ctx)
	repo = h.canonicalRepoKey(repo)
	for _, row := range rows {
		if row.Kind == "pr" && row.Number == number && sameLaneRepo(h.canonicalRepoKey(row.Repo), repo) {
			return laneReworkAsk(row), true
		}
	}
	return "", false
}

// currentFixAsk is the queued fix as it should be sent now. A queued item
// keeps the text it was built with, so one that names a trust gate, or repeats
// head defects for a gated or already handed-out pull request, is read again.
// owed is false when nothing is left for a worker to do; a person's reroute or
// release is work of its own and always owed.
func (h *ContributeWSHub) currentFixAsk(it fixqueue.Item) (fresh fixqueue.Item, owed bool) {
	if it.Cause.Check != "" {
		// The prompt names the check, never the summary.
		return it, true
	}
	gated := fixReasonIsTrustGate(it.Cause.Signature)
	rest, named := withoutTrustAsks(it.Summary)
	fromHead := laneReworkAskText(rest)
	handedBefore := it.HandedHead != "" || it.HeadUnread
	if !named && !(fromHead && (gated || handedBefore)) {
		return it, true
	}
	if h.server != nil && !it.Rerouted() && !it.ReleasedToQueue {
		offer, open := h.server.baseMergeOffered(h.server.clankerLaneClaims(), it.Repo, it.Number, it.HeadSHA)
		if open && offer.Turns < baseMergeTurns {
			// takeBaseMerge replaces the asks with the merge at send time.
			return it, true
		}
	}
	defects, listed := h.fixHeadDefects(it.Repo, it.Number)
	switch {
	case defects != "":
		if named && !fromHead && rest != "" {
			defects = rest + "; " + defects
		}
		it.Summary = defects
		return it, true
	case fromHead && listed && (gated || named):
		rest = ""
	case !named:
		return it, true
	}
	it.Summary = rest
	return it, rest != "" || it.Rerouted()
}
