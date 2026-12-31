package collect

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var scaleT0 = time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

// warmed returns a recorder over path that has been up for its warm-up at t0.
func warmedAgentScale(path string) *AgentScaleRecorder {
	r := &AgentScaleRecorder{Path: path}
	r.Snapshot(scaleT0.Add(-AgentScaleWarmUp))
	return r
}

func scaleWorkers(role string, n, busy int) []AgentScaleRow {
	rows := make([]AgentScaleRow, n)
	for i := range rows {
		rows[i] = AgentScaleRow{Role: role, Login: "alice", Busy: i < busy}
	}
	return rows
}

func oneAgentScale(t *testing.T, r *AgentScaleRecorder, now time.Time) AgentScaleSeries {
	t.Helper()
	h := r.Snapshot(now)
	if len(h.Agents) != 1 {
		t.Fatalf("agents = %+v, want one", h.Agents)
	}
	s := h.Agents[0]
	if int64(len(s.N)) != AgentScaleBuckets || int64(len(s.Busy)) != AgentScaleBuckets {
		t.Fatalf("series lengths %d/%d, want %d", len(s.N), len(s.Busy), AgentScaleBuckets)
	}
	return s
}

func scaleTail(values []int, n int) []int { return values[len(values)-n:] }

func scaleEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestAgentScaleSamplesFillBuckets(t *testing.T) {
	r := warmedAgentScale(filepath.Join(t.TempDir(), "h.json"))
	r.sample(scaleT0, scaleWorkers("scanner", 26, 10))
	r.sample(scaleT0.Add(AgentScaleSampleInterval-time.Second), scaleWorkers("scanner", 1, 0)) // too soon
	if s := oneAgentScale(t, r, scaleT0); s.N[AgentScaleBuckets-1] != 26 || s.Busy[AgentScaleBuckets-1] != 10 || s.N[AgentScaleBuckets-2] != AgentScaleNoReading || s.Change != nil {
		t.Fatalf("first sample = %v/%v change %+v", scaleTail(s.N, 2), scaleTail(s.Busy, 2), s.Change)
	}
	changedAt := scaleT0.Add(2 * time.Minute)
	r.sample(changedAt, scaleWorkers("scanner", 30, 12)) // same bucket: the later sample stands
	r.sample(scaleT0.Add(3*AgentScaleStep), scaleWorkers("scanner", 30, 0))
	s := oneAgentScale(t, r, scaleT0.Add(3*AgentScaleStep))
	if want := []int{30, AgentScaleNoReading, AgentScaleNoReading, 30}; !scaleEqual(scaleTail(s.N, 4), want) {
		t.Fatalf("n = %v, want %v: unsampled buckets are not invented", scaleTail(s.N, 4), want)
	}
	if want := []int{12, AgentScaleNoReading, AgentScaleNoReading, 0}; !scaleEqual(scaleTail(s.Busy, 4), want) {
		t.Fatalf("busy = %v, want %v", scaleTail(s.Busy, 4), want)
	}
	if want := (AgentScaleChange{At: changedAt.Unix(), From: 26, To: 30}); s.Change == nil || *s.Change != want {
		t.Fatalf("change = %+v, want %+v", s.Change, want)
	}
	// Scaled away: zero, not a missing reading.
	r.sample(scaleT0.Add(4*AgentScaleStep), nil)
	if s = oneAgentScale(t, r, scaleT0.Add(4*AgentScaleStep)); s.N[AgentScaleBuckets-1] != 0 || s.Change.To != 0 {
		t.Fatalf("scaled away: n %d, change %+v", s.N[AgentScaleBuckets-1], s.Change)
	}
}

func TestAgentScaleSpanAndSeriesAreBounded(t *testing.T) {
	r := warmedAgentScale(filepath.Join(t.TempDir(), "h.json"))
	for at := scaleT0; at.Before(scaleT0.Add(2 * AgentScaleSpan)); at = at.Add(AgentScaleStep) {
		r.sample(at, scaleWorkers("quality", 2, 1))
	}
	end := scaleT0.Add(2*AgentScaleSpan - AgentScaleStep)
	h := r.Snapshot(end)
	if got := end.Unix() - h.Start; got >= int64(AgentScaleSpan/time.Second) || got < int64((AgentScaleSpan-AgentScaleStep)/time.Second) {
		t.Fatalf("history reaches back %ds, want the last 24 hours", got)
	}
	if oneAgentScale(t, r, end).N[0] != 2 {
		t.Fatal("the oldest bucket of a full history has no reading")
	}
	if h = r.Snapshot(end.Add(AgentScaleSpan)); len(h.Agents) != 0 {
		t.Fatalf("agents without a worker for 24 hours are kept: %d", len(h.Agents))
	}
	many := make([]AgentScaleRow, 0, AgentScaleMaxSeries+5)
	for i := 0; i < AgentScaleMaxSeries+5; i++ {
		many = append(many, AgentScaleRow{Role: "r" + time.Duration(i).String(), Login: "alice"})
	}
	r.sample(end.Add(AgentScaleSpan+AgentScaleStep), many)
	if h = r.Snapshot(end.Add(AgentScaleSpan + AgentScaleStep)); len(h.Agents) != AgentScaleMaxSeries {
		t.Fatalf("%d series, want at most %d", len(h.Agents), AgentScaleMaxSeries)
	}
}

func TestAgentScaleHistorySurvivesRestartWithoutADip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.json")
	r := warmedAgentScale(path)
	r.sample(scaleT0, scaleWorkers("reviewer", 20, 5))
	r.sample(scaleT0.Add(AgentScaleStep), scaleWorkers("reviewer", 26, 15))
	r.Save()

	// The next hive starts ten minutes later; its workers come back slowly.
	up := scaleT0.Add(3 * AgentScaleStep)
	next := &AgentScaleRecorder{Path: path}
	next.sample(up, nil)
	if s := oneAgentScale(t, next, up); !scaleEqual(scaleTail(s.N, 4), []int{20, 26, AgentScaleNoReading, AgentScaleNoReading}) {
		t.Fatalf("after the restart n = %v", scaleTail(s.N, 4))
	}
	next.sample(up.Add(time.Minute), scaleWorkers("reviewer", 3, 0))
	next.sample(up.Add(AgentScaleWarmUp), scaleWorkers("reviewer", 26, 16))
	s := oneAgentScale(t, next, up.Add(AgentScaleWarmUp))
	if !scaleEqual(scaleTail(s.N, 4), []int{20, 26, AgentScaleNoReading, 26}) || !scaleEqual(scaleTail(s.Busy, 4), []int{5, 15, AgentScaleNoReading, 16}) {
		t.Fatalf("n = %v busy = %v: the reconnecting workers were counted", scaleTail(s.N, 4), scaleTail(s.Busy, 4))
	}
	if s.Change == nil || s.Change.From != 20 || s.Change.To != 26 {
		t.Fatalf("change = %+v, want the one before the restart", s.Change)
	}
}

// Observe writes in the background so a slow volume never holds the roster
// read. SaveAndWait waits for those writes and flushes, so a caller about to
// remove the file's directory (a test taking down its temp folder) cannot
// race a write against the removal.
func TestAgentScaleSaveAndWaitWaitsForTheBackgroundWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.json")
	r := warmedAgentScale(path)
	r.Observe(scaleT0, scaleWorkers("scanner", 3, 1))
	r.SaveAndWait()

	// The write the sample started has finished: a recorder over the same
	// file reloads what it recorded.
	next := &AgentScaleRecorder{Path: path}
	if s := oneAgentScale(t, next, scaleT0); s.N[AgentScaleBuckets-1] != 3 || s.Busy[AgentScaleBuckets-1] != 1 {
		t.Fatalf("reloaded n/busy = %v/%v, want the three workers, one busy, that the background save wrote", scaleTail(s.N, 1), scaleTail(s.Busy, 1))
	}
}

func TestAgentScaleDamagedFileStartsEmpty(t *testing.T) {
	for name, body := range map[string]string{
		"not json":     "{",
		"other step":   `{"v":1,"start":0,"step_s":60,"agents":[]}`,
		"short series": `{"v":1,"start":0,"step_s":300,"agents":[{"role":"a","login":"b","n":[1],"busy":[1]}]}`,
	} {
		path := filepath.Join(t.TempDir(), "h.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		r := warmedAgentScale(path)
		r.sample(scaleT0, scaleWorkers("scanner", 1, 0))
		if s := oneAgentScale(t, r, scaleT0); s.N[AgentScaleBuckets-1] != 1 {
			t.Errorf("%s: n = %v", name, scaleTail(s.N, 1))
		}
	}
}

func TestAgentScalePayloadShape(t *testing.T) {
	r := &AgentScaleRecorder{Path: filepath.Join(t.TempDir(), "missing", "h.json")}
	now := time.Now()
	r.Snapshot(now.Add(-AgentScaleWarmUp))
	r.sample(now, append(scaleWorkers("scanner", 2, 1), AgentScaleRow{Login: "Bob"}))
	r.Save() // no directory: memory only, no error
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("GET", "/api/clankers/scale-history", nil))
	var got struct {
		Start  int64 `json:"start"`
		Step   int64 `json:"step_s"`
		Agents []struct {
			Role  *string `json:"role"`
			Login string  `json:"login"`
			N     []int   `json:"n"`
			Busy  []int   `json:"busy"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if rec.Header().Get("Cache-Control") != "no-store" || got.Step != agentScaleStepSeconds || got.Start%agentScaleStepSeconds != 0 || len(got.Agents) != 2 {
		t.Fatalf("payload = %s", rec.Body)
	}
	if a := got.Agents[0]; a.Role == nil || *a.Role != "" || a.Login != "Bob" || int64(len(a.N)) != AgentScaleBuckets {
		t.Fatalf("a worker without a role = %+v", a)
	}
	// The menu fetches this once a minute: a full day of one agent stays
	// under 2 KB.
	const maxBytesPerAgent = 2048
	if per := rec.Body.Len() / len(got.Agents); per > maxBytesPerAgent {
		t.Fatalf("%d bytes per agent, want at most %d", per, maxBytesPerAgent)
	}
}
