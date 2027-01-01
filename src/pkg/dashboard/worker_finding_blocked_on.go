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

const blockedReportRefusedReason = "blocked report refused: name an open issue or pull request, a date, an outside event, an owner action, or a missing file"

var (
	blockedPersonRolePattern = `(?:human|person|(?:org(?:anization)?\s+|repo(?:sitory)?\s+)?(?:admin(?:istrator)?|owner|maintainer|operator)s?)`
	blockedOnPersonRE        = regexp.MustCompile(`(?i)(?:\b` + blockedPersonRolePattern + `\b.{0,40}\b(?:must|needs? to|has to|have to|is required to)\b|\b(?:requires?|needs?|waiting (?:on|for))\s+(?:an?\s+|the\s+)?` + blockedPersonRolePattern + `\b|\bonly\s+(?:an?\s+|the\s+)?` + blockedPersonRolePattern + `\b.{0,30}\bcan\b|\bmanual(?:ly)?\s+(?:action|step|intervention|approval)\b)`)
	blockedOutsideOrDatedRE  = regexp.MustCompile(`(?i)\b(?:upstream|release[sd]?|publish(?:es|ed|ing)?)\b`)
)

func isPersonBlockedReason(reason string) bool {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return false
	}
	return decisionpolicy.IsOwnerAction(reason) || blockedOnPersonRE.MatchString(reason)
}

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

func isHiveStepBlockedReason(reason string) bool {
	if _, ok := itemblocker.HiveStepFor(reason); ok {
		return true
	}
	return itemblocker.HasStepRequest(reason)
}

func isCheckableNonRefBlockedReason(reason string) bool {
	return isPersonBlockedReason(reason) || isOutsideOrDatedBlockedReason(reason) || isHiveStepBlockedReason(reason)
}

func isCheckableBlockedReport(reason, taskRepo string, taskNumber int) bool {
	if _, ok := ghpkg.ParseVerdictBlocker(reason, taskRepo, taskNumber); ok {
		return true
	}
	return isCheckableNonRefBlockedReason(reason)
}

// parkLaneIssueOnBlocker makes a lane worker's "blocked" report wait for the
// item it starts with, as a relay's does: the blocked-on marker, then the
// `blocked` label. The blocked sweep takes the label off when that item closes,
// which also ends the report (simpleBlockerClosed). It returns the blocker's
// item key when both were written; if not (""), the caller checks status. A
// blocker that already waits on this issue, directly or through other recorded
// blockers, parks nothing: both would wait forever.
func (s *Server) parkLaneIssueOnBlocker(repo string, number int, reason string) string {
	blocker, _ := s.parkLaneIssueOnBlockerStatus(repo, number, reason)
	return blocker
}

func (s *Server) parkLaneIssueOnBlockerStatus(repo string, number int, reason string) (string, string) {
	m := laneBlockedOnRE.FindStringSubmatch(reason)
	if m == nil || s.deps == nil || s.deps.GHClient == nil || !s.deps.Config.IsManagedRepo(m[1]) {
		return "", "not_ref"
	}
	full := s.canonicalLaneRepo(repo)
	blocker, err := strconv.Atoi(m[2])
	if err != nil || (blocker == number && sameLaneRepo(m[1], full)) {
		return "", "refused"
	}
	blockerKey := worksource.Ref{Repo: s.canonicalLaneRepo(m[1]), Number: blocker}.Key()
	if s.contributeHub.blockerChainReaches(blockerKey, worksource.Ref{Repo: full, Number: number}.Key()) {
		s.logger.Info("lane blocked report: named blocker already waits on this issue; refused", "repo", full, "number", number, "blocker", blockerKey)
		return "", "refused"
	}
	if detail, paused := s.repoWritesPaused(full); paused {
		s.logger.Info("lane blocked report: not parked on its blocker: repository writes paused", "repo", full, "number", number, "reason", detail)
		return "", "unreadable"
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
		return "", "unreadable"
	}
	if !found || summary.State != "open" {
		s.logger.Info("lane blocked report: named blocker missing or closed; refused", "repo", full, "number", number, "blocker", blockerKey, "found", found, "state", summary.State)
		return "", "refused"
	}
	// The pull request that closes this issue is the issue's own work in
	// progress, never what blocks it: parked on it, the issue would hold back
	// the pull request that ends the park. The report waits for that pull
	// request in the hive's own ledger, and nothing is written.
	if own, err := gh.PullRequestFixesIssue(ctx, m[1], blocker, full, number); err == nil && own {
		s.logger.Info("lane blocked report: the named pull request closes this issue; not a block", "repo", full, "number", number, "pr", blockerKey)
		return blockerKey, "parked"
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
		return "", "unreadable"
	}
	err = gh.EnsureIssueLabel(ctx, full, ghpkg.BlockedLabel, ghpkg.BlockedLabelColor, ghpkg.BlockedLabelDescription)
	if err == nil {
		// Fresh: a label this hive put on and took off before is written again.
		err = gh.AddLabelsFresh(ctx, full, number, ghpkg.BlockedLabel) // writeback:solicited the worker's own blocked report on this item
	}
	if err != nil {
		s.logger.Warn("lane blocked report: adding the blocked label failed; the owner is asked instead", "repo", full, "number", number, "error", err)
		return "", "unreadable"
	}
	s.logger.Info("lane blocked report: issue waits for its blocker", "repo", full, "number", number, "blocker", blockerKey)
	return blockerKey, "parked"
}

// recordLaneIssueBlockedOutcome books a lane worker's "blocked" report on an
// issue: it parks the issue on the blocker the reason names when there is
// one, and refuses the report when it names nothing the hive can check — a
// self-reference, a closed or missing blocker — so the item stays workable
// (hivecommons/hive#29179). It returns the booking the caller hands back to
// the worker.
func (s *Server) recordLaneIssueBlockedOutcome(repo string, req clankerRoleClaimRequest, login, outcome, reason string) map[string]any {
	blocker, status := s.parkLaneIssueOnBlockerStatus(repo, req.Number, reason)
	switch {
	case blocker != "":
		s.contributeHub.markTaskCompletedVerdict(repo, req.Number, "", outcome, login, reason)
		s.contributeHub.editNoWorkVerdict(worksource.Ref{Repo: repo, Number: req.Number}.Key(), func(r *noWorkVerdictRecord) { r.WaitsOnBlocker, r.Blocker = true, blocker })
	case status == "unreadable":
		s.contributeHub.markTaskCompletedVerdict(repo, req.Number, "", outcome, login, reason)
	case status == "refused" && !isPersonBlockedReason(reason):
		s.laneSnapshots().invalidate()
		return map[string]any{
			"outcome":  outcome,
			"withheld": false,
			"refused":  true,
			"reason":   blockedReportRefusedReason,
		}
	case status == "not_ref" && !isCheckableNonRefBlockedReason(reason):
		s.laneSnapshots().invalidate()
		return map[string]any{
			"outcome":  outcome,
			"withheld": false,
			"refused":  true,
			"reason":   blockedReportRefusedReason,
		}
	default:
		s.contributeHub.markTaskCompletedVerdict(repo, req.Number, "", outcome, login, reason)
	}
	s.laneSnapshots().invalidate()
	return map[string]any{"outcome": outcome, "withheld": true}
}
