package dashboard

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// laneBlockedOnRE reads the issue or pull request a lane worker's "blocked"
// report starts with: "owner/repo#123 <why>". A reference further on is only
// part of the sentence and names no blocker.
var laneBlockedOnRE = regexp.MustCompile(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#([1-9][0-9]*)(?:[\s:;,.)]|$)`)

// waitsOnItsBlocker reports that the hive parked the issue on the blocker the
// worker named, so nobody is asked: the `blocked` label is on the row, or was
// added too recently for the listing to show it.
func (rec noWorkVerdictRecord) waitsOnItsBlocker(labels []string, now time.Time) bool {
	return rec.WaitsOnBlocker && (stageTrackerHasLabel(labels, ghpkg.BlockedLabel) || now.Sub(rec.RecordedAt) < workerFindingLabelLag)
}

// parkLaneIssueOnBlocker makes a lane worker's "blocked" report wait for the
// item it starts with, as a relay's does: the blocked-on marker, then the
// `blocked` label. The blocked sweep takes the label off when that item closes,
// which also ends the report (simpleBlockerClosed). It reports whether both were
// written; if not, the owner is asked as for any other report.
func (s *Server) parkLaneIssueOnBlocker(repo string, number int, reason string) bool {
	m := laneBlockedOnRE.FindStringSubmatch(reason)
	if m == nil || s.deps == nil || s.deps.GHClient == nil || !s.deps.Config.IsManagedRepo(m[1]) {
		return false
	}
	full := s.canonicalLaneRepo(repo)
	blocker, err := strconv.Atoi(m[2])
	if err != nil || (blocker == number && sameLaneRepo(m[1], full)) {
		return false
	}
	if detail, paused := s.repoWritesPaused(full); paused {
		s.logger.Info("lane blocked report: not parked on its blocker: repository writes paused", "repo", full, "number", number, "reason", detail)
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), clankerLaneSupersededVerifyTimeout)
	defer cancel()
	gh := s.deps.GHClient
	// The blocker is read before anything is written, as a relay's blocked
	// verdict reads its own (RecordVerdictBlocker): a number that names nothing
	// readable and open must not park the issue, because a `blocked` label that
	// nothing can lift would hide it from the owner for good.
	if summary, found, err := gh.IssueSummary(ctx, m[1], blocker); err != nil || !found || summary.State != "open" {
		s.logger.Info("lane blocked report: named blocker unreadable, missing or closed; the owner is asked instead", "repo", full, "number", number, "blocker", m[1]+"#"+m[2], "error", err)
		return false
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
		return false
	}
	err = gh.EnsureIssueLabel(ctx, full, ghpkg.BlockedLabel, ghpkg.BlockedLabelColor, ghpkg.BlockedLabelDescription)
	if err == nil {
		// Fresh: a label this hive put on and took off before is written again.
		err = gh.AddLabelsFresh(ctx, full, number, ghpkg.BlockedLabel) // writeback:solicited the worker's own blocked report on this item
	}
	if err != nil {
		s.logger.Warn("lane blocked report: adding the blocked label failed; the owner is asked instead", "repo", full, "number", number, "error", err)
		return false
	}
	s.logger.Info("lane blocked report: issue waits for its blocker", "repo", full, "number", number, "blocker", m[1]+"#"+m[2])
	return true
}
