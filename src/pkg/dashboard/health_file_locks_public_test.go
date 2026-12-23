package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/filelock"
)

// publicLockEntry returns the entry for file from a file_locks check decoded
// from JSON, or nil when the check does not list it.
func publicLockEntry(check map[string]any, file string) map[string]any {
	locks, _ := check["locks"].([]any)
	for _, raw := range locks {
		if entry, _ := raw.(map[string]any); entry != nil && entry["file"] == file {
			return entry
		}
	}
	return nil
}

// GET /api/health and GET /api/health/deep need no sign-in. They name a busy
// lock file by its base name and a reason code, and never give the directory
// it is in (#26437).
func TestPublicHealthEndpointsDoNotDiscloseLockFilePaths(t *testing.T) {
	filelock.ResetForTest()
	t.Cleanup(filelock.ResetForTest)
	s := newTestServer()
	s.statusMu.Lock()
	s.ready, s.status = true, minimalPayload()
	s.statusMu.Unlock()

	const lockFile = "integration-orchestration.jsonl.lock"
	dir := t.TempDir()
	filelock.MarkBusyForTest(filepath.Join(dir, lockFile))

	surfaces := []struct {
		name    string
		handler http.HandlerFunc
		check   func(body map[string]any) map[string]any
	}{
		{"/api/health", s.handleHealth, func(body map[string]any) map[string]any {
			check, _ := body[healthCheckFileLocks].(map[string]any)
			return check
		}},
		{"/api/health/deep", s.handleHealthDeep, func(body map[string]any) map[string]any {
			checks, _ := body["checks"].(map[string]any)
			check, _ := checks[healthCheckFileLocks].(map[string]any)
			return check
		}},
	}
	for _, surface := range surfaces {
		rec := httptest.NewRecorder()
		surface.handler(rec, httptest.NewRequest(http.MethodGet, surface.name, nil))
		if strings.Contains(rec.Body.String(), dir) {
			t.Fatalf("%s discloses the directory of a lock file", surface.name)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: %v", surface.name, err)
		}
		check := surface.check(body)
		if check["status"] != "fail" {
			t.Fatalf("%s file_locks check = %v, want status fail", surface.name, check)
		}
		entry := publicLockEntry(check, lockFile)
		if entry == nil {
			t.Fatalf("%s must still list the busy lock by its file name: %v", surface.name, check)
		}
		if _, has := entry["path"]; has {
			t.Fatalf("%s lock entry has a path field: %v", surface.name, entry)
		}
		if entry["reason"] != "busy" || entry["busy"] != true {
			t.Fatalf("%s lock entry = %v, want reason busy and busy true", surface.name, entry)
		}
	}
}

// The error text of a failed lock replacement names absolute paths. The public
// form of the check gives the file name and a reason code in its place; the
// signed-in health summary keeps the text (#26437).
func TestPublicFileLockStatusHasNoPathAndNoErrorText(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	entries := []filelock.Status{
		{File: "a.lock", Path: "/data/hive/state/a.lock", Busy: true, BusySeconds: 90, BusySince: "2026-12-23T11:58:30Z", Timeouts: 3},
		{File: "b.lock", Path: "/data/hive/state/b.lock", TakeoverError: "rename /data/hive/state/b.lock.takeover /data/hive/state/b.lock: permission denied"},
		{File: "c.lock", Path: "/data/hive/state/c.lock", Takeovers: 1, LastTakeover: "2026-12-23T11:00:00Z", LastTakeoverAt: now.Add(-time.Hour)},
	}
	status, detail, locks, ok := publicFileLockStatus(entries, now)
	if !ok || status != "fail" {
		t.Fatalf("public lock status = %q ok=%v, want fail and ok", status, ok)
	}
	raw, err := json.Marshal(map[string]any{"detail": detail, "locks": locks})
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"/data/hive", "permission denied", `"path"`, `"takeover_error"`} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("public lock health contains %s", leak)
		}
	}
	for _, want := range []string{
		"a.lock held by another holder for 1m30s",
		"b.lock could not be replaced: replace_failed",
		"c.lock was stale and replaced at 2026-12-23T11:00:00Z",
	} {
		if !strings.Contains(detail, want) {
			t.Fatalf("public detail = %q, want it to contain %q", detail, want)
		}
	}
	var decoded []map[string]any
	listed, err := json.Marshal(locks)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(listed, &decoded); err != nil {
		t.Fatal(err)
	}
	reasons := map[string]any{}
	for _, entry := range decoded {
		reasons[fmt.Sprint(entry["file"])] = entry["reason"]
	}
	if len(decoded) != 3 || reasons["a.lock"] != "busy" || reasons["b.lock"] != "replace_failed" || reasons["c.lock"] != "replaced" {
		t.Fatalf("public lock reasons = %v, want a.lock busy, b.lock replace_failed, c.lock replaced", reasons)
	}

	// Nothing to report: no check, on the public form as on the full one.
	if st, text, listedLocks, found := publicFileLockStatus(nil, now); found || st != "" || text != "" || listedLocks != nil {
		t.Fatalf("public lock status with no entries = %q %q %v %v, want nothing", st, text, listedLocks, found)
	}

	// The signed-in health summary is built by fileLockStatus and keeps the
	// error text an operator needs.
	if _, summary, _ := fileLockStatus(entries, now); !strings.Contains(summary, "b.lock could not be replaced: rename /data/hive/state/b.lock.takeover") {
		t.Fatalf("health summary detail = %q, want the raw error text kept", summary)
	}
}

// Each lock entry's reason code follows the lock helper's record: a failed
// replacement wins over an earlier one, a replacement keeps its code after the
// notice window (the counter still says it happened), and an entry with
// nothing to say has no code.
func TestPublicFileLockReasonCodes(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	entries := []filelock.Status{
		{File: "failed.lock", Takeovers: 2, LastTakeoverAt: now.Add(-time.Minute), TakeoverError: "rename failed"},
		{File: "old.lock", Takeovers: 1, LastTakeover: "2026-12-20T12:00:00Z", LastTakeoverAt: now.Add(-3 * fileLockTakeoverNoticeWindow)},
		{File: "quiet.lock", Timeouts: 1},
	}
	_, _, locks, ok := publicFileLockStatus(entries, now)
	if !ok {
		t.Fatal("public lock status not reported, want the failed replacement to warn")
	}
	reasons := map[string]string{}
	for _, lock := range locks {
		reasons[lock.File] = lock.Reason
	}
	want := map[string]string{"failed.lock": "replace_failed", "old.lock": "replaced", "quiet.lock": ""}
	for file, reason := range want {
		if got, listed := reasons[file]; !listed || got != reason {
			t.Fatalf("reason for %s = %q (listed %v), want %q; all = %v", file, got, listed, reason, reasons)
		}
	}
}

// GET /api/snapshot needs no sign-in when Hub.AutoSnapshot is on and serves the
// status payload, whose health summary carries the raw lock error text. It
// gives the public wording of the file_locks check instead, and keeps the
// other checks as they are (#26437).
func TestSnapshotAPIDoesNotDiscloseLockErrorText(t *testing.T) {
	filelock.ResetForTest()
	t.Cleanup(filelock.ResetForTest)
	const rawError = "b.lock could not be replaced: rename /data/hive/state/b.lock.takeover /data/hive/state/b.lock: permission denied"
	serve := func(t *testing.T) (string, map[string]any) {
		t.Helper()
		s := newTestServer()
		s.deps = &Dependencies{Config: &config.Config{Hub: config.HubConfig{AutoSnapshot: true}}}
		payload := minimalPayload()
		payload.DeepHealth = map[string]any{
			"status": "degraded",
			"checks": []map[string]any{
				{"name": "ready", "status": "pass"},
				{"name": healthCheckFileLocks, "status": "warn", "detail": rawError},
			},
		}
		s.statusMu.Lock()
		s.ready, s.status = true, payload
		s.statusMu.Unlock()
		rec := httptest.NewRecorder()
		s.handleSnapshotAPI(rec, httptest.NewRequest(http.MethodGet, "/api/snapshot", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("/api/snapshot = %d, want 200", rec.Code)
		}
		var body struct {
			DeepHealth struct {
				Status string           `json:"status"`
				Checks []map[string]any `json:"checks"`
			} `json:"deepHealth"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.DeepHealth.Status != "degraded" || len(body.DeepHealth.Checks) != 2 || body.DeepHealth.Checks[0]["name"] != "ready" {
			t.Fatalf("/api/snapshot deepHealth = %+v, want the other keys and checks kept", body.DeepHealth)
		}
		if raw := payload.DeepHealth["checks"].([]map[string]any)[1]["detail"]; raw != rawError {
			t.Fatalf("the signed-in summary was changed: detail = %v", raw)
		}
		return rec.Body.String(), body.DeepHealth.Checks[1]
	}

	// A lock is busy now: the check gets the public wording.
	filelock.MarkBusyForTest(filepath.Join(t.TempDir(), "a.lock"))
	text, check := serve(t)
	for _, leak := range []string{"/data/hive", "permission denied"} {
		if strings.Contains(text, leak) {
			t.Fatalf("/api/snapshot discloses %q", leak)
		}
	}
	if detail, _ := check["detail"].(string); !strings.Contains(detail, "a.lock held by another holder") {
		t.Fatalf("/api/snapshot file_locks check = %v, want the public wording", check)
	}

	// Nothing to report now: the check has no detail at all.
	filelock.ResetForTest()
	text, check = serve(t)
	if strings.Contains(text, "/data/hive") {
		t.Fatal("/api/snapshot discloses a lock path")
	}
	if _, has := check["detail"]; has || check["name"] != healthCheckFileLocks {
		t.Fatalf("/api/snapshot file_locks check = %v, want it without a detail", check)
	}
}
