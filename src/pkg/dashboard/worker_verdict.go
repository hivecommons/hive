package dashboard

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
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
// lanes, the claim check and the board's withheld rows. The websocket task
// selector (selectTaskPass, contribute_select.go) and the stale-claim
// takeover (stalled_claim_lane.go) keep inline twins of the ladder's gates;
// withholdsOffered below is the verdict gate's twin, so the dispatcher that
// commits a claim answers what the ladder lists. The fix queue reads the
// verdict of the pull request's own row (fixVerdict below): the relay
// hand-out (dispatchFixesHeld), the role-work lane's fix-queue rows and the
// claim that reads them. The scheduler's kicks and the workflow hand-outs do
// not read it yet (#28659), and the owner's acceptance condition for the
// step — scenarios in the conformance suite for who is offered an item and
// who is refused, for every shipped workflow, naming the ACMM level and
// the opener the way #28679's scenario table does (stated on #28659) — is
// deferred, not
// delivered here: until they exist, nothing protects this behaviour from
// an engine change, and `legacy` stays the default. What only the asking
// worker can settle (its capabilities, its repository scope, its quota)
// stays at the claim.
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
	if out.offered != nil {
		if offer, withhold := lc.verdict.withholdsOffered(lc.hub, ref); withhold {
			w := newWithheldItem(withheldCandidateFrom(repo.Full, ref, issue), withheldReasonVerdict)
			if detail := workerVerdictDetail(offer); detail != "" {
				w.Detail = detail
			}
			return admissionOutcome{withheld: &w}
		}
		return out
	}
	// The ladder withheld the item. A verdict that would offer what the
	// ladder refuses is a disagreement worth one log line (report and
	// evaluate alike — the ladder's transient gates keep their answer); a
	// verdict that withholds too leaves no disagreement to remember.
	offer, ok := lc.verdict.offerFor(ref)
	if !ok {
		return out
	}
	if offer.ToContributor() {
		workerVerdictReport(lc.hub, ref.Key(), false, offer, out)
	} else {
		workerVerdictForget(lc.hub, ref.Key())
	}
	return out
}

// withholdsOffered is the verdict's answer for an item the asking surface
// would otherwise offer: whether the one verdict hands it to nobody or to
// another worker while decisions.worker_verdict is evaluate. It is the one
// definition the ladder's gate (workerVerdictGate) and the dispatcher's
// inline twin (selectTaskPass, contribute_select.go) share, so the selector
// that commits a claim and the ladder that lists, queues and checks cannot
// answer differently. The disagreement is reported once per change and
// forgotten when it no longer stands, exactly as the gate does.
func (w workerVerdictLadder) withholdsOffered(h *ContributeWSHub, ref worksource.Ref) (stageengine.WorkerOffer, bool) {
	if w.mode == config.WorkerVerdictLegacy {
		return stageengine.WorkerOffer{}, false
	}
	offer, ok := w.offerFor(ref)
	if !ok {
		return stageengine.WorkerOffer{}, false
	}
	if offer.ToContributor() {
		workerVerdictForget(h, ref.Key())
		return stageengine.WorkerOffer{}, false
	}
	workerVerdictReport(h, ref.Key(), true, offer, admissionOutcome{})
	if w.mode != config.WorkerVerdictEvaluate {
		return stageengine.WorkerOffer{}, false
	}
	return offer, true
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

// workerVerdictSeen remembers the last disagreement reported per server and
// item, so a pass that finds the same one again logs nothing. It is keyed
// by the server a hub serves, never by the hub itself: a hub-less server
// builds a fresh transient hub per lane pass (laneAdmissionHub), and a
// hub-keyed map would retain every one of those pointers until the cap
// reset the whole map. Every hub of one server — the live one and the
// transient ones alike — logs through that server's logger, so they share
// its one entry, and a server that goes away leaves at most that entry
// behind. Both levels are bounded (workerVerdictSeenCap): a map at the cap
// starts a fresh epoch, so a long-lived hive re-logs its standing
// disagreements once per epoch rather than growing forever.
var workerVerdictSeen = struct {
	sync.Mutex
	byServer map[*Server]map[string]string
}{byServer: map[*Server]map[string]string{}}

// workerVerdictSeenCap bounds each level of workerVerdictSeen. A live hive
// has one server and disagreements that lapse are forgotten, so the cap is
// a backstop, not a working size.
const workerVerdictSeenCap = 4096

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
	if len(workerVerdictSeen.byServer) >= workerVerdictSeenCap {
		workerVerdictSeen.byServer = map[*Server]map[string]string{}
	}
	seen := workerVerdictSeen.byServer[h.server]
	if seen == nil {
		seen = map[string]string{}
		workerVerdictSeen.byServer[h.server] = seen
	}
	if seen[key] == sig {
		workerVerdictSeen.Unlock()
		return
	}
	if len(seen) >= workerVerdictSeenCap {
		seen = map[string]string{}
		workerVerdictSeen.byServer[h.server] = seen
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
	delete(workerVerdictSeen.byServer[h.server], key)
	workerVerdictSeen.Unlock()
}

func workerVerdictModeOfHub(h *ContributeWSHub) string {
	if h == nil {
		return config.WorkerVerdictLegacy
	}
	return workerVerdictMode(h.server)
}

// The fix queue reads the one verdict too (hivecommons/hive#28659). A queued
// fix is the fix queue's to hand to a relay or a lane worker when the verdict
// of the pull request's own board row hands the pull request to a fixing
// worker the queue serves (stageengine.WorkerOffer.ToFixQueue: the hive's
// fixer, or the contributor whose pull request it is). Under evaluate, a
// queued fix the verdict gives to anyone else (a bound workflow's own agent
// profile, the reviewer, the rebase, the person who wrote it) or to nobody
// is withheld: it stays queued, so it is handed out as soon as a later
// build's verdict agrees, and the relay takes ordinary work meanwhile.
// Under report the queue's answer stands and each disagreement is logged
// once per change, as the issue lanes do.
//
// The queue's answer stands, in every mode, when the verdict is no answer:
// it abstained, the board has no row for the pull request, the build is
// older than workerVerdictMaxAge, or the build predates the item's entry
// into the queue (the queue has seen a failure or a change request the
// build has not). A queued fix carrying the author's recorded direction, or
// one a person rerouted to a relay, is left alone too: either is a person's
// answer the verdict does not carry.

// fixVerdict is the fix queue's read of the verdict for one pass.
type fixVerdict struct {
	mode   string
	built  time.Time
	offers map[string]stageengine.WorkerOffer
}

// newFixVerdict reads the setting and, unless it is legacy, the offers the
// board's last build left on its pull request rows.
func newFixVerdict(s *Server, now time.Time) fixVerdict {
	mode := workerVerdictMode(s)
	if mode == config.WorkerVerdictLegacy || s == nil {
		return fixVerdict{mode: mode}
	}
	s.stageTrackerCacheMu.Lock()
	defer s.stageTrackerCacheMu.Unlock()
	built := s.stageTrackerCache.generatedAt
	if built.IsZero() || now.Sub(built) > workerVerdictMaxAge {
		return fixVerdict{mode: mode}
	}
	offers := map[string]stageengine.WorkerOffer{}
	for i := range s.stageTrackerCache.items {
		it := &s.stageTrackerCache.items[i]
		if it.Kind != "pr" || it.workerOffer == nil || it.Number <= 0 {
			continue
		}
		offers[workerVerdictKey(it.Repo, it.Number)] = *it.workerOffer
	}
	return fixVerdict{mode: mode, built: built, offers: offers}
}

// withholds reports whether the verdict withholds the queued fix it while
// decisions.worker_verdict is evaluate, and the offer it read. A
// disagreement is reported once per change in report and evaluate alike,
// and forgotten when it no longer stands.
func (v fixVerdict) withholds(h *ContributeWSHub, it fixqueue.Item) (stageengine.WorkerOffer, bool) {
	if v.offers == nil || it.Number <= 0 || it.Cause.Signature == authorDirectionReason || it.RerouteFrom != "" {
		return stageengine.WorkerOffer{}, false
	}
	offer, ok := v.offers[workerVerdictKey(it.Repo, it.Number)]
	if !ok || !offer.Known {
		return stageengine.WorkerOffer{}, false
	}
	if !it.EnqueuedAt.IsZero() && v.built.Before(it.EnqueuedAt) {
		return stageengine.WorkerOffer{}, false
	}
	key := "fix-queue " + workerVerdictKey(it.Repo, it.Number)
	if offer.ToFixQueue() {
		workerVerdictForget(h, key)
		return stageengine.WorkerOffer{}, false
	}
	workerVerdictReport(h, key, true, offer, admissionOutcome{})
	if v.mode != config.WorkerVerdictEvaluate {
		return stageengine.WorkerOffer{}, false
	}
	return offer, true
}

// withoutVerdictWithheldFixes drops from the relay's takeable fixes the
// queued ones the verdict withholds. v is read before the dispatch lock.
func (h *ContributeWSHub) withoutVerdictWithheldFixes(v fixVerdict, takeable map[string]fixTake, queued []fixqueue.Item) map[string]fixTake {
	if h == nil || v.offers == nil || len(takeable) == 0 {
		return takeable
	}
	for _, it := range queued {
		if _, ok := takeable[it.Key()]; !ok {
			continue
		}
		if _, withhold := v.withholds(h, it); withhold {
			delete(takeable, it.Key())
		}
	}
	return takeable
}

// fixLaneRowWithheld is the role-work lane's refusal of a queued fix by name:
// a fixer already found nothing to push on its head (hivecommons/hive#25979),
// or the verdict withholds it (fixVerdict.withholds), which the claim that
// reads the lane (claimInFixQueueLane) then refuses too.
func (s *Server) fixLaneRowWithheld(v fixVerdict, claims *clankerLaneClaimStore, it fixqueue.Item) (clankerRoleWorkWithheld, bool) {
	if row, held := s.laneNoWorkWithheld(claims, it.Repo, it.Number, it.HeadSHA, it.Title, it.URL); held {
		return row, true
	}
	offer, withhold := v.withholds(s.contributeHub, it)
	if !withhold {
		return clankerRoleWorkWithheld{}, false
	}
	return clankerWithheldRow(AdmissionWithheldItem{
		Repo: it.Repo, Number: it.Number, Title: it.Title, URL: it.URL,
		Reason: withheldReasonVerdict,
		Detail: workerVerdictDetail(offer),
	}), true
}
