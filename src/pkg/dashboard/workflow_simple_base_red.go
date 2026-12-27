package dashboard

import (
	"regexp"
	"slices"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A pull request that is red only because its base branch is red waits for the
// base (hivecommons/hive#27312).
//
// On 2026-12-27 a merged pull request broke a dashboard ratchet on v6
// (hivecommons/hive#27293). Every open pull request tested against v6 went
// red on checks that failed on v6 itself. The simple workflow offered each of
// them to workers for its red check, the workers reported, correctly, that
// there was nothing they could change, and after their turns the rows asked
// the owner "Send it back, adopt it, or close it?" (hivecommons/hive#27285).
//
// Such a head is now offered to nobody and asks nobody. The row says what it
// waits for. When the failing checks pass on the base again, the stale-red
// base refresh (cmd/hive/stale_red_base_refresh.go) merges the base into the
// pull request, CI runs on the new head, and the wait is over because it was
// recorded for the old one.
//
// The hive knows a red is the base's in three ways:
//
//   - the stage engine recorded it (prstage.StageReasonBaseBranchRed);
//   - every check failing on the head is in the base's remembered red set
//     (github.Client.BaseRedSnapshot), read without a forge call;
//   - a worker's report on this head says the checks fail on the base too.
//     That is a worker's word, so it holds for simpleBaseRedWorkerWait only;
//     after it the owner is asked as before.
//
// A conflict or a change request on the head is a worker's job whatever the
// base does, so neither waits.

// simpleBaseRedWorkerWait is how long a worker's "it fails on the base too"
// keeps a head waiting when the hive cannot see the base's red itself.
const simpleBaseRedWorkerWait = 24 * time.Hour

// baseRedSaysRE matches a worker's sentence that a failure is the base
// branch's. The base ref's own name is replaced by "base branch" first
// (simpleBaseRedSays), so "fails on v6 too" is covered.
var baseRedSaysRE = regexp.MustCompile(`(?i)\b(?:` +
	`base[- ]inherited|inherited from (?:the )?base` +
	`|(?:fail\w*|red|broken)\b[^.;]{0,80}\bon (?:the )?base branch\b[^.;]{0,30}\b(?:too|as well|itself|also)\b` +
	`|\b(?:also|same|identical)\b[^.;]{0,60}(?:fail\w*|red|broken)\b[^.;]{0,80}\bon (?:the )?base branch\b` +
	`|base branch(?:'s (?:own )?CI)?(?: itself)? is (?:also )?(?:red|broken|failing)` +
	`)`)

// baseRedRefRE is the first issue or pull request a report names.
var baseRedRefRE = regexp.MustCompile(`(?:[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)?#[1-9][0-9]*`)

// simpleBaseRedSays reports whether a worker's report says the failure is on
// the base branch too, and the first issue or pull request it names ("" when
// it names none).
func simpleBaseRedSays(report, baseRef string) (says bool, ref string) {
	// The text is only matched, never shown, so it is lowercased once and
	// rewritten with plain replacements: no pattern is compiled per call, and
	// "Default branch" is covered exactly like "default branch". The base
	// ref's own name is replaced only as a whole token (baseRedWholeWord), so
	// "fails on v6-only code paths too" is not rewritten into a sentence that
	// names the base branch.
	text := strings.ToLower(strings.Join(strings.Fields(report), " "))
	text = strings.ReplaceAll(text, "default branch", "base branch")
	if base := strings.TrimSpace(strings.ToLower(baseRef)); base != "" {
		text = strings.ReplaceAll(text, "`"+base+"`", "base branch")
		text = baseRedWholeWord(text, base)
	}
	if !baseRedSaysRE.MatchString(text) {
		return false, ""
	}
	return true, baseRedRefRE.FindString(report)
}

// baseRedWholeWord replaces every whole-token occurrence of base (both
// arguments already lowercased) with "base branch". A base name inside a
// larger token — "v6-only", "notv6" — is left alone: the report did not name
// the base branch, and rewriting it would make baseRedSaysRE match a sentence
// about something else. Hyphens and underscores count as token characters
// here, unlike a regexp \b, because a suffix like "-only" makes a different
// word.
func baseRedWholeWord(text, base string) string {
	if base == "" {
		return text
	}
	var b strings.Builder
	for {
		i := strings.Index(text, base)
		if i < 0 {
			b.WriteString(text)
			return b.String()
		}
		end := i + len(base)
		if baseRedTokenByte(text, i-1) || baseRedTokenByte(text, end) {
			// Part of a larger token: keep it and continue after it.
			b.WriteString(text[:end])
		} else {
			b.WriteString(text[:i])
			b.WriteString("base branch")
		}
		text = text[end:]
	}
}

// baseRedTokenByte reports whether the byte at i is part of the token around
// it; an index past either end is not.
func baseRedTokenByte(text string, i int) bool {
	if i < 0 || i >= len(text) {
		return false
	}
	c := text[i]
	return c == '-' || c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// baseRedCovers reports that every check failing on a head is red on its base:
// failing is not empty and each name is in baseRed.
func baseRedCovers(failing, baseRed []string) bool {
	if len(failing) == 0 {
		return false
	}
	for _, check := range failing {
		if !slices.ContainsFunc(baseRed, func(red string) bool { return strings.EqualFold(strings.TrimSpace(red), strings.TrimSpace(check)) }) {
			return false
		}
	}
	return true
}

// simpleBaseRedChecks are the checks the stage engine recorded as the base's
// red for this row, nil when it recorded none.
func simpleBaseRedChecks(it StageTrackerItem) []string {
	if it.reasonOnOtherHead {
		return nil
	}
	reason, _ := stagelabels.HumanApprovedReason(it.Reason)
	rest, ok := strings.CutPrefix(strings.TrimSpace(reason), stageengineprstage.StageReasonBaseBranchRed)
	if !ok {
		return nil
	}
	var checks []string
	for _, c := range strings.Split(rest, ",") {
		if c = strings.TrimSpace(c); c != "" {
			checks = append(checks, c)
		}
	}
	if len(checks) == 0 {
		return []string{"its checks"}
	}
	return checks
}

// simpleBaseRedWait is why a red pull request waits for its base branch
// instead of for a worker or its owner, "" when it does not. baseRed is the
// base's remembered red set; report and reportedAt a worker's standing report
// on this head.
func simpleBaseRedWait(it StageTrackerItem, baseRed []string, report string, reportedAt, now time.Time) string {
	if it.Kind != "pr" {
		return ""
	}
	plain := it
	plain.Reason = "" // the recorded reason is read below, not as a defect
	d := stageTrackerReworkDefects(plain)
	if !d.CheckFailing || d.Conflicting || d.ChangesRequested {
		return ""
	}
	base := strings.TrimSpace(it.BaseRef)
	if base == "" {
		base = "the base branch"
	}
	const refresh = " The hive updates this pull request when they pass there again."
	var failing []string
	if a := it.CIActivity; a != nil {
		failing = a.ChecksFailing
	}
	checks := simpleBaseRedChecks(it)
	if checks == nil && baseRedCovers(failing, baseRed) {
		checks = failing
	}
	if checks != nil {
		return "Waiting for " + base + " to be green again: " + fixingLaneSafeText(strings.Join(checks, ", "), fixingTextMaxFailingReason) + " fail there too." + refresh
	}
	if says, ref := simpleBaseRedSays(report, it.BaseRef); says && !reportedAt.IsZero() && now.Sub(reportedAt) < simpleBaseRedWorkerWait {
		why := "Waiting for " + base + " to be green again: a worker says the failing checks fail there too"
		if ref != "" {
			why += " (" + ref + ")"
		}
		return why + "." + refresh
	}
	return ""
}

// simpleBaseRedWaitFor is simpleBaseRedWait with what this hive knows: the
// base's remembered red set and the standing worker report on the head.
func (s *Server) simpleBaseRedWaitFor(it StageTrackerItem, claims *clankerLaneClaimStore, now time.Time) string {
	if s == nil || it.Kind != "pr" {
		return ""
	}
	repo := s.canonicalLaneRepo(it.Repo)
	var baseRed []string
	if s.deps != nil && s.deps.GHClient != nil {
		baseRed = s.deps.GHClient.BaseRedSnapshot()[ghpkg.BaseRedRememberedKey(repo, it.BaseRef)]
	}
	report, at := "", time.Time{}
	if claims != nil {
		if rec, ok := claims.noWorkAtHead(repo, it.Number, it.Head); ok && rec.Outcome != clankerLaneOutcomeUnmoved {
			report, at = rec.Reason, rec.At
		}
	}
	return simpleBaseRedWait(it, baseRed, report, at, now)
}
