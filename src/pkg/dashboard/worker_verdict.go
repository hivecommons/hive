package dashboard

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/worksource"
)

// The worker lanes read the one verdict (hivecommons/hive#28659).
//
// Whether an issue is offered to a contributor, and to whom, is the verdict's
// answer (stageengine.Evaluate, read through stageengine.WorkerOfferOf): the
// board's verdict pass states each row's facts once and leaves the offer on
// the row (StageTrackerItem.workerOffer), and the one admission ladder
// (contribute_offerability.go) reads it for every surface that offers work:
// the websocket listing, the Operations ready-work queue, the role-work
// lanes, the claim check and the board's withheld rows. What only the asking
// worker can settle (its capabilities, its repository scope, its quota) stays
// at the claim.
//
// decisions.worker_verdict picks the answer:
//
//   - legacy (the default): the ladder alone, as before; no verdict is
//     computed for the lanes.
//   - report: the ladder's answer stands, and each item the verdict would
//     offer differently is logged once per change of the disagreement, so
//     the owner compares the offered sets of the old and the new answer on
//     every pass before switching.
//   - evaluate: an item the verdict hands to nobody, or to another worker (a
//     bound workflow's own agent profile, the reviewer, the closer), is
//     withheld with the verdict's reason. The ladder's transient gates
//     (cooldowns, live holds, leases) still withhold what the verdict would
//     offer: they are observations the verdict does not carry yet.
//
// An item the verdict answered nothing for (it abstained, the board has no
// row for it, or the board's last build is older than workerVerdictMaxAge)
// keeps the ladder's answer in every mode.

// withheldReasonVerdict: the one verdict does not hand the issue to a
// contributor (decisions.worker_verdict: evaluate).
const withheldReasonVerdict = "worker_verdict"

// workerVerdictMaxAge is how old the board's last build may be before its
// verdicts are no answer for the lanes: an offer read from facts that old
// would withhold an issue that has since become workable.
const workerVerdictMaxAge = 15 * time.Minute

// workerVerdictMode is the effective decisions.worker_verdict.
func workerVerdictMode(s *Server) string {
	if cfg := trackerConfig(s); cfg != nil {
		return cfg.Decisions.WorkerVerdictMode()
	}
	return config.WorkerVerdictLegacy
}

// workerVerdictKey is the index key of repo#number, case-folded as the board
// matches repositories.
func workerVerdictKey(repo string, number int) string {
	return strings.ToLower(repo) + "#" + strconv.Itoa(number)
}

// workerOfferIndex snapshots the offers the board's last build left on its
// issue rows. nil when there is none to read, or the build is too old.
func workerOfferIndex(s *Server, now time.Time) map[string]stageengine.WorkerOffer {
	if s == nil {
		return nil
	}
	s.stageTrackerCacheMu.Lock()
	defer s.stageTrackerCacheMu.Unlock()
	built := s.stageTrackerCache.generatedAt
	if built.IsZero() || now.Sub(built) > workerVerdictMaxAge {
		return nil
	}
	out := map[string]stageengine.WorkerOffer{}
	for i := range s.stageTrackerCache.items {
		it := &s.stageTrackerCache.items[i]
		if it.Kind == "pr" || it.workerOffer == nil || it.Number <= 0 {
			continue
		}
		out[workerVerdictKey(it.Repo, it.Number)] = *it.workerOffer
	}
	return out
}

// workerVerdictLadder is the ladder's view of the verdict for one pass.
type workerVerdictLadder struct {
	mode   string
	offers map[string]stageengine.WorkerOffer
}

// newWorkerVerdictLadder reads the setting and, unless it is legacy, the
// offers for one pass.
func newWorkerVerdictLadder(s *Server, now time.Time) workerVerdictLadder {
	mode := workerVerdictMode(s)
	if mode == config.WorkerVerdictLegacy {
		return workerVerdictLadder{mode: mode}
	}
	return workerVerdictLadder{mode: mode, offers: workerOfferIndex(s, now)}
}

// offerFor is the verdict's offer for ref, false when there is none.
func (w workerVerdictLadder) offerFor(ref worksource.Ref) (stageengine.WorkerOffer, bool) {
	if w.offers == nil || ref.Number <= 0 {
		return stageengine.WorkerOffer{}, false
	}
	offer, ok := w.offers[workerVerdictKey(ref.Repo, ref.Number)]
	if !ok || !offer.Known {
		return stageengine.WorkerOffer{}, false
	}
	return offer, true
}

// workerVerdictGate lays the verdict over the ladder's outcome for one
// candidate. An operator-held item is left alone: the hold is the operator's
// and is surfaced either way.
func (lc *admissionLadder) workerVerdictGate(repo FrontendRepo, issue map[string]any, ref worksource.Ref, out admissionOutcome) admissionOutcome {
	if lc == nil || lc.verdict.mode == config.WorkerVerdictLegacy || out.heldItem != nil {
		return out
	}
	if ref.Repo == "" {
		ref.Repo = repo.Full
	}
	offer, ok := lc.verdict.offerFor(ref)
	if !ok {
		return out
	}
	legacyOffered := out.offered != nil
	if legacyOffered == offer.ToContributor() {
		workerVerdictForget(lc.hub, ref.Key())
		return out
	}
	if lc.verdict.mode == config.WorkerVerdictReport || !legacyOffered {
		workerVerdictReport(lc.hub, ref.Key(), legacyOffered, offer, out)
		return out
	}
	w := newWithheldItem(withheldCandidateFrom(repo.Full, ref, issue), withheldReasonVerdict)
	if detail := workerVerdictDetail(offer); detail != "" {
		w.Detail = detail
	}
	workerVerdictReport(lc.hub, ref.Key(), legacyOffered, offer, out)
	return admissionOutcome{withheld: &w}
}

// workerVerdictDetail is the withheld row's detail: who the verdict gives the
// item to, or why it gives it to nobody.
func workerVerdictDetail(offer stageengine.WorkerOffer) string {
	label := withheldReasonLabel(withheldReasonVerdict)
	switch {
	case offer.Workflow:
		return label + ": the workflow's " + offer.Worker + " agent takes it"
	case offer.Offered:
		return label + ": handed to the " + offer.Worker
	case offer.Reason != "":
		return label + ": " + offer.Reason
	}
	return label
}

// workerVerdictSeen remembers the last disagreement reported per hub and
// item, so a pass that finds the same one again logs nothing.
var workerVerdictSeen = struct {
	sync.Mutex
	byHub map[*ContributeWSHub]map[string]string
}{byHub: map[*ContributeWSHub]map[string]string{}}

// workerVerdictReport logs one disagreement between the ladder and the
// verdict the first time it is seen, and again whenever it changes.
func workerVerdictReport(h *ContributeWSHub, key string, legacyOffered bool, offer stageengine.WorkerOffer, out admissionOutcome) {
	if h == nil || key == "" {
		return
	}
	legacyWhy := ""
	if out.withheld != nil {
		legacyWhy = out.withheld.Reason
	}
	sig := strconv.FormatBool(legacyOffered) + "|" + legacyWhy + "|" + offer.Worker + "|" + offer.Reason
	workerVerdictSeen.Lock()
	seen := workerVerdictSeen.byHub[h]
	if seen == nil {
		seen = map[string]string{}
		workerVerdictSeen.byHub[h] = seen
	}
	if seen[key] == sig {
		workerVerdictSeen.Unlock()
		return
	}
	seen[key] = sig
	workerVerdictSeen.Unlock()
	if h.server == nil || h.server.logger == nil {
		return
	}
	h.server.logger.Info("worker verdict disagrees with the admission ladder",
		"item", key, "mode", workerVerdictModeOfHub(h),
		"ladder_offers", legacyOffered, "ladder_reason", legacyWhy,
		"verdict_offers", offer.ToContributor(), "verdict_worker", offer.Worker,
		"verdict_workflow", offer.Workflow, "verdict_reason", offer.Reason)
}

// workerVerdictForget drops a disagreement that no longer stands.
func workerVerdictForget(h *ContributeWSHub, key string) {
	if h == nil {
		return
	}
	workerVerdictSeen.Lock()
	delete(workerVerdictSeen.byHub[h], key)
	workerVerdictSeen.Unlock()
}

func workerVerdictModeOfHub(h *ContributeWSHub) string {
	if h == nil {
		return config.WorkerVerdictLegacy
	}
	return workerVerdictMode(h.server)
}
