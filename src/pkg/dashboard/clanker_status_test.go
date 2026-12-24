package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

func clankerStatusServer(t *testing.T, action string, rows []AuditEntry, webhooks bool) *Server {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	var b strings.Builder
	for _, r := range rows {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	restoreAuditLogPath := setAuditLogPathForTest(path)
	prevHook := clankerWebhookEverReceived
	clankerWebhookEverReceived = func(*Server) bool { return webhooks }
	t.Cleanup(func() { restoreAuditLogPath(); clankerWebhookEverReceived = prevHook })
	on := true
	cfg := &config.Config{}
	cfg.Project.Org = "o"
	cfg.Project.Repos = []string{"r", "quiet"}
	cfg.Project.IssueFilter.ReporterTrust.ClankerRequested = &on
	cfg.Project.IssueFilter.ReporterTrust.ClankerRequestedAction = &action
	return &Server{audit: &AuditLog{}, deps: &Dependencies{Config: cfg}}
}

func clankerRow(action string, target int, ago time.Duration, detail string) AuditEntry {
	return AuditEntry{
		Timestamp: time.Now().Add(-ago).UTC().Format(time.RFC3339),
		User:      "system", Action: action, Repo: "o/r", Target: target, Detail: detail,
	}
}

// The spec's activity criterion: two closes, one re-close, one park, one
// "would close" and one maintainer reopen show in every window, and a PR
// skipped three times counts once.
func TestClankerRequestedStatus_ActivityWindows(t *testing.T) {
	lastClose := clankerRow(github.AuditActionClankerRequestedClosed, 2, time.Hour, "")
	rows := []AuditEntry{
		clankerRow(github.AuditActionClankerRequestedClosed, 1, 2*time.Hour, ""),
		lastClose,
		clankerRow(github.AuditActionClankerRequestedReclosed, 3, time.Hour, ""),
		clankerRow(github.AuditActionClankerRequestedParked, 4, time.Hour, ""),
		clankerRow(github.AuditActionClankerRequestedWouldClose, 5, time.Hour, ""),
		clankerRow(github.AuditActionClankerRequestedReleased, 1, 30*time.Minute, "via=reopen, actor=governor"),
		clankerRow(github.AuditActionClankerRequestedReleased, 6, 30*time.Minute, "via=label_removed"),
		clankerRow(github.AuditActionClankerRequestedSkipped, 7, 3*time.Hour, "skip_reason=approval_check_failed"),
		clankerRow(github.AuditActionClankerRequestedSkipped, 7, 2*time.Hour, "skip_reason=approval_check_failed"),
		clankerRow(github.AuditActionClankerRequestedSkipped, 7, time.Hour, "skip_reason=approval_check_failed"),
		// Older than 24 hours: only the 7- and 30-day windows count it.
		clankerRow(github.AuditActionClankerRequestedParked, 8, 3*24*time.Hour, ""),
	}
	s := clankerStatusServer(t, "close", rows, true)

	st := s.ClankerRequestedStatus(time.Now())
	if st == nil || len(st.Repos) != 2 || st.Repos[0].Repo != "o/r" {
		t.Fatalf("status = %+v, want both active repositories", st)
	}
	for _, w := range []string{"24h", "7d", "30d"} {
		got := st.Repos[0].Windows[w]
		want := ClankerRequestedActivity{Closed: 2, Reclosed: 1, Parked: 1, WouldClose: 1, Reopened: 1, ReopenedPercent: 50, LastClosedAt: lastClose.Timestamp, Skipped: 1}
		if w != "24h" {
			want.Parked = 2
		}
		if got != want {
			t.Errorf("%s window = %+v, want %+v", w, got, want)
		}
	}
	if q := st.Repos[1].Windows["30d"]; q != (ClankerRequestedActivity{}) {
		t.Errorf("a repository without rows = %+v, want zero counts", q)
	}
	if st.BackstopOnly {
		t.Error("a hive receiving event delivery must not show the backstop-only note")
	}
}

func TestClankerRequestedStatus_BackstopOnlyWithoutWebhooks(t *testing.T) {
	s := clankerStatusServer(t, "close", nil, false)
	st := s.ClankerRequestedStatus(time.Now())
	if st == nil || !st.BackstopOnly {
		t.Fatalf("status = %+v, want the backstop-only note", st)
	}
	for _, r := range st.Repos {
		for _, w := range r.Warnings {
			if w.Cause == string(github.ClankerCauseMissingEvents) {
				t.Errorf("%s: a no-webhook hive must not warn about missing events", r.Repo)
			}
		}
	}
}

func TestClankerRequestedStatus_AbsentWhenPolicyOff(t *testing.T) {
	s := clankerStatusServer(t, "close", nil, true)
	off := false
	s.deps.Config.Project.IssueFilter.ReporterTrust.ClankerRequested = &off
	if st := s.ClankerRequestedStatus(time.Now()); st != nil {
		t.Fatalf("status = %+v, want nil while the policy is off everywhere", st)
	}
}

// A restart forgets the in-memory deliveries; the marker file must keep the
// backstop-only note hidden on a hive that received events before it.
func TestClankerRequestedStatus_BackstopOnlyFalseAfterRestart(t *testing.T) {
	clock := func() time.Time { return time.Now() }
	isolateWebhookStateForDashboard(t, clock)
	real := clankerWebhookEverReceived
	s := clankerStatusServer(t, "close", nil, false)
	clankerWebhookEverReceived = real // clankerStatusServer's cleanup restores it

	if st := s.ClankerRequestedStatus(time.Now()); st == nil || !st.BackstopOnly {
		t.Fatalf("status = %+v, want the note before any delivery", st)
	}
	github.RecordWebhookEventForTest("o/r")
	if st := s.ClankerRequestedStatus(time.Now()); st == nil || st.BackstopOnly {
		t.Fatalf("status = %+v, want no note after a delivery", st)
	}

	// Restart: a fresh tracker and a fresh in-memory view of the marker.
	marker := webhookDeliveredState.path
	t.Cleanup(github.ResetWebhookTrackerForTestWithClock(clock))
	t.Cleanup(setWebhookDeliveredMarkerPathForTest(marker))
	if st := s.ClankerRequestedStatus(time.Now()); st == nil || st.BackstopOnly {
		t.Fatalf("status = %+v, want no note after a restart of a hive that had deliveries", st)
	}
}
