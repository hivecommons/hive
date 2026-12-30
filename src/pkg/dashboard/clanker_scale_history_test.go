package dashboard

// Tests for the per-agent scale history behind the "All agents" sparklines
// (hivecommons/hive#28700): the step-compressed series (a point only on
// change), the zero recorded when a group leaves the roster, window pruning
// that keeps the opening step, the PVC round-trip that makes the history
// survive a restart, the served window (current, min, max, last change,
// downscale cap), and the roster grouping that counts instances and busy
// instances per person+role.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func TestClankerScaleRowBusy(t *testing.T) {
	busy := []string{
		clankerStateProducing, clankerStateReviewing, codeStateRemediating,
		clankerStateWorking, clankerStateClaiming, clankerStateDelivering,
	}
	for _, state := range busy {
		if !clankerScaleRowBusy(state) {
			t.Errorf("clankerScaleRowBusy(%q) = false, want true: it is one of the six busy words", state)
		}
	}
	for _, state := range []string{clankerStateIdle, clankerStateConnecting, ""} {
		if clankerScaleRowBusy(state) {
			t.Errorf("clankerScaleRowBusy(%q) = true, want false: idle and connecting are not work", state)
		}
	}
}

func TestClankerScaleKeyMatchesRosterGrouping(t *testing.T) {
	// The roster's own group identity (clankerRoster): role + NUL +
	// lowercased login, so a row groups with its own person whatever case
	// the login arrives in.
	if got, want := clankerScaleKey("scanner", "Alice"), "scanner\x00alice"; got != want {
		t.Fatalf("clankerScaleKey = %q, want %q", got, want)
	}
	if got, want := clankerScaleKey("", "Bob"), "\x00bob"; got != want {
		t.Fatalf("clankerScaleKey(task) = %q, want %q: a task-driven group has no role", got, want)
	}
}

func TestClankerScaleRecordAppendsOnlyOnChange(t *testing.T) {
	st := newClankerScaleStore(filepath.Join(t.TempDir(), "scale.json"), nil)
	now := time.Now()
	key := clankerScaleKey("scanner", "alice")
	groups := map[string]clankerScalePoint{key: {N: 3, B: 1}}

	st.record(now, groups)
	st.record(now.Add(time.Minute), groups)
	series := st.points[key]
	if len(series) != 1 {
		t.Fatalf("unchanged sample appended: series = %+v, want 1 point", series)
	}

	// The busy count alone moves: a new point, same instance count.
	busier := map[string]clankerScalePoint{key: {N: 3, B: 2}}
	st.record(now.Add(2*time.Minute), busier)
	series = st.points[key]
	if len(series) != 2 || series[1].B != 2 || series[1].N != 3 {
		t.Fatalf("busy change not recorded as its own step: %+v", series)
	}

	// The instance count moves: the scale change the sparkline exists for.
	bigger := map[string]clankerScalePoint{key: {N: 5, B: 2}}
	st.record(now.Add(3*time.Minute), bigger)
	series = st.points[key]
	if len(series) != 3 || series[2].N != 5 {
		t.Fatalf("scale change not recorded: %+v", series)
	}
}

func TestClankerScaleRecordZeroWhenGroupLeaves(t *testing.T) {
	st := newClankerScaleStore(filepath.Join(t.TempDir(), "scale.json"), nil)
	now := time.Now()
	key := clankerScaleKey("scanner", "alice")
	st.record(now, map[string]clankerScalePoint{key: {N: 4, B: 0}})

	// The roster no longer lists the group: the series must show the drop,
	// so a returning agent draws the gap instead of a flat line.
	st.record(now.Add(time.Minute), nil)
	series := st.points[key]
	if len(series) != 2 || series[1].N != 0 || series[1].B != 0 {
		t.Fatalf("a gone group must record a zero step: %+v", series)
	}

	// Staying gone records nothing further.
	st.record(now.Add(2*time.Minute), nil)
	if len(st.points[key]) != 2 {
		t.Fatalf("a still-gone group appended again: %+v", st.points[key])
	}
}

func TestClankerScalePruneKeepsOpeningStep(t *testing.T) {
	st := newClankerScaleStore(filepath.Join(t.TempDir(), "scale.json"), nil)
	now := time.Now()
	key := clankerScaleKey("scanner", "alice")
	old := now.Add(-30 * time.Hour)
	st.points[key] = []clankerScalePoint{
		{T: old, N: 1, B: 0},
		{T: old.Add(time.Hour), N: 2, B: 0},
		{T: now.Add(-2 * time.Hour), N: 7, B: 3},
	}
	st.record(now, map[string]clankerScalePoint{key: {N: 7, B: 3}})

	series := st.points[key]
	// The two points older than the window collapse to the newest one at or
	// before the cutoff (the value the window opens on), the fresh point
	// stays, and the unchanged sample appends nothing.
	if len(series) != 2 {
		t.Fatalf("pruned series = %+v, want the opening step and the live one", series)
	}
	if !series[0].T.Equal(old.Add(time.Hour)) || series[0].N != 2 {
		t.Fatalf("opening step = %+v, want the 29h-old point kept as the window's start", series[0])
	}

	// A group whose every point is zero carries no information: an empty
	// slot reads the same, so the series is dropped.
	zeroKey := clankerScaleKey("reviewer", "bob")
	st.points[zeroKey] = []clankerScalePoint{{T: now.Add(-time.Hour), N: 0, B: 0}}
	st.record(now.Add(time.Minute), map[string]clankerScalePoint{key: {N: 7, B: 3}})
	if _, ok := st.points[zeroKey]; ok {
		t.Fatalf("an all-zero series must be dropped, got %+v", st.points[zeroKey])
	}
}

func TestClankerScaleHistorySurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scale.json")
	now := time.Now()
	key := clankerScaleKey("scanner", "alice")

	first := newClankerScaleStore(path, nil)
	first.record(now, map[string]clankerScalePoint{key: {N: 2, B: 1}})

	// A restart: a new store at the same PVC path restores the series, and
	// an unchanged roster records nothing — the line continues flat instead
	// of resetting to an empty sparkline.
	second := newClankerScaleStore(path, nil)
	second.load()
	second.record(now.Add(time.Minute), map[string]clankerScalePoint{key: {N: 2, B: 1}})
	if len(second.points[key]) != 1 {
		t.Fatalf("restart re-recorded an unchanged group: %+v", second.points[key])
	}
	if len(second.points) != 1 || !second.points[key][0].T.Equal(first.points[key][0].T) {
		t.Fatalf("restored series = %+v, want the pre-restart point %+v", second.points[key], first.points[key][0])
	}

	// A change across the restart is recorded at the first sample after it.
	second.record(now.Add(2*time.Minute), map[string]clankerScalePoint{key: {N: 4, B: 1}})
	if len(second.points[key]) != 2 || second.points[key][1].N != 4 {
		t.Fatalf("post-restart change not recorded: %+v", second.points[key])
	}
}

func TestClankerScaleHistoryServesWindow(t *testing.T) {
	st := newClankerScaleStore(filepath.Join(t.TempDir(), "scale.json"), nil)
	now := time.Now()
	key := clankerScaleKey("scanner", "alice")
	st.points[key] = []clankerScalePoint{
		{T: now.Add(-23 * time.Hour), N: 2, B: 1},
		{T: now.Add(-10 * time.Hour), N: 6, B: 4},
		{T: now.Add(-1 * time.Hour), N: 3, B: 0},
	}
	live := map[string]int{key: 3}

	groups := st.history(now, live)
	hist, ok := groups[key]
	if !ok {
		t.Fatalf("group %q not served: %+v", key, groups)
	}
	if hist.Current != 3 || hist.Min != 2 || hist.Max != 6 {
		t.Fatalf("current/min/max = %d/%d/%d, want 3/2/6", hist.Current, hist.Min, hist.Max)
	}
	if hist.LastChange == nil || hist.LastChange.From != 6 || hist.LastChange.To != 3 {
		t.Fatalf("last change = %+v, want the 6→3 drop an hour ago", hist.LastChange)
	}
	if len(hist.Points) != 3 {
		t.Fatalf("served %d points, want the 3 recorded (under the cap)", len(hist.Points))
	}

	// The live count wins over the last recorded step, and min/max follow a
	// count that moved since the last sample.
	fresher := st.history(now, map[string]int{key: 9})
	if fresher[key].Current != 9 || fresher[key].Max != 9 || fresher[key].Min != 2 {
		t.Fatalf("live count not folded in: %+v", fresher[key])
	}

	// A group with no live rows serves its last recorded count (zero after
	// the roster dropped it), so a returning agent's tooltip stays honest.
	gone := st.history(now, nil)
	if gone[key].Current != 3 {
		t.Fatalf("gone group current = %d, want the last recorded 3", gone[key].Current)
	}
}

func TestClankerScaleHistoryDownscalesLongSeries(t *testing.T) {
	st := newClankerScaleStore(filepath.Join(t.TempDir(), "scale.json"), nil)
	now := time.Now()
	key := clankerScaleKey("scanner", "alice")
	// A busy group flapping every sample for the whole window: far more
	// points than the cap.
	series := make([]clankerScalePoint, 0, 600)
	for i := 599; i >= 0; i-- {
		p := clankerScalePoint{
			T: now.Add(-time.Duration(i) * time.Minute),
			N: 4,
			B: i % 2,
		}
		if i == 0 {
			p.N = 5
		}
		series = append(series, p)
	}
	st.points[key] = series
	groups := st.history(now, map[string]int{key: 5})
	if len(groups[key].Points) > clankerScaleServeMaxPoints+1 {
		t.Fatalf("served %d points, want at most %d", len(groups[key].Points), clankerScaleServeMaxPoints+1)
	}
	// The exact last change is reported from the recorded series even when
	// the drawn steps are downscaled.
	hist := groups[key]
	if hist.LastChange == nil || hist.LastChange.From != 4 || hist.LastChange.To != 5 {
		t.Fatalf("last change = %+v, want the 4→5 step at the final sample", hist.LastChange)
	}
	if hist.Min != 4 || hist.Max != 5 {
		t.Fatalf("min/max = %d/%d, want 4/5 from the recorded series", hist.Min, hist.Max)
	}
}

func TestClankerScaleGroupsCountsInstancesAndBusy(t *testing.T) {
	s := presenceTestServer(t, []string{"reviewer", "scanner"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}, {Login: "alice", Role: "scanner"}})
	// Three presence workers of one person+role: one reviewing (busy), two
	// idle. The roster is the same read the endpoint serves.
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-1","items":[],"ttl_s":90}`)
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-2","items":[],"ttl_s":90}`)
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-3","phase":"reviewing","ttl_s":90,
		"items":[{"repo":"acme/widgets","number":1,"kind":"review","state":"working"}]}`)

	groups := s.clankerScaleGroups(time.Now())
	key := clankerScaleKey("reviewer", "alice")
	got, ok := groups[key]
	if !ok {
		t.Fatalf("group %q missing from %+v", key, groups)
	}
	if got.N != 3 {
		t.Fatalf("instances = %d, want 3", got.N)
	}
	if got.B != 1 {
		t.Fatalf("busy = %d, want 1 (the reviewing worker only)", got.B)
	}
}

func TestHandleClankerScaleHistory(t *testing.T) {
	// The lazy store accessor reads HIVE_CLANKER_SCALE_FILE; point it at a
	// temp dir so the test never touches a live hive's /data.
	t.Setenv("HIVE_CLANKER_SCALE_FILE", filepath.Join(t.TempDir(), "scale.json"))
	s := rosterTestServer(t)
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-1","items":[],"ttl_s":90}`)
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-2","phase":"reviewing","ttl_s":90,
		"items":[{"repo":"acme/widgets","number":1,"kind":"review","state":"working"}]}`)

	// The sampler's first sample, exactly as StartClankerScaleHistory takes it.
	now := time.Now()
	sample := s.clankerScaleGroups(now)
	s.clankerScaleHistoryStore().record(now, sample)

	rec := httptest.NewRecorder()
	s.handleClankerScaleHistory(rec, httptest.NewRequest(http.MethodGet, "/api/clankers/scale-history", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	var resp clankerScaleHistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	if !resp.OK || resp.WindowHours != 24 {
		t.Fatalf("ok/window = %v/%d, want true/24", resp.OK, resp.WindowHours)
	}
	key := clankerScaleKey("reviewer", "alice")
	hist, ok := resp.Groups[key]
	if !ok {
		t.Fatalf("group %q not served: %s", key, rec.Body.String())
	}
	if hist.Current != 2 || hist.Min != 2 || hist.Max != 2 {
		t.Fatalf("current/min/max = %d/%d/%d, want 2/2/2: the live roster feeds Current", hist.Current, hist.Min, hist.Max)
	}
	if len(hist.Points) != 1 || hist.Points[0].B != 1 {
		t.Fatalf("points = %+v, want one step with 1 busy of 2", hist.Points)
	}
}

func TestClankerScaleStoreLoadsCorruptFileCleanly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scale.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	st := newClankerScaleStore(path, nil)
	st.load()
	if len(st.points) != 0 {
		t.Fatalf("corrupt file loaded %+v, want an empty store", st.points)
	}
	// Recording still works and persists over the corrupt file.
	st.record(time.Now(), map[string]clankerScalePoint{clankerScaleKey("scanner", "alice"): {N: 1, B: 0}})
	if len(st.points) != 1 {
		t.Fatalf("record after corrupt load: %+v", st.points)
	}
}
