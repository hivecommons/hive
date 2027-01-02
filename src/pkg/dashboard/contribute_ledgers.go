package dashboard

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/decisionpolicy"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/worksource"
)

// completedTaskCooldownHours is the cooldown applied when a task completes
// having actually shipped a pull request: real work landed, so we should not
// re-dispatch the same issue for a week.
const completedTaskCooldownHours = 168

// completedNoPRCooldownHours is the cooldown applied when a task "completes"
// only because the agent went idle WITHOUT reporting a PR (the common case the
// old code could not distinguish — see kubestellar/hive#2393 item 7). Nothing
// shipped, so locking the issue for a full week wrongly starves it: another
// contributor should be able to pick it up soon. We keep a short, non-zero
// cooldown (not zero) so the very next selector pass does not instantly hand
// the same untouched issue back to the same idle contributor in a tight loop;
// a few hours is long enough to break that loop while still freeing the issue
// the same day.
const completedNoPRCooldownHours = 4

// noPRStreakResetAfter is how long a no-PR completion streak (#3980) survives
// without another no-PR completion before it forgets itself and the next
// no-PR cooldown starts back at completedNoPRCooldownHours. It must be LONGER
// than the streak's own cooldown cap (the with-PR cooldown, default
// completedTaskCooldownHours = 168h): the whole point is that the issue is
// only re-dispatched AFTER its escalated cooldown expires, so a reset window
// shorter than the cap would wipe the streak before the capped re-offer ever
// happened and the backoff could never reach — or hold — its ceiling. Two
// weeks = 2× the default cap, so one full capped cycle plus slack.
const noPRStreakResetAfter = 14 * 24 * time.Hour

// completionVerdict* are the recognized values of WSMessage.Verdict on
// task_complete (#3987). Anything else — including an absent field, which is
// what every relay written before this sends — normalizes to idle, i.e.
// byte-for-byte today's behavior (see normalizeCompletionVerdict).
//
// completionVerdictBlocked (hivecommons/hive#7924) is no_work_needed's
// sibling: nothing in the task's repo can change until something OUTSIDE it
// lands — another repo's release or factory build, a dependency that has not
// published. utah#100 reached exactly that conclusion and, booked as a plain
// no_work_needed, was re-offered on the short no-PR backoff to re-discover
// "still no factory build". A blocked verdict is held for the FULL with-PR
// cooldown instead (markTaskCompletedVerdictKeySignal) and its ledger row
// carries the marker, so an operator can see what the issue is waiting on.
const (
	completionVerdictShipped       = "shipped"
	completionVerdictIdle          = "idle"
	completionVerdictNoWorkNeeded  = "no_work_needed"
	completionVerdictBlocked       = "blocked"
	completionVerdictNeedsDecision = "needs_decision"
	completionVerdictWrongBase     = "wrong_base"
)

// noWorkReasonMaxLen caps the client-supplied VerdictReason before it is stored
// in the PVC-backed verdict ledger and echoed into logs: the field is scraped
// from arbitrary agent output, so an unbounded value would let a confused (or
// hostile) relay bloat the ledger file. 200 bytes comfortably fits the
// machine-readable reasons ("maintainer_gated", "already_covered") plus a short
// free-text explanation.
const noWorkReasonMaxLen = 200

// truncateReasonBytes caps a reason at noWorkReasonMaxLen bytes without splitting
// a UTF-8 rune. It preserves the retained text verbatim for ledger auditing;
// GitHub comments apply their additional sanitization in sanitizeReportedReason.
func truncateReasonBytes(reason string) string {
	if len(reason) <= noWorkReasonMaxLen {
		return reason
	}
	cut := noWorkReasonMaxLen
	for cut > 0 && !utf8.RuneStart(reason[cut]) {
		cut--
	}
	return reason[:cut]
}

var completedTasksFile = "/data/contributors/completed-tasks.json"

// completedTaskRecord is the on-disk shape of one completed-task entry. It
// carries the completion time plus, since #2393 item 7, the per-task cooldown
// and the PR URL that decided it, so a hub restart preserves whether an issue
// got the short no-PR cooldown or the full one. Entries written by older builds
// were a bare RFC3339 timestamp string; loadCompletedTasks still accepts that
// legacy form and treats it as a full-cooldown, no-PR entry.
type completedTaskRecord struct {
	CompletedAt   time.Time `json:"completed_at"`
	CooldownHours float64   `json:"cooldown_hours,omitempty"`
	PRURL         string    `json:"pr_url,omitempty"`
}

var failedTasksFile = "/data/contributors/failed-tasks.json"

var noPRStreaksFile = "/data/contributors/no-pr-streaks.json"

// noPRStreakRecord is the in-memory and on-disk shape of one no-PR completion
// streak (#3980). LastAt is the most recent no-PR completion; the streak is
// discarded once it is older than noPRStreakResetAfter — enforced lazily on
// advance, on save, and on load, so a hub bounce cannot resurrect a stale
// streak and the map cannot grow without bound.
//
// Contributors lists the distinct contributor accounts whose idle no-PR
// completions are in the streak (hivecommons/hive#23906). Only
// markIdleNoPRCompletionFor fills it; it decides when an idle drop is the
// "nobody can do this" signal that earns the escalating global hold.
type noPRStreakRecord struct {
	Count        int       `json:"count"`
	LastAt       time.Time `json:"last_at"`
	Contributors []string  `json:"contributors,omitempty"`
}

// noPRStreakMaxContributors bounds noPRStreakRecord.Contributors. The ladder
// reaches the with-PR ceiling long before this many accounts have dropped one
// issue, so a longer list would change nothing.
const noPRStreakMaxContributors = 16

func (h *ContributeWSHub) loadNoPRStreaks() {
	if h != nil && !h.persistTaskLedgers {
		return
	}
	h.completedMu.Lock()
	defer h.completedMu.Unlock()
	data, err := os.ReadFile(h.noPRStreaksPath())
	if err != nil {
		return
	}
	records := make(map[string]noPRStreakRecord)
	if json.Unmarshal(data, &records) != nil {
		return
	}
	for k, rec := range records {
		if rec.Count <= 0 || rec.LastAt.IsZero() {
			continue
		}
		if time.Since(rec.LastAt) >= noPRStreakResetAfter {
			continue
		}
		if h.noPRStreaks != nil {
			h.noPRStreaks[k] = rec
		}
	}
	h.logger.Info("[contribute-ws] loaded no-PR streaks", "count", len(h.noPRStreaks))
}

func (h *ContributeWSHub) saveNoPRStreaks() {
	saveContributorLedger(h, &h.noPRStreaksSaveMu, h.noPRStreaksPath, func() map[string]noPRStreakRecord {
		saved := make(map[string]noPRStreakRecord, len(h.noPRStreaks))
		for k, rec := range h.noPRStreaks {
			if time.Since(rec.LastAt) >= noPRStreakResetAfter {
				continue
			}
			saved[k] = rec
		}
		return saved
	})
}

func (h *ContributeWSHub) noPRStreaksPath() string {
	if h != nil && h.noPRStreaksFile != "" {
		return h.noPRStreaksFile
	}
	return noPRStreaksFile
}

// advanceNoPRStreakLocked books one more consecutive no-PR completion against
// key and returns the escalated cooldown to apply (#3980): the base
// completedNoPRCooldownHours doubled per prior streak entry, capped at the
// operator's with-PR cooldown. 4h → 8h → 16h → … keeps the original "another
// contributor can retry soon" behavior for a first idle completion, while an
// issue that repeatedly yields "nothing to ship" — however a future parsing
// gap lets that happen — converges to at most one wasted task cycle per
// with-PR cooldown period instead of one every 4h forever. Callers must hold
// completedMu.
func (h *ContributeWSHub) advanceNoPRStreakLocked(key string, ceiling time.Duration) time.Duration {
	if h.noPRStreaks == nil {
		h.noPRStreaks = make(map[string]noPRStreakRecord)
	}
	rec := h.noPRStreaks[key]
	if rec.Count > 0 && time.Since(rec.LastAt) >= noPRStreakResetAfter {
		rec = noPRStreakRecord{}
	}
	rec.Count++
	rec.LastAt = time.Now()
	h.noPRStreaks[key] = rec
	return noPRLadderCooldown(rec.Count, ceiling)
}

// noPRLadderCooldown is the no-PR ladder's rung (1-based):
// completedNoPRCooldownHours doubled per rung above the first, capped at
// ceiling.
func noPRLadderCooldown(rung int, ceiling time.Duration) time.Duration {
	cooldown := completedNoPRCooldownHours * time.Hour
	for i := 1; i < rung; i++ {
		if cooldown >= ceiling {
			break
		}
		cooldown *= 2
	}
	if cooldown > ceiling {
		cooldown = ceiling
	}
	return cooldown
}

// advanceNoPRContributorStreakLocked books account's idle no-PR completion in
// key's streak and returns how many distinct accounts the streak now holds.
// Callers must hold completedMu.
func (h *ContributeWSHub) advanceNoPRContributorStreakLocked(key, account string, now time.Time) int {
	if h.noPRStreaks == nil {
		h.noPRStreaks = make(map[string]noPRStreakRecord)
	}
	rec := h.noPRStreaks[key]
	if rec.Count > 0 && now.Sub(rec.LastAt) >= noPRStreakResetAfter {
		rec = noPRStreakRecord{}
	}
	rec.Count++
	rec.LastAt = now
	if !slices.Contains(rec.Contributors, account) && len(rec.Contributors) < noPRStreakMaxContributors {
		rec.Contributors = append(slices.Clone(rec.Contributors), account)
	}
	h.noPRStreaks[key] = rec
	return len(rec.Contributors)
}

// noWorkVerdictsFileName is the on-disk ledger for no_work_needed completion
// verdicts (#3987), living in the same PVC-backed contributors dir as the
// cooldown/streak ledgers so a hub pod restart does not forget a verdict.
// The full path comes from noWorkVerdictsPath(), which honours
// HIVE_CONTRIBUTORS_DIR exactly as the contributor profiles do — that is what
// lets the persistence round-trip test point it at a temp dir.
const noWorkVerdictsFileName = "no-work-verdicts.json"

func noWorkVerdictsPath() string {
	return filepath.Join(getContributorsDir(), noWorkVerdictsFileName)
}

func (h *ContributeWSHub) noWorkVerdictsPath() string {
	if h != nil && h.noWorkVerdictsFile != "" {
		return h.noWorkVerdictsFile
	}
	return noWorkVerdictsPath()
}

// noWorkVerdictRecord is the in-memory and on-disk shape of one no_work_needed
// verdict (#3987). RecordedAt anchors both the suppression window and the
// invalidation comparison (issue updated_at newer than RecordedAt voids the
// verdict). SuppressHours snapshots the operator's with-PR cooldown at record
// time so a later config change cannot retroactively stretch an old verdict;
// 0 (an older entry) falls back to the completedTaskCooldownHours default.
// Reporter/Reason are audit-only. Blocked marks a blocked verdict (#7924):
// the reason names an external dependency the issue is waiting on, not a
// settlement — an operator reading the ledger sees which it is.
type noWorkVerdictRecord struct {
	RecordedAt            time.Time `json:"recorded_at"`
	SuppressHours         float64   `json:"suppress_hours,omitempty"`
	Reporter              string    `json:"reporter,omitempty"`
	Reason                string    `json:"reason,omitempty"`
	NeedsDecision         bool      `json:"needs_decision,omitempty"`
	ReasonKind            string    `json:"reason_kind,omitempty"`
	EvidencePR            int       `json:"evidence_pr,omitempty"`
	EvidenceCommit        string    `json:"evidence_commit,omitempty"`
	AlreadyDoneUnverified bool      `json:"already_done_unverified,omitempty"`
	AwaitsNextRun         bool      `json:"awaits_next_run,omitempty"`
	CitedMergedAt         time.Time `json:"cited_merged_at,omitempty"`
	Blocked               bool      `json:"blocked,omitempty"`
	WrongBase             bool      `json:"wrong_base,omitempty"`
	OwnerAction           bool      `json:"owner_action,omitempty"`
	// ParkedAt is when the hive asked the owner about this verdict; Asked is
	// set once needs-human was seen on the issue (worker_finding.go).
	ParkedAt time.Time `json:"parked_at,omitzero"`
	Asked    bool      `json:"asked,omitempty"`
	// WaitsOnBlocker is set when the hive itself put the blocked-on marker and
	// the `blocked` label on the issue for this report (worker_finding_blocked_on.go).
	WaitsOnBlocker bool `json:"waits_on_blocker,omitempty"`
	// HeldWait is set when the hive held the issue for the wait this report
	// named (worker_finding_wait_hold.go): the `hold` label parks the item, so
	// the unmoved sweep adds no needs-human question on top of it.
	HeldWait bool `json:"held_wait,omitempty"`
	// Blocker is the item key ("owner/repo#n") that report waits on: the
	// cycle check walks it (blockerChainReaches), and the owner's question
	// names it once the wait runs out (laneBlockerWaitLimit).
	Blocker string `json:"blocker,omitempty"`
	// Unmoved marks a record the hive wrote itself: the issue's turns were
	// spent, and Reason is the sentence the owner reads.
	Unmoved      bool   `json:"unmoved,omitempty"`
	TargetBranch string `json:"target_branch,omitempty"`
}

// suppressWindow is how long, from RecordedAt, this verdict withholds the
// issue from the contribute offer pool (absent earlier invalidation).
func (r noWorkVerdictRecord) suppressWindow() time.Duration {
	if r.SuppressHours > 0 {
		return time.Duration(r.SuppressHours * float64(time.Hour))
	}
	return completedTaskCooldownHours * time.Hour
}

func (h *ContributeWSHub) configuredAlreadyDoneUnverifiedHold() time.Duration {
	days := 30
	if h != nil && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		days = h.server.deps.Config.HubView().ContributeAlreadyDoneHoldDaysOrDefault()
	}
	return time.Duration(days) * 24 * time.Hour
}

func (h *ContributeWSHub) loadNoWorkVerdicts() {
	if h != nil && !h.persistTaskLedgers {
		return
	}
	h.completedMu.Lock()
	defer h.completedMu.Unlock()
	data, err := os.ReadFile(h.noWorkVerdictsPath())
	if err != nil {
		return
	}
	records := make(map[string]noWorkVerdictRecord)
	if json.Unmarshal(data, &records) != nil {
		return
	}
	for k, rec := range records {
		if rec.RecordedAt.IsZero() {
			continue
		}
		// Drop entries already past their own suppression window so a stale
		// verdict is never resurrected across a restart.
		if h.verdictLapsed(rec, time.Now()) {
			continue
		}
		// Booked before the hub told a worker's own failure from a finding
		// about the issue (hivecommons/hive#27695): it would offer to close.
		if rec.saysDone() && !rec.WrongBase && !rec.Unmoved && isWorkerFailureReport(rec.Reason) {
			continue
		}
		if h.noWorkVerdicts != nil {
			h.noWorkVerdicts[k] = rec
		}
	}
	h.logger.Info("[contribute-ws] loaded no-work verdicts", "count", len(h.noWorkVerdicts))
}

func (h *ContributeWSHub) saveNoWorkVerdicts() {
	saveContributorLedger(h, &h.noWorkVerdictsSaveMu, h.noWorkVerdictsPath, func() map[string]noWorkVerdictRecord {
		saved := make(map[string]noWorkVerdictRecord, len(h.noWorkVerdicts))
		for k, rec := range h.noWorkVerdicts {
			if h.verdictLapsed(rec, time.Now()) {
				continue
			}
			saved[k] = rec
		}
		return saved
	})
}

// normalizeCompletionVerdict maps the client-reported verdict plus the
// SERVER-side PR verification outcome to the verdict the hub acts on (#3987).
// A VERIFIED PR always wins ("shipped") regardless of what the client claimed —
// the self-reported field can neither hide nor fabricate shipped work. With no
// verified PR, only a recognized completion verdict is honoured; anything else
// normalizes to idle so older relays retain their existing behaviour.
func normalizeCompletionVerdict(reported string, blocked bool, needsDecision bool, verifiedPR string) string {
	if verifiedPR != "" {
		return completionVerdictShipped
	}
	reported = strings.TrimSpace(reported)
	if strings.EqualFold(reported, completionVerdictBlocked) {
		return completionVerdictBlocked
	}
	if strings.EqualFold(reported, completionVerdictWrongBase) {
		return completionVerdictWrongBase
	}
	if strings.EqualFold(reported, completionVerdictNoWorkNeeded) {
		if blocked {
			return completionVerdictBlocked
		}
		if needsDecision {
			return completionVerdictNeedsDecision
		}
		return completionVerdictNoWorkNeeded
	}
	return completionVerdictIdle
}

// isNoWorkFamilyVerdict reports whether a normalized verdict is an affirmative
// conclusion that the dispatched task cannot ship on this attempt, as opposed
// to shipped work or a bare return to idle.
func isNoWorkFamilyVerdict(verdict string) bool {
	return verdict == completionVerdictNoWorkNeeded || verdict == completionVerdictBlocked ||
		verdict == completionVerdictNeedsDecision || verdict == completionVerdictWrongBase
}

// Completion-signal vocabulary (kubestellar/hive#5376). Originally diagnostic
// only; since #6723 an explicit chrome_idle also marks a completion as
// evidence-less, which bounds its cooldown and preserves failure history (see
// isEvidenceLessCompletion). It still grants no trust and no selection.
const (
	// completionSignalVerdict — the agent printed its own HIVE_VERDICT: line.
	// This is the trustworthy signal.
	completionSignalVerdict = "verdict"
	// completionSignalChromeIdle — the agent never printed one and the relay
	// fell back to a bounded grace period of idle-looking terminal chrome.
	// Chrome inference is the mechanism behind thirteen separate
	// false-completion issues, so a rising count here for some backend is the
	// operator's cue that that backend is not honouring the sentinel.
	completionSignalChromeIdle = "chrome_idle"
	// completionSignalHeadPushed — the relay saw the task's own checkout push a
	// head (its branch's remote-tracking ref equals HEAD and moved past the
	// task's baseline) and released the claim for CI/review without waiting
	// for a verdict or idle chrome (hivecommons/hive#25060 follow-up). It is
	// evidence of work even when no PR URL is visible yet.
	completionSignalHeadPushed = "head_pushed"
	// completionSignalUnknown — the field was absent (a relay predating #5376,
	// or the headless path, which takes the CLI's exit code) or carried a
	// value the hub does not recognise.
	completionSignalUnknown = "unknown"
)

// isEvidenceLessCompletion reports whether a task_complete carries NO evidence
// that the work was attempted (#6723).
//
// The hub accepts three kinds of evidence, and this returns false if ANY is
// present:
//
//   - a verified PR URL — the strongest, and the only one that is not
//     self-reported;
//   - an affirmative no_work_needed (or blocked, #7924) verdict — the agent
//     reached a conclusion and said so;
//   - an "unknown" completion signal. This is the conservative half of the
//     predicate and it is deliberate: the field is absent from every relay
//     predating #5376 and from the headless path, both of which normalize
//     to "unknown". Keying off the two AFFIRMATIVE signals means this policy
//     changes behaviour only for a relay that has told us how it decided the
//     task was over. No existing relay silently changes behaviour by
//     upgrading the hub.
//
// What remains is a completion with no PR and no conclusion from a relay that
// said how it got there — and neither way is evidence:
//
//   - chrome_idle: the relay inferred completion from idle terminal chrome.
//     That is the #6717 shape exactly: a prompt that was never submitted,
//     reported as done.
//   - verdict: the agent printed `HIVE_VERDICT: complete` but opened nothing.
//     The prompt defines `complete` as "the PR is open"; a `complete` with no
//     PR is a sentence, not a result (#7862 — three in nine tasks from one
//     model, every one of them 30+ read-only tool calls and then the
//     sentinel). It used to book a real completion: TasksCompleted++ and the
//     escalating no-PR cooldown on the issue, parking live work behind prose.
func isEvidenceLessCompletion(prURL, verdict, signal string) bool {
	if strings.TrimSpace(prURL) != "" {
		return false
	}
	if isNoWorkFamilyVerdict(verdict) {
		return false
	}
	switch normalizeCompletionSignal(signal) {
	case completionSignalChromeIdle, completionSignalVerdict:
		return true
	case completionSignalHeadPushed:
		// The relay read a push out of the checkout itself. That is evidence
		// of work even when the PR URL has not been resolved yet, so a
		// head-pushed completion is never booked as evidence-less.
		return false
	}
	return false
}

// normalizeCompletionSignal maps a client-reported completion_signal onto the
// closed vocabulary above. Client-supplied free text never reaches the hub's
// structured logs: an unrecognised value is reported as unknown, exactly as an
// absent one is.
func normalizeCompletionSignal(reported string) string {
	switch strings.ToLower(strings.TrimSpace(reported)) {
	case completionSignalVerdict:
		return completionSignalVerdict
	case completionSignalChromeIdle:
		return completionSignalChromeIdle
	case completionSignalHeadPushed:
		return completionSignalHeadPushed
	default:
		return completionSignalUnknown
	}
}

// Release reasons a relay reports with task_complete. Closed vocabulary: free
// text never reaches the run record.
const (
	releaseReasonHeadPushed = "head_pushed"
	releaseReasonNoHead     = "no_head"
	// releaseReasonHeadUnknown is the honest third outcome: the turn ended and
	// the forge could not be read, so the relay released anyway rather than
	// retrying (or holding) on an unknown. It is recorded so an operator sees
	// a detection failure instead of a silent success.
	releaseReasonHeadUnknown = "head_unknown"
)

// normalizeReleaseReason maps a relay-reported release_reason onto the closed
// vocabulary; anything else is unknown and stored empty.
func normalizeReleaseReason(reported string) string {
	switch strings.ToLower(strings.TrimSpace(reported)) {
	case releaseReasonHeadPushed:
		return releaseReasonHeadPushed
	case releaseReasonNoHead:
		return releaseReasonNoHead
	case releaseReasonHeadUnknown:
		return releaseReasonHeadUnknown
	default:
		return ""
	}
}

// normalizeReportedHeadSHA accepts only a plain hex commit id (7-64 chars) and
// lower-cases it. Anything else is dropped rather than stored as free text.
func normalizeReportedHeadSHA(reported string) string {
	sha := strings.ToLower(strings.TrimSpace(reported))
	if len(sha) < minReportedHeadSHALen || len(sha) > maxReportedHeadSHALen {
		return ""
	}
	for _, r := range sha {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return ""
		}
	}
	return sha
}

// Bounds of a reported head SHA: git abbreviates to at least 7 hex characters
// and a full SHA-256 object id is 64.
const (
	minReportedHeadSHALen = 7
	maxReportedHeadSHALen = 64
)

// isSuppressedByNoWorkVerdict reports whether a live no_work_needed verdict
// (#3987) withholds this issue from the contribute OFFER pool. It is consulted
// ONLY by the two offer surfaces — selectTask and ReadyQueue — never by the
// hive agent pipeline, and it can only ever exclude an offer: it closes and
// labels nothing.
//
// Invalidation beats suppression. The verdict is discarded (and the issue
// offerable again) when:
//   - the issue shows activity NEWER than the verdict (issueUpdatedAt after
//     RecordedAt): the maintainer answered, commits or comments landed, the
//     decision the remainder was gated on may have arrived; or
//   - the suppression window (the with-PR cooldown snapshotted at record time)
//     has elapsed.
//
// When the issue's updated_at is UNKNOWN (zero — an older status producer that
// does not carry the field), the check fails OPEN: we cannot prove the issue
// has been quiet since the verdict, and suppressing genuinely reopened work is
// the one failure mode this feature must not have. The record is kept (not
// discarded) so a later snapshot that does carry updated_at can still honour
// or void it. Like every completion cooldown, the operator kill-switch
// disables the exclusion entirely.
func (h *ContributeWSHub) isSuppressedByNoWorkVerdict(repo string, number int, issueUpdatedAt time.Time) bool {
	return h.isSuppressedByNoWorkVerdictKey(worksource.Ref{Repo: repo, Number: number}.Key(), issueUpdatedAt)
}

func (h *ContributeWSHub) isSuppressedByNoWorkVerdictKey(key string, issueUpdatedAt time.Time) bool {
	if !h.cooldownEnabled() {
		return false
	}
	if key == "" {
		return false
	}
	h.completedMu.Lock()
	rec, ok := h.noWorkVerdicts[key]
	if !ok {
		h.completedMu.Unlock()
		return false
	}
	expired := time.Since(rec.RecordedAt) >= rec.suppressWindow()
	voided := !issueUpdatedAt.IsZero() && issueUpdatedAt.After(rec.RecordedAt)
	if expired || voided {
		delete(h.noWorkVerdicts, key)
		h.completedMu.Unlock()
		h.saveNoWorkVerdicts()
		h.logger.Info("[contribute-ws] no-work verdict lifted",
			"key", key, "expired", expired, "voided_by_activity", voided)
		return false
	}
	if rec.WrongBase {
		// A wrong-base record is routing memory, not a "nothing to do" hold.
		// Keep the issue offerable after its ordinary short completion cooldown.
		h.completedMu.Unlock()
		return false
	}
	h.completedMu.Unlock()
	if issueUpdatedAt.IsZero() {
		// Activity unknown → fail open. See doc comment.
		return false
	}
	return true
}

func (h *ContributeWSHub) noWorkVerdictRecordKey(key string) (noWorkVerdictRecord, bool) {
	if h == nil || key == "" {
		return noWorkVerdictRecord{}, false
	}
	h.completedMu.Lock()
	defer h.completedMu.Unlock()
	rec, ok := h.noWorkVerdicts[key]
	return rec, ok
}

// wrongBaseTargetBranchKey returns the validated branch correction retained
// from the latest wrong_base completion. Staleness is swept by the immediately
// preceding isSuppressedByNoWorkVerdictKey call in both offer paths.
func (h *ContributeWSHub) wrongBaseTargetBranchKey(key string, issueUpdatedAt time.Time) string {
	if h == nil || key == "" {
		return ""
	}
	h.completedMu.Lock()
	defer h.completedMu.Unlock()
	rec, ok := h.noWorkVerdicts[key]
	if !ok || !rec.WrongBase || rec.TargetBranch == "" {
		return ""
	}
	if time.Since(rec.RecordedAt) >= rec.suppressWindow() ||
		(!issueUpdatedAt.IsZero() && issueUpdatedAt.After(rec.RecordedAt)) {
		return ""
	}
	return rec.TargetBranch
}

// issueUpdatedAtFromMap extracts the issue's GitHub updated_at from the
// map[string]any shape selectTask/ReadyQueue read out of ActionableIssues.
// ghpkg.Issue.UpdatedAt marshals as an RFC3339 string; anything absent or
// unparseable yields the zero time, which isSuppressedByNoWorkVerdict treats
// as "activity unknown" (fail open).
func issueUpdatedAtFromMap(issue map[string]any) time.Time {
	s, _ := issue["updated_at"].(string)
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// issueEndUserFromMap reads the enumerated issue's end_user flag: the
// author is a person the hive classifies as an end user (the customers
// `end-user` tag, stamped by the enumeration). Absent or non-bool reads
// false, so an older snapshot offers the issue as ordinary work.
func issueEndUserFromMap(issue map[string]any) bool {
	endUser, _ := issue["end_user"].(bool)
	return endUser
}

// issueAuthorTrustedFromMap reads the enumerated issue's author_trusted
// (github.Issue.AuthorTrusted). Absent or malformed reads as false: an
// unknown author is not trusted, so the reporter-trust awaiting label keeps
// withholding the issue.
func issueAuthorTrustedFromMap(issue map[string]any) bool {
	trusted, _ := issue["author_trusted"].(bool)
	return trusted
}

// issueCreatedAtFromMap reads the enumerated issue's creation time, zero when
// absent or malformed.
func issueCreatedAtFromMap(issue map[string]any) time.Time {
	s, _ := issue["created_at"].(string)
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// failedTaskRecord is the on-disk shape of one failed-task entry (#2435). It
// preserves the last-failure time and the running consecutive-failure count so a
// hub restart does not reset a quarantine — otherwise a bounce would re-admit a
// poison issue that had already earned its longer parking window.
type failedTaskRecord struct {
	FailedAt            time.Time `json:"failed_at"`
	ConsecutiveFailures int       `json:"consecutive_failures,omitempty"`
}

func (h *ContributeWSHub) loadFailedTasks() {
	if h != nil && !h.persistTaskLedgers {
		return
	}
	h.completedMu.Lock()
	defer h.completedMu.Unlock()
	data, err := os.ReadFile(h.failedTasksPath())
	if err != nil {
		return
	}
	records := make(map[string]failedTaskRecord)
	if json.Unmarshal(data, &records) != nil {
		return
	}
	for k, rec := range records {
		if rec.FailedAt.IsZero() {
			continue
		}
		// Drop entries already past the longest failure-side window we could have
		// applied (the quarantine cooldown) so we never resurrect a stale park.
		if time.Since(rec.FailedAt) >= quarantineCooldownHours*time.Hour {
			continue
		}
		if h.failedTasks != nil {
			h.failedTasks[k] = rec.FailedAt
		}
		if h.consecutiveFailures != nil && rec.ConsecutiveFailures > 0 {
			h.consecutiveFailures[k] = rec.ConsecutiveFailures
		}
	}
	h.logger.Info("[contribute-ws] loaded failed tasks", "count", len(h.failedTasks))
}

func (h *ContributeWSHub) saveFailedTasks() {
	saveContributorLedger(h, &h.failedTasksSaveMu, h.failedTasksPath, func() map[string]failedTaskRecord {
		saved := make(map[string]failedTaskRecord, len(h.failedTasks))
		for k, t := range h.failedTasks {
			saved[k] = failedTaskRecord{FailedAt: t, ConsecutiveFailures: h.consecutiveFailures[k]}
		}
		return saved
	})
}

func (h *ContributeWSHub) failedTasksPath() string {
	if h != nil && h.failedTasksFile != "" {
		return h.failedTasksFile
	}
	return failedTasksFile
}

func (h *ContributeWSHub) loadCompletedTasks() {
	if h != nil && !h.persistTaskLedgers {
		return
	}
	h.completedMu.Lock()
	defer h.completedMu.Unlock()
	data, err := os.ReadFile(h.completedTasksPath())
	if err != nil {
		return
	}

	// Accept both the current object form and the legacy map[string]string
	// (key -> RFC3339 timestamp) form so an upgrade never drops cooldowns.
	records := make(map[string]completedTaskRecord)
	if json.Unmarshal(data, &records) != nil {
		var legacy map[string]string
		if json.Unmarshal(data, &legacy) != nil {
			return
		}
		records = make(map[string]completedTaskRecord, len(legacy))
		for k, v := range legacy {
			if t, err := time.Parse(time.RFC3339, v); err == nil {
				records[k] = completedTaskRecord{CompletedAt: t}
			}
		}
	}

	for k, rec := range records {
		if rec.CompletedAt.IsZero() {
			continue
		}
		cooldown := completedTaskCooldownHours * time.Hour
		if rec.CooldownHours > 0 {
			cooldown = time.Duration(rec.CooldownHours * float64(time.Hour))
		}
		// Skip anything already past its own cooldown so we don't resurrect
		// stale locks.
		if time.Since(rec.CompletedAt) >= cooldown {
			continue
		}
		h.completedTasks[k] = rec.CompletedAt
		if h.completedTaskCooldown != nil {
			h.completedTaskCooldown[k] = cooldown
		}
		if h.completedTaskPRURL != nil {
			h.completedTaskPRURL[k] = rec.PRURL
		}
	}
	h.logger.Info("[contribute-ws] loaded completed tasks", "count", len(h.completedTasks))
}

func (h *ContributeWSHub) saveCompletedTasks() {
	saveContributorLedger(h, &h.completedTasksSaveMu, h.completedTasksPath, func() map[string]completedTaskRecord {
		saved := make(map[string]completedTaskRecord, len(h.completedTasks))
		for k, t := range h.completedTasks {
			saved[k] = completedTaskRecord{
				CompletedAt:   t,
				CooldownHours: h.completedTaskCooldown[k].Hours(),
				PRURL:         h.completedTaskPRURL[k],
			}
		}
		return saved
	})
}

// saveContributorLedger takes the file's save lock before taking a snapshot
// under completedMu. It keeps the save lock through publication so an older
// snapshot cannot replace a newer one, without holding completedMu during I/O.
func saveContributorLedger[T any](h *ContributeWSHub, saveMu *sync.Mutex, pathFor func() string, snapshot func() T) {
	if !h.persistTaskLedgers || h.draining.Load() {
		return
	}
	saveMu.Lock()
	defer saveMu.Unlock()
	// The replacement hub can already be serving on the shared PVC. Don't
	// publish a queued save from this hub after the shutdown drain starts.
	if h.draining.Load() {
		return
	}
	h.completedMu.Lock()
	saved := snapshot()
	h.completedMu.Unlock()

	data, err := json.Marshal(saved)
	if err != nil {
		h.logger.Warn("[contribute-ws] contributor ledger marshal failed", "path", pathFor(), "error", err)
		return
	}
	// An atomic write already in progress may finish; the urgent socket
	// drain must not wait on disk I/O.
	if h.draining.Load() {
		return
	}
	path := pathFor()
	if err := writeFileAtomicUnique(path, data); err != nil {
		h.logger.Warn("[contribute-ws] contributor ledger save failed", "path", path, "error", err)
	}
}

func (h *ContributeWSHub) completedTasksPath() string {
	if h != nil && h.completedTasksFile != "" {
		return h.completedTasksFile
	}
	return completedTasksFile
}

// markTaskCompleted records a completed task and starts its issue cooldown.
//
// The cooldown length is conditional on whether the completion actually shipped
// a pull request (kubestellar/hive#2393 item 7): a completion WITH a prURL gets
// the full completedTaskCooldownHours (real work landed — don't re-dispatch for
// a week), while a completion WITHOUT one — the agent merely returned to idle —
// gets the short completedNoPRCooldownHours so an issue where nothing shipped
// is not locked out for a week. Since #3980 that short cooldown escalates on
// CONSECUTIVE no-PR completions of the same issue (see advanceNoPRStreakLocked)
// so a correct "nothing to ship" verdict cannot loop every 4h indefinitely.
// The chosen expiry is stored per task and honored
// by isTaskInCooldown; the prURL is retained for stats/audit and #2356
// duplicate detection.
func (h *ContributeWSHub) markTaskCompleted(repo string, number int, prURL string) {
	h.markTaskCompletedVerdict(repo, number, prURL, completionVerdictIdle, "", "")
}

// markTaskCompletedVerdict is markTaskCompleted plus the completion's
// normalized verdict (#3987). A no_work_needed verdict — the agent
// affirmatively determined nothing is shippable, as opposed to merely going
// idle — additionally records a durable entry in the noWorkVerdicts ledger,
// which withholds the issue from the OFFER pool for the full with-PR cooldown
// window unless/until the issue shows newer activity (see
// isSuppressedByNoWorkVerdict). The regular escalating no-PR cooldown is still
// booked as the backstop, so behavior for relays that never learn the verdict
// field — and for hubs where the verdict is later voided — is unchanged.
// A blocked verdict (#7924) books the full with-PR cooldown outright instead
// of the ladder. reporter/reason are audit-only and stored with the verdict.
func (h *ContributeWSHub) markTaskCompletedVerdict(repo string, number int, prURL, verdict, reporter, reason string) {
	h.markTaskCompletedVerdictKey(worksource.Ref{Repo: repo, Number: number}.Key(), prURL, verdict, reporter, reason)
}

// markAlreadyDoneUnverified handles an "already done" verdict whose cited PR
// or commit is missing or did not verify. The contributor's word is a claim,
// not a fact: the issue gets a claim-worded comment and the longer offer hold,
// but never the already-done label. That label is reserved for verified
// evidence; it is a contributor skip label, so on an unverified claim it kept
// unfinished work out of the queue until a maintainer noticed
// (projectbluefin/chairlift#591, fixed later by chairlift#626).
//
// A contributor relay may already have put the label on with the task
// credential (projectbluefin/utah-packages#1175: labelled at 11:49:55, the
// "not labelled" comment at 11:50:11, the label left on). The hub takes off a
// label the hive added since dispatchedAt; one a person added stays.
//
// When GitHub fails the removal or the comment, the label would otherwise
// stay for good: it withholds the issue from offers and kicks, so no second
// verdict ever comes to try again. The failed part is queued, after the hold
// it belongs to is booked, as a pending cleanup that a later pass retries
// (contribute_already_done_cleanup.go). A part GitHub refuses for good (403,
// 404, 410, 422) is logged as given up instead.
func (h *ContributeWSHub) markAlreadyDoneUnverified(repo string, number int, reporter, reason string, evidence *VerdictEvidence, dispatchedAt time.Time) {
	h.markAlreadyDoneUnverifiedChecked(repo, number, reporter, reason, evidence, dispatchedAt, "")
}

// markAlreadyDoneUnverifiedChecked is markAlreadyDoneUnverified for a verdict
// whose cited references were checked and refused. checked names them with
// the verifier's reasons (alreadyDoneCheckedText) and goes into the comment.
func (h *ContributeWSHub) markAlreadyDoneUnverifiedChecked(repo string, number int, reporter, reason string, evidence *VerdictEvidence, dispatchedAt time.Time, checked string) {
	if h == nil || repo == "" || number <= 0 {
		return
	}
	reason = truncateReasonBytes(reason)
	hold := h.configuredAlreadyDoneUnverifiedHold()
	cleanup := unverifiedAlreadyDoneCleanup{
		Repo:         repo,
		Number:       number,
		DispatchedAt: dispatchedAt,
		Reporter:     reporter,
		HoldHours:    hold.Hours(),
		Checked:      checked,
	}
	// The label removal and the comment go out before the hold is booked so
	// the hive's own activity does not count as newer issue activity that
	// lifts the hold.
	labelCtx := context.Background()
	if h.server != nil && h.server.deps != nil && h.server.deps.Ctx != nil {
		labelCtx = h.server.deps.Ctx
	}
	labelCtx, cancel := context.WithTimeout(labelCtx, verdictSettleTimeout)
	if _, err := h.removeUnverifiedAlreadyDoneLabel(labelCtx, repo, number, dispatchedAt); err != nil {
		cleanup.Label = h.unverifiedAlreadyDoneRetryable(repo, number, unverifiedAlreadyDonePartLabel, 0, err)
	}
	cancel()
	if _, err := h.noteAlreadyDoneUnverified(context.Background(), repo, number, reporter, hold, checked); err != nil && err != ghpkg.ErrNoGitHubClient {
		cleanup.Comment = h.unverifiedAlreadyDoneRetryable(repo, number, unverifiedAlreadyDonePartComment, 0, err)
	}
	rec := noWorkVerdictRecord{
		RecordedAt:            time.Now(),
		SuppressHours:         hold.Hours(),
		Reporter:              reporter,
		Reason:                reason,
		ReasonKind:            verdictReasonKindAlreadyDone,
		AlreadyDoneUnverified: true,
	}
	if evidence != nil {
		rec.EvidencePR = evidence.PR
		rec.EvidenceCommit = strings.TrimSpace(evidence.Commit)
	}
	key := worksource.Ref{Repo: repo, Number: number}.Key()
	h.completedMu.Lock()
	h.noWorkVerdicts[key] = rec
	h.completedMu.Unlock()
	h.saveNoWorkVerdicts()
	// After the hold: the retry pass posts a pending comment only while the
	// hold it announces is on the books.
	if cleanup.pending() {
		h.queueUnverifiedAlreadyDoneCleanup(cleanup)
	} else {
		h.dropUnverifiedAlreadyDoneCleanup(repo, number)
	}
}

func (h *ContributeWSHub) clearNoWorkVerdict(repo string, number int) {
	if h == nil || repo == "" || number <= 0 {
		return
	}
	key := worksource.Ref{Repo: repo, Number: number}.Key()
	h.completedMu.Lock()
	_, had := h.noWorkVerdicts[key]
	if had {
		delete(h.noWorkVerdicts, key)
	}
	h.completedMu.Unlock()
	if had {
		h.saveNoWorkVerdicts()
	}
}

// markTaskCompletedVerdictKey books completion against the canonical identity
// (kubestellar/hive#4245), so a Linear or Jira task's cooldown and verdict land
// on that item rather than on a shared "repo#0" record that would suppress
// every other zero-numbered item in the repository.
func (h *ContributeWSHub) markTaskCompletedVerdictKey(key string, prURL, verdict, reporter, reason string) {
	h.markTaskCompletedVerdictKeySignal(key, prURL, verdict, reporter, reason, completionSignalUnknown)
}

// markTaskCompletedVerdictKeySignal is markTaskCompletedVerdictKey plus the
// completion SIGNAL (#6723), which decides whether this completion carries
// evidence at all.
//
// #6717 showed a task reported complete by the chrome_idle fallback when the
// prompt was never submitted: no commit, no branch, no PR, no HIVE_VERDICT.
// That completion still escalated the no-PR streak and still cleared the
// issue's failure history, so repeated false completions walked the cooldown
// up to the full with-PR window and parked live work. A false completion is
// strictly worse than a failure — failures are re-offered, false completions
// silently strand the issue.
//
// So an EVIDENCE-LESS completion (defined by isEvidenceLessCompletion) books
// only the flat base cooldown, never escalates, and leaves failure history
// intact. It is loop-protected but re-offered, which is the behaviour the
// absent evidence actually justifies.
func (h *ContributeWSHub) markTaskCompletedVerdictKeySignal(key string, prURL, verdict, reporter, reason, signal string) {
	if key == "" {
		return
	}
	// The WITH-PR period is operator-tunable (Config.HubView().ContributeCooldownHours,
	// default completedTaskCooldownHours). We still RECORD this even when cooldown
	// is disabled — isTaskInCooldown short-circuits the gating, so the history is
	// kept for stats/audit but never excludes the issue. It also caps the no-PR
	// escalation below. Read before taking completedMu: it walks server config,
	// which the lock has no business covering.
	withPRCooldown := h.configuredWithPRCooldown()
	h.simpleDropDecidedTurns(key)
	evidenceLess := isEvidenceLessCompletion(prURL, verdict, signal)
	h.completedMu.Lock()
	var cooldown time.Duration
	verdictLedgerDirty := false
	if prURL != "" {
		cooldown = withPRCooldown
		// A shipped, verified PR ends any no-PR streak: the issue's next no-PR
		// completion (if any) starts back at the short base cooldown.
		delete(h.noPRStreaks, key)
		// It also voids any standing no_work_needed verdict (#3987): real work
		// just landed, so "nothing is shippable" is no longer true.
		if _, had := h.noWorkVerdicts[key]; had {
			delete(h.noWorkVerdicts, key)
			verdictLedgerDirty = true
		}
	} else if evidenceLess {
		// #6723/#7862: no PR and no affirmative no_work_needed — the relay
		// either fell back to idle-looking terminal chrome or read a bare
		// `complete` with nothing behind it, and has told us which. Neither is
		// evidence that the work was even attempted, so it must not escalate.
		// A flat base cooldown keeps the issue out of a tight re-offer loop
		// (#2492/#2557) while leaving it offerable.
		cooldown = completedNoPRCooldownHours * time.Hour
	} else if verdict == completionVerdictWrongBase {
		// #13146: the issue is still actionable, just not on the dispatched
		// branch. Keep the ordinary short completion cooldown to prevent an
		// immediate loop, and persist the server-validated branch as routing
		// memory for the next offer. Unlike no_work_needed, this record never
		// suppresses the issue.
		cooldown = completedNoPRCooldownHours * time.Hour
		targetBranch := strings.TrimSpace(reason)
		h.noWorkVerdicts[key] = noWorkVerdictRecord{
			RecordedAt:    time.Now(),
			SuppressHours: withPRCooldown.Hours(),
			Reporter:      reporter,
			Reason:        targetBranch,
			WrongBase:     true,
			TargetBranch:  targetBranch,
		}
		verdictLedgerDirty = true
	} else if verdict == completionVerdictBlocked || verdict == completionVerdictNeedsDecision {
		// #7924: blocked on something outside the repo. Nothing a retry can
		// do until that lands, so the no-PR ladder's first rungs (4h, 8h, …)
		// are pure cost: every retry re-runs the same research to re-find the
		// same external dependency. Book the FULL with-PR cooldown at once —
		// one wasted cycle per cooldown period at worst — and record the
		// verdict with its marker so the ledger says what the issue is
		// waiting on. The relay, when its credential allows, also applies the
		// repo's `blocked` label, and that admission gate then holds the issue
		// past this cooldown until a human clears it. The no-PR streak is
		// left alone: it exists to escalate, and this is already the ceiling.
		cooldown = withPRCooldown
		reason = truncateReasonBytes(reason)
		// A one-shot owner write is re-nudged on a cadence rather than held
		// for the full cooldown (#21368); a longer cooldown is never shortened
		// past the nudge interval, a shorter one is left alone.
		ownerAction := verdict == completionVerdictNeedsDecision && decisionpolicy.IsOwnerAction(reason)
		if ownerAction {
			if nudge := h.configuredOwnerActionNudge(); nudge < cooldown {
				cooldown = nudge
			}
		}
		h.noWorkVerdicts[key] = noWorkVerdictRecord{
			RecordedAt:    time.Now(),
			SuppressHours: cooldown.Hours(),
			Reporter:      reporter,
			Reason:        reason,
			Blocked:       verdict == completionVerdictBlocked,
			NeedsDecision: verdict == completionVerdictNeedsDecision,
			OwnerAction:   ownerAction,
		}
		verdictLedgerDirty = true
	} else {
		// #3980: repeated no-PR completions escalate geometrically (4h → 8h →
		// …, capped at the with-PR cooldown) so a "nothing to ship" loop —
		// e.g. an issue whose remaining work is maintainer-gated (#2547) —
		// cannot burn a full contributor task cycle every 4h forever.
		cooldown = h.advanceNoPRStreakLocked(key, withPRCooldown)
		// #3987: an affirmative no_work_needed verdict eliminates that loop
		// rather than just bounding it — the issue is withheld from the offer
		// pool for the full with-PR window, subject to invalidation by newer
		// issue activity. Only the OFFER surfaces read this ledger; the
		// escalating cooldown above still stands as the backstop.
		if verdict == completionVerdictNoWorkNeeded {
			reason = truncateReasonBytes(reason)
			h.noWorkVerdicts[key] = noWorkVerdictRecord{
				RecordedAt:    time.Now(),
				SuppressHours: withPRCooldown.Hours(),
				Reporter:      reporter,
				Reason:        reason,
				AwaitsNextRun: ghpkg.AwaitsNextGreenRun(reason),
			}
			verdictLedgerDirty = true
		}
	}
	// Why a no-PR idle ended is kept for the withheld list and the Activity
	// monitor; any other completion replaces it (bookIdleCompletionLocked).
	idleLedgerDirty := h.bookIdleCompletionLocked(key, prURL, verdict, reporter, reason, signal)
	h.completedTasks[key] = time.Now()
	if h.completedTaskCooldown != nil {
		h.completedTaskCooldown[key] = cooldown
	}
	if h.completedTaskPRURL != nil {
		h.completedTaskPRURL[key] = prURL
	}
	// A completion clears any failure history for the issue (#2435): the
	// consecutive-failure counter resets so a flaky-then-fixed issue does not
	// carry a stale quarantine, and the short failure cooldown is superseded by
	// the (longer) completion cooldown recorded just above.
	//
	// #6723: an evidence-less completion is exempt. Clearing the quarantine
	// counter on it lets an issue that fails, then false-completes, then fails
	// again evade consecutive-failure quarantine forever — the counter is reset
	// by the very signal that indicates nothing was attempted.
	failureCleared := false
	if !evidenceLess {
		if h.failedTasks != nil {
			if _, ok := h.failedTasks[key]; ok {
				delete(h.failedTasks, key)
				failureCleared = true
			}
		}
		if h.consecutiveFailures != nil {
			if _, ok := h.consecutiveFailures[key]; ok {
				delete(h.consecutiveFailures, key)
				failureCleared = true
			}
		}
	}
	h.completedMu.Unlock()
	h.saveCompletedTasks()
	h.saveNoPRStreaks()
	if verdictLedgerDirty {
		h.saveNoWorkVerdicts()
	}
	if idleLedgerDirty {
		h.saveIdleCompletions()
	}
	if failureCleared {
		h.saveFailedTasks()
	}
}

// markIdleNoPRCompletionFor books a no-PR idle completion reported by a known
// contributor (hivecommons/hive#23906).
//
// The four-hour no-PR cooldown is global: it held a freshly filed issue from
// every relay because ONE relay dropped it, often a minute after the claim
// with "agent exited without a conclusion". Its only purpose was to stop the
// same contributor getting the issue straight back, and the per-contributor
// reclaim cooldown (governor.claims.reclaim_cooldown_s) already does exactly
// that. So a known contributor's idle no-PR completion books:
//
//   - the reclaim cooldown for that contributor, keeping them off the item;
//   - only the short failedTaskCooldownMinutes hold for everyone else;
//   - the escalating global ladder only once DIFFERENT contributors have
//     dropped the item: the second distinct account starts it at
//     completedNoPRCooldownHours, each further one doubles it. Repeat drops
//     by one account do not climb it.
//
// An evidence-less completion (isEvidenceLessCompletion: no conclusion
// inferred from idle chrome, or a bare `complete` with no PR) is a failure in
// all but name, so it is booked like task_failed: the short hold plus one
// step toward consecutive-failure quarantine, and no ladder step. Failure
// history is otherwise cleared and kept exactly as markTaskCompletedVerdictKeySignal
// does.
//
// With no identity, or with the reclaim cooldown turned off, there is no
// per-contributor hold to lean on, so the completion is booked the old way.
func (h *ContributeWSHub) markIdleNoPRCompletionFor(identity, account, key, reporter, reason, signal string) {
	if key == "" {
		return
	}
	if identity == "" || account == "" || h.configuredReclaimCooldown() <= 0 {
		h.markTaskCompletedVerdictKeySignal(key, "", completionVerdictIdle, reporter, reason, signal)
		return
	}
	withPRCooldown := h.configuredWithPRCooldown()
	h.simpleDropDecidedTurns(key)
	evidenceLess := isEvidenceLessCompletion("", completionVerdictIdle, signal)
	now := time.Now()
	cooldown := failedTaskCooldownMinutes * time.Minute
	h.completedMu.Lock()
	failureDirty := false
	if evidenceLess {
		h.failedTasks[key] = now
		h.consecutiveFailures[key]++
		failureDirty = true
	} else {
		if distinct := h.advanceNoPRContributorStreakLocked(key, account, now); distinct > 1 {
			cooldown = noPRLadderCooldown(distinct-1, withPRCooldown)
		}
		if _, ok := h.failedTasks[key]; ok {
			delete(h.failedTasks, key)
			failureDirty = true
		}
		if _, ok := h.consecutiveFailures[key]; ok {
			delete(h.consecutiveFailures, key)
			failureDirty = true
		}
	}
	if cooldown > withPRCooldown {
		cooldown = withPRCooldown
	}
	idleLedgerDirty := h.bookIdleCompletionLocked(key, "", completionVerdictIdle, reporter, reason, signal)
	h.completedTasks[key] = now
	if h.completedTaskCooldown != nil {
		h.completedTaskCooldown[key] = cooldown
	}
	if h.completedTaskPRURL != nil {
		h.completedTaskPRURL[key] = ""
	}
	h.completedMu.Unlock()
	h.bookReclaimCooldownAt(identity, key, now)
	h.saveCompletedTasks()
	if !evidenceLess {
		h.saveNoPRStreaks()
	}
	if idleLedgerDirty {
		h.saveIdleCompletions()
	}
	if failureDirty {
		h.saveFailedTasks()
	}
}

// releaseIdleCompletionKey books a no-PR idle completion as a release of the
// item, not a completion. The task_complete handler calls it in place of
// markTaskCompletedVerdictKeySignal when the same report booked a push hold
// for the reporting contributor, or arrived while that hold stood
// (contribute_repo_push_hold.go): the agent's
// work was lost to that contributor's fork, not to anything about the issue,
// and the hold already keeps that contributor off the whole repository, so
// the issue should be offered to others soon, not after the four-hour no-PR
// cooldown.
//
// The item gets the release cooldown, the same stamp bookReleaseCooldownKey
// books: failedTaskCooldownMinutes, no step toward quarantine. Of what
// markTaskCompletedVerdictKeySignal books for a no-PR idle:
//   - kept: the idle-completion record (bookIdleCompletionLocked), the reason
//     the relay dropped the item. bookReleaseCooldownKey would drop it,
//     because a release normally comes after the completion it replaces;
//     here it is that completion's own reason, so it stays;
//   - not booked: the completion cooldown (completedTasks and its duration
//     and PR maps) and the no-PR streak, whose only use is to escalate the
//     next completion cooldown;
//   - left as it stands: the failure history. A completion with evidence
//     clears it and a failure adds to it; a release does neither, as on the
//     provider-quota path.
//
// An idle verdict books no no_work verdict and no claim, so nothing else is
// skipped. Every other part of the task_complete settlement (run record,
// profile counters, failure streak, quota hold) is the handler's and runs as
// for any idle completion.
func (h *ContributeWSHub) releaseIdleCompletionKey(key, reporter, reason, signal string) {
	if key == "" {
		return
	}
	h.completedMu.Lock()
	h.failedTasks[key] = time.Now()
	idleLedgerDirty := h.bookIdleCompletionLocked(key, "", completionVerdictIdle, reporter, reason, signal)
	h.completedMu.Unlock()
	h.saveFailedTasks()
	if idleLedgerDirty {
		h.saveIdleCompletions()
	}
}
