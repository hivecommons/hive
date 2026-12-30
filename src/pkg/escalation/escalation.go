// Package escalation implements the fix-loop circuit breaker for agent-authored
// PRs: when the same PR keeps failing CI across distinct fix attempts (new head
// SHAs, still red), the hub stops re-dispatching fix work and escalates to a
// human with the raw CI failure evidence attached.
//
// The counting, evidence-gathering, and stop-order are all deterministic code —
// no agent judgment is involved. This exists because of the 2026-07-31→08-04
// incident on kubestellar/console: a truncated test-file split kept main red for
// four days while the scanner iterated blind fix PRs, never seeing the one-line
// "ReferenceError: seedMission is not defined" buried in the shard logs.
//
// Not to be confused with package escalate (pkg/escalate), which carries the
// typed Event the Spektacular stage runner raises when a run stage exhausts its
// retry budget. Per-PR fix-attempt counting and re-engagement belong here;
// run-stage escalation events belong in escalate.
package escalation

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	escalatepkg "github.com/hivecommons/hive/pkg/escalate"
)

// DefaultThreshold is the number of distinct red head SHAs (fix attempts that
// still failed CI) after which a PR is escalated instead of re-dispatched.
const DefaultThreshold = 3

// maxTrackedSHAs bounds the per-PR attempt history so the ledger cannot grow
// without limit on a pathological PR.
const maxTrackedSHAs = 20

// RedPRStaleAfter is how long a PR's CURRENT red head SHA must have gone
// unchanged before the re-engagement machinery treats it as "stuck" (rather
// than "still churning"). It is a zero-API staleness signal: we record when
// each red head SHA was first seen and compare to now — no GitHub commit-date
// fetch is needed. Ten minutes is long enough that a fix agent actively pushing
// new commits (each a new SHA, each resetting the clock) is never mistaken for
// a stalled PR, but short enough that a genuinely abandoned red PR is re-engaged
// within a couple of governor ticks. This keys ONLY off GitHub check state +
// commit staleness — it is entirely language/linter-agnostic.
const RedPRStaleAfter = 10 * time.Minute

// MaxReEngagements bounds how many times the re-engagement machinery (merge
// watcher #2 / governor reaper #4) may re-dispatch a fix for the SAME red head
// SHA of a PR before it stops and leaves the PR to the distinct-SHA escalation
// path. Without this cap a permanently-red PR whose head never moves would be
// re-dispatched every tick forever. Distinct from DefaultThreshold, which
// counts distinct red SHAs (real fix attempts); this counts re-nudges of an
// unchanged red SHA.
const MaxReEngagements = 6

// ReEngageCooldown is the minimum spacing between two re-engagements of the
// SAME red head SHA.
//
// Without it, MaxReEngagements is not a budget of six ATTEMPTS — it is a budget
// of six governor TICKS. StaleRed gates on now-FirstRedAt, and FirstRedAt does
// not advance while the head SHA is unchanged, so once a red PR crosses
// RedPRStaleAfter it reads as stale on every subsequent tick, forever. The
// reaper then burned all six re-engagements back-to-back at tick cadence
// (~2 min) and the PR was escalated to needs-human ~13 minutes after it went
// stale — before the owning agent's next kick could even be built, let alone
// answered. Observed on kubestellar/console#23459 and #23475: both reached
// re_engagements=6 with exactly ONE entry in RedSHAs, i.e. they were parked for
// a human having never received a single repair attempt, which is precisely the
// outcome the re-engagement path exists to prevent.
//
// Spacing re-engagements by RedPRStaleAfter makes each one cost at least as
// much wall-clock as the staleness signal that justified it, so the six
// attempts span >=1h.
//
// The spacing is a FLOOR, not the whole story: callers pass the owning agent's
// effective cadence through ReEngageEligible/TryReEngageAfter so a budget is
// never spent faster than the owner can answer it (an owner on a 1h cadence
// would otherwise burn all six re-engagements inside a single cadence window —
// hivecommons/hive#9472). And a grant is only recorded once a kick has actually
// been DELIVERED to a fixer, so an unreachable owner cannot consume the budget.
const ReEngageCooldown = RedPRStaleAfter

// MaxReEngageCooldown caps the owner-cadence-derived spacing so a pathological
// or mis-configured cadence (a daily kick, say) cannot park a red PR in the
// automated lane indefinitely without ever reaching a human.
const MaxReEngageCooldown = time.Hour

// MachineryVersion identifies the GENERATION of the fix-dispatch machinery.
// Bump it when the kick/repair pipeline changes materially enough that
// attempts burned under the previous generation are no longer predictive of
// the next attempt's success. Entries whose recorded generation is older get
// ONE fresh set of re-engagements (and are un-escalated) on their next
// TryReEngage — without this, a PR escalated under machinery that could not
// possibly have fixed it (pre-#4828 kicks carried no CI evidence, no branch
// name, no push-to-branch instruction, and most "attempts" never produced a
// single commit) stays human-parked forever even after the machinery is
// repaired. Observed on kubestellar/console 2026-09-01: nine split PRs
// escalated under generation-1 no-op attempts, permanently outside the loop.
//
// Generation 2: evidence-rich FIX-BEFORE-NEW kicks (#4828) + per-agent
// attribution + AGENTS.md repair contracts.
const MachineryVersion = 2

// Entry is the persisted per-PR attempt record.
type Entry struct {
	// ReporterTrustReason is an independent human-only gate, not a CI failure.
	ReporterTrustReason string `json:"reporter_trust_reason,omitempty"`
	// RedSHAs are the distinct head SHAs observed with failing CI, oldest
	// first. Length == number of failed fix attempts.
	RedSHAs []string `json:"red_shas"`
	// RedTrees are the tree OIDs of the heads recorded in RedSHAs. A `ci:
	// retrigger` commit is a new SHA over an IDENTICAL tree — no fix was
	// attempted — so a head whose tree is already recorded does not advance
	// the attempt count (hivecommons/hive#9473: three "distinct fix attempts"
	// on a one-file docs PR were the original commit plus two empty
	// retriggers). Empty when the forge did not report a tree; the SHA then
	// counts as before.
	RedTrees []string `json:"red_trees,omitempty"`
	// SharedAtEscalation names the failing checks that were classified as
	// shared/base breakage (see Observation.SharedChecks) at the moment this
	// entry escalated. It is what lets the sweep un-park the PR by itself once
	// the shared incident clears, instead of waiting for a human to notice
	// that a runner outage — not the PR — was the cause.
	SharedAtEscalation []string `json:"shared_at_escalation,omitempty"`
	// BaseRedHeldSHA is the head the base-branch-red hold comment was last
	// posted for (Result.BaseRedHold), so the comment is posted once per
	// head however many passes the base stays red.
	BaseRedHeldSHA string `json:"base_red_held_sha,omitempty"`
	// Escalated is set once the escalation actions (comment + label) have
	// fired, so they never repeat for the same PR.
	Escalated bool `json:"escalated"`
	// RaisedHere records that the hive itself raised this escalation: it is
	// set only by MarkEscalated, which runs after the escalation comment was
	// posted, and cleared wherever the entry un-parks or resets. Escalated
	// alone cannot say this, because a needs-human label a person applied is
	// adopted into the ledger as Escalated too, and LabelApplied is set by
	// observing the label as well as by adding it. The required-green lift
	// (Observation.RequiredGreen) only ever removes a needs-human the hive
	// raised. An entry written before the field existed reads false, so it
	// keeps the label until the head goes fully green or a person lifts it.
	RaisedHere bool `json:"raised_here,omitempty"`
	// LabelApplied records that the needs-human label was confirmed on the
	// forge (either we added it successfully or we observed it present). It
	// is what lets a LATER absence of the label be read as "a human removed
	// it — return the PR to the automated lane" rather than "our AddLabels
	// call failed last pass — retry it". Without this distinction a label
	// failure would un-park and re-escalate (re-comment) the PR every pass.
	LabelApplied bool `json:"label_applied,omitempty"`
	// LabelAppliedAt is when LabelApplied was set. An absence of the label
	// observed within LabelUnparkGrace of it is ignored rather than read as
	// a human un-park: the enumeration that feeds a pass can lag the label
	// write by a tick, and a stale listing must not bounce the PR out of and
	// back into escalation.
	LabelAppliedAt time.Time `json:"label_applied_at,omitempty"`
	// LastExcerpt is the most recent CI failure excerpt, kept so the
	// escalation comment can include evidence even if the final enumeration
	// pass failed to fetch annotations.
	LastExcerpt string    `json:"last_excerpt,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`

	// CurRedSHA is the head SHA of the CURRENT red observation. FirstRedAt is
	// when that SHA was first seen red. Together they are the zero-API
	// staleness signal used by the re-engagement paths (#2/#3/#4): a red SHA
	// unchanged for longer than RedPRStaleAfter is "stale/stuck". A new red
	// SHA (an agent pushed a fix that is still red) resets both, so an actively
	// worked PR never reads as stale.
	CurRedSHA  string    `json:"cur_red_sha,omitempty"`
	FirstRedAt time.Time `json:"first_red_at,omitempty"`
	// ReEngagements counts how many fix re-dispatches have been DELIVERED for
	// the CURRENT red SHA (CurRedSHA) — a kick the owning agent (or the
	// fallback fixer) actually accepted, not merely an intent to nudge. Reset
	// to 0 whenever CurRedSHA changes or the PR goes green. The re-engagement
	// cap (MaxReEngagements) reads this so a permanently-red, never-moving PR
	// is not nudged forever, and so a PR whose owner was never reachable is
	// never escalated as "N re-dispatches" that nobody received
	// (hivecommons/hive#9472).
	ReEngagements int `json:"re_engagements,omitempty"`
	// LastReEngagedAt is when the most recent re-engagement was granted for
	// CurRedSHA. ReEngageCooldown is enforced against it so the budget is
	// spent at the pace an agent can actually answer, not at governor-tick
	// pace. Reset alongside ReEngagements whenever CurRedSHA changes.
	LastReEngagedAt time.Time `json:"last_re_engaged_at,omitempty"`
	// Machinery is the MachineryVersion under which this entry's attempts
	// were burned. Older-generation entries are granted amnesty (see
	// MachineryVersion).
	Machinery int `json:"machinery,omitempty"`
	// AutoUnparked records that the sweep itself returned this PR to the
	// automated lane (green head, or the shared incident behind the
	// escalation cleared) and asked the caller to take the needs-human label
	// off. While it is set, a pass that still SEES the label retries the
	// removal instead of re-escalating and re-commenting. Cleared as soon as
	// a pass observes the label gone.
	AutoUnparked bool `json:"auto_unparked,omitempty"`

	// ReviewerPassedSHA / ReviewerPassedAt record the reviewer-lane pass that
	// Sweep reconciled into this entry: the head SHA the reviewer left on the
	// branch, and when the hub first observed that verdict. They deliberately
	// SURVIVE the ledger reset that reconciliation performs, so a later
	// re-escalation can hand the PR to a human with the reviewer's context
	// attached (#5617 item 3) rather than the bare label set a human used to
	// get. They are cleared only with the entry itself: a PR that goes green
	// has converged, and a future regression starts a fresh story.
	ReviewerPassedSHA string    `json:"reviewer_passed_sha,omitempty"`
	ReviewerPassedAt  time.Time `json:"reviewer_passed_at,omitempty"`
	// RunWaitEscalatedGen records the run generation whose human wait timeout
	// already paged a human. It makes run-wait escalation once-per-generation.
	RunWaitEscalatedGen uint64 `json:"run_wait_escalated_gen,omitempty"`

	// TransientTriagedSHA is the red head on which every failing check run
	// carries a `hive-ci-transient` triage marker (Observation.
	// TransientTriaged), as of the last ObserveRed pass; "" otherwise.
	// TransientRerunSHA is the head whose failed jobs the hive already
	// re-ran because of such a triage. Together they make the re-run once
	// per head and hold fix kicks while it is owed (transient_rerun.go).
	TransientTriagedSHA string `json:"transient_triaged_sha,omitempty"`
	TransientRerunSHA   string `json:"transient_rerun_sha,omitempty"`
	// TransientRerunSkipped is why the re-run spent on TransientRerunSHA
	// re-ran nothing (a write-back gate reason, "rerun-forbidden",
	// "no-failed-runs"), or transientRerunRequested while a requested re-run
	// has not started; "" when the failed jobs were re-run. It is only
	// read together with TransientRerunSHA.
	TransientRerunSkipped string `json:"transient_rerun_skipped,omitempty"`

	// AwaitingDecision mirrors Observation.AwaitingDecision from the latest
	// ObserveRed pass. DecisionBlockedSHA is the head an agent reported, in a
	// note on the PR, it cannot fix without a person's decision. While both
	// hold for the current red head no fix is re-dispatched
	// (hivecommons/hive#22265); a person's reply lifts the park and clears
	// DecisionBlockedSHA, and a new head no longer matches it.
	AwaitingDecision   bool   `json:"awaiting_decision,omitempty"`
	DecisionBlockedSHA string `json:"decision_blocked_sha,omitempty"`
	// AgentNote is the latest note a hive agent posted on the PR while its
	// red head was CurRedSHA, quoted in the escalation comment so the person
	// sees what the fixer said, not only the check annotations.
	AgentNote *AgentNote `json:"agent_note,omitempty"`
	// DiagnosedFix is a hive agent's FIX_DIFF diagnosis naming concrete
	// line-level fixes, posted after the hive escalated this PR at the fix
	// loop cap. DiagnosedFixSent records that the one extra fix dispatch it
	// earns was delivered, so a later diagnosis earns nothing more until
	// the PR leaves this escalation (hivecommons/hive#23854).
	DiagnosedFix     *AgentNote `json:"diagnosed_fix,omitempty"`
	DiagnosedFixSent bool       `json:"diagnosed_fix_sent,omitempty"`
}

// Store is the on-PVC attempt ledger. All methods are safe for concurrent use.
type Store struct {
	mu      sync.Mutex
	path    string
	entries map[string]*Entry // key: "repo#number"
	// clock is the time source; nil means time.Now().UTC(). Overridable via
	// SetClock so staleness/re-engagement tests are deterministic.
	clock func() time.Time
}

// DefaultLedgerPath is where the hive process keeps the shared escalation
// ledger; the dashboard reads the same file.
const DefaultLedgerPath = "/data/metrics/fix-streaks.json"

// Load reads the ledger at path, returning an empty usable store on any error
// (a missing or corrupt ledger must never block enumeration).
func Load(path string) *Store {
	s := &Store{path: path, entries: map[string]*Entry{}}
	data, err := os.ReadFile(path)
	if err != nil {
		return s
	}
	var m map[string]*Entry
	if json.Unmarshal(data, &m) == nil && m != nil {
		s.entries = m
	}
	return s
}

// Key builds the ledger key for a PR.
func Key(repo string, number int) string {
	return fmt.Sprintf("%s#%d", repo, number)
}

// Observation is one PR's CI state from the current enumeration pass.
type Observation struct {
	Repo    string
	Number  int
	HeadSHA string
	Red     bool // CI status is failure
	// Pending is set when this pass could NOT conclude CI state for the PR:
	// checks still running, no check runs yet, or the check-run fetch itself
	// failed (EnrichCIStatus maps an API error to "pending" too). A pending
	// observation is not evidence that the loop converged, so Sweep leaves
	// the entry exactly as it was — it neither counts an attempt nor forgets
	// the history. Before this flag existed every non-red pass was read as
	// green and wiped the entry, INCLUDING its Escalated marker, so one
	// transient API error was enough to make the hub re-post the "Fix loop
	// escalated" comment on the next red pass (tuna-os/corral#268 collected
	// fifteen identical escalation comments in 32 hours that way).
	Pending bool
	// Labeled reports that the forge already shows the needs-human label on
	// the PR. The label is the durable, human-visible record of escalation;
	// the ledger is a cache of it. Sweep treats a labeled PR as escalated no
	// matter what the ledger says (never re-comment), and treats a ledger
	// entry whose confirmed label has since disappeared as un-parked by a
	// human (fresh budget, back to the automated lane).
	Labeled bool
	Excerpt string
	// Labels are the PR's current forge labels. Sweep reads them to reconcile
	// reviewer-lane verdicts (which are expressed as label edits, possibly made
	// entirely outside the hub's view) back into the ledger — see the
	// reviewer-pass reset in Sweep.
	Labels []string
	// Agent is the agent that owns the PR (the one the audit trail records as
	// having opened it), "" when unattributed. Carried so the re-engagement
	// paths can kick the OWNER rather than only counting an attempt, and so
	// the escalation_red hook payload can name it (hivecommons/hive#9474).
	Agent string
	// HeadTree is the tree OID of the head commit, "" when unknown. Two red
	// heads with the same tree are the same attempt (see Entry.RedTrees).
	HeadTree string
	// CIRunning reports that the PR is red on a check that has already
	// completed WHILE other required checks are still running. The failure is
	// real evidence (it feeds FIX-BEFORE-NEW immediately), but the PR is not
	// yet "stuck": the staleness clock must not start until CI has settled, or
	// a slow shard can spend the whole re-engagement budget before the last
	// check reports (hivecommons/hive#9472).
	CIRunning bool
	// IndependentControl marks a human-authored PR that was not opened through
	// Hive. A shared failure requires one such control so multiple agent PRs
	// carrying the same defect cannot suppress each other's escalation.
	IndependentControl bool
	// FailingChecks names the checks failing on this head, and SharedChecks
	// the subset of those classified as shared/base breakage by
	// MarkSharedFailures. Shared is set when EVERY failing check is shared:
	// nothing about this PR is broken, so Sweep must treat it like Pending —
	// no attempt counted, no staleness clock, no re-engagement.
	FailingChecks []string
	SharedChecks  []string
	Shared        bool
	// BaseRedChecks names the failing checks that are also red on the PR's
	// base branch tip while the PR touches no CI-owning path
	// (github.PullRequest.BaseRedChecks). MarkSharedFailures folds them into
	// SharedChecks: a check red on the base is shared breakage whatever the
	// rest of the fleet shows. When they cover every failing check the pass
	// is a base-branch-red hold (Result.BaseRedHold), and an escalation the
	// hive itself raised over such a head is un-parked.
	BaseRedChecks []string
	// SharedCIIncident is the open [shared-ci] incident the PR is deferred
	// to, 0 when none; named in the hold comment.
	SharedCIIncident int
	// TransientTriaged reports that every failing check run on this head
	// carries an agent's `hive-ci-transient` marker for this head and run
	// (github.PullRequest.TransientCITriaged): the failure was diagnosed as
	// infrastructure, not this change. The fix loop re-runs the failed jobs
	// once instead of kicking a fixer (transient_rerun.go).
	TransientTriaged bool
	// RequiredGreen reports a settled head that is red only on checks
	// outside the base branch's required set while every required check
	// passed: the required set is known and non-empty, each required check
	// completed on the head with conclusion success, neutral or skipped, and
	// no check is still running. The caller also requires that the forge
	// reports the PR mergeable with only unrequired checks failing, that no
	// reviewer verdict keeps needs-human on purpose, and, before a label is
	// removed, that the hive itself added the label last.
	// Such a head is Pending, not Red (nothing for a fixer to repair, and
	// nothing that proves the loop converged), so the plain green lift never
	// fires for it. Sweep reads RequiredGreen to lift a needs-human the hive
	// raised itself (Entry.RaisedHere) from it.
	RequiredGreen bool
	// NoPushCapableFixer marks a red PR that no agent of this hive can push a
	// repair to: its owner's mode cannot push contents and no push-capable
	// fixer is configured (hivecommons/hive#20677). Sweep escalates it as soon
	// as CI has settled on the head, instead of spending the re-dispatch
	// budget on agents whose pushes are refused.
	NoPushCapableFixer bool
	// AwaitingDecision marks a PR parked for a person's decision
	// (stage/085-needs-decision). On its own it does not stop repair: a
	// parked red PR is still its fixer's to fix. Together with the fixer's
	// own report that the current head is blocked on that decision
	// (Entry.DecisionBlockedSHA) it stops the re-dispatches
	// (hivecommons/hive#22265).
	AwaitingDecision bool
}

// MarkSharedFailures classifies each red observation's failing checks as
// PR-local or shared, in place. A check is shared only when it fails on every
// conclusive open PR in the same repository and that evidence includes an
// independent human-authored control. A green PR disproves a repo-wide outage;
// pending PRs provide no evidence either way. The failing-check names of every
// enumerated PR are already in hand, so classification costs no API call.
//
// An observation whose failing checks are ALL shared gets Shared = true; a
// mixed one keeps its PR-local checks countable and records the shared subset,
// which is what lets an escalation be un-parked when the shared incident
// clears without losing a genuine PR-local failure.
func MarkSharedFailures(obs []Observation) {
	type repoEvidence struct {
		conclusive int
		hasControl bool
		common     map[string]bool
	}

	evidence := make(map[string]*repoEvidence)
	for i := range obs {
		o := &obs[i]
		o.SharedChecks = nil
		o.Shared = false
		if o.Pending {
			continue
		}

		checks := uniqueStrings(o.FailingChecks)
		e := evidence[o.Repo]
		if e == nil {
			e = &repoEvidence{common: make(map[string]bool, len(checks))}
			for _, check := range checks {
				e.common[check] = true
			}
			evidence[o.Repo] = e
		} else {
			for check := range e.common {
				if !slices.Contains(o.FailingChecks, check) {
					delete(e.common, check)
				}
			}
		}
		e.conclusive++
		e.hasControl = e.hasControl || o.IndependentControl
	}

	for i := range obs {
		o := &obs[i]
		if !o.Red {
			continue
		}
		checks := uniqueStrings(o.FailingChecks)
		e := evidence[o.Repo]
		fleetWide := e != nil && e.conclusive >= 2 && e.hasControl && len(e.common) > 0
		for _, check := range checks {
			// A check that is red on the base branch tip is shared breakage
			// on its own evidence: the fleet-wide consensus is not needed,
			// and a green PR that has not been rebased onto the red base
			// does not disprove it.
			if (fleetWide && e.common[check]) || slices.Contains(o.BaseRedChecks, check) {
				o.SharedChecks = append(o.SharedChecks, check)
			}
		}
		o.Shared = len(checks) > 0 && len(o.SharedChecks) == len(checks)
	}
}

// baseRedHold reports a red observation whose every failing check is red
// on the base branch: nothing about the PR is broken, so the fix loop holds
// rather than counts, kicks or escalates.
func baseRedHold(o Observation) bool {
	return o.Red && o.Shared && len(o.BaseRedChecks) > 0
}

func uniqueStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// Result reports the ledger's verdict for one observed PR.
type Result struct {
	Attempts    int
	Escalated   bool // escalation actions already fired (now or previously)
	NewlyEscala bool // this pass crossed the threshold — fire actions now
	// Exhausted is set when the escalation was (or is being) triggered by the
	// re-engagement budget running out on an UNCHANGED red head SHA rather than
	// by the distinct-SHA threshold. The evidence comment words the two cases
	// differently: "N distinct fix attempts" is misleading when N is 1.
	Exhausted bool
	// NeedsLabel is set for a PR the ledger already escalated whose needs-human
	// label is not confirmed on the forge and was not observed this pass — the
	// AddLabels call failed at escalation time. The caller should retry ONLY
	// the label (never the comment) and then call MarkLabelApplied.
	NeedsLabel bool
	// ReEngagements is how many fix kicks were actually DELIVERED for the
	// current red head SHA. The escalation comment quotes it rather than the
	// MaxReEngagements constant, so a human is never told about six
	// re-dispatches that were never sent.
	ReEngagements int
	// SharedChecks names the failing checks this pass classified as shared
	// (base/infra breakage). The escalation comment lists them separately so
	// the human is not sent looking for a PR-local bug that is not there.
	SharedChecks []string
	// Shared reports that EVERY failing check on this head is shared, so the
	// pass was treated as no-information: no attempt counted, no staleness
	// clock, no re-engagement.
	Shared bool
	// Unparked is set on the pass that automatically returns an escalated PR
	// to the automated lane — its head went green, or the shared incident
	// behind its escalation cleared. The caller removes the needs-human label
	// and posts UnparkReason as a one-line comment.
	Unparked bool
	// UnparkReason is the human-readable sentence explaining an Unparked
	// result. Empty unless Unparked is set.
	UnparkReason string
	// NoPusher is set when no agent of this hive can push a repair to the PR
	// (Observation.NoPushCapableFixer) on a settled red head. A NewlyEscala
	// result with NoPusher is escalated for that reason, not for spent budget.
	NoPusher bool
	// RerunRefused is set when the settled red head is transient-triaged and
	// the hive may not re-run its failed jobs (TransientRerunRefused). A
	// NewlyEscala result with RerunRefused is escalated for that reason, not
	// for spent budget.
	RerunRefused bool
	// BaseRedHold is set on the first pass that sees a head red only on
	// checks that are also red on the base branch (Observation.BaseRedChecks
	// covering every failing check). The caller posts BaseRedHoldCommentBody
	// once and then calls MarkBaseRedHeld; later passes on the same head
	// report Shared without BaseRedHold.
	BaseRedHold bool
}

type RunObservation struct {
	Key          string
	Title        string
	Repo         string
	Stage        string
	Gen          uint64
	WaitingOn    string
	WaitingSince time.Time
	Link         string
}

type RunEscalation struct {
	Key   string
	Gen   uint64
	Event escalatepkg.Event
}

// PruneAfter is how long a ledger entry survives after its PR stops
// appearing in the enumerated open set before it is dropped. Merged and
// closed PRs age out; a PR that merely fell out of ONE pass (a per-repo
// listing error, pagination hiccup) keeps its history — and, crucially, its
// Escalated marker — instead of being re-counted from zero and re-escalated
// with a fresh comment when it reappears.
const PruneAfter = 24 * time.Hour

// LabelUnparkGrace is how long after the needs-human label was confirmed a
// pass must be before the label's ABSENCE is trusted as a deliberate removal
// by a human (see Entry.LabelAppliedAt).
const LabelUnparkGrace = 5 * time.Minute

// Sweep folds a full enumeration pass into the ledger: increments attempt
// counts for red PRs with unseen head SHAs, clears entries for PRs that went
// green, prunes PRs no longer present, and reports which PRs crossed the
// escalation threshold on this pass. Pending observations (checks still
// running) are no-ops: they neither count nor clear (#5617, gap G2). The
// caller performs the side effects (comment, label, notify) and then calls
// MarkEscalated for each.
func (s *Store) Sweep(obs []Observation, threshold int) map[string]Result {
	if threshold <= 0 {
		threshold = DefaultThreshold
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	seen := make(map[string]bool, len(obs))
	results := make(map[string]Result, len(obs))
	for _, o := range obs {
		key := Key(o.Repo, o.Number)
		seen[key] = true
		e := s.entries[key]

		// Human-only policy holds never recover just because CI turns green.
		if e != nil && e.ReporterTrustReason != "" {
			e.UpdatedAt = s.now()
			results[key] = Result{Escalated: true, NeedsLabel: !o.Labeled}
			continue
		}

		// The forge label is authoritative in both directions.
		//
		// Label present: the PR IS escalated, whatever the ledger says. This
		// is what makes escalation idempotent across ledger loss (a wiped or
		// unwritable /data, a pruned entry, an amnesty pass): the comment can
		// never be posted twice onto a PR that already wears the label.
		if o.Labeled {
			if e == nil {
				e = &Entry{Machinery: MachineryVersion}
				s.entries[key] = e
			}
			// Already auto-un-parked on an earlier pass: the label removal has
			// not landed (or failed). Ask the caller to retry the removal, but
			// never re-escalate and never comment again.
			if e.AutoUnparked {
				e.UpdatedAt = s.now()
				results[key] = Result{Attempts: len(e.RedSHAs), Unparked: true}
				continue
			}
			// Auto-un-park #1: the head is green. Before this the labeled
			// branch returned here unconditionally, BEFORE the green branch
			// below, so a PR that had recovered stayed escalated in the ledger
			// and on the forge until a human noticed (hivecommons/hive#9473).
			//
			// Only an escalation this ledger raised (RaisedHere) is lifted,
			// and never one on a PR parked for a person's decision
			// (AwaitingDecision). A needs-human an agent or a person placed
			// is not a CI escalation, so a green head does not answer it:
			// it stays until a person removes it (hivecommons/hive#23096,
			// where a governance "owner must approve" ask was lifted ten
			// minutes after it was asked and the PR merged unanswered). An
			// entry written before RaisedHere existed reads false and keeps
			// its label for a person to lift.
			if !o.Red && !o.Pending && e.RaisedHere && !o.AwaitingDecision {
				s.unparkLocked(e)
				results[key] = Result{
					Unparked:     true,
					UnparkReason: "CI is green on the current head — returning this PR to the automated lane.",
				}
				continue
			}
			// Auto-un-park #1b: every required check passed on the head and
			// only checks outside the required set are red. Such a head is
			// Pending (since hivecommons/hive#15803 an advisory-only red
			// draws no fix kick and counts no attempt), so #1 never fires for
			// it and the label stayed until a person took it off, although
			// GitHub would merge the PR as it stands. Only an escalation the
			// hive raised itself is lifted here: a person's needs-human, or
			// one this ledger merely observed, waits for a fully green head.
			if e.RaisedHere && o.RequiredGreen && !o.AwaitingDecision {
				s.unparkLocked(e)
				results[key] = Result{
					Unparked:     true,
					UnparkReason: RequiredGreenUnparkReason,
				}
				continue
			}
			// Auto-un-park #2: this PR was escalated over shared breakage (a
			// red base branch, a runner outage) and those checks are no longer
			// shared. The PR was never the problem, so it must not need a human
			// to take the label off once the incident clears.
			if o.Red && len(e.SharedAtEscalation) > 0 && !anyStillShared(o.SharedChecks, e.SharedAtEscalation) {
				cleared := strings.Join(e.SharedAtEscalation, ", ")
				s.unparkLocked(e)
				results[key] = Result{
					Unparked: true,
					UnparkReason: fmt.Sprintf(
						"The shared CI breakage this escalation was raised over (%s) has cleared — returning this PR to the automated lane.",
						cleared),
				}
				continue
			}
			// Auto-un-park #3: the hive itself applied the label (LabelApplied
			// — a human's needs-human is never touched) and every check now
			// red on the head is red on the base branch too. The attempts
			// that escalated it were spent against a red baseline; the PR is
			// held, not parked, until the base recovers (hivecommons/hive
			// 2026-10-20, #13258). The un-park comment is the hold notice.
			if e.LabelApplied && baseRedHold(o) {
				checks := strings.Join(o.BaseRedChecks, ", ")
				s.unparkLocked(e)
				e.BaseRedHeldSHA = o.HeadSHA
				results[key] = Result{
					Unparked:     true,
					UnparkReason: baseRedUnparkReason(checks, o.SharedCIIncident),
				}
				continue
			}
			e.Escalated = true
			if !e.LabelApplied {
				e.LabelApplied = true
				e.LabelAppliedAt = s.now()
			}
			e.Machinery = MachineryVersion
			if o.Red && !o.Shared {
				s.recordRedHeadLocked(e, o)
			}
			if o.Excerpt != "" {
				e.LastExcerpt = o.Excerpt
			}
			e.UpdatedAt = s.now()
			results[key] = Result{
				Attempts:      len(e.RedSHAs),
				Escalated:     true,
				ReEngagements: e.ReEngagements,
				SharedChecks:  o.SharedChecks,
				Shared:        o.Shared,
			}
			continue
		}
		// The label is gone: whatever an earlier auto-un-park asked for has
		// landed, so stop asking for it.
		if e != nil && e.AutoUnparked {
			e.AutoUnparked = false
		}
		// The hive raised this escalation but its needs-human never landed
		// (the AddLabels call failed, so NeedsLabel would retry it), and the
		// head now qualifies for the required-green lift. Adding the label
		// only for the next pass to remove it again would page a person and
		// then retract it, so the entry is returned to the automated lane
		// here, quietly: no label to remove and no comment. AutoUnparked
		// stays false, because there is no removal to retry and a later
		// needs-human on this PR is not the hive's.
		if e != nil && e.Escalated && e.RaisedHere && !e.LabelApplied && o.RequiredGreen {
			s.unparkLocked(e)
			e.AutoUnparked = false
			results[key] = Result{}
			continue
		}
		// Label absent but the ledger says we escalated AND confirmed the
		// label: a human took the label off to return the PR to the automated
		// lane ("Remove the needs-human label after addressing the root
		// cause"). Honour that — fresh budget, fresh distinct-SHA count —
		// instead of leaving the ledger's Escalated flag to keep the PR
		// hands-off forever, which is what happened before.
		if e != nil && e.Escalated && e.LabelApplied && s.now().Sub(e.LabelAppliedAt) >= LabelUnparkGrace {
			e.Escalated = false
			e.RaisedHere = false
			e.LabelApplied = false
			e.LabelAppliedAt = time.Time{}
			e.RedSHAs = nil
			e.ReEngagements = 0
			e.LastReEngagedAt = time.Time{}
			// A person returned the PR to the lane: a fresh transient
			// triage on the same head earns one more re-run.
			e.TransientRerunSHA = ""
			clearDiagnosedFix(e)
			e.UpdatedAt = s.now()
		}

		if o.Pending || (o.Red && o.Shared) {
			// Inconclusive pass: keep the entry exactly as it is. It is
			// neither a converged loop (which would clear history) nor a new
			// failed attempt. Report the current state so callers keep
			// treating an already-escalated PR as hands-off.
			//
			// A red pass whose failing checks are ALL shared (a broken base
			// branch, a fleet-wide runner outage) carries exactly as much
			// information about this PR's fix loop as a pending one: none. It
			// used to advance the attempt count, which is how one gocache
			// outage escalated twelve unrelated PRs in a morning
			// (hivecommons/hive#9473).
			hold := baseRedHold(o) && o.HeadSHA != "" && (e == nil || e.BaseRedHeldSHA != o.HeadSHA)
			if e == nil && hold {
				// A fresh PR red only on the base's checks still gets its
				// hold notice once; the entry carries nothing else and is
				// dropped as soon as the head goes green.
				e = &Entry{Machinery: MachineryVersion}
				s.entries[key] = e
			}
			if e != nil {
				e.UpdatedAt = s.now()
				results[key] = Result{
					Attempts:      len(e.RedSHAs),
					Escalated:     e.Escalated,
					Exhausted:     e.ReEngagements >= MaxReEngagements,
					NeedsLabel:    e.Escalated && !e.LabelApplied,
					ReEngagements: e.ReEngagements,
					SharedChecks:  o.SharedChecks,
					Shared:        o.Shared,
					BaseRedHold:   hold,
				}
			}
			continue
		}
		if !o.Red {
			// Green: the loop converged — forget the history entirely so a
			// future regression on the same PR starts a fresh count.
			delete(s.entries, key)
			continue
		}
		if e == nil {
			e = &Entry{Machinery: MachineryVersion}
			s.entries[key] = e
		}
		// Machinery amnesty (see MachineryVersion): attempts and escalations
		// burned under an older fix-dispatch generation are wiped once, and
		// the distinct-SHA ledger restarts, so the CURRENT machinery gets its
		// own budget before a human is paged again. Without the RedSHAs reset
		// the very next sweep would re-escalate on the old ledger. (A PR that
		// still wears the label was handled above and stays parked: the
		// forge, not the ledger, is the record of escalation.)
		if e.Machinery < MachineryVersion {
			e.Machinery = MachineryVersion
			e.ReEngagements = 0
			e.LastReEngagedAt = time.Time{}
			e.Escalated = false
			e.RaisedHere = false
			e.LabelApplied = false
			e.RedSHAs = nil
			e.RedTrees = nil
		}
		// Reviewer-verdict reconciliation (#5511, gap G1): the reviewer lane's
		// REPAIR/DE-ESCALATE verdict is expressed as label edits only —
		// needs-human removed, reviewer-passed added — usually via a direct
		// `gh pr edit` the hub never observes. Without syncing that verdict
		// into the ledger the entry stays Escalated forever, and if the
		// reviewer's pushed fix goes red again the PR is orphaned: the fix
		// lane and the reaper skip escalated rows, reviewer-passed excludes it
		// from the reviewer lane, and NewlyEscala requires !Escalated so
		// needs-human can never re-fire (proven by the Spin model in
		// src/formal/escalation, property P5). Reset the entry the way
		// machinery amnesty does — un-escalate, restart the distinct-SHA
		// ledger, fresh re-engagement budget, Machinery untouched — so the PR
		// re-enters the normal lifecycle. A later re-escalation then fires
		// normally, and the reviewer-passed label routes it to a human rather
		// than back to the reviewer.
		if e.Escalated && containsLabel(o.Labels, ReviewerPassedLabel) && !containsLabel(o.Labels, NeedsHumanLabel) {
			e.Escalated = false
			e.RaisedHere = false
			e.RedSHAs = nil
			e.RedTrees = nil
			e.ReEngagements = 0
			e.TransientRerunSHA = ""
			// Remember WHAT the reviewer left on the branch and WHEN, so a
			// later re-escalation can hand the human the reviewer's context
			// instead of a bare label (#5617 item 3). Keyed on the SHA so a
			// repeat reconciliation of the same verdict cannot walk the
			// timestamp forward and misdate the hand-off.
			if e.ReviewerPassedSHA != o.HeadSHA {
				e.ReviewerPassedSHA = o.HeadSHA
				e.ReviewerPassedAt = s.now()
			}
		}
		s.recordRedHeadLocked(e, o)
		// Maintain the zero-API staleness clock: a change of red head SHA means
		// the branch moved (a fix was pushed, still red) — reset the first-seen
		// time and the per-SHA re-engagement counter so a freshly-pushed red SHA
		// is treated as "just started", not stale.
		if o.Excerpt != "" {
			e.LastExcerpt = o.Excerpt
		}
		e.UpdatedAt = s.now()
		// A PR whose CURRENT red SHA has exhausted its re-engagement budget has
		// had every automated nudge it is going to get. If no new SHA ever
		// appears — fix attempts are not even being PUSHED, e.g. the agents lost
		// their write credentials (kubestellar/console, 2026-08-22: eight red
		// PRs re-engaged every cycle for 15h with zero pushes) — the distinct-SHA
		// count can never advance, so without this clause the PR sits in limbo
		// forever: nudged, never fixed, never handed to a human. Budget
		// exhaustion on an unchanged red SHA is therefore escalation-worthy in
		// its own right.
		exhausted := e.ReEngagements >= MaxReEngagements
		noPusher := o.NoPushCapableFixer && !o.CIRunning
		rerunRefused := o.TransientTriaged && !o.CIRunning && e.transientRerunForbidden(o.HeadSHA)
		newly := !e.Escalated && (len(e.RedSHAs) >= threshold || exhausted || noPusher || rerunRefused)
		if newly {
			// Remember which checks were shared at escalation time so a later
			// pass can un-park the PR by itself once the shared incident
			// clears (see the labeled branch above).
			e.SharedAtEscalation = append([]string(nil), o.SharedChecks...)
		}
		results[key] = Result{
			Attempts:      len(e.RedSHAs),
			Escalated:     e.Escalated,
			NewlyEscala:   newly,
			Exhausted:     exhausted && len(e.RedSHAs) < threshold,
			NeedsLabel:    e.Escalated && !e.LabelApplied,
			ReEngagements: e.ReEngagements,
			SharedChecks:  o.SharedChecks,
			NoPusher:      noPusher,
			RerunRefused:  rerunRefused,
		}
	}
	// Prune PRs that left the open set (merged or closed) — but only once
	// they have been gone for PruneAfter, so one pass that failed to list a
	// repo does not erase the ledger for every PR in it.
	now := s.now()
	for key, e := range s.entries {
		if !seen[key] && now.Sub(e.UpdatedAt) >= PruneAfter {
			delete(s.entries, key)
		}
	}
	s.saveLocked()
	return results
}

func (s *Store) SweepRuns(obs []RunObservation, timeout time.Duration, severity escalatepkg.Severity) []RunEscalation {
	if timeout <= 0 {
		return nil
	}
	if !escalatepkg.SeverityAtLeast(severity, escalatepkg.SeverityInfo) {
		severity = escalatepkg.SeverityDecision
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	seen := make(map[string]bool, len(obs))
	events := make([]RunEscalation, 0)
	for _, o := range obs {
		if strings.TrimSpace(o.Key) == "" {
			continue
		}
		key := runWaitKey(o.Key)
		seen[key] = true
		if o.WaitingOn != "human" || o.WaitingSince.IsZero() || now.Sub(o.WaitingSince) < timeout {
			continue
		}
		e := s.entries[key]
		if e == nil {
			e = &Entry{Machinery: MachineryVersion}
			s.entries[key] = e
		}
		e.UpdatedAt = now
		if e.RunWaitEscalatedGen == o.Gen {
			continue
		}
		events = append(events, RunEscalation{
			Key: o.Key,
			Gen: o.Gen,
			Event: escalatepkg.Event{
				Severity: severity,
				Title:    fmt.Sprintf("Run checkpoint waiting: %s", o.Key),
				Body:     runWaitEventBody(o, now),
				Link:     o.Link,
			},
		})
	}
	for key, e := range s.entries {
		if strings.HasPrefix(key, runWaitEntryPrefix) && !seen[key] && now.Sub(e.UpdatedAt) >= PruneAfter {
			delete(s.entries, key)
		}
	}
	s.saveLocked()
	return events
}

func (s *Store) MarkRunWaitEscalated(key string, gen uint64) {
	if strings.TrimSpace(key) == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entryKey := runWaitKey(key)
	e := s.entries[entryKey]
	if e == nil {
		e = &Entry{Machinery: MachineryVersion}
		s.entries[entryKey] = e
	}
	e.RunWaitEscalatedGen = gen
	e.UpdatedAt = s.now()
	s.saveLocked()
}

const runWaitEntryPrefix = "run-wait:"

func runWaitKey(key string) string {
	return runWaitEntryPrefix + key
}

func runWaitEventBody(o RunObservation, now time.Time) string {
	parts := []string{
		fmt.Sprintf("Run: %s", o.Key),
		fmt.Sprintf("Stage: %s", firstNonEmpty(o.Stage, "unknown")),
		fmt.Sprintf("Generation: %d", o.Gen),
		fmt.Sprintf("Waiting since: %s", o.WaitingSince.UTC().Format(time.RFC3339)),
		fmt.Sprintf("Wait age: %s", now.Sub(o.WaitingSince).Round(time.Second)),
	}
	if o.Title != "" && o.Title != o.Key {
		parts = append(parts, "Title: "+o.Title)
	}
	if o.Repo != "" {
		parts = append(parts, "Repo: "+o.Repo)
	}
	return strings.Join(parts, "\n")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// recordRedHeadLocked folds one red observation's head into the entry: the
// distinct-attempt ledger and the zero-API staleness clock.
//
// An attempt is counted per TREE, not per commit. A `ci: retrigger` commit is
// a new head SHA over a byte-identical tree — the agent asked CI to run again,
// it did not attempt a fix — and counting those as distinct attempts escalated
// PRs whose only "three attempts" were one real commit and two retriggers
// (hivecommons/hive#9473). When the forge did not report a tree the SHA counts
// on its own, exactly as before.
//
// The staleness clock only STARTS once CI has settled: a head that is red on a
// completed check while other required checks are still running is not stuck,
// it is still reporting, and stamping FirstRedAt then let the re-engagement
// budget drain before the last shard finished (hivecommons/hive#9472).
func (s *Store) recordRedHeadLocked(e *Entry, o Observation) {
	if o.HeadSHA == "" {
		return
	}
	if !containsSHA(e.RedSHAs, o.HeadSHA) && !(o.HeadTree != "" && containsSHA(e.RedTrees, o.HeadTree)) {
		e.RedSHAs = appendSHA(e.RedSHAs, o.HeadSHA)
		if o.HeadTree != "" {
			e.RedTrees = appendSHA(e.RedTrees, o.HeadTree)
		}
	}
	if o.HeadSHA != e.CurRedSHA {
		e.CurRedSHA = o.HeadSHA
		e.FirstRedAt = time.Time{}
		e.ReEngagements = 0
		e.LastReEngagedAt = time.Time{}
	}
	if o.CIRunning {
		return
	}
	if e.FirstRedAt.IsZero() {
		e.FirstRedAt = s.now()
	}
}

// unparkLocked returns an escalated entry to the automated lane: the
// escalation state and the whole attempt ledger are cleared (a fresh story
// starts from here) and AutoUnparked is raised so the caller's needs-human
// removal is retried until a pass observes the label gone.
func (s *Store) unparkLocked(e *Entry) {
	e.Escalated = false
	e.RaisedHere = false
	e.LabelApplied = false
	e.LabelAppliedAt = time.Time{}
	e.RedSHAs = nil
	e.RedTrees = nil
	e.SharedAtEscalation = nil
	e.ReEngagements = 0
	e.LastReEngagedAt = time.Time{}
	e.CurRedSHA = ""
	e.FirstRedAt = time.Time{}
	e.AutoUnparked = true
	clearDiagnosedFix(e)
	e.UpdatedAt = s.now()
}

// anyStillShared reports whether any check that was shared when the PR
// escalated is STILL shared on this pass. False means the incident cleared.
func anyStillShared(current, atEscalation []string) bool {
	for _, c := range current {
		if containsSHA(atEscalation, c) {
			return true
		}
	}
	return false
}

// appendSHA appends sha to the distinct red-SHA history, bounded to
// maxTrackedSHAs (oldest dropped first).
func appendSHA(shas []string, sha string) []string {
	shas = append(shas, sha)
	if len(shas) > maxTrackedSHAs {
		shas = shas[len(shas)-maxTrackedSHAs:]
	}
	return shas
}

// MarkEscalated records that escalation side effects fired for the PR, so they
// are never repeated. The caller reaches it only after the hive posted its own
// escalation comment, so it is also the one place that sets RaisedHere.
func (s *Store) MarkEscalated(repo string, number int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[Key(repo, number)]; e != nil {
		e.Escalated = true
		e.RaisedHere = true
		clearDiagnosedFix(e)
		e.UpdatedAt = s.now()
	}
	s.saveLocked()
}

// RequiredGreenLiftDue reports that Sweep would lift the PR's needs-human
// on a required-green head (Observation.RequiredGreen): the hive raised the
// escalation itself, no reporter-trust hold stands, and no earlier un-park is
// still waiting for its label removal. The caller reads it to decide whether
// the label's provenance is worth one forge read before the observation
// reaches Sweep, so the read happens at most once per un-park.
func (s *Store) RequiredGreenLiftDue(repo string, number int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[Key(repo, number)]
	return e != nil && e.ReporterTrustReason == "" && e.Escalated && e.RaisedHere && !e.AutoUnparked
}

// DisownEscalation clears RaisedHere: the needs-human now on the PR was not
// last added by the hive (a person removed it and put it back), so it is
// theirs, and the required-green lift must never remove it. The entry stays
// escalated. Clearing it also stops the caller from reading the label's
// provenance again on later passes.
func (s *Store) DisownEscalation(repo string, number int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[Key(repo, number)]; e != nil && e.RaisedHere {
		e.RaisedHere = false
		e.UpdatedAt = s.now()
		s.saveLocked()
	}
}

// MarkLabelApplied records that the needs-human label is confirmed present
// on the forge for the PR. Call it after a successful AddLabels. From then on
// a pass that observes the label ABSENT is read as a deliberate human
// un-park (see Sweep), not as a failed label call to retry.
func (s *Store) MarkLabelApplied(repo string, number int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[Key(repo, number)]; e != nil {
		e.LabelApplied = true
		e.LabelAppliedAt = s.now()
		e.UpdatedAt = s.now()
	}
	s.saveLocked()
}

// MarkBaseRedHeld records that the base-branch-red hold comment was posted
// for headSHA, so Sweep stops asking for it until the head moves.
func (s *Store) MarkBaseRedHeld(repo string, number int, headSHA string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[Key(repo, number)]
	if e == nil {
		e = &Entry{Machinery: MachineryVersion}
		s.entries[Key(repo, number)] = e
	}
	e.BaseRedHeldSHA = headSHA
	e.UpdatedAt = s.now()
	s.saveLocked()
}

// SetReporterTrustReason registers (or releases) a policy gate without
// overwriting an independent CI escalation. The return value reports that
// independent escalation, so callers must retain its needs-human label.
func (s *Store) SetReporterTrustReason(repo string, number int, reason string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := Key(repo, number)
	e := s.entries[key]
	if e == nil {
		if reason == "" {
			return false
		}
		e = &Entry{Machinery: MachineryVersion}
		s.entries[key] = e
	}
	if e.ReporterTrustReason == reason {
		return e.Escalated
	}
	if reason == "" && e.ReporterTrustReason != "" && !e.Escalated {
		// The released gate's needs-human was the hive's own policy hold,
		// not a person's ask: the green lift may take it off, as it did
		// before that lift required RaisedHere (hivecommons/hive#23096).
		e.RaisedHere = true
	}
	e.ReporterTrustReason = reason
	e.UpdatedAt = s.now()
	s.saveLocked()
	return e.Escalated
}

// Excerpt returns the stored failure excerpt for a PR ("" if none).
func (s *Store) Excerpt(repo string, number int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[Key(repo, number)]; e != nil {
		return e.LastExcerpt
	}
	return ""
}

// IsEscalated reports an independent fix-loop reason to retain needs-human.
func (s *Store) IsEscalated(repo string, number int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[Key(repo, number)]
	return e != nil && e.Escalated
}

// Attempts returns the recorded failed-attempt count for a PR.
func (s *Store) Attempts(repo string, number int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[Key(repo, number)]; e != nil {
		return len(e.RedSHAs)
	}
	return 0
}

// ReviewerPass reports the reviewer-lane pass recorded for a PR: the head SHA
// the reviewer left on the branch, and when Sweep reconciled that verdict into
// the ledger. ok is false when no reviewer has ever passed on this PR — which
// is what routes the escalation sweep between the plain first-escalation
// comment and the structured hand-off note.
func (s *Store) ReviewerPass(repo string, number int) (sha string, at time.Time, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[Key(repo, number)]
	if e == nil || e.ReviewerPassedAt.IsZero() {
		return "", time.Time{}, false
	}
	return e.ReviewerPassedSHA, e.ReviewerPassedAt, true
}

// LabelAppliedAt reports when the needs-human label was confirmed applied to a
// PR (MarkLabelApplied). ok is false when the ledger has no such record.
func (s *Store) LabelAppliedAt(repo string, number int) (at time.Time, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[Key(repo, number)]
	if e == nil || !e.LabelApplied || e.LabelAppliedAt.IsZero() {
		return time.Time{}, false
	}
	return e.LabelAppliedAt, true
}

// nowFn is the store's clock, overridable for tests via SetClock.
func (s *Store) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now().UTC()
}

// SetClock overrides the store's time source. Intended for tests so staleness
// can be exercised deterministically without sleeping.
func (s *Store) SetClock(fn func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clock = fn
}

// ObserveRed folds a set of CI observations into the staleness clock WITHOUT
// touching the distinct-SHA attempt count that drives human escalation. It
// records the first-seen time of each PR's current red head SHA (resetting it
// when the SHA changes) and clears the record for PRs that went green. This is
// called early in the eval cycle so the claim-suppression guard (#3), the merge
// watcher (#2), and the reaper (#4) all read a consistent, current staleness
// signal within the same tick. Idempotent: re-observing the same red SHA leaves
// FirstRedAt unchanged.
func (s *Store) ObserveRed(obs []Observation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for _, o := range obs {
		key := Key(o.Repo, o.Number)
		if e := s.entries[key]; e != nil {
			e.observeDecisionPark(o.AwaitingDecision)
		}
		if o.Pending || (o.Red && o.Shared) {
			// Inconclusive pass (checks running, the check fetch failed, or
			// every failing check is shared/base breakage rather than this
			// PR's): neither red nor green, so the staleness clock keeps
			// whatever it had. Clearing it here would let a single API error
			// make a stuck PR look freshly red again on the next pass.
			continue
		}
		if !o.Red {
			// Green now: drop the staleness/re-engagement record so a future
			// regression starts a fresh clock. (Attempt history is managed by
			// Sweep, not here.)
			if e := s.entries[key]; e != nil {
				e.CurRedSHA = ""
				e.FirstRedAt = time.Time{}
				e.ReEngagements = 0
				e.LastReEngagedAt = time.Time{}
				e.TransientTriagedSHA = ""
				e.noteTransientRerunAnswered()
			}
			continue
		}
		if o.HeadSHA == "" {
			continue
		}
		e := s.entries[key]
		if e == nil {
			e = &Entry{Machinery: MachineryVersion, AwaitingDecision: o.AwaitingDecision}
			s.entries[key] = e
		}
		if o.HeadSHA != e.CurRedSHA {
			e.CurRedSHA = o.HeadSHA
			e.FirstRedAt = time.Time{}
			e.ReEngagements = 0
			e.LastReEngagedAt = time.Time{}
		}
		// The clock starts when CI SETTLES, not when the first shard reports
		// a failure: see recordRedHeadLocked (hivecommons/hive#9472).
		if !o.CIRunning && e.FirstRedAt.IsZero() {
			e.FirstRedAt = now
		}
		if o.Excerpt != "" {
			e.LastExcerpt = o.Excerpt
		}
		e.TransientTriagedSHA = ""
		if o.TransientTriaged {
			e.TransientTriagedSHA = o.HeadSHA
		} else {
			e.noteTransientRerunAnswered()
		}
		e.UpdatedAt = now
	}
	s.saveLocked()
}

// StaleRed reports whether the PR's CURRENT red head SHA (headSHA) has been
// unchanged and red for at least RedPRStaleAfter. It is the single source of
// truth for "this red PR is stuck, not churning". A PR whose headSHA does not
// match the tracked CurRedSHA (the branch moved and we have not observed it yet)
// is treated as NOT stale — fail safe toward leaving healthy/fresh PRs alone.
// Keys only off check state + commit staleness; nothing language-specific.
func (s *Store) StaleRed(repo string, number int, headSHA string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[Key(repo, number)]
	if e == nil || e.CurRedSHA == "" || headSHA == "" || e.CurRedSHA != headSHA {
		return false
	}
	if e.FirstRedAt.IsZero() {
		return false
	}
	return s.now().Sub(e.FirstRedAt) >= RedPRStaleAfter
}

// ClaimReleaseAfter is how long a red head may sit unchanged before the
// claim-release valve lets the covered issue go even though no re-engagement
// was ever delivered (an owner the fix loop could not reach). It is the
// whole re-engagement window — MaxReEngagements spaced by ReEngageCooldown —
// so an issue is never offered for a second PR while the first is still
// inside the hive's own repair budget.
const ClaimReleaseAfter = time.Duration(MaxReEngagements) * ReEngageCooldown

// AbandonedRed reports whether the hive has stopped repairing the PR's
// CURRENT red head SHA: the head is StaleRed AND the fix loop has given up
// on it — the PR was escalated to a human, the re-engagement budget for
// this head is spent, or the head has been red for ClaimReleaseAfter with
// nobody reachable to re-engage. It is the predicate the claim-release
// valve (FilterClaimedIssues, "Fix #3") must use instead of StaleRed: a
// red head that is merely stale is still being re-engaged by the reaper
// and the merge watcher, and releasing its issue then stages the issue
// 010-actionable while the covering PR reads 070-fixing — one piece of
// work with two owners (hivecommons/hive#16522).
func (s *Store) AbandonedRed(repo string, number int, headSHA string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[Key(repo, number)]
	if e == nil || e.CurRedSHA == "" || headSHA == "" || e.CurRedSHA != headSHA || e.FirstRedAt.IsZero() {
		return false
	}
	redFor := s.now().Sub(e.FirstRedAt)
	if redFor < RedPRStaleAfter {
		return false
	}
	return e.Escalated || e.ReEngagements >= MaxReEngagements || redFor >= ClaimReleaseAfter
}

// TryReEngage atomically decides whether the re-engagement paths (#2/#4) may
// dispatch another fix for the PR's current red head SHA, and if so records the
// attempt. It returns true at most MaxReEngagements times per red SHA: the cap
// is what stops a permanently-red, never-moving PR from being nudged every tick
// forever. A changed head SHA resets the counter (via ObserveRed/Sweep), so a
// PR that is actively being fixed is never blocked by the cap. Returns false
// once the cap is reached (the distinct-SHA escalation path then owns the PR).
//
// Prefer ReEngageEligible + RecordReEngagement on any path that can actually
// DELIVER a kick: budget must be spent on attempts an agent received, not on
// intentions (hivecommons/hive#9472).
func (s *Store) TryReEngage(repo string, number int, headSHA string) bool {
	return s.TryReEngageAfter(repo, number, headSHA, 0)
}

// TryReEngageAfter is TryReEngage with an explicit minimum spacing: the caller
// passes the owning agent's effective cadence so a budget of six attempts
// cannot be spent inside a single cadence window, where no kick the owner could
// answer would ever fit between two grants. The effective spacing is
// max(ReEngageCooldown, cooldown), capped at MaxReEngageCooldown.
func (s *Store) TryReEngageAfter(repo string, number int, headSHA string, cooldown time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.reEngageEligibleLocked(repo, number, headSHA, cooldown) {
		return false
	}
	s.recordReEngagementLocked(repo, number)
	s.saveLocked()
	return true
}

// ReEngageEligible reports whether a fix re-dispatch may be sent for the PR's
// current red head SHA, WITHOUT spending any budget. Callers that deliver a
// kick check this first and call RecordReEngagement only once the kick has been
// accepted, so an owner that is wedged, paused, or unreachable cannot burn the
// PR's budget and strand it in needs-human having never been asked to fix
// anything (hivecommons/hive#9472).
//
// It is not side-effect free: like TryReEngage it syncs a moved head SHA and
// applies machinery amnesty, both idempotent.
func (s *Store) ReEngageEligible(repo string, number int, headSHA string, cooldown time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	ok := s.reEngageEligibleLocked(repo, number, headSHA, cooldown)
	s.saveLocked()
	return ok
}

// RecordReEngagement spends one unit of the PR's re-engagement budget. Call it
// only after a fix kick has actually been delivered.
func (s *Store) RecordReEngagement(repo string, number int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recordReEngagementLocked(repo, number)
	s.saveLocked()
}

// EffectiveReEngageCooldown is the spacing actually enforced for an owner whose
// effective cadence is ownerCadence: never tighter than ReEngageCooldown, never
// looser than MaxReEngageCooldown.
func EffectiveReEngageCooldown(ownerCadence time.Duration) time.Duration {
	cooldown := ReEngageCooldown
	if ownerCadence > cooldown {
		cooldown = ownerCadence
	}
	if cooldown > MaxReEngageCooldown {
		cooldown = MaxReEngageCooldown
	}
	return cooldown
}

func (s *Store) reEngageEligibleLocked(repo string, number int, headSHA string, cooldown time.Duration) bool {
	key := Key(repo, number)
	e := s.entries[key]
	if e == nil {
		e = &Entry{Machinery: MachineryVersion}
		s.entries[key] = e
	}
	// If the tracked SHA differs from the observed head, sync to the observed
	// head and reset the counter — the branch moved.
	if headSHA != "" && headSHA != e.CurRedSHA {
		e.CurRedSHA = headSHA
		e.FirstRedAt = s.now()
		e.ReEngagements = 0
		e.LastReEngagedAt = time.Time{}
	}
	// Machinery amnesty: attempts burned under an older fix-dispatch
	// generation don't count against the current one. Grant one fresh set
	// and pull the PR back out of the escalated (needs-human) state so the
	// current machinery gets its own chance before a human is paged again.
	if e.Machinery < MachineryVersion {
		e.Machinery = MachineryVersion
		e.ReEngagements = 0
		e.LastReEngagedAt = time.Time{}
		e.Escalated = false
		e.RaisedHere = false
		e.LabelApplied = false
		e.LabelAppliedAt = time.Time{}
		e.RedSHAs = nil
		e.RedTrees = nil
	}
	// An escalated (needs-human) entry is out of the automated lane entirely:
	// re-engaging it would burn budget on a PR the fix loop is standing down
	// from and let a caller log "re-engaged fix loop" for a human-parked PR
	// (#5511, gap G3 — the merge-request watcher's terminal path reaches here
	// without consulting the escalated set, unlike the governor reaper). The
	// amnesty above may have just un-escalated an older-generation entry, in
	// which case re-engagement proceeds on its fresh budget as intended.
	if e.Escalated || e.ReporterTrustReason != "" {
		return false
	}
	// The fixer said this head cannot be fixed without the decision the PR
	// is parked on: another kick would only re-ask it (hivecommons/hive#22265).
	if decisionBlockedLocked(e) {
		return false
	}
	if e.ReEngagements >= MaxReEngagements {
		return false
	}
	// Budget is spent at agent pace, not tick pace: a stale red SHA re-reads as
	// stale every tick, so without this the whole budget evaporates in minutes.
	if !e.LastReEngagedAt.IsZero() && s.now().Sub(e.LastReEngagedAt) < EffectiveReEngageCooldown(cooldown) {
		return false
	}
	return true
}

func (s *Store) recordReEngagementLocked(repo string, number int) {
	e := s.entries[Key(repo, number)]
	if e == nil {
		return
	}
	e.ReEngagements++
	e.LastReEngagedAt = s.now()
	e.UpdatedAt = s.now()
}

// ReEngagements returns how many re-engagements have fired for the PR's current
// red SHA. Exposed for tests and observability.
func (s *Store) ReEngagements(repo string, number int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[Key(repo, number)]; e != nil {
		return e.ReEngagements
	}
	return 0
}

func (s *Store) saveLocked() {
	if s.path == "" {
		return
	}
	data, err := json.MarshalIndent(s.entries, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(s.path), 0o755)
	tmp := s.path + ".tmp"
	if os.WriteFile(tmp, data, 0o644) == nil {
		_ = os.Rename(tmp, s.path)
	}
}

func containsSHA(shas []string, sha string) bool {
	for _, s := range shas {
		if s == sha {
			return true
		}
	}
	return false
}

func containsLabel(labels []string, label string) bool {
	for _, l := range labels {
		if l == label {
			return true
		}
	}
	return false
}

// ReviewerHandoff is the record of a completed reviewer-lane pass, carried
// into the escalation comment when a PR the reviewer already adjudicated goes
// red again. SHA is the head commit the reviewer left on the branch; At is
// when Sweep reconciled that verdict into the ledger.
type ReviewerHandoff struct {
	SHA string
	At  time.Time
}

// FixerCandidate is one agent the fix loop considered for a PR and why it was
// ruled out.
type FixerCandidate struct {
	Name   string
	Mode   string
	Reason string
}

// NoPusherDetail explains a no-push-capable-fixer escalation.
type NoPusherDetail struct {
	// Owner and OwnerMode are the agent that owns the PR and its mode.
	Owner     string
	OwnerMode string
	// Candidates are the fixers considered, with the reason each was refused.
	Candidates []FixerCandidate
	// Suggested is the agent to name as review.fixer_agent; SuggestedMode is
	// the mode it needs, empty when it already pushes.
	Suggested     string
	SuggestedMode string
}

// DraftFix is a ready-to-apply branch holding another agent's repair.
type DraftFix struct {
	Branch string
}

// NoPusherSnippet renders the hive.yaml excerpt that gives the hive a
// push-capable fixer.
func NoPusherSnippet(d NoPusherDetail) string {
	agent, mode := d.Suggested, d.SuggestedMode
	if agent == "" {
		agent, mode = "quality", "ISSUES_AND_PRS"
	}
	var b strings.Builder
	b.WriteString("review:\n  fixer_agent: " + agent + "\n  fixer_fallback_agents: [ci-maintainer]\n")
	if mode != "" {
		b.WriteString("agents:\n  " + agent + ":\n    enabled: true\n    mode: " + mode + "\n")
	}
	return b.String()
}

func writeNoPusherDetail(b *strings.Builder, d *NoPusherDetail, drafts []DraftFix) {
	if d != nil {
		fmt.Fprintf(b, "The PR is owned by agent `%s`", d.Owner)
		if d.OwnerMode != "" {
			fmt.Fprintf(b, ", which runs in mode `%s`. Only ISSUES_AND_PRS and above get a credential with contents:write", d.OwnerMode)
		}
		b.WriteString(". Fixers considered:\n\n")
		for _, c := range d.Candidates {
			fmt.Fprintf(b, "- `%s`", c.Name)
			if c.Mode != "" {
				fmt.Fprintf(b, " (%s)", c.Mode)
			}
			fmt.Fprintf(b, ": %s\n", c.Reason)
		}
		b.WriteString("\nTo let the hive repair it by itself, set this in hive.yaml:\n\n```yaml\n")
		b.WriteString(NoPusherSnippet(*d))
		b.WriteString("```\n\n")
		b.WriteString("Until a fixer is configured the hive will not re-dispatch fixes for this PR; once one is, remove `" + NeedsHumanLabel + "` and the loop resumes.\n\n")
	}
	if len(drafts) > 0 {
		b.WriteString("**A draft fix already exists.** Another agent pushed it but could not open a second PR. Apply it with:\n\n```sh\n")
		for _, dr := range drafts {
			fmt.Fprintf(b, "git fetch origin %s && git merge --no-edit FETCH_HEAD   # on this PR's branch, then push\n", dr.Branch)
		}
		b.WriteString("```\n\n")
	}
}

// Evidence is everything the escalation comment renders about one PR.
type Evidence struct {
	// Attempts is the number of distinct fix attempts (red heads with
	// distinct trees) recorded for the PR.
	Attempts int
	// FailingChecks names the checks red on the head, SharedChecks the subset
	// of those that are shared/base breakage rather than this PR's defect.
	FailingChecks []string
	SharedChecks  []string
	Excerpt       string
	// Exhausted selects the wording for the second trigger: the re-engagement
	// budget ran out on a head SHA that never moved (no fix was ever pushed),
	// as opposed to the distinct-SHA threshold ("N fix attempts, still red").
	Exhausted bool
	// ReEngagements is how many fix kicks were actually DELIVERED. The
	// exhausted wording quotes it rather than the MaxReEngagements constant:
	// telling a human about six re-dispatches that were never sent sent them
	// hunting for a bug in the PR instead of in the delivery path
	// (hivecommons/hive#9472).
	ReEngagements int
	// NoPusher selects the wording for an escalation raised because no agent
	// of this hive can push a repair to the PR (hivecommons/hive#20677).
	NoPusher bool
	// NoPusherDetail names who owns the PR and why each candidate fixer was
	// ruled out; it makes the NoPusher wording actionable. nil renders the
	// generic wording.
	NoPusherDetail *NoPusherDetail
	// RerunRefused selects the wording for an escalation raised because an
	// agent traced the failure to infrastructure and the hive may not re-run
	// the failed jobs.
	RerunRefused bool
	// DraftFixes are branches another agent pushed with a repair it could not
	// open as a PR (hivecommons/hive#24923); they are offered ready to apply.
	DraftFixes []DraftFix
	// AgentNote is the latest note an agent left on the escalated head,
	// quoted so the person sees the blocker the fixer named, not only the
	// check annotations (hivecommons/hive#22265). nil when there is none.
	AgentNote *AgentNote
}

// CommentBody renders the escalation comment posted on the PR. It leads with
// the raw CI evidence — the whole point is that a human (or the next agent
// pass) sees the actual error, not just "CI failed".
func CommentBody(ev Evidence) string {
	return commentBody(ev, nil)
}

// HandoffCommentBody renders the escalation comment for a PR that has ALREADY
// had a reviewer-lane pass (#5617 item 3). The lane is a one-pass ladder: a PR
// that re-escalates after `reviewer-passed` is excluded from the reviewer work
// list forever and belongs to a true human. Until now that human's only
// context was the label set — nothing distinguished a first escalation from a
// second one, nor said that a mechanical repair had already been tried and had
// not held. This body says both, and points at the reviewer's own audited
// record rather than restating it (the hub never saw the reviewer's reasoning;
// claiming to summarise it would be invention).
func HandoffCommentBody(ev Evidence, h ReviewerHandoff) string {
	return commentBody(ev, &h)
}

// UnparkCommentBody renders the one-line note posted when the sweep returns an
// escalated PR to the automated lane by itself (its head went green, or the
// shared CI incident behind the escalation cleared).
// BaseRedHoldMarker is the hidden marker on the base-branch-red hold
// comment, so the notice stays greppable and is never posted twice for one
// head.
const BaseRedHoldMarker = "<!-- hive-base-branch-red -->"

// BaseRedHoldCommentBody is the one-line hold notice for a head whose every
// failing check is red on the base branch too. incident, when non-zero,
// names the open [shared-ci] issue tracking the breakage.
func BaseRedHoldCommentBody(checks []string, incident int) string {
	var b strings.Builder
	b.WriteString(BaseRedHoldMarker)
	b.WriteString("\n⏸️ CI is red on the base branch (")
	b.WriteString(strings.Join(checks, ", "))
	b.WriteString("); holding until it recovers — this is not a failure in this PR, so no fix attempt is counted and no one needs to act here.")
	if incident > 0 {
		fmt.Fprintf(&b, " Tracked on the shared-CI incident #%d.", incident)
	}
	b.WriteString("\n")
	return b.String()
}

// RequiredGreenUnparkReason words the auto-un-park of an escalation the hive
// raised once every required check is green on the head and only checks
// outside the required set are still red (Observation.RequiredGreen).
const RequiredGreenUnparkReason = "Every required check is green on the current head; only non-required checks are red, so this PR returns to the automated lane."

// baseRedUnparkReason words the auto-un-park of an escalation the hive
// raised over a red base branch.
func baseRedUnparkReason(checks string, incident int) string {
	reason := fmt.Sprintf("CI is red on the base branch (%s) — not this PR's fault. The fix attempts that escalated it were spent against a red baseline; removing needs-human and holding until the base recovers.", checks)
	if incident > 0 {
		reason += fmt.Sprintf(" Tracked on the shared-CI incident #%d.", incident)
	}
	return reason
}

func UnparkCommentBody(reason string) string {
	return fmt.Sprintf("## ✅ Escalation cleared — back in the automated lane\n\n%s\n\nThe `%s` label has been removed; the fix loop owns this PR again.\n",
		reason, NeedsHumanLabel)
}

func commentBody(ev Evidence, h *ReviewerHandoff) string {
	attempts := ev.Attempts
	var b strings.Builder
	b.WriteString("## 🛑 Fix loop escalated — human attention needed\n\n")
	if ev.RerunRefused {
		b.WriteString("**What I need from you:** re-run the failed checks listed below. ")
		b.WriteString("A hive agent traced this failure to infrastructure, not to this change, so there is nothing to fix in the code. The hive tried to re-run the failed jobs itself, but GitHub does not allow its App to do that, and the repository's own re-run workflow (`ci-rerun-request.yml`) could not be asked for it or did not answer. ")
		b.WriteString("If the checks pass, the hive removes the `" + NeedsHumanLabel + "` label by itself.\n\n")
	} else if ev.NoPusher {
		b.WriteString("This PR is red and no agent of this hive can push a fix to its branch: the agent that owns it runs in a mode whose credential cannot push contents, and no push-capable fixer agent is configured and enabled. ")
		b.WriteString("Rather than re-dispatch rework that would be refused, the hive escalated it right away. Fix it by hand, or give the hive a push-capable fixer (`review.fixer_agent` / `review.fixer_fallback_agents`).\n\n")
		writeNoPusherDetail(&b, ev.NoPusherDetail, ev.DraftFixes)
	} else if ev.Exhausted {
		fmt.Fprintf(&b, "This PR has stayed red on the same commit through **%d delivered fix re-dispatch%s** with no new commit pushed (%d distinct red head%s seen). ", ev.ReEngagements, plural2(ev.ReEngagements), attempts, plural(attempts))
	} else {
		fmt.Fprintf(&b, "This PR has failed CI on **%d distinct fix attempts** (new commits, still red). ", attempts)
	}
	b.WriteString("The hive has stopped dispatching further automated fixes for it.\n\n")
	// A re-run refusal has nothing to repair in the code, so the reviewer
	// "second failure" block (fix attempts that did not hold) does not apply.
	if h != nil && !ev.RerunRefused {
		b.WriteString("### A reviewer already adjudicated this PR — this is the second failure\n\n")
		b.WriteString("The reviewer lane repaired or de-escalated this PR once and returned it to the\n")
		b.WriteString("automated lane; that is what the `" + ReviewerPassedLabel + "` label records.\n\n")
		if h.SHA != "" {
			fmt.Fprintf(&b, "- **Head commit the reviewer left on the branch:** `%s`\n", h.SHA)
		}
		if !h.At.IsZero() {
			fmt.Fprintf(&b, "- **Returned to the automated lane:** %s\n", h.At.UTC().Format(time.RFC3339))
		}
		fmt.Fprintf(&b, "- **Since then:** %d distinct fix attempts, all still red. That count is\n", attempts)
		b.WriteString("  measured FROM the reviewer's pass — the ledger restarts at the verdict.\n\n")
		b.WriteString("What the reviewer tried, and why it believed the repair sufficient, is recorded on\n")
		b.WriteString("this PR: look for its `Reviewer adjudication:` comment (posted through the hive\n")
		b.WriteString("relay and attributed as `agent_pr_reviewed`) and the matching advisory bead. Read\n")
		b.WriteString("that first — the repair it describes has now been tried and has not held, so\n")
		b.WriteString("repeating it is the one approach already known to fail here.\n\n")
		b.WriteString("**No further automated pass is coming.** One reviewer pass per PR is the whole\n")
		b.WriteString("ladder: the reviewer work list excludes `" + ReviewerPassedLabel + "` rows permanently, so from\n")
		b.WriteString("here this PR is a human's or it is nobody's.\n\n")
	}
	if !ev.NoPusher && len(ev.DraftFixes) > 0 {
		writeNoPusherDetail(&b, nil, ev.DraftFixes)
	}
	writeAgentNote(&b, ev.AgentNote)
	if len(ev.FailingChecks) > 0 {
		local, shared := splitShared(ev.FailingChecks, ev.SharedChecks)
		if len(local) > 0 {
			fmt.Fprintf(&b, "**Failing checks:** %s\n\n", strings.Join(local, ", "))
		}
		if len(shared) > 0 {
			// Naming these separately is the difference between a human
			// reading the PR's diff for a bug that is not there and reading
			// the incident that actually broke the check
			// (hivecommons/hive#9473).
			fmt.Fprintf(&b, "**Also red on the base branch / other open PRs (shared breakage, not this PR):** %s\n\n", strings.Join(shared, ", "))
		}
	}
	if ev.Excerpt != "" {
		b.WriteString("**Raw failure evidence (from the failing checks):**\n\n```\n")
		b.WriteString(ev.Excerpt)
		b.WriteString("\n```\n\n")
	}
	b.WriteString("Remove the `needs-human` label after addressing the root cause to return the PR to the automated fix lane.\n")
	return b.String()
}

// splitShared partitions the failing checks into PR-local and shared, each
// sorted, so the comment can name them separately.
func splitShared(failing, shared []string) (local, sharedOut []string) {
	for _, c := range uniqueStrings(failing) {
		if containsSHA(shared, c) {
			sharedOut = append(sharedOut, c)
		} else {
			local = append(local, c)
		}
	}
	sort.Strings(local)
	sort.Strings(sharedOut)
	return local, sharedOut
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// plural2 is plural for a noun whose plural takes "es" ("re-dispatches").
func plural2(n int) string {
	if n == 1 {
		return ""
	}
	return "es"
}

// NeedsHumanLabel is the label applied to escalated PRs. Kick builders exclude
// items carrying it from fix dispatch.
const NeedsHumanLabel = "needs-human"

// ReviewerPassedLabel marks a PR the reviewer lane (#5480) has repaired or
// de-escalated once. Canonical here because Sweep's reviewer-verdict
// reconciliation reads it against the ledger; the scheduler's reviewer lane
// (pkg/scheduler) re-exports it for the work-list builder and kick contract.
const ReviewerPassedLabel = "reviewer-passed"

// HasNeedsHumanLabel reports whether labels (as enumerated from the forge)
// contains NeedsHumanLabel. Case-insensitive: GitHub label matching is.
func HasNeedsHumanLabel(labels []string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, NeedsHumanLabel) {
			return true
		}
	}
	return false
}
