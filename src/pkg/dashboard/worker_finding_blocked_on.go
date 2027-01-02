package dashboard

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/decisionpolicy"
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

// holdsItsWait reports that the hive held the issue for the wait this report
// named (worker_finding_wait_hold.go): the `hold` label is on the row, or was
// written too recently for the listing to show it. A held row asks nobody — a
// person releases the hold, or its recheck does — so the unmoved sweep does
// not add its needs-human question on top, exactly as it does not while an
// issue waits for the blocker its report named.
func (rec noWorkVerdictRecord) holdsItsWait(labels []string, now time.Time) bool {
	return rec.HeldWait && now.Sub(rec.RecordedAt) < workerFindingLabelLag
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
	// settings/configuration that only an owner can change. This hub-only
	// check is broader than decisionpolicy.IsOwnerAction, which requires the
	// owner/admin role to be named in the same phrase.
	blockedOwnerSettingsRE = regexp.MustCompile(`(?i)\b(?:repo(?:sitory)?|org(?:ani[sz]ation)?|[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)\s+(?:settings?|config(?:uration)?)\b`)
	// blockedOnItemRE matches the vocabulary that names a wait on another
	// item: a numbered reference, an upstream, a release or a publish. On the
	// relay path it wins over the person table below, exactly as it does in
	// the relay's own needs-human routing, so the hub's relay-path hold
	// answers beside the same reports the relay holds.
	// Keep in sync with BLOCKED_ON_ITEM_RE in bin/contributor-relay.js.
	blockedOnItemRE = regexp.MustCompile(`(?i)\b[\w.-]+/[\w.-]+#\d+\b|(?:^|[\s(])#\d+\b|\bupstream\b|\brelease[sd]?\b|\bpublish(?:es|ed|ing)?\b`)
)

// relayRoutedToNeedsHuman reports whether the relay would route this report to
// needs-human (hivecommons/hive#12376): the relay's person table, not the
// hub's own — its blockedOnPersonRE (the same pattern, kept in sync) AND no
// item-naming vocabulary (blockedOnItemRE wins there, so its routing never
// wins over a named item). The hub's broader isPersonBlockedReason above
// (owner-settings prose, item-naming person waits) is deliberately NOT this
// table: for those the relay holds the issue itself, so the hub's relay-path
// hold must hold beside it and write the record, or the sweep double-asks
// during the label-lag window. Do not fold the two tables together.
func relayRoutedToNeedsHuman(reason string) bool {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return false
	}
	return blockedOnPersonRE.MatchString(reason) && !blockedOnItemRE.MatchString(reason)
}

// isPersonBlockedReason reports whether reason describes a block waiting on a
// person or owner action. It includes owner-settings prose
// (blockedOwnerSettingsRE) and does not exclude a reason that also names an
// item. The relay's same-named isPersonBlockedReason in
// bin/contributor-relay.js is a different table by design, not a copy: it
// excludes a reason that also names an item, upstream or release
// (BLOCKED_ON_ITEM_RE wins there, so its needs-human routing never wins over
// a named item) and does not carry this owner-settings-specific check.
// Do not sync one onto the other.
func isPersonBlockedReason(reason string) bool {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return false
	}
	return decisionpolicy.IsOwnerAction(reason) || blockedOnPersonRE.MatchString(reason) || blockedOwnerSettingsRE.MatchString(reason)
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
		// The answer keeps the base's nothing-checkable shape (#29390): an
		// idle turn with the refusal in its note, no withheld/refused keys —
		// those name the unwaitable-blocker refusal below.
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
	// The wait no open item can settle is a hold, written at once
	// (hivecommons/hive#29179, order-of-work step 2): the same label, record
	// and note the sweep's move makes, without the `blocked` label first.
	// Only a report that parked on no blocker reaches here — one that did
	// waits for the item it named above. A hold that could not be written
	// leaves the booking as it is, and the owner is asked as before.
	held := false
	if blocker == "" {
		held = s.holdLaneIssueWait(repo, number, reason)
	}
	if held {
		s.contributeHub.editNoWorkVerdict(worksource.Ref{Repo: repo, Number: number}.Key(), func(r *noWorkVerdictRecord) { r.HeldWait = true })
	}
	if blocker != "" {
		s.contributeHub.editNoWorkVerdict(worksource.Ref{Repo: repo, Number: number}.Key(), func(r *noWorkVerdictRecord) { r.WaitsOnBlocker, r.Blocker = true, blocker })
	}
	return map[string]any{"outcome": completionVerdictBlocked, "withheld": true}
}
