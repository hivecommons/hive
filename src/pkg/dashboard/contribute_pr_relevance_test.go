package dashboard

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The #19985 case: the contributor was dispatched #19985, reported blocked,
// and the relay scraped the URL of their own older PR #19984 (for #19979).
// That PR must not count as #19985's work.
func TestUnrelatedReportedPR_OlderPRForAnotherIssueIsDropped(t *testing.T) {
	assigned := time.Date(2026, 11, 26, 4, 13, 47, 0, time.UTC)
	task := &WSTaskAssign{Kind: "issue", Repo: "hivecommons/hive", Number: 19985}
	pr := ghpkg.PRVerification{
		Verified:  true,
		Title:     "feat: chat config assist phase 1",
		Body:      "Refs #19979\n\nPhase 1 of RFC #19788. Not #199850 either.",
		HeadRef:   "feat/chat-config-assist-phase-1",
		CreatedAt: assigned.Add(-6 * time.Hour),
	}
	if !unrelatedReportedPR(pr, task, assigned) {
		t.Fatal("an older PR that never names the issue must be unrelated")
	}
	hub := &ContributeWSHub{logger: covBLogger()}
	got := hub.dropUnrelatedReportedPR(task, pr, "https://github.com/hivecommons/hive/pull/19984", "hanthor", assigned)
	if got.Verified {
		t.Fatal("dropUnrelatedReportedPR must downgrade the PR to unverified")
	}
	if got.Reason != reportedPRUnrelatedReason {
		t.Fatalf("reason = %q, want %q", got.Reason, reportedPRUnrelatedReason)
	}
	// A nil hub (no logger) still downgrades.
	var nilHub *ContributeWSHub
	if nilHub.dropUnrelatedReportedPR(task, pr, "u", "hanthor", assigned).Verified {
		t.Fatal("nil hub must still downgrade an unrelated PR")
	}
}

type unrelatedPRDropLevels struct {
	mu     sync.Mutex
	levels []slog.Level
}

func (r *unrelatedPRDropLevels) Enabled(context.Context, slog.Level) bool { return true }
func (r *unrelatedPRDropLevels) WithAttrs([]slog.Attr) slog.Handler       { return r }
func (r *unrelatedPRDropLevels) WithGroup(string) slog.Handler            { return r }
func (r *unrelatedPRDropLevels) Handle(_ context.Context, rec slog.Record) error {
	if rec.Message == "[contribute-ws] reported PR NOT counted for the task: it predates the assignment and does not claim the issue" {
		r.mu.Lock()
		r.levels = append(r.levels, rec.Level)
		r.mu.Unlock()
	}
	return nil
}

// Dropping a pane-scraped PR that predates the assignment is the #19985
// relevance guard working as designed, not a hub fault, and the rejection is
// recorded on the task-run log and timeline. It must log below Warn so the
// fleet self-report feed does not file it as unclassified_error_repeated
// (hivecommons/hive#23597).
func TestDropUnrelatedReportedPR_LogsBelowWarn(t *testing.T) {
	assigned := time.Date(2026, 12, 13, 13, 59, 13, 0, time.UTC)
	task := &WSTaskAssign{Kind: "issue", Repo: "tuna-os/.github", Number: 387}
	pr := ghpkg.PRVerification{
		Verified:  true,
		Title:     "feat(publish-flatpak)!: stop updating the retired tuna-os Flatpak index",
		Body:      "Policy: TunaOS does not use the tuna-os Flatpak remote.",
		HeadRef:   "flatpak/retire-tuna-os-index",
		CreatedAt: assigned.Add(-90 * time.Hour),
	}
	levels := &unrelatedPRDropLevels{}
	hub := &ContributeWSHub{logger: slog.New(levels)}

	got := hub.dropUnrelatedReportedPR(task, pr, "https://github.com/tuna-os/.github/pull/428", "hanthor", assigned)
	if got.Verified {
		t.Fatal("dropUnrelatedReportedPR must downgrade an unrelated PR")
	}
	if got.Reason != reportedPRUnrelatedReason {
		t.Fatalf("reason = %q, want %q", got.Reason, reportedPRUnrelatedReason)
	}

	levels.mu.Lock()
	gotLevels := append([]slog.Level(nil), levels.levels...)
	levels.mu.Unlock()
	if len(gotLevels) != 1 {
		t.Fatalf("drop logged %d time(s) at %v, want exactly once", len(gotLevels), gotLevels)
	}
	if gotLevels[0] >= slog.LevelWarn {
		t.Fatalf("drop logged at %v, want below Warn so the self-report feed does not file it", gotLevels[0])
	}
}

func TestUnrelatedReportedPR_KeepsRelatedOrUnknown(t *testing.T) {
	assigned := time.Date(2026, 11, 26, 4, 0, 0, 0, time.UTC)
	older := assigned.Add(-time.Hour)
	task := &WSTaskAssign{Kind: "issue", Repo: "o/r", Number: 42}
	base := ghpkg.PRVerification{Verified: true, CreatedAt: older}

	cases := []struct {
		name       string
		pr         func() ghpkg.PRVerification
		task       *WSTaskAssign
		assignedAt time.Time
	}{
		{"opened during the task", func() ghpkg.PRVerification { p := base; p.CreatedAt = assigned.Add(time.Minute); return p }, task, assigned},
		{"opened within clock skew", func() ghpkg.PRVerification {
			p := base
			p.CreatedAt = assigned.Add(-reportedPRAssignmentSkew / 2)
			return p
		}, task, assigned},
		{"older PR whose body fixes the issue", func() ghpkg.PRVerification { p := base; p.Body = "Fixes #42"; return p }, task, assigned},
		{"older PR whose body fixes the issue in prose", func() ghpkg.PRVerification { p := base; p.Body = "Fixes the wiring for #42"; return p }, task, assigned},
		{"older PR whose body references the issue", func() ghpkg.PRVerification { p := base; p.Body = "Refs #42"; return p }, task, assigned},
		{"older PR whose title names the issue", func() ghpkg.PRVerification { p := base; p.Title = "fix: thing (#42)"; return p }, task, assigned},
		{"older PR linking the issue URL", func() ghpkg.PRVerification {
			p := base
			p.Body = "see https://github.com/o/r/issues/42"
			return p
		}, task, assigned},
		{"older PR on the issue's branch", func() ghpkg.PRVerification { p := base; p.HeadRef = "scanner/fix-42"; return p }, task, assigned},
		{"not verified", func() ghpkg.PRVerification { p := base; p.Verified = false; return p }, task, assigned},
		{"adopted task, no assignment time", func() ghpkg.PRVerification { return base }, task, time.Time{}},
		{"no creation time", func() ghpkg.PRVerification { p := base; p.CreatedAt = time.Time{}; return p }, task, assigned},
		{"nil task", func() ghpkg.PRVerification { return base }, nil, assigned},
		{"not an issue task", func() ghpkg.PRVerification { return base }, &WSTaskAssign{Kind: "fix-pr", Repo: "o/r", Number: 42}, assigned},
		{"no issue number", func() ghpkg.PRVerification { return base }, &WSTaskAssign{Kind: "issue", Repo: "o/r"}, assigned},
		{"external source", func() ghpkg.PRVerification { return base }, &WSTaskAssign{Kind: "issue", Repo: "o/r", Number: 42, SourceType: "jira"}, assigned},
	}
	hub := &ContributeWSHub{logger: covBLogger()}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pr := tc.pr()
			if unrelatedReportedPR(pr, tc.task, tc.assignedAt) {
				t.Fatal("must not be treated as unrelated")
			}
			got := hub.dropUnrelatedReportedPR(tc.task, pr, "u", "c", tc.assignedAt)
			if got.Verified != pr.Verified || got.Reason != pr.Reason {
				t.Fatalf("PR changed: got %+v, want %+v", got, pr)
			}
		})
	}
}

// The #29204 case: the contributor's PR for another issue, opened hours before
// the task, mentioned the dispatched issue in passing as work that remains.
// The hub credited it as the task's PR, appended `Fixes #N` to it, and the
// merge closed the issue with its work not done. A passing mention must not
// count; only a PR that says it is for the issue does.
func TestUnrelatedReportedPR_OlderPRPassingMentionIsDropped(t *testing.T) {
	assigned := time.Date(2026, 12, 30, 22, 25, 38, 0, time.UTC)
	task := &WSTaskAssign{Kind: "issue", Repo: "projectbluefin/testsuite", Number: 1760}
	pr := ghpkg.PRVerification{
		Verified:  true,
		Title:     "test: run both scripts on a real AppArmor guest (#1756)",
		Body:      "Refs #1756 (partial): remains to run both scripts on a real AppArmor guest, which needs the workflow wiring (#1760) or a manual run.",
		HeadRef:   "apparmor/run-both-scripts",
		CreatedAt: assigned.Add(-4 * time.Hour),
	}
	if !unrelatedReportedPR(pr, task, assigned) {
		t.Fatal("an older PR that only mentions the issue in passing must be unrelated")
	}
	hub := &ContributeWSHub{logger: covBLogger()}
	got := hub.dropUnrelatedReportedPR(task, pr, "https://github.com/projectbluefin/testsuite/pull/1783", "hanthor", assigned)
	if got.Verified {
		t.Fatal("dropUnrelatedReportedPR must downgrade the PR to unverified: no shipped verdict, no claim, no Fixes edit, no sidebar link")
	}
	if got.Reason != reportedPRUnrelatedReason {
		t.Fatalf("reason = %q, want %q", got.Reason, reportedPRUnrelatedReason)
	}
	// The same PR opened during the task still counts with the bare mention:
	// the relevance guard is the only place a passing mention is refused, and
	// only for work that predates the assignment (#14763).
	during := pr
	during.CreatedAt = assigned.Add(time.Minute)
	if unrelatedReportedPR(during, task, assigned) {
		t.Fatal("a PR opened during the task must keep its verification")
	}
}

// The claim check behind the #29204 guard: what says "this PR is for the
// issue" versus what only names the issue while talking about something else.
func TestPRTextClaimsIssueForTask(t *testing.T) {
	claims := []ghpkg.PRVerification{
		{Body: "Fixes #42"},
		{Body: "Closes o/r#42"},
		{Body: "Fixes the wiring for #42"},
		{Body: "Refs #42"},
		{Body: "Part of #42 and #43"},
		{Title: "fix: thing (#42)"},
		{Body: "see https://github.com/o/r/issues/42"},
		{Body: "see o/r#42 for the shape of the fix"},
		{HeadRef: "scanner/fix-42"},
	}
	for _, pr := range claims {
		if !prTextClaimsIssueForTask(pr, "o/r", 42) {
			t.Errorf("%+v must claim o/r#42", pr)
		}
	}
	passing := []ghpkg.PRVerification{
		{Body: "Refs #41 (partial): remains to run both scripts, which needs the workflow wiring (#42) or a manual run."},
		{Body: "see #42 for background"},
		{Body: "unlike #42, this keeps the old path"},
		{Body: "Fixes #420 and #4", HeadRef: "fix-420"},
		{Body: "Refs other/repo#42"},
		{Body: "Fixes other/repo#42"},
	}
	for _, pr := range passing {
		if prTextClaimsIssueForTask(pr, "o/r", 42) {
			t.Errorf("%+v must not claim o/r#42", pr)
		}
	}
}

// Issue numbers are matched whole: #4 is not #42, and branch fix-420 is not 42.
func TestPRTextReferencesIssue_WholeNumber(t *testing.T) {
	if prTextReferencesIssue(ghpkg.PRVerification{Body: "Fixes #420 and #4", HeadRef: "fix-420"}, "o/r", 42) {
		t.Fatal("#420 / fix-420 must not reference #42")
	}
	if !prTextReferencesIssue(ghpkg.PRVerification{Body: "Fixes #42"}, "o/r", 42) {
		t.Fatal("#42 at end of text must reference #42")
	}
	if !prTextReferencesIssue(ghpkg.PRVerification{HeadRef: "42-fix"}, "o/r", 42) {
		t.Fatal("branch starting with the number must reference it")
	}
}

// A reference to the same number in another repository is not this issue.
func TestPRTextReferencesIssue_OtherRepoDoesNotCount(t *testing.T) {
	for _, body := range []string{"Fixes other/repo#42", "see https://github.com/other/repo/issues/42"} {
		if prTextReferencesIssue(ghpkg.PRVerification{Body: body}, "o/r", 42) {
			t.Errorf("%q must not reference o/r#42", body)
		}
	}
	for _, body := range []string{"Fixes o/r#42", "Fixes O/R#42", "https://github.com/o/r/issues/42", "(#42)", "#42"} {
		if !prTextReferencesIssue(ghpkg.PRVerification{Body: body}, "o/r", 42) {
			t.Errorf("%q must reference o/r#42", body)
		}
	}
	if prTextReferencesIssue(ghpkg.PRVerification{Body: "path/to#42"}, "o/r", 42) {
		t.Error("an owner/repo#N that is not the task repo must not count")
	}
}

// The issue time survives a re-record of the same task and a persist/load
// round trip, so a resumed task still gets the relevance check.
func TestTaskLease_IssuedAtSurvivesRerecordAndReload(t *testing.T) {
	h := &ContributeWSHub{logger: covBLogger()}
	first := time.Date(2026, 11, 26, 4, 0, 0, 0, time.UTC)
	if err := h.recordLease("alice", "t1", "o/r", 42, "trusted", 1, first); err != nil {
		t.Fatal(err)
	}
	if err := h.recordLease("alice", "t1", "o/r", 42, "trusted", 2, first.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	h.leaseMu.Lock()
	got := h.leases[leaseKey("alice", "t1")].issuedAt
	h.leaseMu.Unlock()
	if !got.Equal(first) {
		t.Fatalf("issuedAt after re-record = %v, want %v", got, first)
	}
	if err := h.recordLease("alice", "t2", "o/r", 43, "trusted", 1, first.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	h.leaseMu.Lock()
	got = h.leases[leaseKey("alice", "t2")].issuedAt
	h.leaseMu.Unlock()
	if !got.Equal(first.Add(2 * time.Hour)) {
		t.Fatalf("a new task must get its own issuedAt, got %v", got)
	}
	raw, err := json.Marshal(persistedLease{TaskID: "t1", IssuedAt: first})
	if err != nil || !strings.Contains(string(raw), `"issued_at"`) {
		t.Fatalf("persisted lease = %s, %v", raw, err)
	}
	if raw, _ := json.Marshal(persistedLease{TaskID: "t1"}); strings.Contains(string(raw), "issued_at") {
		t.Fatalf("zero issuedAt must be omitted: %s", raw)
	}
}
