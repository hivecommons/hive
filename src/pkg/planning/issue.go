package planning

// Phase 4 planning intelligence: the GitHub-issue entry point. This file turns
// an actionable GitHub issue into an epic bead so it can be decomposed by the
// same machinery Phases 1-3 use. It is the shared, idempotent core behind both
// the dashboard "Plan this issue" click (Part A) and the `plan`-label auto-trigger
// (Part B): both call EpicFromIssue, then request decomposition.
//
// EpicFromIssue creates NO children and kicks NO agent — it only mints (or finds)
// the epic and stamps its metadata. Decomposition is driven separately (the
// dashboard kicks the architect out-of-band, then the plan-review flow materializes
// the children), keeping this function pure, fast, and safe to call every eval
// cycle. It never touches the agent-manager launch path.

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/classify"
	"github.com/hivecommons/hive/pkg/github"
)

// Issue metadata keys stamped on an epic minted from a GitHub issue. They let
// the dashboard/plan-review flow trace an epic back to its source issue and
// render a link, and let the classifier reuse the issue's labels.
const (
	// MetaIssueRepo records the source issue's "owner/repo".
	MetaIssueRepo = "issue_repo"
	// MetaIssueSourceType records the work source that produced the issue
	// ("github", "jira", "linear", ...). Empty means GitHub for older epics.
	MetaIssueSourceType = "issue_source_type"
	// MetaIssueExternalID records the source-native key for non-GitHub work
	// items (for example Jira ENG-7 or Linear ENG-7).
	MetaIssueExternalID = "issue_external_id"
	// MetaIssueNumber records the source issue's number (as a string).
	MetaIssueNumber = "issue_number"
	// MetaIssueURL records the source issue's HTML URL.
	MetaIssueURL = "issue_url"
	// MetaIssueLabels records the source issue's labels, comma-separated, so
	// deriveActor/epicLabels can route the epic (and its children) by label.
	MetaIssueLabels = "labels"
	// MetaSource records how an epic was created ("github-issue" here) so the
	// dashboard can distinguish issue-sourced epics from bd-created ones.
	MetaSource = "source"
	// MetaDecomposePending marks an epic that has been ACCEPTED for planning but
	// not yet decomposed by the architect — the request is queued. It is set at
	// mint time (alongside plan_status=draft) so the epic immediately surfaces in
	// the plan-review flow as "waiting to be built", and it makes the label
	// trigger idempotent (no re-kick while a decompose is already pending). The
	// architect clears it when it materializes the children.
	MetaDecomposePending = "decompose_pending"
	// MetaDecomposeKickedAt is the RFC3339 time of the most recent architect kick
	// for a pending epic. The label trigger runs every eval cycle; before this
	// marker existed it re-sent the same prompt every cycle for as long as the
	// epic stayed pending (hivecommons/hive#8010). A kick is not repeated until
	// DecomposeRekickAfter has passed.
	MetaDecomposeKickedAt = "decompose_kicked_at"
	// MetaDecomposeAttempts counts architect kicks for a pending epic. Once it
	// reaches DecomposeMaxAttempts without children appearing, the epic is
	// marked failed rather than kicked forever.
	MetaDecomposeAttempts = "decompose_attempts"
	// MetaDecomposeFailed marks an epic the architect was asked to decompose
	// DecomposeMaxAttempts times without producing children. It is a visible
	// stuck state (the PLANNING tile counts it separately from queued) and
	// stops the label trigger from spending another kick on it. A human
	// re-requesting the plan from the dashboard resets it.
	MetaDecomposeFailed = "decompose_failed"
	// MetaDecomposeFailedReason records why the last decomposition attempt did
	// not produce children: a plan file the daemon could not ingest, or no plan
	// arriving before the attempt cap (hivecommons/hive#25156). It is shown with
	// the stuck state so an operator sees the cause, not only the symptom.
	MetaDecomposeFailedReason = "decompose_failed_reason"
	// MetaDecomposedAt is the RFC3339 time a requested (decompose_pending)
	// decomposition finished materializing its children. It outlives the
	// pending marker so a later `bd decompose` of the same epic, on a copy of
	// the plan the daemon already ingested, is refused instead of building a
	// second child set (hivecommons/hive#25168). Epics never requested through
	// decompose_pending (run-plan imports) do not carry it and keep re-importing.
	MetaDecomposedAt = "decomposed_at"
)

// DecomposeRekickAfter is how long a pending epic waits after an architect kick
// before the label trigger may kick again. The architect's own cadence is
// hours; half an hour is long enough for a plan to be written and `bd
// decompose` to run, and short enough that a lost kick is retried the same day.
const DecomposeRekickAfter = 30 * time.Minute

// DecomposeMaxAttempts is the number of architect kicks a pending epic gets
// before it is marked decompose_failed instead of being kicked again.
const DecomposeMaxAttempts = 3

// decomposeNow is the clock the throttle reads; tests override it.
var decomposeNow = time.Now

// SourceGitHubIssue is the MetaSource value for epics minted from a GH issue.
const SourceGitHubIssue = "github-issue"

// externalRefPrefix namespaces issue-sourced epics' external refs so they never
// collide with other external-ref conventions.
const externalRefPrefix = "gh-"

// IssueRef returns the stable external ref for a GitHub issue: "gh-<repo>#<num>"
// when a repo and number are known, else the issue URL, else "". The ref is the
// idempotency key EpicFromIssue uses via FindByExternalRef, so it must be stable
// across eval cycles for the same issue.
func IssueRef(issue github.Issue) string {
	repo := strings.TrimSpace(issue.Repo)
	if repo != "" && issue.Number > 0 {
		return externalRefPrefix + repo + "#" + strconv.Itoa(issue.Number)
	}
	if repo != "" && strings.TrimSpace(issue.ExternalID) != "" {
		return "ws-" + repo + "!" + strings.TrimSpace(issue.ExternalID)
	}
	if u := strings.TrimSpace(issue.URL); u != "" {
		return u
	}
	return ""
}

// EpicFromIssue mints (or returns the existing) epic bead for a GitHub issue.
// body is the issue's description text (the github.Issue struct carries no body,
// so the caller supplies it — the dashboard from its request payload, the label
// trigger as ""); it is stored in the epic's Notes so BuildPrompt can plan
// against it.
//
// It is IDEMPOTENT: if an epic already exists for the issue's external ref, that
// epic is returned unchanged rather than duplicated — so it is safe to call on
// every eval cycle (Part B's label trigger) and on repeated clicks (Part A).
//
// The epic carries the issue title, the body in Notes (so BuildPrompt/epicBody
// pick it up), the issue's labels in "labels" metadata (so the classifier can
// route it), and issue_repo/issue_number/issue_url/source metadata for tracing.
// It creates NO children (plan_status starts as draft) — decomposition is a separate,
// caller-driven step (kick architect + plan-review), keeping this pure and cheap.
func EpicFromIssue(store *beads.Store, issue github.Issue, body string) (*beads.Bead, error) {
	if store == nil {
		return nil, fmt.Errorf("planning: bead store is nil")
	}
	title := strings.TrimSpace(issue.Title)
	if title == "" {
		return nil, fmt.Errorf("planning: issue has no title")
	}

	ref := IssueRef(issue)
	if ref == "" {
		return nil, fmt.Errorf("planning: issue has no stable ref (need repo+number or url)")
	}

	// Idempotency guard: an epic already minted for this issue wins, no dup.
	if existing := store.FindByExternalRef(ref); existing != nil {
		return existing, nil
	}

	// Derive the epic lane from the issue up front so the epic's actor is
	// meaningful even before decomposition; the classifier already knows lanes.
	c := classify.Classify(issue)

	// Bead priority is computed from the issue's labels via
	// governor.labels.priority, never chosen here: a mapped label above
	// none sets it deterministically (urgent=0 through low=3), anything
	// else keeps the medium default (hivecommons/hive#22215).
	priority := beads.PriorityMedium
	if scale := github.IssueLabelPriority(issue); scale != "" && scale != github.PriorityNone {
		priority = beads.Priority(github.BeadPriority(scale))
	}

	epic, err := store.Create(title, beads.TypeEpic, priority, string(c.Lane), ref)
	if err != nil {
		return nil, fmt.Errorf("planning: creating epic for issue %s: %w", ref, err)
	}
	// The hive mints this epic under the lane actor; stamp it so kick
	// outcomes do not count it as that agent's work (hivecommons/hive#20487).
	if err := store.MarkHiveFiled(epic.ID); err != nil {
		return nil, fmt.Errorf("planning: stamping provenance on epic %s: %w", epic.ID, err)
	}

	// Carry the issue body so BuildPrompt has DETAILS to plan against. Notes is
	// preferred by epicBody; set it via Update to keep a single persist.
	if b := strings.TrimSpace(body); b != "" {
		if err := store.Update(epic.ID, func(bd *beads.Bead) { bd.Notes = b }); err != nil {
			return nil, fmt.Errorf("planning: setting body on epic %s: %w", epic.ID, err)
		}
	}

	// Trace + state metadata. SetMetadata failures are underlying-persistence
	// errors; a failure here leaves a valid epic (external ref already set), so
	// surface it but the caller can still find the epic next cycle by ref.
	//
	// plan_status=draft + decompose_pending=true is the ACCEPTED-BUT-NOT-YET-BUILT
	// state: the epic shows up immediately in the plan-review flow ("awaiting
	// review") and the PLANNING tile ("pending"), so a queued request is visible
	// even when the architect is paused and hasn't decomposed it yet. Ready() gates
	// the (still non-existent) children on the draft status, so nothing is
	// claimable until a human approves the eventual plan.
	meta := map[string]string{
		MetaSource:           SourceGitHubIssue,
		MetaPlanStatus:       PlanStatusDraft,
		MetaDecomposePending: "true",
		MetaIssueRepo:        strings.TrimSpace(issue.Repo),
		MetaIssueSourceType:  strings.TrimSpace(issue.SourceType),
		MetaIssueExternalID:  strings.TrimSpace(issue.ExternalID),
		MetaIssueURL:         strings.TrimSpace(issue.URL),
		MetaIssueLabels:      strings.Join(issue.Labels, ","),
	}
	if issue.Number > 0 {
		meta[MetaIssueNumber] = strconv.Itoa(issue.Number)
	}
	for k, v := range meta {
		if v == "" {
			continue
		}
		if err := store.SetMetadata(epic.ID, k, v); err != nil {
			return nil, fmt.Errorf("planning: tagging %s on epic %s: %w", k, epic.ID, err)
		}
	}

	// Return the freshly-loaded epic so callers see the metadata/notes written
	// above (Get cannot fail here — the epic was just created in this store).
	refreshed, err := store.Get(epic.ID)
	if err != nil {
		return nil, fmt.Errorf("planning: reloading epic %s: %w", epic.ID, err)
	}
	return refreshed, nil
}

// DecomposePending reports whether an epic is accepted for planning but not yet
// decomposed by the architect (its decompose_pending marker is set). Callers use
// it to know a plan request is QUEUED — waiting on the architect — so the
// dashboard can surface the "architect paused" message and the label trigger
// knows there is still work to hand off.
func DecomposePending(epic *beads.Bead) bool {
	return epic != nil && epic.Meta(MetaDecomposePending) == "true"
}

// decomposeClaimPrefix is the value decompose_pending holds while one writer
// is materializing the plan: "claimed:<RFC3339 time>". It is neither "true"
// (so a second writer finds nothing to claim) nor absent (so a crash leaves a
// visible, reclaimable trace instead of a silently un-pending epic).
const decomposeClaimPrefix = "claimed:"

// DecomposeClaimStaleAfter is how long a materialization claim is honoured. A
// plan is turned into children in milliseconds; a claim older than this came
// from a writer that died mid-way and may be taken over.
const DecomposeClaimStaleAfter = 5 * time.Minute

// ErrDecomposeNotPending is returned by ClaimDecompose when the epic is no
// longer decompose_pending: another writer (the daemon ingest or a `bd
// decompose` run) has materialized the plan, or is doing so right now.
var ErrDecomposeNotPending = errors.New("planning: epic is not decompose_pending: already decomposed or being decomposed")

// ErrAlreadyDecomposed is returned when an epic still marked pending already
// has plan children, so materializing a plan again would duplicate them.
var ErrAlreadyDecomposed = errors.New("planning: epic already has plan children")

// ClaimDecompose atomically takes the right to materialize epicID's plan. The
// check that the epic is still "true"-pending and the switch to the claim value
// run inside one locked, cross-process-refreshed store update, so of the daemon
// ingest and a concurrent `bd decompose` exactly one proceeds and the other
// gets ErrDecomposeNotPending (hivecommons/hive#25168). A claim older than
// DecomposeClaimStaleAfter is treated as abandoned and taken over.
func ClaimDecompose(store *beads.Store, epicID string) error {
	claimed, err := claimDecomposeIfPending(store, epicID)
	if err == nil && !claimed {
		return ErrDecomposeNotPending
	}
	return err
}

// errDecomposeNotRequested aborts the claim update for an epic that carries no
// decompose_pending value at all; nothing is written.
var errDecomposeNotRequested = errors.New("planning: epic was not requested for decomposition")

// claimDecomposeIfPending is ClaimDecompose for a caller that does not know
// whether the epic was requested: it decides from the refreshed on-disk marker
// under the store lock, never from the caller's snapshot. It reports claimed
// when the marker was "true" (or a stale claim) and is now this writer's claim;
// (false, nil) when the epic carries no marker, so there is nothing to claim;
// and ErrDecomposeNotPending when another writer holds a live claim.
func claimDecomposeIfPending(store *beads.Store, epicID string) (bool, error) {
	now := decomposeNow()
	err := store.UpdateIf(epicID, func(b *beads.Bead) error {
		v := metaString(b, MetaDecomposePending)
		switch {
		case v == "":
			return errDecomposeNotRequested
		case v == "true":
		case strings.HasPrefix(v, decomposeClaimPrefix):
			// One staleness rule for the claim and the ingest's reclaim:
			// if they disagreed, one side would take over a claim the
			// other still honours.
			if !decomposeClaimStale(v, now) {
				return ErrDecomposeNotPending
			}
		default:
			return ErrDecomposeNotPending
		}
		if b.Metadata == nil {
			b.Metadata = map[string]interface{}{}
		}
		b.Metadata[MetaDecomposePending] = decomposeClaimPrefix + now.UTC().Format(time.RFC3339)
		return nil
	})
	if errors.Is(err, errDecomposeNotRequested) {
		return false, nil
	}
	return err == nil, err
}

// ReleaseDecomposeClaim hands a claimed epic back to the pending queue after a
// materialization failed, so the re-kick throttle and attempt cap see it
// again. It only touches an epic that still carries a claim value.
func ReleaseDecomposeClaim(store *beads.Store, epicID string) error {
	return store.UpdateIf(epicID, func(b *beads.Bead) error {
		if !strings.HasPrefix(metaString(b, MetaDecomposePending), decomposeClaimPrefix) {
			return nil
		}
		b.Metadata[MetaDecomposePending] = "true"
		return nil
	})
}

// decomposeClaimStale reports whether v is a claim value older than
// DecomposeClaimStaleAfter (or one whose time does not parse). It is the only
// statement of the rule: ClaimDecompose and ReclaimStaleDecomposeClaim both
// call it.
func decomposeClaimStale(v string, now time.Time) bool {
	if !strings.HasPrefix(v, decomposeClaimPrefix) {
		return false
	}
	at, err := time.Parse(time.RFC3339, strings.TrimPrefix(v, decomposeClaimPrefix))
	return err != nil || now.Sub(at) >= DecomposeClaimStaleAfter
}

// ReclaimStaleDecomposeClaim hands an abandoned claim back to the pending
// queue: a writer that panicked in materializeTasks, or whose
// ReleaseDecomposeClaim failed, leaves decompose_pending at a claim value that
// is neither "true" nor absent. Nothing that keys off DecomposePending (the
// ingest, the label trigger, DecomposeStuck) would see that epic again, so it
// would stay stuck with no visible state. It reports whether the claim was
// reset; a fresh claim, or any other value, is left alone.
func ReclaimStaleDecomposeClaim(store *beads.Store, epicID string) (bool, error) {
	now := decomposeNow()
	errNotStale := errors.New("claim not stale")
	err := store.UpdateIf(epicID, func(b *beads.Bead) error {
		// Re-checked under the store lock: a writer may have finished or
		// re-claimed since the caller's snapshot. Aborting skips the write.
		if !decomposeClaimStale(metaString(b, MetaDecomposePending), now) {
			return errNotStale
		}
		b.Metadata[MetaDecomposePending] = "true"
		return nil
	})
	if errors.Is(err, errNotStale) {
		return false, nil
	}
	return err == nil, err
}

// DecomposeClaimed reports whether a writer currently holds the
// materialization claim on epic (see ClaimDecompose).
func DecomposeClaimed(epic *beads.Bead) bool {
	return epic != nil && strings.HasPrefix(epic.Meta(MetaDecomposePending), decomposeClaimPrefix)
}

// ClearDecomposePending removes the pending marker once the architect has
// decomposed the epic (children materialized). It is a single metadata write; a
// failure is non-fatal (the marker is advisory — the tile would just show the
// epic as pending one cycle longer).
func ClearDecomposePending(store *beads.Store, epicID string) error {
	return store.Update(epicID, clearDecomposePendingKeys)
}

func clearDecomposePendingKeys(b *beads.Bead) {
	if b.Metadata == nil {
		return
	}
	for _, k := range []string{MetaDecomposePending, MetaDecomposeKickedAt, MetaDecomposeAttempts, MetaDecomposeFailed, MetaDecomposeFailedReason} {
		delete(b.Metadata, k)
	}
}

// MarkDecomposed is ClearDecomposePending for a requested decomposition whose
// children now exist: besides dropping the pending markers it stamps
// decomposed_at, which DecomposeFromOutput reads to refuse a second
// materialization of the same epic once the marker is gone
// (hivecommons/hive#25168).
func MarkDecomposed(store *beads.Store, epicID string) error {
	return store.Update(epicID, func(b *beads.Bead) {
		clearDecomposePendingKeys(b)
		if b.Metadata == nil {
			b.Metadata = map[string]interface{}{}
		}
		b.Metadata[MetaDecomposedAt] = decomposeNow().UTC().Format(time.RFC3339)
	})
}

// Decomposed reports whether epic's requested decomposition has already
// materialized children (see MarkDecomposed).
func Decomposed(epic *beads.Bead) bool {
	return epic != nil && epic.Meta(MetaDecomposedAt) != ""
}

// DecomposeFailed reports whether the architect was asked DecomposeMaxAttempts
// times to decompose this epic without children appearing. The epic is still
// pending (nothing was built) but it is STUCK, not queued, and the label
// trigger leaves it alone until a human re-requests it.
func DecomposeFailed(epic *beads.Bead) bool {
	return epic != nil && epic.Meta(MetaDecomposeFailed) == "true"
}

// DecomposeFailedReason returns the recorded reason the epic's decomposition
// has not produced children, or "" when none was recorded.
func DecomposeFailedReason(epic *beads.Bead) string {
	if epic == nil {
		return ""
	}
	return strings.TrimSpace(epic.Meta(MetaDecomposeFailedReason))
}

// DecomposeStuckAfter is how long a pending epic may sit after its last
// architect kick before the dashboard calls it stuck even without the
// explicit failure marker. The marker only lands on the label path (which
// re-kicks and counts); a button-kicked epic is kicked once and then waits,
// so age is the only signal that its architect never answered. 12h is three
// missed architect cycles at ACMM L5 (credit: Danathar, hivecommons/hive#8013).
const DecomposeStuckAfter = 12 * time.Hour

// DecomposeStuck is the display-side "this needs a human" test: the epic
// either exhausted its attempt budget (DecomposeFailed) or has been pending
// for DecomposeStuckAfter since it was last kicked with nothing to show.
func DecomposeStuck(epic *beads.Bead) bool {
	if epic == nil || !DecomposePending(epic) {
		return false
	}
	if DecomposeFailed(epic) {
		return true
	}
	at := DecomposeKickedAt(epic)
	return !at.IsZero() && decomposeNow().Sub(at) >= DecomposeStuckAfter
}

// DecomposeAttempts returns how many times the architect has been kicked for
// this epic since it was minted (or last reset).
func DecomposeAttempts(epic *beads.Bead) int {
	if epic == nil {
		return 0
	}
	n, _ := strconv.Atoi(epic.Meta(MetaDecomposeAttempts))
	return n
}

// DecomposeKickedAt returns the time of the most recent architect kick for this
// epic, or the zero time when it has never been kicked (or the marker is
// unreadable, which fails OPEN — an unreadable marker must not block a kick).
func DecomposeKickedAt(epic *beads.Bead) time.Time {
	if epic == nil {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, epic.Meta(MetaDecomposeKickedAt))
	if err != nil {
		return time.Time{}
	}
	return t
}

// ResetDecomposeAttempts clears the kick throttle and the failed marker so an
// explicit human re-request (the dashboard button) kicks the architect right
// now and gets a fresh DecomposeMaxAttempts budget. The pending marker stays.
func ResetDecomposeAttempts(store *beads.Store, epicID string) error {
	return store.Update(epicID, func(b *beads.Bead) {
		if b.Metadata == nil {
			return
		}
		for _, k := range []string{MetaDecomposeKickedAt, MetaDecomposeAttempts, MetaDecomposeFailed, MetaDecomposeFailedReason} {
			delete(b.Metadata, k)
		}
	})
}

// RecordDecomposeKick stamps the epic with the kick time and bumps the attempt
// counter. Called after a successful SendKick by every planning entry point so
// the throttle sees dashboard and label kicks alike.
func RecordDecomposeKick(store *beads.Store, epicID string, now time.Time) error {
	return store.Update(epicID, func(b *beads.Bead) {
		if b.Metadata == nil {
			b.Metadata = make(map[string]interface{})
		}
		n, _ := strconv.Atoi(metaString(b, MetaDecomposeAttempts))
		b.Metadata[MetaDecomposeKickedAt] = now.UTC().Format(time.RFC3339)
		b.Metadata[MetaDecomposeAttempts] = strconv.Itoa(n + 1)
	})
}

func metaString(b *beads.Bead, key string) string {
	if b == nil || b.Metadata == nil {
		return ""
	}
	if v, ok := b.Metadata[key].(string); ok {
		return v
	}
	return ""
}

// RequestDecomposeThrottled is RequestDecompose for the per-cycle label
// trigger: it refuses to kick a pending epic that was kicked less than
// DecomposeRekickAfter ago (DecomposeWaiting), marks an epic that has used its
// DecomposeMaxAttempts budget as failed instead of kicking it again
// (DecomposeFailedState), and records every kick it does send. The dashboard
// button does NOT go through here — a human clicking is an explicit request
// and resets the budget first (ResetDecomposeAttempts).
func RequestDecomposeThrottled(store *beads.Store, kicker DecomposeKicker, epic *beads.Bead) DecomposeState {
	if epic == nil {
		return DecomposeQueuedNoAgent
	}
	if DecomposeFailed(epic) {
		return DecomposeFailedState
	}
	now := decomposeNow()
	if at := DecomposeKickedAt(epic); !at.IsZero() && now.Sub(at) < DecomposeRekickAfter {
		return DecomposeWaiting
	}
	if DecomposeAttempts(epic) >= DecomposeMaxAttempts {
		if store != nil {
			_ = markDecomposeFailed(store, epic.ID)
		}
		return DecomposeFailedState
	}
	state := RequestDecompose(kicker, epic)
	if state == DecomposeKicked && store != nil {
		_ = RecordDecomposeKick(store, epic.ID, now)
	}
	return state
}

// markDecomposeFailed sets decompose_failed and records why. A reason already
// on the epic (a plan file the ingest rejected) is kept, since it names the
// actual cause; otherwise the reason is that no plan arrived at all.
func markDecomposeFailed(store *beads.Store, epicID string) error {
	return store.Update(epicID, func(b *beads.Bead) {
		if b.Metadata == nil {
			b.Metadata = make(map[string]interface{})
		}
		b.Metadata[MetaDecomposeFailed] = "true"
		if strings.TrimSpace(metaString(b, MetaDecomposeFailedReason)) == "" {
			b.Metadata[MetaDecomposeFailedReason] = fmt.Sprintf("no plan arrived after %d architect kicks", DecomposeMaxAttempts)
		}
	})
}

// HasPlanLabel reports whether any of the issue's labels is a plan trigger
// label using the default RFC #7993 vocabulary. A nil/empty label set returns
// false. Use HasPlanLabelIn when applying operator configuration.
func HasPlanLabel(issue github.Issue) bool {
	return HasPlanLabelIn(issue, DefaultDesignConfig())
}

// ArchitectAgentName is the agent that decomposes epics. It is the general
// architect lane (RFCs, refactor/perf scans) — decomposition is just one more
// job it does — so decomposition RESPECTS the architect's pause: a request for a
// paused architect queues (the epic stays decompose_pending) rather than
// force-unpausing it.
const ArchitectAgentName = "architect"

// PlanningMinACMMLevel is the lowest ACMM level at which issue planning is
// offered. The architect agent that decomposes epics is only SCHEDULED at ACMM
// L5 (4h cadence) and L6 (15m); it has no cadence at L1-L4 (see
// pkg/config/packs/level-{5,6}.yaml). Offering the ⧉ Plan button or honoring
// the `plan` label below L5 would mint an epic that nothing ever decomposes —
// it would sit in decompose_pending forever. Gate all planning entrypoints to
// this level.
const PlanningMinACMMLevel = 5

// PlanningLevelGateMessage is the user-facing explanation returned when planning
// is attempted below PlanningMinACMMLevel. It names the reason (the architect is
// not scheduled that low) and points at the fix.
const PlanningLevelGateMessage = "Planning requires ACMM level 5+ — the architect agent that decomposes plans is not scheduled below L5. Raise the level or manually assign the architect."

// PlanningAllowedAtLevel reports whether issue planning should be offered at the
// given ACMM level. It is the single source of truth for the L5+ gate shared by
// the dashboard handler and the label trigger.
func PlanningAllowedAtLevel(acmmLevel int) bool {
	return acmmLevel >= PlanningMinACMMLevel
}

// DecomposeKicker drives the architect out-of-band and reports whether it is
// currently paused. Both methods must be safe to call from the governor tick /
// an HTTP handler and must NOT touch the agent-launch mutex. *agent.Manager
// satisfies this via SendKick + IsPaused (each takes the manager lock itself,
// called off the launch path — the #1980/#2018/#2021 lesson).
type DecomposeKicker interface {
	SendKick(name, message string) error
	IsPaused(name string) bool
}

// DecomposeState is the outcome of RequestDecompose, so callers can surface the
// right message (toast / plan-review / PLANNING tile).
type DecomposeState string

const (
	// DecomposeKicked: the architect was available and was kicked to decompose now.
	DecomposeKicked DecomposeState = "kicked"
	// DecomposeQueuedPaused: the architect is PAUSED, so the request is queued —
	// the epic stays decompose_pending and will be built when the architect
	// resumes. The user must be told the pause is why nothing is happening.
	DecomposeQueuedPaused DecomposeState = "queued_paused"
	// DecomposeQueuedNoAgent: no architect/manager is wired, so the request is
	// queued for a later cycle (also covers the kick failing transiently).
	DecomposeQueuedNoAgent DecomposeState = "queued_no_agent"
	// DecomposeWaiting: the architect was kicked less than DecomposeRekickAfter
	// ago and has not produced children yet; no new kick was sent this cycle.
	DecomposeWaiting DecomposeState = "waiting"
	// DecomposeFailedState: the epic has used its DecomposeMaxAttempts kicks
	// without children appearing and is marked decompose_failed. Nothing more
	// is sent until a human re-requests the plan.
	DecomposeFailedState DecomposeState = "failed"
)

// ArchitectPausedMessage is the user-facing explanation shown wherever a plan is
// queued because the architect is paused. It names the deliberate pause as the
// cause and points at the fix.
const ArchitectPausedMessage = "⏸ Architect is paused — this plan won't be built until you resume the architect agent."

// RequestDecompose hands a pending epic off to the architect, RESPECTING its
// pause. It is the shared core behind the dashboard click and the label trigger:
//
//   - architect paused        → do NOT kick, do NOT unpause; leave the epic
//     decompose_pending and return DecomposeQueuedPaused so the caller shows the
//     "architect is paused" message.
//   - architect available     → kick it with the decomposition prompt and return
//     DecomposeKicked; the pending marker stays until the architect materializes
//     children (DecomposeFromOutput clears it).
//   - no manager / kick failed → return DecomposeQueuedNoAgent; the epic stays
//     pending and a later cycle retries.
//
// It never force-unpauses and only ever calls SendKick/IsPaused — never the
// launch-path mutex. epic must be the (already minted) pending epic.
func RequestDecompose(kicker DecomposeKicker, epic *beads.Bead) DecomposeState {
	if kicker == nil {
		return DecomposeQueuedNoAgent
	}
	if kicker.IsPaused(ArchitectAgentName) {
		return DecomposeQueuedPaused
	}
	if err := kicker.SendKick(ArchitectAgentName, BuildPrompt(epic)); err != nil {
		return DecomposeQueuedNoAgent
	}
	return DecomposeKicked
}

// LabelPlanResult summarizes one PlanIssuesFromLabels pass.
type LabelPlanResult struct {
	// Minted is the number of NEW epics created this pass (idempotent — an issue
	// already turned into an epic is not counted again).
	Minted int
	// Design summarizes Gate 1 actions taken before decomposition.
	Design DesignPlanResult
	// Kicked is the number of pending epics handed to an available architect.
	Kicked int
	// QueuedPaused is the number left queued because the architect is paused.
	QueuedPaused int
	// Waiting is the number of pending epics kicked recently enough that no
	// new kick was sent this cycle (hivecommons/hive#8010).
	Waiting int
	// Failed is the number of pending epics marked decompose_failed — either
	// already so at the start of the pass or tripped by it.
	Failed int
}

// LabelPlanSink observes PlanIssuesFromLabels decisions (audit + logging). Both
// callers implement it; either method may be a no-op. It keeps this function
// free of the dashboard/logging types so it is unit-testable in pkg/planning.
type LabelPlanSink interface {
	DesignSink
	// KickedPlan is called when a labeled issue's epic was handed to the architect.
	KickedPlan(epic *beads.Bead)
	// QueuedPlan is called when the plan is queued (architect paused or absent);
	// paused reports which case, so the caller can log the "architect paused"
	// message once.
	QueuedPlan(epic *beads.Bead, paused bool)
	// FailedPlan is called once, on the pass that marks an epic decompose_failed
	// after DecomposeMaxAttempts kicks produced no children.
	FailedPlan(epic *beads.Bead)
}

// PlanIssuesFromLabels is the Phase 4 Part B core using the default RFC #7993
// label vocabulary. See PlanIssuesFromLabelsWithConfig for the configured form.
func PlanIssuesFromLabels(store *beads.Store, kicker DecomposeKicker, issues []github.Issue, sink LabelPlanSink, mintErr func(ref string, err error), acmmLevel int) LabelPlanResult {
	return PlanIssuesFromLabelsWithConfig(store, kicker, issues, DefaultDesignConfig(), sink, mintErr, acmmLevel)
}

// PlanIssuesFromLabelsWithConfig is the configured label loop: for every issue
// that carries a plan label, a design label, or already has an epic minted from
// it, advance Gate 1 (design) first and only then request decomposition. The
// ACMM gate remains outside label semantics: below L5, the architect has no
// cadence, so this is a no-op.
func PlanIssuesFromLabelsWithConfig(store *beads.Store, kicker DecomposeKicker, issues []github.Issue, cfg DesignConfig, sink LabelPlanSink, mintErr func(ref string, err error), acmmLevel int) LabelPlanResult {
	var res LabelPlanResult
	if store == nil {
		return res
	}
	// Gate: the architect that decomposes/designs these epics is not scheduled
	// below L5. Minting here would create epics nothing ever progresses.
	if !PlanningAllowedAtLevel(acmmLevel) {
		return res
	}
	inFlight := countDesignsInFlight(store)
	for _, issue := range issues {
		ref := IssueRef(issue)
		existing := store.FindByExternalRef(ref)
		if !HasPlanLabelIn(issue, cfg) && !HasDesignLabel(issue, cfg) && existing == nil {
			continue
		}
		// The github.Issue carries no body; the epic plans against title + labels,
		// and BuildPrompt/BuildDesignPrompt send the issue URL so the architect
		// reads the body itself (hivecommons/hive#8010).
		epic, err := EpicFromIssue(store, issue, "")
		if err != nil {
			if mintErr != nil {
				mintErr(ref, err)
			}
			continue
		}
		if existing == nil {
			res.Minted++
		}
		// Gate 1: design-labeled epics (and epics already in the design state) do
		// not decompose until the approval label is observed.
		if stepDesign(store, kicker, issue, epic, cfg, sink, &res.Design, &inFlight) {
			continue
		}
		// Only hand off while still pending (not yet decomposed by the architect).
		if !DecomposePending(epic) {
			continue
		}
		// A failed epic is stuck, not queued: count it, do not kick it.
		if DecomposeFailed(epic) {
			res.Failed++
			continue
		}
		switch RequestDecomposeThrottled(store, kicker, epic) {
		case DecomposeKicked:
			res.Kicked++
			if sink != nil {
				sink.KickedPlan(epic)
			}
		case DecomposeWaiting:
			res.Waiting++
		case DecomposeFailedState:
			res.Failed++
			if sink != nil {
				// markDecomposeFailed wrote the reason via copy-on-write, so the
				// epic we hold is the pre-update snapshot; hand the sink the
				// stored bead so it can log the recorded reason.
				if fresh, err := store.Get(epic.ID); err == nil && fresh != nil {
					epic = fresh
				}
				sink.FailedPlan(epic)
			}
		case DecomposeQueuedPaused:
			res.QueuedPaused++
			if sink != nil {
				sink.QueuedPlan(epic, true)
			}
		case DecomposeQueuedNoAgent:
			if sink != nil {
				sink.QueuedPlan(epic, false)
			}
		}
	}
	return res
}
