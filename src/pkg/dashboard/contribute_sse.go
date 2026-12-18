package dashboard

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/worksource"
)

// sseReplayCap is how many recent ActivityEntry events a freshly-connected SSE
// subscriber is replayed so its page is not blank on load. It is bounded by the
// hub's own maxActivityEntries ring buffer (50); we cap the replay a little lower
// so a reconnect does not re-narrate the entire history every time.
const sseReplayCap = 20

// sseSubscriberBuffer is the per-subscriber channel depth. A slow browser that
// falls this far behind is dropped rather than allowed to back-pressure the hub —
// the broadcast must NEVER block the WS event path (an appended activity entry
// fans out under a non-blocking send). The subscriber simply reconnects and
// replays the recent buffer, so a momentary drop is self-healing.
const sseSubscriberBuffer = 32

// readyQueueDefaultLimit is the default number of ready-work items surfaced in the
// queue snapshot / SSE initial payload. It is the "top of the stack" an operator
// watches get picked off. The full admissible set can be large (the hive routinely
// has ~150+ actionable items), and the operator wants to SEE and REORDER a long
// list, not just the top handful. So the cap is generous — high enough that the
// whole realistic backlog is visible and draggable — but still bounded so a
// pathological backlog can never blow out the JSON payload or the DOM. The queue
// panel is a fixed-height scroll container (.cc-queue), so a long list scrolls
// inside its card rather than stretching the page.
const readyQueueDefaultLimit = 150

// readyQueueMaxPageSize is the largest page a caller of the paginated
// /api/v1/queue endpoint may request in one call. It bounds a caller-supplied
// limit so a pathological or malicious ?limit=<huge> query can never force the
// server to marshal an unbounded JSON payload.
const readyQueueMaxPageSize = 1000

// sseEvent is one framed message pushed to subscribers. Type distinguishes the
// initial hydration payload (queue + replay) from subsequent single activity
// events so the client can render each without guessing.
type sseEvent struct {
	Type     string              `json:"type"`               // "activity" | "hello" | "gap"
	Activity *ActivityEntry      `json:"activity,omitempty"` // set when Type=="activity"
	WallPost *ContributeWallPost `json:"wall_post,omitempty"`
	Replay   []ActivityEntry     `json:"replay,omitempty"` // set when Type=="hello"
	Queue    []ReadyQueueItem    `json:"queue,omitempty"`  // set when Type=="hello"
	// Seq is the stream position (#6218). It is a monotonic counter over every
	// event broadcast, assigned once at fan-out so all subscribers see the SAME
	// number for the same event. On "activity" it is that event's position; on
	// "hello" it is the position the stream had when this subscriber registered,
	// so the first activity it receives should be Seq+1; on "gap" it is the
	// position reached so far.
	//
	// A client that tracks it detects loss on its own: a jump from 41 to 45
	// means three events never arrived. That is the primitive the "gap" frame
	// below cannot give precisely — see the ordering note in flushGap.
	//
	// omitempty, so a stream that has broadcast nothing yet (Seq 0) serialises
	// exactly as it did before this field existed.
	Seq uint64 `json:"seq,omitempty"`
	// Dropped is how many events were discarded for THIS subscriber because its
	// channel was full. Set only on Type=="gap".
	Dropped uint64 `json:"dropped,omitempty"`
	// Withheld and AdmissionCoverage are the #4246 convergence admission
	// diagnostics, set on the "hello" frame ONLY when the convergence toggle is
	// in shadow mode (default off → both absent, payload unchanged). They come
	// from the SAME sweep that produced Queue, so the two cannot disagree.
	// Existing SSE clients ignore additive fields.
	Withheld          []AdmissionWithheldItem        `json:"withheld,omitempty"`
	AdmissionCoverage *AdmissionCoverage             `json:"admission_coverage,omitempty"`
	Announcement      *config.ContributeAnnouncement `json:"announcement,omitempty"`
	HelpLinks         []config.ContributeHelpLink    `json:"help_links,omitempty"`
}

// ReadyQueueItem is one admissible/ready issue in the "queue waiting to be picked
// off". It carries only public issue metadata (repo, number, title, labels) —
// exactly what selectTask reads as its candidate set. No credentials, no prompt.
type ReadyQueueItem struct {
	Repo   string   `json:"repo"`
	Number int      `json:"number"`
	Title  string   `json:"title"`
	URL    string   `json:"url,omitempty"`
	Labels []string `json:"labels,omitempty"`
	Lane   string   `json:"lane,omitempty"`
	// Key, SourceType and ExternalID carry the item's canonical, source-aware
	// identity (kubestellar/hive#4245). All three are additive and omitempty, so
	// a GitHub-only hive's payload is byte-for-byte what it was.
	//
	// Key is the identity every exclusion and the operator's hold/order controls
	// match on: "owner/repo#42" for GitHub-backed work (unchanged), and
	// "owner/repo!ENG-123" for a string-keyed source. Number stays 0 for
	// external work — clients that only understand GitHub keep reading it and
	// simply do not recognise those rows, rather than seeing a bogus "#0".
	Key        string `json:"key,omitempty"`
	SourceType string `json:"source_type,omitempty"`
	ExternalID string `json:"external_id,omitempty"`
	// UnparkDecision carries the standing accepted un-park decision from
	// github.Issue.UnparkDecision (hivecommons/hive#23238) so standby
	// dispatch passes it into the contributor prompt too.
	UnparkDecision string `json:"unpark_decision,omitempty"`
	// MatchesInterest is set true, per VIEWER, when at least one of the issue's
	// labels exactly matches (case-insensitive) a label the viewing contributor
	// declared interest in (issue #2637). It is a SOFT signal the Operations tab
	// uses to highlight and float this row for that viewer; it is NEVER set on the
	// shared/anonymous queue snapshot (no viewer identity there) and NEVER used to
	// exclude an item. omitempty so the anonymous payload is byte-for-byte unchanged.
	MatchesInterest bool `json:"matches_interest,omitempty"`
	// Held is set true when the operator has manually parked this issue via the
	// queue HOLD control (Config.Hub.ContributeQueueHold). A held item is NEVER
	// offered — selectTask excludes it outright and ReadyQueue never sorts it into
	// the offer-eligible set — but it is still SURFACED here (appended after the
	// offerable items) so the Operations tab can render it greyed with an "on hold"
	// badge, letting the operator see and Resume it. Distinct from cooldown: a hold
	// is persistent and only clears when the operator Resumes it. omitempty so a
	// snapshot with no holds is byte-for-byte unchanged.
	Held bool `json:"held,omitempty"`
	// HeldReason is the OPTIONAL short operator note attached when the issue was
	// parked (Config.Hub.ContributeQueueHoldReasons). Only ever set on a Held item;
	// the Operations tab shows it in the on-hold badge tooltip ("On hold — <reason>").
	// Empty when the operator held with no note, so the badge falls back to its
	// generic text. omitempty so a hold without a reason is byte-for-byte unchanged.
	HeldReason string `json:"held_reason,omitempty"`
	// NotOfferedReason, NotOfferedDetail and NotOfferedUntil are set per
	// VIEWER (hivecommons/hive#23728) on a row the assigner would refuse the
	// signed-in contributor for a hold of their own: a failure streak, a
	// fork-push hold, a reclaim cooldown, a contributor cool-off or a yank
	// self-exclusion. Reason is the code, Detail the plain words, Until the
	// RFC 3339 end of the hold when known. Such rows sort behind the rows the
	// viewer can be given. Never set on the shared/anonymous snapshot.
	NotOfferedReason string `json:"not_offered_reason,omitempty"`
	NotOfferedDetail string `json:"not_offered_detail,omitempty"`
	NotOfferedUntil  string `json:"not_offered_until,omitempty"`
}

// identityKey returns the canonical identity this row is matched by. It prefers
// the explicit Key, and falls back to the GitHub "repo#number" spelling so a
// row built by older code (or by a test constructing the struct literally) still
// matches operator hold and order entries exactly as it always did.
func (it ReadyQueueItem) identityKey() string {
	if it.Key != "" {
		return it.Key
	}
	return worksource.Ref{Repo: it.Repo, Number: it.Number}.Key()
}

// sseSubscriber is one connected browser. events is the fan-out channel; done is
// closed by the HTTP handler when the client disconnects so the registry can drop
// it. Guarded by the hub's sseMu.
type sseSubscriber struct {
	events chan sseEvent
	// startSeq is the stream position when this subscriber registered, captured
	// under the registry lock so it cannot straddle a concurrent broadcast. The
	// hello frame reports it, which is what lets a client tell an event it
	// missed from one that simply had not happened yet.
	//
	// It is read at registration and never written again, so the handler reads
	// it without the lock.
	startSeq uint64
	// dropped counts events discarded for this subscriber because its channel
	// was full. Atomic because broadcast increments it under the REGISTRY lock
	// while the HTTP writer drains it holding nothing — and the writer must
	// never take that lock, since the whole point of the non-blocking send is
	// that a slow client cannot reach the hub's event path (#6218).
	dropped atomic.Uint64
}

// sseRegistry holds the live SSE subscribers. It is a small struct on the hub so
// the broadcast path (addActivity) can fan out without reaching into HTTP state.
type sseRegistry struct {
	mu   sync.Mutex
	subs map[*sseSubscriber]struct{}
	// seq is the monotonic stream position, incremented once per broadcast so a
	// single event carries one number for every subscriber. Guarded by mu.
	seq uint64
}

func newSSERegistry() *sseRegistry {
	return &sseRegistry{subs: make(map[*sseSubscriber]struct{})}
}

// subscribe registers a new subscriber and returns it. Caller MUST call
// unsubscribe when the client disconnects to avoid a leak.
func (r *sseRegistry) subscribe() *sseSubscriber {
	sub := &sseSubscriber{events: make(chan sseEvent, sseSubscriberBuffer)}
	r.mu.Lock()
	// Under the same lock as the registration, so the recorded position and the
	// set of events this subscriber will receive cannot disagree: every event
	// numbered above startSeq is one it was registered for.
	sub.startSeq = r.seq
	r.subs[sub] = struct{}{}
	r.mu.Unlock()
	return sub
}

// currentSeq returns the stream position reached so far.
func (r *sseRegistry) currentSeq() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seq
}

// unsubscribe removes a subscriber and closes its channel. Idempotent: a second
// call (e.g. handler cleanup after a broadcast already dropped a wedged sub) is a
// no-op because the map delete guards the close.
func (r *sseRegistry) unsubscribe(sub *sseSubscriber) {
	r.mu.Lock()
	if _, ok := r.subs[sub]; ok {
		delete(r.subs, sub)
		close(sub.events)
	}
	r.mu.Unlock()
}

// broadcast fans an event out to every subscriber with a NON-BLOCKING send. A
// subscriber whose buffer is full is skipped (its browser will reconnect and
// replay) — the broadcast must never block the caller, which is the hub's event
// path. This is the leak-safe, back-pressure-free contract the spec requires.
//
// Dropping rather than blocking stays exactly as it was: a slow observer must
// not stall worker assignment. What changed in #6218 is that the drop is no
// longer INVISIBLE. Each event carries a monotonic Seq, and a discarded one
// bumps that subscriber's dropped counter, which the HTTP writer turns into a
// "gap" frame. Before, a long-lived client could not tell "nothing happened"
// from "I missed events", so an unattended monitor rendered stale data as
// current until some unrelated reconnect repaired it.
func (r *sseRegistry) broadcast(ev sseEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Numbered here, once, so every subscriber sees the same position for the
	// same event — a per-subscriber counter would make the numbers unusable for
	// comparing two clients or for reasoning about the stream as a whole.
	r.seq++
	ev.Seq = r.seq
	for sub := range r.subs {
		select {
		case sub.events <- ev:
		default:
			// Subscriber is behind; drop this event for it rather than block the
			// hub. Record the loss so the writer can tell the client about it —
			// the client's ring-buffer replay on reconnect is still what
			// RECOVERS the state, but it only gets a chance to if it knows it
			// needs to.
			sub.dropped.Add(1)
		}
	}
}

// count returns the number of live subscribers (used by tests to assert cleanup).
func (r *sseRegistry) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.subs)
}

// broadcastActivity is the hook addActivity calls after appending an entry. It
// fans the single new event out to all SSE subscribers. Nil-safe so a hub built
// without a registry (older tests) never panics.
func (h *ContributeWSHub) broadcastActivity(entry ActivityEntry) {
	if h == nil || h.sse == nil {
		return
	}
	e := entry
	h.sse.broadcast(sseEvent{Type: "activity", Activity: &e})
}

// ReadyQueue returns the top-N ready-work items — the admissible issues selectTask
// would offer from, derived from the SAME ActionableIssues candidate set and the
// SAME cooldown / failure / disabled-repo / admission-filter exclusions used at
// assignment time (contribute_ws.go selectTask). Read-only; it assigns nothing.
//
// Ordering note (honest scope): selectTask's richest ordering signal is OWN-WORK
// first (#2390), which is per-CONNECTED-CONTRIBUTOR and therefore meaningless for
// an anonymous queue view. So this shared queue drops that per-viewer partition
// and offers the deterministic scan order (repo order, then issue scan order) with
// the failure-aware exclusions applied — i.e. exactly the candidate set selectTask
// draws from, minus the per-contributor own-work reshuffle. That is the documented
// "simple recent/top-N is acceptable" fallback the spec permits.
func (h *ContributeWSHub) ReadyQueue(limit int) []ReadyQueueItem {
	return h.admissionQueueSnapshot(limit, withheldNone).queue
}

// admissionQueueSnapshot is the single admission pass behind ReadyQueue and the
// #4246 diagnostics surface. One sweep produces BOTH the offerable queue and —
// when withDiagnostics is true (convergence shadow mode) — the withheld
// collection for convergence-blocked/unknown candidates, retaining the exact
// Decision each refusal computed rather than re-evaluating it. The snapshot is
// ephemeral: built per call, never cached, so every request re-observes current
// authoritative state.
func (h *ContributeWSHub) admissionQueueSnapshot(limit int, scope withheldScope) queueAdmissionSnapshot {
	if limit <= 0 {
		limit = readyQueueDefaultLimit
	}
	snap := queueAdmissionSnapshot{queue: []ReadyQueueItem{}}
	// #6902: one collector for the whole ladder. Every `continue` below records
	// its reason through it immediately before refusing, so the explanation is
	// produced BY the refusal rather than reconstructed from it. Out-of-scope
	// rows are dropped by the collector, so no gate has to know which surface is
	// asking.
	withheld := newWithheldCollector(scope, limit)
	if scope.collects() {
		snap.coverage.Policy = admissionCoveragePolicy
	}
	out := snap.queue
	if h == nil || h.server == nil {
		snap.withheld = withheld.items
		return snap
	}

	h.server.statusMu.RLock()
	status := h.server.status
	h.server.statusMu.RUnlock()
	if status == nil {
		snap.withheld = withheld.items
		return snap
	}
	// candidateRawTotal is the scanner's raw population (the pre-#19078
	// candidate_items). candidateTotal drops the umbrella and owner-only issues
	// so it counts only contributor-workable candidates; those two are counted
	// on their own, from the snapshot, so a disabled repository's umbrellas are
	// still accounted for even though the per-issue ladder never reaches them.
	for _, repo := range status.Repos {
		snap.candidateRawTotal += len(repo.ActionableIssues)
		u, ho := h.excludedCounts(repo.Full, repo.ActionableIssues)
		snap.umbrellaTotal += u
		snap.humanOnlyTotal += ho
	}
	snap.candidateTotal = snap.candidateRawTotal - snap.umbrellaTotal - snap.humanOnlyTotal

	// Which issues are held right now: the same holds selectTask skips, read
	// through the one shared definition (issueHolds, #23609), so a held issue
	// is withheld here with its hold rather than advertised as ready work.
	active := h.issueHolds("", status.Repos, time.Now())

	var disabledRepos []string
	var held map[string]struct{}
	var holdReasons map[string]string
	var cfg *config.Config
	if h.server.deps != nil && h.server.deps.Config != nil {
		cfg = h.server.deps.Config
		disabledRepos = h.server.deps.Config.Hub.DisabledRepos
		held = queueHoldSet(h.server.deps.Config.Hub.ContributeQueueHold)
		holdReasons = h.server.deps.Config.Hub.ContributeQueueHoldReasons
	}

	// heldItems collects issues the operator parked. They are NEVER offered — kept
	// out of `out` (the offer-eligible set that the queue-order sort ranks) — but
	// they are still SURFACED, appended after ordering with Held:true, so the
	// Operations tab renders them greyed with an "on hold" badge and the operator
	// can Resume them. A held key uses the SAME canonical "%s#%d" form selectTask's
	// exclusion uses, so the two stay in lock-step.
	var heldItems []ReadyQueueItem

	// One ledger snapshot for this whole pass (#3845). Built here — not per
	// candidate — so the dependency gate stays cheap, and discarded when the pass
	// ends so the next call re-observes current state.
	sweep := h.newAdmissionSweep()
	if scope.collects() {
		snap.coverage = h.admissionCoverageFromSweep(sweep)
	}

	for _, repo := range status.Repos {
		if len(repo.ActionableIssues) == 0 {
			continue
		}
		if config.RepoMatchesAny(repo.Full, repo.Name, disabledRepos) {
			// #6902: a disabled repository refuses all its candidates before
			// the per-issue ladder, so explain them here. Skip decoding when
			// diagnostics are not being collected.
			if scope.collects() {
				for _, raw := range repo.ActionableIssues {
					issue, ref, ok := decodeActionableIssue(repo.Full, raw)
					if !ok {
						continue
					}
					withheld.addReason(withheldCandidateFrom(repo.Full, ref, issue), withheldReasonDisabledRepo)
				}
			}
			continue
		}
		if _, _, _, eligible := contributorRepoIdentity(cfg, repo.Full); !eligible {
			if scope.collects() {
				for _, raw := range repo.ActionableIssues {
					issue, ref, ok := decodeActionableIssue(repo.Full, raw)
					if ok {
						withheld.addReason(withheldCandidateFrom(repo.Full, ref, issue), contributorRepoRefusal(cfg, repo.Full))
					}
				}
			}
			continue
		}
		if until := h.repoUnmintableUntil(repo.Full, time.Now()); !until.IsZero() {
			// Assignment already discovered this failure. Project its recorded
			// cooldown without speculative GitHub token minting (#14003).
			if scope.collects() {
				for _, raw := range repo.ActionableIssues {
					issue, ref, ok := decodeActionableIssue(repo.Full, raw)
					if ok {
						withheld.add(withheldCooldownItem(withheldCandidateFrom(repo.Full, ref, issue), withheldReasonRepoUnmintable, until))
					}
				}
			}
			continue
		}
		forEachActionableIssue(nil, "", repo.Full, repo.ActionableIssues, func(issue map[string]any, ref worksource.Ref) {
			itemKey := ref.Key()
			number := ref.Number
			// Operator HOLD (#queue-hold): a parked issue is never offered, so it is
			// kept OUT of the offer-eligible `out` set. It is still collected into
			// heldItems (tagged Held) so it stays visible-but-dimmed for the operator.
			// Checked before cooldown/active so a held-AND-cooled issue still shows as
			// held (the operator's manual decision is the stronger, persistent signal).
			if _, isHeld := held[itemKey]; isHeld {
				title, _ := issue["title"].(string)
				url, _ := issue["url"].(string)
				heldItems = append(heldItems, ReadyQueueItem{
					Repo:       repo.Full,
					Number:     number,
					Key:        itemKey,
					SourceType: ref.SourceType,
					ExternalID: ref.ExternalID,
					Title:      title,
					URL:        url,
					Labels:     stringSliceFromAny(issue["labels"]),
					Held:       true,
					HeldReason: holdReasons[itemKey], // "" when no note (map miss) — omitempty
				})
				return
			}
			// A tracker/umbrella issue is coordination-only: its children carry the
			// work and are queued independently, so selectTask refuses to hand the
			// parent to anyone (contribute_ws.go, "skipping tracker/umbrella
			// issue"). This queue is the READ-ONLY PROJECTION of the set selectTask
			// offers from — its doc comment promises the same exclusions — and it
			// was the one gate the projection did not read, so a tracker sat here
			// looking like offerable work that nobody could ever be assigned.
			// Measured on a live hub: kubestellar/hive#4907 held a queue slot
			// permanently. Same omission #4188 fixed on the assignment path, one
			// surface over.
			//
			// Placed AFTER the hold check so a held tracker still renders as held —
			// the operator's manual decision stays the stronger, visible signal —
			// and before every other exclusion because this one can never lapse.
			//
			// Deliberately NOT logged: unlike selectTask, which runs once per
			// assignment, this function runs on every queue request and SSE
			// hydration, so a log line here would be pure noise.
			// #6902: from here down, every refusal records its reason through the
			// collector on the line before its own `continue`. Keeping the two
			// adjacent is the point — a future gate inserted without an
			// explanation is visible in review as a bare `continue` among
			// annotated ones, and the shared ladder test fails it.
			cand := withheldCandidateFrom(repo.Full, ref, issue)
			// #19078: the same classifier selectTask uses, so a prose or marker
			// umbrella and an owner-only issue are refused here too; the reason
			// names which rule class excluded it. A tracker goes through the
			// tracker rule below, which also holds a parent with open sub-issues.
			if reason, _ := h.contributorExclusion(repo.Full, issue); reason != "" && reason != withheldReasonTracker {
				withheld.addReason(cand, reason)
				return
			}
			if hold := contributeTrackerHoldFor(issue); hold.held {
				withheld.add(withheldTrackerItem(cand, hold))
				return
			}
			// The live assign gate refused this item on a recent read and the
			// remembered refusal is still in force: selectTask skips it
			// without another forge read, so this projection of the same
			// offer pool withholds it with the gate's own reason instead of
			// advertising ready work nobody will be handed (#23488).
			if gateReason, until, gateBlocked := h.assignBlockedRefusal(itemKey, time.Now()); gateBlocked {
				item := withheldCooldownItem(cand, withheldReasonLiveGate, until)
				if gateReason != "" && !until.IsZero() {
					item.Detail = fmt.Sprintf("%s until %s — %s", withheldReasonLabel(withheldReasonLiveGate), until.UTC().Format("15:04 MST"), gateReason)
				}
				withheld.add(item)
				return
			}
			if h.isTaskInCooldownKey(itemKey) {
				// When the completion behind the cooldown was a no-PR idle, the
				// row also says why the relay dropped the issue.
				idle, hasIdle := h.idleCompletionKey(itemKey)
				withheld.add(withheldCooldownIdleItem(withheldCooldownItem(cand, withheldReasonCooldown, h.cooldownExpiryKey(itemKey)), idle, hasIdle))
				return
			}
			// #3987: a live no_work_needed verdict withholds the issue from the
			// offer pool, and ReadyQueue is the read-only projection of exactly
			// that pool — the two surfaces must agree (same contract the claim
			// ledger admission pins). The hive AGENT pipeline does not read
			// this ledger anywhere.
			if h.isSuppressedByNoWorkVerdictKey(itemKey, issueUpdatedAtFromMap(issue)) {
				if rec, ok := h.noWorkVerdictRecordKey(itemKey); ok {
					withheld.add(withheldNoWorkVerdictItem(cand, rec))
				} else {
					withheld.addReason(cand, withheldReasonNoWorkNeeded)
				}
				return
			}
			if h.isTaskInFailureCooldownKey(itemKey) {
				withheld.add(withheldCooldownItem(cand, withheldReasonFailureCooldown, h.failureCooldownExpiryKey(itemKey)))
				return
			}
			if hold, isActive := active[itemKey]; isActive {
				item := newWithheldItem(cand, withheldReasonInFlight)
				item.Detail = withheldReasonLabel(withheldReasonInFlight) + ": " + hold
				withheld.add(item)
				return
			}
			labels := stringSliceFromAny(issue["labels"])
			issueClaim, claimed := h.claimFromIssueMap(issue, time.Now())
			reporter, reporterHuman, reporterAssociation := reporterFieldsFromIssueMap(issue)
			closesOnNextRun, authorCommentedAt, waitForRunDecidedAt := closesOnNextRunFromIssueMap(issue)
			decision := h.evaluateContributorNeutralAdmission(sweep, contributorAdmissionCandidate{
				repoFull:   repo.Full,
				repoName:   repo.Name,
				number:     number,
				ref:        ref,
				labels:     labels,
				dependsOn:  dependenciesFromIssueMap(issue),
				issueClaim: issueClaim,
				claimed:    claimed,
				createdAt:  issueCreatedAtFromMap(issue),
				// author_trusted rides on the enumerated envelope
				// (github.Issue.AuthorTrusted); absent reads as untrusted.
				authorTrusted: issueAuthorTrustedFromMap(issue),

				author:              reporter,
				authorIsHuman:       reporterHuman,
				authorAssociation:   reporterAssociation,
				closesOnNextRun:     closesOnNextRun,
				authorCommentedAt:   authorCommentedAt,
				waitForRunDecidedAt: waitForRunDecidedAt,
			})
			if !decision.admitted {
				// #4246 retained the convergence Decision behind this refusal
				// instead of discarding it; #6902 keeps that verbatim and adds
				// the two structured reasons that are NOT convergence judgments
				// (an open-PR claim short-circuits before the dependency gate
				// and carries a zero Decision; a `blocked` workflow label never
				// reaches it either). Which of these a surface keeps is the
				// collector's scope decision, so the #4246 contract is unchanged
				// while one collection serves both. Blocked/unknown work stays
				// OUT of the queue and out of assignment exactly as before.
				withheld.add(withheldFromAdmissionDecision(cand, decision))
				return
			}
			title, _ := issue["title"].(string)
			url, _ := issue["url"].(string)
			author, _ := issue["author"].(string)
			lane, _ := issue["lane"].(string)
			assignees := stringSliceFromAny(issue["assignees"])

			// Apply the SAME admission filters selectTask enforces so the queue
			// shows genuinely-admissible work, not items the filters would reject.
			if h.server.deps != nil && h.server.deps.Config != nil {
				hub := h.server.deps.Config.Hub
				// Evaluated one filter at a time rather than as one boolean so
				// the refusal can name WHICH filter matched (#6902). The
				// short-circuit order and the outcome are identical to the
				// single expression this replaces.
				if decision := rejectingContributorFilter(hub, repo.Full, title, author, labels, issueAuthorTrustedFromMap(issue)); !decision.Admitted() {
					withheld.add(withheldFilterItem(cand, decision))
					return
				}
				// Own-work is meaningless for an anonymous queue view, so pass an
				// empty "self" — an issue assigned solely to OTHERS is skipped, one
				// unassigned stays. This matches selectTask's skip-assigned toggle.
				if hub.ContributeSkipAssignedToOthers && assignedToOthers(assignees, "") {
					withheld.add(withheldAssignedItem(cand, assignees))
					return
				}
			}

			out = append(out, ReadyQueueItem{
				Repo:           repo.Full,
				Number:         number,
				Key:            itemKey,
				SourceType:     ref.SourceType,
				ExternalID:     ref.ExternalID,
				Title:          title,
				URL:            url,
				Labels:         labels,
				Lane:           lane,
				UnparkDecision: stringFromAny(issue["unpark_decision"]),
			})
		})
	}

	// Operator priority override (#queue-reorder): if the operator dragged items to
	// the front on the Operations tab, offer those FIRST — in exactly the operator's
	// order — and keep everything else in the established scan order behind them. A
	// stable sort keyed on the priority index does this without disturbing the
	// relative order of unpinned items. This only reorders OFFER PRIORITY: every item
	// in `out` already passed the SAME admission / cooldown / disabled-repo /
	// in-flight exclusions above, so a pinned issue that is no longer actionable was
	// never collected and is simply absent (stale keys are skipped, not resurrected).
	if h.server.deps != nil && h.server.deps.Config != nil {
		applyQueueOrder(out, h.server.deps.Config.Hub.ContributeQueueOrder)
	}

	// Cap AFTER ordering so the operator's pinned items are guaranteed to survive the
	// truncation (they sort to the front), not be dropped by an arbitrary scan cut.
	// Preserve the totals before truncation: status and queue metadata must describe
	// the whole population, not merely the bounded rendering window.
	snap.offerableTotal = len(out)
	snap.heldTotal = len(heldItems)
	if len(out) > limit {
		out = out[:limit]
	}

	// Held items (#queue-hold) trail ALL offerable work: they are never offered, so
	// they carry no offer priority and sit at the bottom of the display, greyed with
	// a badge. Appended after the cap so a large offerable queue never squeezes the
	// operator's parked rows off-screen — the operator must always be able to see and
	// Resume what they held.
	out = append(out, heldItems...)
	snap.queue = out
	snap.withheld = withheld.items
	return snap
}

// queueOrderIndex builds a "owner/repo#number" -> priority-rank map from the
// operator's ordered override list. Earlier entries rank lower (offered sooner).
// Keys not present rank as "unpinned" for callers (they use a sentinel above the
// map size). Returned map is nil-safe to range over when the override is empty.
func queueOrderIndex(order []string) map[string]int {
	if len(order) == 0 {
		return nil
	}
	idx := make(map[string]int, len(order))
	for i, key := range order {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		// First occurrence wins so a duplicated key keeps its earliest (highest)
		// priority rather than being demoted by a later copy.
		if _, seen := idx[key]; !seen {
			idx[key] = i
		}
	}
	return idx
}

// queueHoldSet builds a "owner/repo#number" -> struct{} membership set from the
// operator's HOLD list (Config.Hub.ContributeQueueHold). A key present here means
// the issue is manually parked and must never be OFFERED. The keys use the SAME
// canonical "%s#%d" (repo.Full # number) form every other admission check builds
// (cooldown / active / failure), so the exclusion cannot silently miss on a
// repo-name spelling mismatch (the #2648 class of bug). nil-safe to range over
// (returns nil for an empty list); membership on a nil map is a clean false.
func queueHoldSet(hold []string) map[string]struct{} {
	if len(hold) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(hold))
	for _, key := range hold {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		set[key] = struct{}{}
	}
	return set
}

// applyQueueOrder stably reorders items so any whose "repo#number" key appears in
// the operator override sort to the front in the operator's order, with unpinned
// items keeping their original relative (scan) order behind them. In place; no-op
// when the override is empty.
func applyQueueOrder(items []ReadyQueueItem, order []string) {
	idx := queueOrderIndex(order)
	if len(idx) == 0 {
		return
	}
	// Unpinned items rank at len(idx) (all pinned ranks are < len(idx)), so they all
	// sort behind every pinned item while SliceStable preserves their scan order.
	rank := func(it ReadyQueueItem) int {
		if r, ok := idx[it.identityKey()]; ok {
			return r
		}
		return len(idx)
	}
	sort.SliceStable(items, func(i, j int) bool {
		return rank(items[i]) < rank(items[j])
	})
}

// activeIssueKeys returns the set of "repo#number" keys currently in flight across
// all connected clankers, so ReadyQueue can exclude work that is already picked up.
// Mirrors the activeIssues set selectTask builds, read-only.
func (h *ContributeWSHub) activeIssueKeys() map[string]bool {
	active := map[string]bool{}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, c := range h.connections {
		c.mu.Lock()
		if c.currentTask != nil {
			active[fmt.Sprintf("%s#%d", c.currentTask.Repo, c.currentTask.Number)] = true
		}
		c.mu.Unlock()
	}
	return active
}

// handleContributeEvents is the READ-ONLY Server-Sent-Events endpoint
// (GET /api/contribute/events). It streams contributor activity events to any
// connected dashboard browser. It lives under /api/contribute*, so isPublicPath
// makes it PUBLIC — anonymous viewers may subscribe (read-only info only). It never
// mutates anything and never carries credentials.
//
// On connect it sends a "hello" frame (recent-activity replay + the ready-work
// queue snapshot) so a fresh page is not blank, then forwards each subsequent
// appended ActivityEntry as an "activity" frame. Subscriber cleanup is guaranteed:
// the deferred unsubscribe runs on ANY exit (client disconnect via r.Context, or
// server flush error), closing the channel and removing the registry entry — no
// goroutine or subscriber leak.
func (s *Server) handleContributeEvents(w http.ResponseWriter, r *http.Request) {
	if s.contributeHub == nil || s.contributeHub.sse == nil {
		http.Error(w, "event stream unavailable", http.StatusServiceUnavailable)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// The dashboard is same-origin; no CORS needed. Prevent proxies from buffering
	// the stream (nginx honours this) so events arrive live.
	w.Header().Set("X-Accel-Buffering", "no")

	sub := s.contributeHub.sse.subscribe()
	defer s.contributeHub.sse.unsubscribe(sub)

	// Initial hydration: recent activity (bounded) + the ready-work queue snapshot.
	replay := s.contributeHub.RecentActivity()
	if len(replay) > sseReplayCap {
		replay = replay[len(replay)-sseReplayCap:]
	}
	// One snapshot feeds queue AND (in shadow mode) the #4246 diagnostics, so
	// the hello frame's queue and withheld collections come from the same sweep.
	scope := s.convergenceWithheldScope()
	snap := s.contributeHub.admissionQueueSnapshot(readyQueueDefaultLimit, scope)
	// #23728: a signed-in contributor's hello marks the rows not offered to them.
	snap.queue = s.markQueueForViewer(r, snap.queue)
	hello := sseEvent{
		Type:   "hello",
		Replay: replay,
		Queue:  snap.queue,
		// The position this subscriber started at (#6218). The first "activity"
		// frame it receives should be Seq+1; anything higher means events were
		// lost between hydration and delivery, which a client can see without
		// waiting for a "gap" frame.
		Seq:          sub.startSeq,
		Announcement: s.activeContributeAnnouncement(),
		HelpLinks:    s.contributeHelpLinks(),
	}
	if scope.collects() {
		hello.Withheld = snap.withheld
		cov := snap.coverage
		hello.AdmissionCoverage = &cov
	}
	if !writeSSE(w, hello) {
		return
	}
	flusher.Flush()

	ctx := r.Context()
	// A heartbeat comment keeps intermediaries from timing out an idle stream and
	// lets a broken pipe surface promptly as a flush error.
	ticker := time.NewTicker(sseHeartbeatInterval)
	defer ticker.Stop()

	// flushGap emits a "gap" frame when this subscriber has had events discarded
	// for a full channel (#6218), and reports whether writing succeeded.
	//
	// It runs on BOTH loop branches, and which one fires is worth being precise
	// about. In practice it is the EVENT branch: a drop can only happen when the
	// channel is full, so there are ~32 queued events behind it and this check
	// runs before each of those pops. The heartbeat branch is the guarantee, not
	// the usual path — it is what makes "reported" unconditional rather than
	// contingent on another event ever arriving for this subscriber, which is
	// the property the report asks for (a client that goes quiet must still
	// learn it is behind, instead of reading heartbeats as health forever).
	//
	// Swap-to-zero, so a gap is reported exactly once and a drop that lands
	// between the read and the write is carried into the next frame rather than
	// lost.
	//
	// Ordering, stated honestly: the frame says "you are missing events", not
	// "the events after this one are the ones you missed". A full channel means
	// the DISCARDED event was newer than the ~32 still queued, so this fires
	// while the client is still draining good ones. That is deliberate — telling
	// a client early that it is behind is strictly better than telling it late —
	// and it is exactly why every event carries Seq: the sequence numbers locate
	// the discontinuity precisely, while this frame is the prompt to go looking.
	flushGap := func() bool {
		n := sub.dropped.Swap(0)
		if n == 0 {
			return true
		}
		return writeSSE(w, sseEvent{
			Type:    "gap",
			Dropped: n,
			Seq:     s.contributeHub.sse.currentSeq(),
		})
	}

	for {
		select {
		case <-ctx.Done():
			return
		case ev, open := <-sub.events:
			if !open {
				return // registry closed our channel (server shutdown / forced drop)
			}
			if !flushGap() {
				return
			}
			if !writeSSE(w, ev) {
				return
			}
			flusher.Flush()
		case <-ticker.C:
			if !flushGap() {
				return
			}
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// sseHeartbeatInterval is how often an idle stream emits an SSE comment ping. It is
// short enough to keep proxies/load-balancers from closing an idle connection and
// to detect a dead client promptly, without meaningful overhead.
//
// A var rather than a const solely so tests can shorten it (the same seam
// CACertPath uses in pkg/proxy); production never reassigns it. The heartbeat
// branch is where a gap gets reported on a stream that has gone quiet — the
// exact case #6218 describes — so leaving it reachable only by a 25-second wait
// would mean leaving it untested.
var sseHeartbeatInterval = 25 * time.Second

// writeSSE marshals one event and writes it as a single SSE "data:" frame. Returns
// false on a write/marshal error so the caller can tear down the subscriber.
func writeSSE(w http.ResponseWriter, ev sseEvent) bool {
	b, err := json.Marshal(ev)
	if err != nil {
		return false
	}
	if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
		return false
	}
	return true
}

// sortReadyQueue is a small helper kept for deterministic test assertions: it
// orders items by repo then number. The live ReadyQueue preserves scan order (to
// mirror selectTask); tests that only care about set membership can sort a copy.
func sortReadyQueue(items []ReadyQueueItem) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Repo != items[j].Repo {
			return items[i].Repo < items[j].Repo
		}
		return items[i].Number < items[j].Number
	})
}

// normalizeLabelInterest lower-cases and trims one label string so interest
// matching is case-insensitive and whitespace-insensitive. Empty after trimming
// means "not a real interest" and callers drop it.
func normalizeLabelInterest(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// labelInterestSet builds a lookup set of normalised interest labels from a
// contributor's declared list, dropping blanks and de-duplicating. A nil/empty
// input yields an empty (non-nil) set, so callers can range/lookup without a nil
// guard and "no interests" naturally matches nothing (→ no reordering).
func labelInterestSet(interests []string) map[string]struct{} {
	set := make(map[string]struct{}, len(interests))
	for _, in := range interests {
		if n := normalizeLabelInterest(in); n != "" {
			set[n] = struct{}{}
		}
	}
	return set
}

// issueMatchesInterests reports whether any of an issue's labels exactly matches
// (case-insensitively) a label in the interest set. An empty interest set or a
// label-less issue returns false — the anti-starvation contract: a non-match is
// never excluded, it simply is not promoted.
func issueMatchesInterests(labels []string, interests map[string]struct{}) bool {
	if len(interests) == 0 {
		return false
	}
	for _, l := range labels {
		if _, ok := interests[normalizeLabelInterest(l)]; ok {
			return true
		}
	}
	return false
}

// personalizeQueueByInterests annotates each item with MatchesInterest for the
// given viewer and STABLY floats matching items to the front, preserving the
// established (operator-pinned + scan) relative order WITHIN the matching group and
// WITHIN the non-matching group. It mutates items in place and returns the same
// slice for convenience.
//
// Soft-signal guarantees:
//   - Empty interests → no item matches → order is unchanged (stable sort with a
//     constant key is a no-op), so a contributor who set nothing sees the exact
//     shared queue: NO STARVATION.
//   - A label-less issue never matches, but is never removed — it keeps its place
//     behind any matches and remains fully eligible.
//   - Only OFFER PRIORITY in THIS VIEWER'S view changes; the persisted operator
//     order and every other viewer's queue are untouched (this runs per-request on
//     a copy the handler owns). A matching item may rise above an operator-pinned
//     non-match for this viewer — that is the intended personalisation and is
//     view-only, never written back.
func personalizeQueueByInterests(items []ReadyQueueItem, interests []string) []ReadyQueueItem {
	set := labelInterestSet(interests)
	for i := range items {
		items[i].MatchesInterest = issueMatchesInterests(items[i].Labels, set)
	}
	if len(set) == 0 {
		return items // fast path: nothing to promote, order untouched
	}
	// Stable partition: matches first, everything else after, each group keeping its
	// prior relative order. SliceStable with a boolean "!match" key does exactly this.
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].MatchesInterest && !items[j].MatchesInterest
	})
	return items
}

// admissionQueueRange returns a page of the offerable ReadyQueueItems along with
// the total number of offerable items. It honours operator ordering but paginates
// the offerable set only (held items are never paged in — they are never
// offerable). Offset < 0 is treated as 0; limit <= 0 uses readyQueueDefaultLimit,
// and any limit is capped at readyQueueMaxPageSize.
//
// This deliberately does NOT re-run the admission sweep: it takes an UNCAPPED
// admissionQueueSnapshot (the same single sweep behind ReadyQueue/the SSE hello
// frame) and slices the ordered result. Duplicating the sweep's candidate
// collection/filtering here previously drifted from admissionQueueSnapshot
// (hivecommons/hive#6477 was exactly this class of bug), so there must be only
// one place that decides what is offerable.
func (h *ContributeWSHub) admissionQueueRange(limit int, offset int, scope withheldScope) (items []ReadyQueueItem, total int) {
	if limit <= 0 {
		limit = readyQueueDefaultLimit
	}
	if limit > readyQueueMaxPageSize {
		limit = readyQueueMaxPageSize
	}
	if offset < 0 {
		offset = 0
	}
	if h == nil {
		return []ReadyQueueItem{}, 0
	}

	// math.MaxInt32 is effectively "no cap": admissionQueueSnapshot truncates
	// AFTER recording offerableTotal, so requesting a limit far larger than any
	// realistic backlog yields the full ordered offerable set with an accurate
	// total, from the exact same sweep every other queue view uses.
	snap := h.admissionQueueSnapshot(math.MaxInt32, scope)
	total = snap.offerableTotal
	if offset >= total {
		return []ReadyQueueItem{}, total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	items = append([]ReadyQueueItem{}, snap.queue[offset:end]...)
	return items, total
}
