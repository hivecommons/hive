package agentscale

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

// warmed returns a recorder over path that has been up for its warm-up at t0.
func warmed(path string) *Recorder {
	r := &Recorder{Path: path}
	r.Snapshot(t0.Add(-WarmUp))
	return r
}

func workers(role string, n, busy int) []Row {
	rows := make([]Row, n)
	for i := range rows {
		rows[i] = Row{Role: role, Login: "alice", Busy: i < busy}
	}
	return rows
}

func one(t *testing.T, r *Recorder, now time.Time) Series {
	t.Helper()
	h := r.Snapshot(now)
	if len(h.Agents) != 1 {
		t.Fatalf("agents = %+v, want one", h.Agents)
	}
	s := h.Agents[0]
	if int64(len(s.N)) != Buckets || int64(len(s.Busy)) != Buckets {
		t.Fatalf("series lengths %d/%d, want %d", len(s.N), len(s.Busy), Buckets)
	}
	return s
}

func tail(values []int, n int) []int { return values[len(values)-n:] }

func equal(a, b []int) bool {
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

func TestSamplesFillBuckets(t *testing.T) {
	r := warmed(filepath.Join(t.TempDir(), "h.json"))
	r.sample(t0, workers("scanner", 26, 10))
	r.sample(t0.Add(SampleInterval-time.Second), workers("scanner", 1, 0)) // too soon
	if s := one(t, r, t0); s.N[Buckets-1] != 26 || s.Busy[Buckets-1] != 10 || s.N[Buckets-2] != NoReading || s.Change != nil {
		t.Fatalf("first sample = %v/%v change %+v", tail(s.N, 2), tail(s.Busy, 2), s.Change)
	}
	changedAt := t0.Add(2 * time.Minute)
	r.sample(changedAt, workers("scanner", 30, 12)) // same bucket: the later sample stands
	r.sample(t0.Add(3*Step), workers("scanner", 30, 0))
	s := one(t, r, t0.Add(3*Step))
	if want := []int{30, NoReading, NoReading, 30}; !equal(tail(s.N, 4), want) {
		t.Fatalf("n = %v, want %v: unsampled buckets are not invented", tail(s.N, 4), want)
	}
	if want := []int{12, NoReading, NoReading, 0}; !equal(tail(s.Busy, 4), want) {
		t.Fatalf("busy = %v, want %v", tail(s.Busy, 4), want)
	}
	if want := (Change{At: changedAt.Unix(), From: 26, To: 30}); s.Change == nil || *s.Change != want {
		t.Fatalf("change = %+v, want %+v", s.Change, want)
	}
	// Scaled away: zero, not a missing reading.
	r.sample(t0.Add(4*Step), nil)
	if s = one(t, r, t0.Add(4*Step)); s.N[Buckets-1] != 0 || s.Change.To != 0 {
		t.Fatalf("scaled away: n %d, change %+v", s.N[Buckets-1], s.Change)
	}
}

func TestSpanAndSeriesAreBounded(t *testing.T) {
	r := warmed(filepath.Join(t.TempDir(), "h.json"))
	for at := t0; at.Before(t0.Add(2 * Span)); at = at.Add(Step) {
		r.sample(at, workers("quality", 2, 1))
	}
	end := t0.Add(2*Span - Step)
	h := r.Snapshot(end)
	if got := end.Unix() - h.Start; got >= int64(Span/time.Second) || got < int64((Span-Step)/time.Second) {
		t.Fatalf("history reaches back %ds, want the last 24 hours", got)
	}
	if one(t, r, end).N[0] != 2 {
		t.Fatal("the oldest bucket of a full history has no reading")
	}
	if h = r.Snapshot(end.Add(Span)); len(h.Agents) != 0 {
		t.Fatalf("agents without a worker for 24 hours are kept: %d", len(h.Agents))
	}
	many := make([]Row, 0, MaxSeries+5)
	for i := 0; i < MaxSeries+5; i++ {
		many = append(many, Row{Role: "r" + time.Duration(i).String(), Login: "alice"})
	}
	r.sample(end.Add(Span+Step), many)
	if h = r.Snapshot(end.Add(Span + Step)); len(h.Agents) != MaxSeries {
		t.Fatalf("%d series, want at most %d", len(h.Agents), MaxSeries)
	}
}

func TestHistorySurvivesRestartWithoutADip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.json")
	r := warmed(path)
	r.sample(t0, workers("reviewer", 20, 5))
	r.sample(t0.Add(Step), workers("reviewer", 26, 15))
	r.Save()

	// The next hive starts ten minutes later; its workers come back slowly.
	up := t0.Add(3 * Step)
	next := &Recorder{Path: path}
	next.sample(up, nil)
	if s := one(t, next, up); !equal(tail(s.N, 4), []int{20, 26, NoReading, NoReading}) {
		t.Fatalf("after the restart n = %v", tail(s.N, 4))
	}
	next.sample(up.Add(time.Minute), workers("reviewer", 3, 0))
	next.sample(up.Add(WarmUp), workers("reviewer", 26, 16))
	s := one(t, next, up.Add(WarmUp))
	if !equal(tail(s.N, 4), []int{20, 26, NoReading, 26}) || !equal(tail(s.Busy, 4), []int{5, 15, NoReading, 16}) {
		t.Fatalf("n = %v busy = %v: the reconnecting workers were counted", tail(s.N, 4), tail(s.Busy, 4))
	}
	if s.Change == nil || s.Change.From != 20 || s.Change.To != 26 {
		t.Fatalf("change = %+v, want the one before the restart", s.Change)
	}
}

func TestDamagedFileStartsEmpty(t *testing.T) {
	for name, body := range map[string]string{
		"not json":     "{",
		"other step":   `{"v":1,"start":0,"step_s":60,"agents":[]}`,
		"short series": `{"v":1,"start":0,"step_s":300,"agents":[{"role":"a","login":"b","n":[1],"busy":[1]}]}`,
	} {
		path := filepath.Join(t.TempDir(), "h.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		r := warmed(path)
		r.sample(t0, workers("scanner", 1, 0))
		if s := one(t, r, t0); s.N[Buckets-1] != 1 {
			t.Errorf("%s: n = %v", name, tail(s.N, 1))
		}
	}
}

func TestPayloadShape(t *testing.T) {
	r := &Recorder{Path: filepath.Join(t.TempDir(), "missing", "h.json")}
	now := time.Now()
	r.Snapshot(now.Add(-WarmUp))
	r.sample(now, append(workers("scanner", 2, 1), Row{Login: "Bob"}))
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
	if rec.Header().Get("Cache-Control") != "no-store" || got.Step != stepSeconds || got.Start%stepSeconds != 0 || len(got.Agents) != 2 {
		t.Fatalf("payload = %s", rec.Body)
	}
	if a := got.Agents[0]; a.Role == nil || *a.Role != "" || a.Login != "Bob" || int64(len(a.N)) != Buckets {
		t.Fatalf("a worker without a role = %+v", a)
	}
	// The menu fetches this once a minute: a full day of one agent stays
	// under 2 KB.
	const maxBytesPerAgent = 2048
	if per := rec.Body.Len() / len(got.Agents); per > maxBytesPerAgent {
		t.Fatalf("%d bytes per agent, want at most %d", per, maxBytesPerAgent)
	}
}
