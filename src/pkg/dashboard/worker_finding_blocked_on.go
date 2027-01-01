package dashboard

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	itemblocker "github.com/hivecommons/hive/pkg/blocker"
	"github.com/hivecommons/hive/pkg/decisionpolicy"
	"github.com/hivecommons/hive/pkg/gfi"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/worksource"
)

// laneBlockedOnRE reads the issue or pull request a lane worker's "blocked"
// report starts with: "owner/repo#123 <why>". A reference further on is only
// part of the sentence and names no blocker.
var laneBlockedOnRE = regexp.MustCompile(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#([1-9][0-9]*)(?:[\s:;,.)]|$)`)

// laneBlockerWaitLimit is how long an issue waits for the blocker a worker
// named before the owner is asked anyway (hivecommons/hive#26991). A worker can
// name a real, open, long-lived item, such as a tracking epic or an issue it
// opened itself; the issue must not wait on it unseen.
const laneBlockerWaitLimit = 14 * 24 * time.Hour

// laneBlockerChainMax bounds the walk along recorded blockers that looks for a
// cycle. A longer chain is not walked to its end and parks nothing either.
const laneBlockerChainMax = 16

// waitsOnItsBlocker reports that the hive parked the issue on the blocker the
// worker named, so nobody is asked: the `blocked` label is on the row, or was
// added too recently for the listing to show it. Past laneBlockerWaitLimit it
// no longer does, and the owner is asked (blockerWaitOverdue).
func (rec noWorkVerdictRecord) waitsOnItsBlocker(labels []string, now time.Time) bool {
	return rec.WaitsOnBlocker && now.Sub(rec.RecordedAt) < laneBlockerWaitLimit &&
		(stageTrackerHasLabel(labels, ghpkg.BlockedLabel) || now.Sub(rec.RecordedAt) < workerFindingLabelLag)
}

// blockerWaitOverdue reports an issue still parked on the blocker the worker
// named after laneBlockerWaitLimit: the `blocked` label keeps it out of the
// Actionable stage, but the owner is asked now.
func (rec noWorkVerdictRecord) blockerWaitOverdue(labels []string, now time.Time) bool {
	return rec.WaitsOnBlocker && now.Sub(rec.RecordedAt) >= laneBlockerWaitLimit && stageTrackerHasLabel(labels, ghpkg.BlockedLabel)
}

// workerQuestion is the question the owner reads for a worker's report: the
// report itself, opened by how long the issue waited when its wait for a
// named blocker ran out. No `<` survives into it: workerFindingText's
// replacer does not rescan its output, so a reason with `<!` and two em
// dashes can still form `<!--` there, and the question becomes the hive's
// own comment on an issue that can still wear the `blocked` label. The
// blocked sweep reads every marker in a comment, so the worker's sentence
// must not put a second hive:blocked-on under the hive's name.
func (rec noWorkVerdictRecord) workerQuestion(labels []string, now time.Time) string {
	question := rec.remainderFinding(labels)
	if rec.blockerWaitOverdue(labels, now) {
		blocker := rec.Blocker
		if blocker == "" {
			blocker = "the item a worker named"
		}
		days := int(now.Sub(rec.RecordedAt) / (24 * time.Hour))
		question = fmt.Sprintf("This issue has waited %d days for %s, which is still open. %s", days, blocker, question)
	}
	return strings.ReplaceAll(question, "<", "&lt;")
}

// blockerChainReaches reports that the item at blockerKey waits, through the
// blockers the hive recorded for workers' reports, on the item at selfKey: so
// parking selfKey on blockerKey would make both wait for each other forever.
// A chain longer than laneBlockerChainMax counts as reaching it.
func (h *ContributeWSHub) blockerChainReaches(blockerKey, selfKey string) bool {
	if h == nil {
		return false
	}
	key := blockerKey
	for range laneBlockerChainMax {
		if sameLaneItemKey(key, selfKey) {
			return true
		}
		rec, ok := h.noWorkVerdictRecordKey(key)
		if !ok || !rec.WaitsOnBlocker || rec.Blocker == "" || h.simpleBlockerClosed(key, rec) {
			return false
		}
		key = rec.Blocker
	}
	return true
}

// sameLaneItemKey reports that two item keys name the same issue or pull
// request, however each spells its repository.
func sameLaneItemKey(a, b string) bool {
	ra, okA := worksource.ParseKey(a)
	rb, okB := worksource.ParseKey(b)
	return okA && okB && ra.Number > 0 && ra.Number == rb.Number && sameLaneRepo(ra.Repo, rb.Repo)
}

const blockedReportRefusedReason = "blocked report refused: the issue or pull request it names is closed, missing, is this issue's own fix, or already waits on this one; name an open item that does not, or say what person, outside event or date the wait is on"

var (
	// blockedPersonRolePattern matches role nouns used when a blocked reason
	// names a person or maintainer action.
	// Keep in sync with BLOCKED_PERSON_ROLE in bin/contributor-relay.js.
	blockedPersonRolePattern = `(?:human|person|(?:org(?:anization)?\s+|repo(?:sitory)?\s+)?(?:admin(?:istrator)?|owner|maintainer|operator)s?)`
	// blockedOnPersonRE matches prose stating that a human or maintainer action
	// is required to unblock the item.
	blockedOnPersonRE = regexp.MustCompile(`(?i)(?:\b` + blockedPersonRolePattern + `\b.{0,40}\b(?:must|needs? to|has to|have to|is required to)\b|\b(?:requires?|needs?|waiting (?:on|for))\s+(?:an?\s+|the\s+)?` + blockedPersonRolePattern + `\b|\bonly\s+(?:an?\s+|the\s+)?` + blockedPersonRolePattern + `\b.{0,30}\bcan\b|\bmanual(?:ly)?\s+(?:action|step|intervention|approval)\b)`)
	// blockedOwnerSettingsRE matches prose naming repository or organization
	// settings/configuration that only an owner can change.
	// Keep in sync with OWNER_SETTINGS_REASON_RE in bin/contributor-relay.js.
	blockedOwnerSettingsRE = regexp.MustCompile(`(?i)\b(?:repo(?:sitory)?|org(?:ani[sz]ation)?|[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)\s+(?:settings?|config(?:uration)?)\b`)
	// blockedOutsideOrDatedRE matches prose naming an outside event, recheck
	// date, or missing artifact that the hive can track or re-check.
	// Keep in sync with OUTSIDE_EVENT_REASON_RE in bin/contributor-relay.js.
	blockedOutsideOrDatedRE = regexp.MustCompile(`(?i)\b(?:upstream|release[sd]?|publish(?:es|ed|ing)?|recheck|until\s+\d{4}-\d{2}-\d{2}|artifact=)\b`)
)

// isPersonBlockedReason reports whether reason describes a block waiting on a
// person or owner action. It includes owner-settings prose
// (blockedOwnerSettingsRE) and does not exclude a reason that also names an
// item. The relay's same-named isPersonBlockedReason in
// bin/contributor-relay.js is a different table by design, not a copy: it
// excludes a reason that also names an item, upstream or release
// (BLOCKED_ON_ITEM_RE wins there, so its needs-human routing never wins over
// a named item) and leaves owner-settings prose to OWNER_SETTINGS_REASON_RE
// at its call site. Do not sync one onto the other.
func isPersonBlockedReason(reason string) bool {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return false
	}
	return decisionpolicy.IsOwnerAction(reason) || blockedOnPersonRE.MatchString(reason) || blockedOwnerSettingsRE.MatchString(reason)
}

// isOutsideOrDatedBlockedReason reports whether reason carries or names an
// outside-event marker, artifact marker, recheck deadline, or outside/dated
// wait condition.
func isOutsideOrDatedBlockedReason(reason string) bool {
	if _, _, ok := ghpkg.ParseBlockedOutsideEventMarker(reason); ok {
		return true
	}
	if _, ok := ghpkg.ParseBlockedArtifactMarker(reason); ok {
		return true
	}
	if _, ok := gfi.ParseRecheckAfter(reason); ok {
		return true
	}
	return blockedOutsideOrDatedRE.MatchString(reason)
}

// isHiveStepBlockedReason reports whether reason names one of the hive's own
// automatic steps that the blocked sweep can execute itself.
func isHiveStepBlockedReason(reason string) bool {
	if _, ok := itemblocker.HiveStepFor(reason); ok {
		return true
	}
	return itemblocker.HasStepRequest(reason)
}

// isCheckableNonRefBlockedReason reports whether reason names a checkable
// condition other than an issue or PR reference (a person/owner action, an
// outside event or dated recheck, or a hive automatic step).
func isCheckableNonRefBlockedReason(reason string) bool {
	return isPersonBlockedReason(reason) || isOutsideOrDatedBlockedReason(reason) || isHiveStepBlockedReason(reason)
}

// isCheckableBlockedReport reports whether a worker's blocked reason names a
// condition the hive can check (a blocker item reference, a person/owner
// action, an outside event or dated recheck, or a hive step). It judges the
// reason string alone. The relay's isCheckableBlockedReason in
// bin/contributor-relay.js is not the same check: it builds on these
// reason-string checks but also accepts a managed sibling repository named
// without #N and a checkable blocked-on or recheck marker already on the
// issue, which only the relay's labelling gate reads. Keep the shared
// reason-string patterns (the item-reference, person, owner-settings,
// outside-event and hive-step checks above) in sync with it.
func isCheckableBlockedReport(reason, taskRepo string, taskNumber int) bool {
	if _, ok := ghpkg.ParseVerdictBlocker(reason, taskRepo, taskNumber); ok {
		return true
	}
	return isCheckableNonRefBlockedReason(reason)
}

// laneBlockerParkStatus describes why parkLaneIssueOnBlocker did or did not
// park a lane issue on a named blocker.
type laneBlockerParkStatus string

const (
	// laneBlockerParkParked means the named blocker was verified open and
	// parked on GitHub.
	laneBlockerParkParked laneBlockerParkStatus = "parked"
	// laneBlockerParkNotRef means the reason did not open with a managed-repo
	// owner/repo#N reference.
	laneBlockerParkNotRef laneBlockerParkStatus = "not_ref"
	// laneBlockerParkRefused means the reason opened with an invalid,
	// self-referential, cyclic, closed, missing, or own-fix blocker reference.
	laneBlockerParkRefused laneBlockerParkStatus = "refused"
	// laneBlockerParkUnreadable means repository writes are paused or reading
	// or writing the blocker on GitHub failed, so the owner should be asked.
	laneBlockerParkUnreadable laneBlockerParkStatus = "unreadable"
)

// parkLaneIssueOnBlocker makes a lane worker's "blocked" report wait for the
// item it starts with, as a relay's does: the blocked-on marker, then the
// `blocked` label. The blocked sweep takes the label off when that item closes,
// which also ends the report (simpleBlockerClosed). It returns the blocker's
// item key and laneBlockerParkParked when both were written; otherwise it
// returns "" and one of
// laneBlockerParkNotRef, laneBlockerParkRefused, or laneBlockerParkUnreadable.
// A blocker that already waits on this issue, directly or through other
// recorded blockers, parks nothing: both would wait forever.
func (s *Server) parkLaneIssueOnBlocker(repo string, number int, reason string) (string, laneBlockerParkStatus) {
	m := laneBlockedOnRE.FindStringSubmatch(reason)
	if m == nil || s.deps == nil || s.deps.GHClient == nil || !s.deps.Config.IsManagedRepo(m[1]) {
		return "", laneBlockerParkNotRef
	}
	full := s.canonicalLaneRepo(repo)
	blocker, err := strconv.Atoi(m[2])
	if err != nil || (blocker == number && sameLaneRepo(m[1], full)) {
		return "", laneBlockerParkRefused
	}
	blockerKey := worksource.Ref{Repo: s.canonicalLaneRepo(m[1]), Number: blocker}.Key()
	if s.contributeHub.blockerChainReaches(blockerKey, worksource.Ref{Repo: full, Number: number}.Key()) {
		s.logger.Info("lane blocked report: named blocker already waits on this issue; refused", "repo", full, "number", number, "blocker", blockerKey)
		return "", laneBlockerParkRefused
	}
	if detail, paused := s.repoWritesPaused(full); paused {
		s.logger.Info("lane blocked report: not parked on its blocker: repository writes paused", "repo", full, "number", number, "reason", detail)
		return "", laneBlockerParkUnreadable
	}
	ctx, cancel := context.WithTimeout(context.Background(), clankerLaneSupersededVerifyTimeout)
	defer cancel()
	gh := s.deps.GHClient
	// The blocker is read before anything is written, as a relay's blocked
	// verdict reads its own (RecordVerdictBlocker): a number that names nothing
	// readable and open must not park the issue, because a `blocked` label that
	// nothing can lift would hide it from the owner for good.
	summary, found, err := gh.IssueSummary(ctx, m[1], blocker)
	if err != nil {
		s.logger.Info("lane blocked report: named blocker unreadable; the owner is asked instead", "repo", full, "number", number, "blocker", blockerKey, "error", err)
		return "", laneBlockerParkUnreadable
	}
	if !found || summary.State != "open" {
		s.logger.Info("lane blocked report: named blocker missing or closed; refused", "repo", full, "number", number, "blocker", blockerKey, "found", found, "state", summary.State)
		return "", laneBlockerParkRefused
	}
	// The pull request that closes this issue is the issue's own work in
	// progress, never what blocks it: parked on it, the issue would hold back
	// the pull request that ends the park. Refuse the report so the issue
	// stays workable while that pull request carries the fix.
	own, err := gh.PullRequestFixesIssue(ctx, m[1], blocker, full, number)
	if err != nil {
		s.logger.Info("lane blocked report: could not tell whether the named pull request fixes this issue; the owner is asked instead", "repo", full, "number", number, "pr", blockerKey, "error", err)
		return "", laneBlockerParkUnreadable
	}
	if own {
		s.logger.Info("lane blocked report: the named pull request closes this issue; refused", "repo", full, "number", number, "pr", blockerKey)
		return "", laneBlockerParkRefused
	}
	// The marker first: a `blocked` label with no marker is one nothing lifts.
	// pr= also covers an issue: the sweep reads it as one when no such pull
	// request exists. The worker's sentence carries no `<` either: the marker
	// sanitizer's output could still form one (`<!` plus two em dashes), and a
	// second hive:blocked-on inside this hive-authored comment would be read by
	// the sweep as real.
	comment := ghpkg.BlockedOnMarker(m[1], blocker) + "\nWaiting for " + m[1] + "#" + m[2] + ". The hive offers this issue again when that closes. A worker reported: " + strings.ReplaceAll(workerFindingText(reason), "<", "&lt;") + "."
	if err := gh.CreateIssueComment(ctx, full, number, comment); err != nil { // writeback:solicited the worker's own blocked report on this item
		s.logger.Warn("lane blocked report: posting the blocked-on marker failed; the owner is asked instead", "repo", full, "number", number, "error", err)
		return "", laneBlockerParkUnreadable
	}
	err = gh.EnsureIssueLabel(ctx, full, ghpkg.BlockedLabel, ghpkg.BlockedLabelColor, ghpkg.BlockedLabelDescription)
	if err == nil {
		// Fresh: a label this hive put on and took off before is written again.
		err = gh.AddLabelsFresh(ctx, full, number, ghpkg.BlockedLabel) // writeback:solicited the worker's own blocked report on this item
	}
	if err != nil {
		s.logger.Warn("lane blocked report: adding the blocked label failed; the owner is asked instead", "repo", full, "number", number, "error", err)
		return "", laneBlockerParkUnreadable
	}
	s.logger.Info("lane blocked report: issue waits for its blocker", "repo", full, "number", number, "blocker", blockerKey)
	return blockerKey, laneBlockerParkParked
}

// recordLaneIssueBlockedOutcome books a lane worker's "blocked" report on an
// issue: it parks the issue on the blocker the reason names when there is
// one, and refuses the report when it names nothing the hive can check — a
// self-reference, a closed or missing blocker — so the item stays workable
// (hivecommons/hive#29179). A reason that names its blocker anywhere, not
// only at the front, is judged by the same check the websocket and relay
// paths judge theirs by (isCheckableBlockedReport), so a worker using the
// `blocked <why>` release form is not refused for naming the blocker
// mid-sentence. A refused report is booked as an idle turn, exactly as the
// lane books a worker's own failure to finish (hivecommons/hive#27695): no
// no-work verdict is recorded — the item stays workable — but the reporting
// worker is kept off it for the reclaim cooldown and the turn counts, so a
// worker that keeps the phrasing does not burn a turn every re-offer
// (hivecommons/hive#2492, #2557). It returns the booking the caller hands
// back to the worker.
func recordLaneIssueBlockedOutcome(s *Server, repo string, number int, login, reason string) map[string]any {
	blocker, status := s.parkLaneIssueOnBlocker(repo, number, reason)
	defer s.laneSnapshots().invalidate()
	if (status == laneBlockerParkRefused && !isPersonBlockedReason(reason)) ||
		(status == laneBlockerParkNotRef && !isCheckableBlockedReport(reason, repo, number)) {
		s.contributeHub.markIdleNoPRCompletionFor(login, login, worksource.Ref{Repo: repo, Number: number}.Key(), login, reason, "")
		return map[string]any{
			"outcome":  completionVerdictBlocked,
			"withheld": false,
			"refused":  true,
			"reason":   blockedReportRefusedReason,
		}
	}
	s.contributeHub.markTaskCompletedVerdict(repo, number, "", completionVerdictBlocked, login, reason)
	if blocker != "" {
		s.contributeHub.editNoWorkVerdict(worksource.Ref{Repo: repo, Number: number}.Key(), func(r *noWorkVerdictRecord) { r.WaitsOnBlocker, r.Blocker = true, blocker })
	}
	return map[string]any{"outcome": completionVerdictBlocked, "withheld": true}
}

// recordLaneIssueBlockedOutcome books a lane worker's "blocked" report on an
// issue, beside the park it can end in. A report whose reason names nothing
// the hive can check — or gives no reason at all — is refused
// (hivecommons/hive#29179, rule 3): booked as blocked it would withhold the
// issue behind a question (or an owner-action marker) naming nothing to wait
// on; booked idle, the issue stays workable and is re-offered, and the answer
// tells the worker why its report changed nothing. A tooling failure is
// classified before that ground, exactly as the ws path's
// reclassifyToolingBlockedVerdict and the relay's detectHiveVerdicts do
// (hivecommons/hive#11775): the lane worker's own push, token or credential
// failing is not a block on the issue and never a report that "named nothing
// the hive can check" — it is booked idle with the tooling note and the
// credential-problem signal the ws path records (hivecommons/hive#24385), so
// the person whose token is broken sees it on their Operations row. Any other
// blocked report is booked and the issue parked on the blocker its reason
// names below. It returns the booking recordLaneIssueOutcome hands back to
// the worker.
func (s *Server) recordLaneIssueBlockedOutcome(repo string, number int, login, reason string) map[string]any {
	if isBlockedVerdictToolingFailure(reason) {
		if s.logger != nil {
			s.logger.Info("lane blocked report reclassified: the worker's own tooling, not a block on the issue; the issue stays workable",
				"repo", repo, "number", number, "reporter", login, "reason", reason)
		}
		s.contributeHub.markIdleNoPRCompletionFor(login, login, worksource.Ref{Repo: repo, Number: number}.Key(), login, reason, "")
		s.contributeHub.recordContributorCredentialProblem(login, &WSTaskAssign{Repo: repo, Number: number}, reason, time.Now())
		s.laneSnapshots().invalidate()
		return map[string]any{
			"outcome": completionVerdictIdle,
			"note":    "blocked report reclassified as the worker's own tooling failure; the issue stays workable",
		}
	}
	if isBlockedVerdictNothingCheckable(reason) || isBlockedVerdictReasonless(reason) {
		if s.logger != nil {
			s.logger.Info("lane blocked report refused: it named nothing the hive can check; the issue stays workable",
				"repo", repo, "number", number, "reporter", login, "reason", reason)
		}
		s.contributeHub.markIdleNoPRCompletionFor(login, login, worksource.Ref{Repo: repo, Number: number}.Key(), login, reason, "")
		s.laneSnapshots().invalidate()
		return map[string]any{
			"outcome": completionVerdictIdle,
			"note":    "blocked report refused: it named nothing the hive can check (no issue or pull request, person's action, outside event or date); the issue stays workable",
		}
	}
	blocker, status := s.parkLaneIssueOnBlocker(repo, number, reason)
	defer s.laneSnapshots().invalidate()
	if status == laneBlockerParkRefused && !isPersonBlockedReason(reason) {
		if s.logger != nil {
			s.logger.Info("lane blocked report refused: the blocker it names is closed, missing, is this issue's own fix, or already waits on this issue; the issue stays workable",
				"repo", repo, "number", number, "reporter", login, "reason", reason)
		}
		s.contributeHub.markIdleNoPRCompletionFor(login, login, worksource.Ref{Repo: repo, Number: number}.Key(), login, reason, "")
		return map[string]any{
			"outcome":  completionVerdictBlocked,
			"withheld": false,
			"refused":  true,
			"reason":   blockedReportRefusedReason,
		}
	}
	s.contributeHub.markTaskCompletedVerdict(repo, number, "", completionVerdictBlocked, login, reason)
	if blocker != "" {
		s.contributeHub.editNoWorkVerdict(worksource.Ref{Repo: repo, Number: number}.Key(), func(r *noWorkVerdictRecord) { r.WaitsOnBlocker, r.Blocker = true, blocker })
	}
	return map[string]any{"outcome": completionVerdictBlocked, "withheld": true}
}
