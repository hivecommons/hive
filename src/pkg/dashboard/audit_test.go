package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

func TestAuditLogLogDefaultsEmptyUserToSystem(t *testing.T) {
	audit := &AuditLog{}

	audit.Log("", "startup", "", "")

	entries := audit.Recent(1)
	if len(entries) != 1 {
		t.Fatalf("Recent(1) returned %d entries, want 1", len(entries))
	}
	if entries[0].User != "system" {
		t.Fatalf("empty user logged as %q, want system", entries[0].User)
	}
	if actions := audit.LastUserActions(); len(actions) != 0 {
		t.Fatalf("system audit entry updated LastUserActions: %#v", actions)
	}
}

func TestAuditLogLogRecordsAllFields(t *testing.T) {
	audit := &AuditLog{}

	audit.Log("alice", "config.save", "file=hive.yaml", "scanner")

	entries := audit.Recent(1)
	if len(entries) != 1 {
		t.Fatalf("Recent(1) returned %d entries, want 1", len(entries))
	}
	entry := entries[0]
	if _, err := time.Parse(time.RFC3339, entry.Timestamp); err != nil {
		t.Fatalf("Timestamp %q is not RFC3339: %v", entry.Timestamp, err)
	}
	if entry.User != "alice" || entry.Action != "config.save" || entry.Detail != "file=hive.yaml" || entry.Agent != "scanner" {
		t.Fatalf("entry = %#v, want all fields preserved", entry)
	}
}

func TestAuditLogRingCapEnforced(t *testing.T) {
	audit := &AuditLog{}

	for i := 0; i < auditRingCap+5; i++ {
		audit.Log("alice", fmt.Sprintf("action-%03d", i), "", "")
	}

	entries := audit.Recent(0)
	if len(entries) != auditRingCap {
		t.Fatalf("Recent(0) returned %d entries, want ring cap %d", len(entries), auditRingCap)
	}
	if newest := entries[0].Action; newest != fmt.Sprintf("action-%03d", auditRingCap+4) {
		t.Fatalf("newest action = %q, want latest action", newest)
	}
	if oldest := entries[len(entries)-1].Action; oldest != "action-005" {
		t.Fatalf("oldest retained action = %q, want action-005 after trimming first five", oldest)
	}
}

func TestAuditLogRecentReturnsNewestFirst(t *testing.T) {
	audit := &AuditLog{}
	audit.ring = []AuditEntry{
		{Action: "oldest"},
		{Action: "middle"},
		{Action: "newest"},
	}

	entries := audit.Recent(0)

	want := []string{"newest", "middle", "oldest"}
	if len(entries) != len(want) {
		t.Fatalf("Recent(0) returned %d entries, want %d", len(entries), len(want))
	}
	for i, wantAction := range want {
		if entries[i].Action != wantAction {
			t.Fatalf("entries[%d].Action = %q, want %q (entries=%#v)", i, entries[i].Action, wantAction, entries)
		}
	}
}

func TestAuditLogRecentLimitsOutput(t *testing.T) {
	audit := &AuditLog{}
	audit.ring = []AuditEntry{
		{Action: "oldest"},
		{Action: "middle"},
		{Action: "newest"},
	}

	entries := audit.Recent(2)

	want := []string{"newest", "middle"}
	if len(entries) != len(want) {
		t.Fatalf("Recent(2) returned %d entries, want %d", len(entries), len(want))
	}
	for i, wantAction := range want {
		if entries[i].Action != wantAction {
			t.Fatalf("entries[%d].Action = %q, want %q", i, entries[i].Action, wantAction)
		}
	}
}

func TestAuditLogNoteUserActionSkipsPseudoUsers(t *testing.T) {
	audit := &AuditLog{}
	ts := "2026-08-11T20:31:38Z"

	for _, user := range []string{"", "system", "local", "unknown"} {
		audit.noteUserAction(user, ts)
	}

	if actions := audit.LastUserActions(); len(actions) != 0 {
		t.Fatalf("pseudo-users updated LastUserActions: %#v", actions)
	}
}

func TestAuditLogNoteUserActionTracksRealUsersAsRFC3339(t *testing.T) {
	audit := &AuditLog{}
	ts := "2026-08-11T20:31:38Z"

	audit.noteUserAction("alice", ts)

	actions := audit.LastUserActions()
	if got := actions["alice"]; got != ts {
		t.Fatalf("LastUserActions()[alice] = %q, want %q", got, ts)
	}
	if _, err := time.Parse(time.RFC3339, actions["alice"]); err != nil {
		t.Fatalf("LastUserActions()[alice] is not RFC3339: %v", err)
	}
}

func TestAuditLogNoteUserActionNeverMovesBackward(t *testing.T) {
	audit := &AuditLog{}
	later := "2026-08-11T20:31:38Z"
	earlier := "2026-08-11T19:31:38Z"

	audit.noteUserAction("alice", later)
	audit.noteUserAction("alice", earlier)

	if got := audit.LastUserActions()["alice"]; got != later {
		t.Fatalf("LastUserActions()[alice] moved backward to %q, want %q", got, later)
	}
}

func TestAuditLogNoteUserActionBoundsMapSize(t *testing.T) {
	audit := &AuditLog{}
	initial := "2026-08-11T20:31:38Z"
	later := "2026-08-11T21:31:38Z"

	for i := 0; i < auditMaxTrackedActionUsers; i++ {
		audit.noteUserAction(fmt.Sprintf("user-%03d", i), initial)
	}
	audit.noteUserAction("overflow", initial)
	audit.noteUserAction("user-000", later)

	actions := audit.LastUserActions()
	if len(actions) != auditMaxTrackedActionUsers {
		t.Fatalf("LastUserActions has %d users, want cap %d", len(actions), auditMaxTrackedActionUsers)
	}
	if _, ok := actions["overflow"]; ok {
		t.Fatal("overflow user was tracked after map reached cap")
	}
	if got := actions["user-000"]; got != later {
		t.Fatalf("existing user was not updated after map reached cap: got %q, want %q", got, later)
	}
}

func TestHandleAuditLogForbidsInsufficientRole(t *testing.T) {
	server := &Server{audit: &AuditLog{}}
	req := httptest.NewRequest(http.MethodGet, "/api/audit", nil)
	req.Header.Set("X-Hive-Role", config.RoleRead)
	rec := httptest.NewRecorder()

	server.handleAuditLog(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestHandleAuditLogRejectsMissingRole(t *testing.T) {
	server := &Server{audit: &AuditLog{}}
	req := httptest.NewRequest(http.MethodGet, "/api/audit", nil)
	rec := httptest.NewRecorder()

	server.handleAuditLog(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing X-Hive-Role status = %d, want 403 fail-closed", rec.Code)
	}
}

func TestHandleAuditLogAllowsReadWriteRole(t *testing.T) {
	server := &Server{audit: &AuditLog{}}
	server.audit.Log("alice", "config.save", "file=hive.yaml", "scanner")
	req := httptest.NewRequest(http.MethodGet, "/api/audit", nil)
	req.Header.Set("X-Hive-Role", config.RoleReadWrite)
	rec := httptest.NewRecorder()

	server.handleAuditLog(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%q", rec.Code, rec.Body.String())
	}
	var body struct {
		Entries []AuditEntry `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v; body=%q", err, rec.Body.String())
	}
	if len(body.Entries) != 1 {
		t.Fatalf("response had %d entries, want 1", len(body.Entries))
	}
	if body.Entries[0].User != "alice" || body.Entries[0].Action != "config.save" {
		t.Fatalf("response entry = %#v, want logged audit entry", body.Entries[0])
	}
}

func TestHandleAuditLogMarksSensitiveEntries(t *testing.T) {
	server := &Server{audit: &AuditLog{}}
	server.audit.Log("alice", "config_github", "updated token settings", "governor")
	server.audit.Log("bob", "repos_rescan", "manual rescan", "scanner")
	req := httptest.NewRequest(http.MethodGet, "/api/audit", nil)
	req.Header.Set("X-Hive-Role", config.RoleReadWrite)
	rec := httptest.NewRecorder()

	server.handleAuditLog(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%q", rec.Code, rec.Body.String())
	}
	var body struct {
		Entries []AuditEntry `json:"entries"`
		Last    *AuditEntry  `json:"last"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v; body=%q", err, rec.Body.String())
	}
	var sensitive, ordinary *AuditEntry
	for i := range body.Entries {
		switch body.Entries[i].Action {
		case "config_github":
			sensitive = &body.Entries[i]
		case "repos_rescan":
			ordinary = &body.Entries[i]
		}
	}
	if sensitive == nil || !sensitive.Sensitive {
		t.Fatalf("sensitive entry flag = %#v, want sensitive=true", sensitive)
	}
	if ordinary == nil || ordinary.Sensitive {
		t.Fatalf("ordinary entry flag = %#v, want sensitive=false", ordinary)
	}
	if body.Last == nil || body.Last.Sensitive {
		t.Fatalf("last entry flag = %#v, want newest ordinary entry with sensitive=false", body.Last)
	}
}

func TestHandleAuditLogSensitiveFilterUsesSummaryWindow(t *testing.T) {
	now := time.Now().UTC()
	server := &Server{audit: &AuditLog{}}
	server.audit.ring = append(server.audit.ring, AuditEntry{
		Timestamp: now.Add(-23 * time.Hour).Format(time.RFC3339),
		User:      "alice",
		Action:    "config_github",
		Detail:    "older than the default page",
	})
	for i := 0; i <= auditMaxEntries; i++ {
		server.audit.ring = append(server.audit.ring, AuditEntry{
			Timestamp: now.Add(-time.Duration(auditMaxEntries-i) * time.Minute).Format(time.RFC3339),
			User:      "system",
			Action:    "repos_rescan",
		})
	}
	req := httptest.NewRequest(http.MethodGet, "/api/audit?sensitive=1", nil)
	req.Header.Set("X-Hive-Role", config.RoleReadWrite)
	rec := httptest.NewRecorder()

	server.handleAuditLog(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%q", rec.Code, rec.Body.String())
	}
	var body struct {
		Entries              []AuditEntry `json:"entries"`
		Sensitive24h         int          `json:"sensitive_24h"`
		SensitiveWindowHours int          `json:"sensitive_window_hours"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v; body=%q", err, rec.Body.String())
	}
	if body.Sensitive24h != 1 {
		t.Fatalf("sensitive_24h = %d, want 1", body.Sensitive24h)
	}
	if body.SensitiveWindowHours != auditSummaryHours {
		t.Fatalf("sensitive_window_hours = %d, want %d", body.SensitiveWindowHours, auditSummaryHours)
	}
	if len(body.Entries) != 1 || body.Entries[0].Action != "config_github" || !body.Entries[0].Sensitive {
		t.Fatalf("filtered entries = %#v, want one sensitive config_github entry outside default page", body.Entries)
	}
}

func TestHandleAuditLogContributorFilter(t *testing.T) {
	now := time.Now().UTC()
	server := &Server{audit: &AuditLog{}}
	server.audit.ring = append(server.audit.ring, AuditEntry{
		Timestamp: now.Add(-3 * time.Hour).Format(time.RFC3339),
		User:      "Octocat",
		Action:    "relay_token_minted",
		Detail:    "older than the default page",
	})
	for i := 0; i <= auditMaxEntries; i++ {
		server.audit.ring = append(server.audit.ring, AuditEntry{
			Timestamp: now.Add(-time.Duration(auditMaxEntries-i) * time.Second).Format(time.RFC3339),
			User:      "system",
			Action:    "repos_rescan",
		})
	}
	server.audit.ring = append(server.audit.ring, AuditEntry{
		Timestamp: now.Format(time.RFC3339),
		User:      "octocat",
		Action:    "relay_task_assigned",
		Repo:      "hivecommons/hive",
		Target:    42,
	})
	req := httptest.NewRequest(http.MethodGet, "/api/audit?contributor=octocat", nil)
	req.Header.Set("X-Hive-Role", config.RoleReadWrite)
	rec := httptest.NewRecorder()

	server.handleAuditLog(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%q", rec.Code, rec.Body.String())
	}
	var body struct {
		Entries []AuditEntry `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v; body=%q", err, rec.Body.String())
	}
	if len(body.Entries) != 2 {
		t.Fatalf("filtered entries = %#v, want both octocat rows", body.Entries)
	}
	if body.Entries[0].Action != "relay_task_assigned" || body.Entries[0].Sensitive {
		t.Fatalf("newest entry = %#v, want non-sensitive relay_task_assigned first", body.Entries[0])
	}
	if body.Entries[1].Action != "relay_token_minted" || !body.Entries[1].Sensitive {
		t.Fatalf("older entry = %#v, want sensitive relay_token_minted outside default page", body.Entries[1])
	}
}

func TestHandleAuditLogContributorFilterCombinesWithSensitive(t *testing.T) {
	server := &Server{audit: &AuditLog{}}
	server.audit.Log("octocat", "relay_task_assigned", "task=t1", "c1")
	server.audit.Log("octocat", "relay_token_minted", "task=t1", "c1")
	server.audit.Log("alice", "relay_token_minted", "task=t2", "c2")
	req := httptest.NewRequest(http.MethodGet, "/api/audit?contributor=octocat&sensitive=1", nil)
	req.Header.Set("X-Hive-Role", config.RoleReadWrite)
	rec := httptest.NewRecorder()

	server.handleAuditLog(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%q", rec.Code, rec.Body.String())
	}
	var body struct {
		Entries []AuditEntry `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v; body=%q", err, rec.Body.String())
	}
	if len(body.Entries) != 1 || body.Entries[0].User != "octocat" || body.Entries[0].Action != "relay_token_minted" {
		t.Fatalf("filtered entries = %#v, want octocat's single sensitive row", body.Entries)
	}
}

func TestHandleAuditLogContributorFilterKeepsRoleGate(t *testing.T) {
	server := &Server{audit: &AuditLog{}}
	server.audit.Log("octocat", "relay_task_assigned", "task=t1", "c1")
	req := httptest.NewRequest(http.MethodGet, "/api/audit?contributor=octocat", nil)
	req.Header.Set("X-Hive-Role", config.RoleRead)
	rec := httptest.NewRecorder()

	server.handleAuditLog(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestAuditContributorEntriesCapsAtLimit(t *testing.T) {
	entries := make([]AuditEntry, 0, auditMaxEntries+10)
	for i := 0; i < auditMaxEntries+10; i++ {
		entries = append(entries, AuditEntry{User: "octocat", Action: "relay_connected"})
	}
	entries = append(entries, AuditEntry{User: "alice", Action: "relay_connected"})
	if got := auditContributorEntries(entries, "octocat", auditMaxEntries); len(got) != auditMaxEntries {
		t.Fatalf("len = %d, want cap %d", len(got), auditMaxEntries)
	}
	if got := auditContributorEntries(entries, "nobody", auditMaxEntries); len(got) != 0 {
		t.Fatalf("unknown contributor returned %d entries, want 0", len(got))
	}
}

func TestAuditLogSummaryHistogramSensitiveTodayAndLast(t *testing.T) {
	now := time.Date(2026, 10, 5, 15, 31, 0, 0, time.UTC)
	entries := []AuditEntry{
		{Timestamp: now.Add(-25 * time.Hour).Format(time.RFC3339), User: "old", Action: "config_github"},
		{Timestamp: now.Add(-23 * time.Hour).Format(time.RFC3339), User: "alice", Action: "repos_rescan"},
		{Timestamp: now.Add(-2 * time.Hour).Format(time.RFC3339), User: "bob", Action: "config_governor_backup_key"},
		{Timestamp: now.Add(-30 * time.Minute).Format(time.RFC3339), User: "carol", Action: "login_denied"},
		{Timestamp: now.Add(-10 * time.Minute).Format(time.RFC3339), User: "dana", Action: "agent_kicked"},
	}

	summary := auditLogSummary(entries, now)

	if len(summary.Histogram) != auditSummaryHours {
		t.Fatalf("histogram length = %d, want %d", len(summary.Histogram), auditSummaryHours)
	}
	if got := summary.Histogram[0]; got != 1 {
		t.Fatalf("oldest hourly bucket = %d, want 1", got)
	}
	if got := summary.Histogram[auditSummaryHours-3]; got != 1 {
		t.Fatalf("two-hour bucket = %d, want 1", got)
	}
	if got := summary.Histogram[auditSummaryHours-1]; got != 2 {
		t.Fatalf("current hourly bucket = %d, want 2", got)
	}
	if summary.Sensitive24h != 2 {
		t.Fatalf("Sensitive24h = %d, want 2", summary.Sensitive24h)
	}
	if summary.Today != 3 {
		t.Fatalf("Today = %d, want 3", summary.Today)
	}
	if summary.Last == nil || summary.Last.User != "dana" || summary.Last.Action != "agent_kicked" {
		t.Fatalf("Last = %#v, want newest audit entry", summary.Last)
	}
}

func TestHandleAuditLogAllowsOwnerRole(t *testing.T) {
	server := &Server{audit: &AuditLog{}}
	server.audit.Log("alice", "config.save", "file=hive.yaml", "scanner")
	req := httptest.NewRequest(http.MethodGet, "/api/audit", nil)
	req.Header.Set("X-Hive-Role", config.RoleOwner)
	rec := httptest.NewRecorder()

	server.handleAuditLog(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%q", rec.Code, rec.Body.String())
	}
	var body struct {
		Entries []AuditEntry `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v; body=%q", err, rec.Body.String())
	}
	if len(body.Entries) != 1 {
		t.Fatalf("response had %d entries, want 1", len(body.Entries))
	}
}

func TestAuditDetailFormatsKeyValuePairs(t *testing.T) {
	if got := auditDetail(); got != "" {
		t.Fatalf("auditDetail() = %q, want empty string", got)
	}
	if got := auditDetail("file", "hive.yaml", "agent", "scanner"); got != "file=hive.yaml, agent=scanner" {
		t.Fatalf("auditDetail pairs = %q, want formatted key/value pairs", got)
	}
	if got := auditDetail("file", "hive.yaml", "dangling"); got != "file=hive.yaml" {
		t.Fatalf("auditDetail with dangling key = %q, want dangling key ignored", got)
	}
}

func TestAuditLogLoadFromDiskPathUsesInjectedPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	data := `{"ts":"2026-09-03T00:00:00Z","user":"alice","action":"saved"}` + "\n" +
		`{"ts":"2026-09-03T00:01:00Z","user":"system","action":"ignored"}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatalf("write audit log: %v", err)
	}
	audit := &AuditLog{ring: make([]AuditEntry, 0, auditRingCap), lastAction: make(map[string]time.Time)}
	audit.loadFromDiskPath(path)
	if len(audit.ring) != 2 {
		t.Fatalf("loaded entries = %d, want 2", len(audit.ring))
	}
	if audit.lastAction["alice"].IsZero() {
		t.Fatalf("real user last action was not rebuilt from injected path")
	}
}

// LogRecord stores the typed repo/target of a hive-mediated write (#9587) and
// they survive a JSON round trip; a plain Log line omits both.
func TestAuditLogLogRecordTypedFields(t *testing.T) {
	audit := &AuditLog{}
	audit.LogRecord("", "agent_pr_created", "repo=o/r, number=42", "scanner", "o/r", 42)
	audit.Log("", "startup", "", "")

	entries := audit.Recent(2)
	if len(entries) != 2 {
		t.Fatalf("Recent(2) returned %d entries, want 2", len(entries))
	}
	var typed, plain AuditEntry
	for _, e := range entries {
		if e.Action == "agent_pr_created" {
			typed = e
		} else {
			plain = e
		}
	}
	if typed.Repo != "o/r" || typed.Target != 42 || typed.User != "system" || typed.Agent != "scanner" {
		t.Fatalf("typed entry = %#v", typed)
	}
	b, err := json.Marshal(typed)
	if err != nil {
		t.Fatal(err)
	}
	var back AuditEntry
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Repo != "o/r" || back.Target != 42 {
		t.Errorf("typed fields lost in JSON round trip: %s", b)
	}
	pb, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(pb, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["repo"]; ok {
		t.Errorf("plain Log entry serialized a repo field: %s", pb)
	}
	if _, ok := raw["target"]; ok {
		t.Errorf("plain Log entry serialized a target field: %s", pb)
	}
}

// TestAuditLogPRObserversAreSlices pins #25212's observer contract: Set keeps
// the legacy slot-0 observer, Add appends alongside it, every observer sees
// each deduped terminal entry once, and a panicking observer cannot stop the
// ones after it.
func TestAuditLogPRObserversAreSlices(t *testing.T) {
	audit := &AuditLog{}
	var legacy, firstAdded, secondAdded int
	audit.SetPRMergedHook(func(AuditEntry) {
		legacy++
		panic("observer boom")
	})
	audit.AddPRMergedHook(func(AuditEntry) { firstAdded++ })
	audit.AddPRMergedHook(func(AuditEntry) { secondAdded++ })

	merge := func() {
		audit.LogRecord("system", github.AuditActionPRMerged,
			"repo=acme/widgets, number=7, path=sweep", "governor", "acme/widgets", 7)
	}
	merge()
	merge() // the same PR's merge again is deduped before any observer runs

	if legacy != 1 || firstAdded != 1 || secondAdded != 1 {
		t.Fatalf("merge observer calls = legacy %d, added %d, second %d; want 1 each", legacy, firstAdded, secondAdded)
	}

	var closedLegacy, closedAdded int
	audit.SetPRClosedHook(func(AuditEntry) {
		closedLegacy++
		panic("observer boom")
	})
	audit.AddPRClosedHook(func(AuditEntry) { closedAdded++ })

	closePR := func() {
		audit.LogRecord("system", github.AuditActionPRClosed,
			"repo=acme/widgets, number=9, path=human, actor=alice", "governor", "acme/widgets", 9)
	}
	closePR()
	closePR()

	if closedLegacy != 1 || closedAdded != 1 {
		t.Fatalf("close observer calls = legacy %d, added %d; want 1 each", closedLegacy, closedAdded)
	}

	// Set still replaces slot 0 without disturbing the appended observers.
	var replacement int
	audit.SetPRMergedHook(func(AuditEntry) { replacement++ })
	audit.LogRecord("system", github.AuditActionPRMerged,
		"repo=acme/widgets, number=8, path=queue", "governor", "acme/widgets", 8)
	if replacement != 1 || firstAdded != 2 || secondAdded != 2 {
		t.Fatalf("after Set replacement: replacement %d, added %d/%d; want 1 and 2/2",
			replacement, firstAdded, secondAdded)
	}
}

// TestMergedLedgerStillRecordsWithExtraObserver pins that adding the #25212
// emitter alongside the merged ledger's slot-0 observer leaves the ledger's
// own recording unchanged.
func TestMergedLedgerStillRecordsWithExtraObserver(t *testing.T) {
	srv := &Server{audit: &AuditLog{}}
	srv.mergedLedger() // installs the ledger's slot-0 observers
	srv.GetAudit().AddPRMergedHook(func(AuditEntry) {})

	srv.GetAudit().LogRecord("system", github.AuditActionPRMerged,
		"repo=acme/widgets, number=7, path=sweep", "governor", "acme/widgets", 7)

	entry, ok := srv.mergedLedger().Entry("acme/widgets", 7)
	if !ok {
		t.Fatal("merged ledger did not record the pr_merged entry with an extra observer installed")
	}
	if entry.MergedBy != MergedByHive {
		t.Fatalf("merged ledger MergedBy = %q, want %q", entry.MergedBy, MergedByHive)
	}
}
