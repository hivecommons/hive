package hub

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/evidence/benchmarks"
)

func useTempBenchmarksStore(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldDir, oldState := benchmarksStoreDir, benchmarksStatePath
	benchmarksStoreDir = filepath.Join(dir, "benchmarks")
	benchmarksStatePath = filepath.Join(dir, "state.json")
	hubBenchmarks.mu.Lock()
	hubBenchmarks.pending = map[string]bool{}
	hubBenchmarks.state = BenchmarksPublishState{}
	hubBenchmarks.loaded = true
	hubBenchmarks.mu.Unlock()
	t.Cleanup(func() {
		benchmarksStoreDir, benchmarksStatePath = oldDir, oldState
		hubBenchmarks.mu.Lock()
		hubBenchmarks.pending = map[string]bool{}
		hubBenchmarks.state = BenchmarksPublishState{}
		hubBenchmarks.loaded = false
		hubBenchmarks.mu.Unlock()
	})
	return dir
}

func benchRecord(hash, id, mergedAt string) benchmarks.Record {
	return benchmarks.Record{
		SchemaVersion: benchmarks.SchemaVersion, ID: id, PublishedAt: "2026-11-11T00:00:00Z",
		Source:         benchmarks.Source{HiveID: hash, HiveVersion: "v5"},
		Agent:          benchmarks.Agent{Name: "a", Role: "author", Harness: "copilot"},
		Model:          benchmarks.Model{Provider: "anthropic", Name: "claude-fable-5.1"},
		SandboxRuntime: "none", Task: benchmarks.Task{Kind: "docs"},
		Outcome: benchmarks.Outcome{PROpened: true, PRMerged: mergedAt != "", MergedAt: mergedAt, CIStatusAtMerge: "unknown", ReviewVerdict: "none"},
	}
}

func benchIngest(s *HubServer, body string, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, benchmarksIngestPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	s.handleBenchmarksIngest(rec, req)
	return rec
}

func TestBenchmarksIngestStoresByMonthAndRejectsForeignHash(t *testing.T) {
	useTempBenchmarksStore(t)
	s := npsTestHub("h1")
	hash := benchmarks.HiveHash("h1")
	payload := benchmarksIngestBody{HiveID: "h1", Records: []benchmarks.Record{
		benchRecord(hash, "aaaaaaaa", "2026-10-02T00:00:00Z"),
		benchRecord(hash, "bbbbbbbb", "2026-11-05T00:00:00Z"),
		benchRecord(benchmarks.HiveHash("h2"), "cccccccc", "2026-11-05T00:00:00Z"),
	}}
	body, _ := json.Marshal(payload)
	rec := benchIngest(s, string(body), s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"accepted":2`) || !strings.Contains(rec.Body.String(), `"rejected":1`) {
		t.Errorf("response: %s", rec.Body.String())
	}
	for _, f := range []string{"2026-10.json", "2026-11.json"} {
		if _, err := os.Stat(filepath.Join(benchmarksStoreDir, hash, f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(benchmarksStoreDir, benchmarks.HiveHash("h2"))); err == nil {
		t.Error("a record claiming another hive's hash was stored")
	}
	// Re-ingesting the same id merges rather than duplicates.
	benchIngest(s, string(body), s.heartbeatKeyFor("h1"))
	data, _ := os.ReadFile(filepath.Join(benchmarksStoreDir, hash, "2026-11.json"))
	var recs []benchmarks.Record
	_ = json.Unmarshal(data, &recs)
	if len(recs) != 1 {
		t.Errorf("want 1 record after re-ingest, got %d", len(recs))
	}
	hubBenchmarks.mu.Lock()
	pending := len(hubBenchmarks.pending)
	hubBenchmarks.mu.Unlock()
	if pending != 2 {
		t.Errorf("pending files = %d, want 2", pending)
	}

	// Status reflects the store.
	st := httptest.NewRecorder()
	s.handleBenchmarksStatus(st, httptest.NewRequest(http.MethodGet, benchmarksStatusPath, nil))
	var status BenchmarksPublishState
	_ = json.Unmarshal(st.Body.Bytes(), &status)
	if status.HiveCount != 1 || status.RecordCount != 2 || status.PendingFiles != 2 || status.Hives[hash] != 2 {
		t.Errorf("status = %+v", status)
	}
}

// TestBenchmarksIngestRejectsSchemaInvalidRecord is the done-when of
// hivecommons/hive#27508: one invalid record is refused on its own and never
// reaches the store the publisher commits from.
func TestBenchmarksIngestRejectsSchemaInvalidRecord(t *testing.T) {
	useTempBenchmarksStore(t)
	s := npsTestHub("h1")
	var logs bytes.Buffer
	s.logger = slog.New(slog.NewTextHandler(&logs, nil))
	hash := benchmarks.HiveHash("h1")
	bad := benchRecord(hash, "badbadbad", "2026-11-05T00:00:00Z")
	bad.Task.Kind = "juggling"
	body, _ := json.Marshal(benchmarksIngestBody{HiveID: "h1", Records: []benchmarks.Record{
		bad, benchRecord(hash, "goodgood", "2026-11-05T00:00:00Z"),
	}})
	rec := benchIngest(s, string(body), s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"accepted":1`) || !strings.Contains(rec.Body.String(), `"rejected":1`) {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	data, err := os.ReadFile(filepath.Join(benchmarksStoreDir, hash, "2026-11.json"))
	if err != nil {
		t.Fatal(err)
	}
	var recs []benchmarks.Record
	if err := json.Unmarshal(data, &recs); err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].ID != "goodgood" {
		t.Fatalf("stored = %+v, want only the valid record", recs)
	}
	// benchRecord sets no cost basis, as older exporters do.
	if recs[0].Cost.Basis != benchmarks.CostBasisUnknown {
		t.Errorf("empty cost basis stored as %q, want unknown", recs[0].Cost.Basis)
	}
	if !strings.Contains(logs.String(), "badbadbad") || !strings.Contains(logs.String(), "/properties/task/properties/kind") {
		t.Errorf("rejection log must name the record and field: %s", logs.String())
	}
}

func TestBenchmarksIngestRecordsLastContact(t *testing.T) {
	useTempBenchmarksStore(t)
	s := npsTestHub("h1", "h2")
	readStatus := func() BenchmarksPublishState {
		t.Helper()
		rec := httptest.NewRecorder()
		s.handleBenchmarksStatus(rec, httptest.NewRequest(http.MethodGet, benchmarksStatusPath, nil))
		var st BenchmarksPublishState
		if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
		return st
	}

	// An empty check-in is contact, but not an ingest, and publishes nothing.
	if rec := benchIngest(s, `{"hive_id":"h1","records":[]}`, s.heartbeatKeyFor("h1")); rec.Code != http.StatusAccepted {
		t.Fatalf("check-in: code=%d body=%s", rec.Code, rec.Body.String())
	}
	st := readStatus()
	if _, err := time.Parse(time.DateOnly, st.LastContact[benchmarks.HiveHash("h1")]); err != nil {
		t.Errorf("last_contact must be a bare date: %v", st.LastContact)
	}
	if st.LastIngestAt != "" || st.PendingFiles != 0 || st.HiveCount != 0 {
		t.Errorf("check-in must not look like an ingest: %+v", st)
	}

	// A batch whose every record is refused is not contact.
	body, _ := json.Marshal(benchmarksIngestBody{HiveID: "h2", Records: []benchmarks.Record{
		benchRecord(benchmarks.HiveHash("h1"), "aaaaaaaa", "2026-11-05T00:00:00Z"),
	}})
	benchIngest(s, string(body), s.heartbeatKeyFor("h2"))
	if got, ok := readStatus().LastContact[benchmarks.HiveHash("h2")]; ok {
		t.Errorf("fully rejected batch recorded as contact: %q", got)
	}

	// Contact survives a hub restart.
	hubBenchmarks.mu.Lock()
	hubBenchmarks.state, hubBenchmarks.loaded = BenchmarksPublishState{}, false
	hubBenchmarks.mu.Unlock()
	if readStatus().LastContact[benchmarks.HiveHash("h1")] == "" {
		t.Error("last_contact lost on reload")
	}
}

func TestBenchmarksIngestAuth(t *testing.T) {
	useTempBenchmarksStore(t)
	s := npsTestHub("h1", "h2")
	body := `{"hive_id":"h1","records":[]}`
	for name, bearer := range map[string]string{"none": "", "other hive": s.heartbeatKeyFor("h2"), "fleet key": s.heartbeatKey()} {
		if rec := benchIngest(s, body, bearer); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: code=%d want 401", name, rec.Code)
		}
	}
	if rec := benchIngest(s, `{"hive_id":"h3","records":[]}`, s.heartbeatKeyFor("h3")); rec.Code != http.StatusForbidden {
		t.Errorf("unregistered hive: code=%d want 403", rec.Code)
	}
}

func TestPublishBenchmarksCommitsPendingFiles(t *testing.T) {
	useTempBenchmarksStore(t)
	hash := benchmarks.HiveHash("h1")
	changed, _, err := storeBenchmarkRecords(slog.Default(), hash, []benchmarks.Record{benchRecord(hash, "aaaaaaaa", "2026-11-05T00:00:00Z")})
	if err != nil || len(changed) != 1 {
		t.Fatalf("store: %v %v", changed, err)
	}
	hubBenchmarks.mu.Lock()
	hubBenchmarks.pending[changed[0]] = true
	hubBenchmarks.mu.Unlock()

	var puts atomic.Int32
	var gotPath, gotSHA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer tok") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]string{"sha": "oldsha", "content": base64.StdEncoding.EncodeToString([]byte("[]"))})
		case http.MethodPut:
			puts.Add(1)
			var p map[string]any
			_ = json.NewDecoder(r.Body).Decode(&p)
			gotPath = r.URL.Path
			gotSHA, _ = p["sha"].(string)
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()
	oldAPI, oldTok := benchmarksGitHubAPI, hubGitHubAuthTokenForRequest
	benchmarksGitHubAPI = srv.URL
	hubGitHubAuthTokenForRequest = func(ctx context.Context) string { return "tok" }
	t.Cleanup(func() { benchmarksGitHubAPI, hubGitHubAuthTokenForRequest = oldAPI, oldTok })
	t.Setenv(benchmarksRepoEnv, "example/data")

	s := newTestHubServer("secret")
	s.publishBenchmarks(t.Context())
	if puts.Load() != 1 {
		t.Fatalf("puts = %d, want 1", puts.Load())
	}
	if want := "/repos/example/data/contents/data/fleet/" + hash + "/2026-11.json"; gotPath != want {
		t.Errorf("path = %s, want %s", gotPath, want)
	}
	if gotSHA != "oldsha" {
		t.Errorf("update must carry the existing blob sha, got %q", gotSHA)
	}
	hubBenchmarks.mu.Lock()
	defer hubBenchmarks.mu.Unlock()
	if len(hubBenchmarks.pending) != 0 || hubBenchmarks.state.LastPublishFiles != 1 || hubBenchmarks.state.LastPublishAt == "" {
		t.Errorf("state after publish: pending=%v state=%+v", hubBenchmarks.pending, hubBenchmarks.state)
	}
}

func TestValidBenchmarkRel(t *testing.T) {
	for rel, ok := range map[string]bool{"0123456789abcdef/2026-11.json": true, "../x/2026-11.json": false, "0123456789abcdef/evil.json": false, "0123456789abcdef/2026-11.json/..": false} {
		if validBenchmarkRel(rel) != ok {
			t.Errorf("%q: want %v", rel, ok)
		}
	}
}

func TestBenchmarksIngestRejectsMalformedBodies(t *testing.T) {
	useTempBenchmarksStore(t)
	s := npsTestHub("h1")
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"not json":       {"{", http.StatusBadRequest},
		"bad hive id":    {`{"hive_id":"../x","records":[]}`, http.StatusBadRequest},
		"too large":      {`{"hive_id":"h1","records":[` + strings.Repeat(`{},`, benchmarksIngestMaxBodyBytes/3) + `{}]}`, http.StatusRequestEntityTooLarge},
		"publish is off": {`{"hive_id":"h1","records":[]}`, http.StatusAccepted},
	} {
		if rec := benchIngest(s, tc.body, s.heartbeatKeyFor("h1")); rec.Code != tc.want {
			t.Errorf("%s: code=%d want %d (%s)", name, rec.Code, tc.want, rec.Body.String())
		}
	}
	nosecret := newTestHubServer("")
	if rec := benchIngest(nosecret, `{"hive_id":"h1","records":[]}`, "x"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no hub secret: code=%d", rec.Code)
	}
}

func TestBenchmarksStatePersistsAcrossLoad(t *testing.T) {
	useTempBenchmarksStore(t)
	hash := benchmarks.HiveHash("h1")
	changed, _, err := storeBenchmarkRecords(slog.Default(), hash, []benchmarks.Record{benchRecord(hash, "aaaaaaaa", "2026-11-05T00:00:00Z")})
	if err != nil {
		t.Fatal(err)
	}
	hubBenchmarks.mu.Lock()
	hubBenchmarks.pending[changed[0]] = true
	hubBenchmarks.state.LastIngestAt = "2026-11-11T00:00:00Z"
	hubBenchmarks.save(slog.Default())
	hubBenchmarks.pending = map[string]bool{}
	hubBenchmarks.state = BenchmarksPublishState{}
	hubBenchmarks.loaded = false
	hubBenchmarks.load(slog.Default())
	defer hubBenchmarks.mu.Unlock()
	if !hubBenchmarks.pending[changed[0]] || hubBenchmarks.state.LastIngestAt != "2026-11-11T00:00:00Z" {
		t.Fatalf("state did not round-trip: pending=%v state=%+v", hubBenchmarks.pending, hubBenchmarks.state)
	}
}

func TestStoreBenchmarkRecordsDropsOldMonthCopyWhenRecordMoves(t *testing.T) {
	useTempBenchmarksStore(t)
	hash := benchmarks.HiveHash("h1")
	// Opened (published) in November, not yet merged: filed under 2026-11.
	if _, _, err := storeBenchmarkRecords(slog.Default(), hash, []benchmarks.Record{
		benchRecord(hash, "19e5b53d05b0cab12707ffd7", ""),
		benchRecord(hash, "keepkeep", ""),
	}); err != nil {
		t.Fatal(err)
	}
	// The same id merges in December: it must leave the November file.
	changed, _, err := storeBenchmarkRecords(slog.Default(), hash, []benchmarks.Record{benchRecord(hash, "19e5b53d05b0cab12707ffd7", "2026-12-01T01:41:11Z")})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{hash + "/2026-11.json", hash + "/2026-12.json"}
	if strings.Join(changed, ",") != strings.Join(want, ",") {
		t.Fatalf("changed = %v, want %v", changed, want)
	}
	read := func(month string) []benchmarks.Record {
		data, err := os.ReadFile(filepath.Join(benchmarksStoreDir, hash, month+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var recs []benchmarks.Record
		if err := json.Unmarshal(data, &recs); err != nil {
			t.Fatal(err)
		}
		return recs
	}
	if nov := read("2026-11"); len(nov) != 1 || nov[0].ID != "keepkeep" {
		t.Fatalf("November file should keep only the unmoved record, got %+v", nov)
	}
	if dec := read("2026-12"); len(dec) != 1 || dec[0].ID != "19e5b53d05b0cab12707ffd7" || !dec[0].Outcome.PRMerged {
		t.Fatalf("December file should hold the merged record, got %+v", dec)
	}
	// Re-storing the merged record touches only December.
	changed, _, err = storeBenchmarkRecords(slog.Default(), hash, []benchmarks.Record{benchRecord(hash, "19e5b53d05b0cab12707ffd7", "2026-12-01T01:41:11Z")})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(changed, ",") != hash+"/2026-12.json" {
		t.Fatalf("changed = %v, want only December", changed)
	}
}

func TestPublishBenchmarksRecordsMissingIdentity(t *testing.T) {
	useTempBenchmarksStore(t)
	hash := benchmarks.HiveHash("h1")
	changed, _, _ := storeBenchmarkRecords(slog.Default(), hash, []benchmarks.Record{benchRecord(hash, "aaaaaaaa", "")})
	hubBenchmarks.mu.Lock()
	hubBenchmarks.pending[changed[0]] = true
	hubBenchmarks.mu.Unlock()
	oldTok := hubGitHubAuthTokenForRequest
	hubGitHubAuthTokenForRequest = func(ctx context.Context) string { return "" }
	t.Cleanup(func() { hubGitHubAuthTokenForRequest = oldTok })
	s := newTestHubServer("secret")
	s.publishBenchmarks(t.Context())
	hubBenchmarks.mu.Lock()
	defer hubBenchmarks.mu.Unlock()
	if hubBenchmarks.state.LastError == "" || len(hubBenchmarks.pending) != 1 {
		t.Fatalf("missing identity must be surfaced and keep files pending: %+v pending=%v", hubBenchmarks.state, hubBenchmarks.pending)
	}
	if benchmarkMonth(benchmarks.Record{}) != time.Now().UTC().Format("2006-01") {
		t.Error("record without timestamps must land in the current month")
	}
}

func TestBenchmarksStateFailuresAreLogged(t *testing.T) {
	dir := useTempBenchmarksStore(t)
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	b := &benchmarksHub{pending: map[string]bool{}}

	b.load(logger) // no state file yet: a first run is not a failure
	if logs.Len() != 0 {
		t.Fatalf("first run logged: %s", logs.String())
	}

	if err := os.WriteFile(benchmarksStatePath, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	b.loaded = false
	b.load(logger)
	if !strings.Contains(logs.String(), "benchmarks: state not loaded") {
		t.Fatalf("corrupt state not logged: %s", logs.String())
	}

	logs.Reset()
	benchmarksStatePath = dir // a directory cannot be written as a file
	b.save(logger)
	if !strings.Contains(logs.String(), "benchmarks: state not saved") {
		t.Fatalf("failed save not logged: %s", logs.String())
	}
}

func TestStoreBenchmarkRecordsLogsUnreadableMonthFile(t *testing.T) {
	useTempBenchmarksStore(t)
	const hash = "0123456789abcdef"
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	recs := []benchmarks.Record{benchRecord(hash, "aaaaaaaa", "2026-11-05T00:00:00Z")}

	if _, _, err := storeBenchmarkRecords(logger, hash, recs); err != nil {
		t.Fatal(err)
	}
	if logs.Len() != 0 {
		t.Fatalf("new month file logged: %s", logs.String())
	}
	path := filepath.Join(benchmarksStoreDir, hash, "2026-11.json")
	if err := os.WriteFile(path, []byte("["), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := storeBenchmarkRecords(logger, hash, recs); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "benchmarks: month file unreadable") {
		t.Fatalf("corrupt month file not logged: %s", logs.String())
	}
}
