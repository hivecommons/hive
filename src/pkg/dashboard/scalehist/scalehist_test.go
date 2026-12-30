package scalehist

// Tests for the per-group scale series behind the "All agents" sparklines
// (hivecommons/hive#28700): the step-compressed series (a point only on
// change), the zero recorded when a group leaves the roster, window pruning
// that keeps the opening step, the PVC round-trip that makes the history
// survive a restart, the served window (current, min, max, last change,
// downscale cap), and the series key the client rows rebuild.

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestKeyMatchesRosterGrouping(t *testing.T) {
	// The roster's own group identity: role + NUL + lowercased login, so a
	// row groups with its own person whatever case the login arrives in.
	if got, want := Key("scanner", "Alice"), "scanner\x00alice"; got != want {
		t.Fatalf("Key = %q, want %q", got, want)
	}
	if got, want := Key("", "Bob"), "\x00bob"; got != want {
		t.Fatalf("Key(task) = %q, want %q: a task-driven group has no role", got, want)
	}
}

func TestRecordAppendsOnlyOnChange(t *testing.T) {
	st := New(filepath.Join(t.TempDir(), "scale.json"), nil)
	now := time.Now()
	key := Key("scanner", "alice")
	groups := map[string]Point{key: {N: 3, B: 1}}

	st.Record(now, groups)
	st.Record(now.Add(time.Minute), groups)
	series := st.points[key]
	if len(series) != 1 {
		t.Fatalf("unchanged sample appended: series = %+v, want 1 point", series)
	}

	// The busy count alone moves: a new point, same instance count.
	busier := map[string]Point{key: {N: 3, B: 2}}
	st.Record(now.Add(2*time.Minute), busier)
	series = st.points[key]
	if len(series) != 2 || series[1].B != 2 || series[1].N != 3 {
		t.Fatalf("busy change not recorded as its own step: %+v", series)
	}

	// The instance count moves: the scale change the sparkline exists for.
	bigger := map[string]Point{key: {N: 5, B: 2}}
	st.Record(now.Add(3*time.Minute), bigger)
	series = st.points[key]
	if len(series) != 3 || series[2].N != 5 {
		t.Fatalf("scale change not recorded: %+v", series)
	}
}

func TestRecordZeroWhenGroupLeaves(t *testing.T) {
	st := New(filepath.Join(t.TempDir(), "scale.json"), nil)
	now := time.Now()
	key := Key("scanner", "alice")
	st.Record(now, map[string]Point{key: {N: 4, B: 0}})

	// The roster no longer lists the group: the series must show the drop,
	// so a returning agent draws the gap instead of a flat line.
	st.Record(now.Add(time.Minute), nil)
	series := st.points[key]
	if len(series) != 2 || series[1].N != 0 || series[1].B != 0 {
		t.Fatalf("a gone group must record a zero step: %+v", series)
	}

	// Staying gone records nothing further.
	st.Record(now.Add(2*time.Minute), nil)
	if len(st.points[key]) != 2 {
		t.Fatalf("a still-gone group appended again: %+v", st.points[key])
	}
}

func TestPruneKeepsOpeningStep(t *testing.T) {
	st := New(filepath.Join(t.TempDir(), "scale.json"), nil)
	now := time.Now()
	key := Key("scanner", "alice")
	old := now.Add(-30 * time.Hour)
	st.points[key] = []Point{
		{T: old, N: 1, B: 0},
		{T: old.Add(time.Hour), N: 2, B: 0},
		{T: now.Add(-2 * time.Hour), N: 7, B: 3},
	}
	st.Record(now, map[string]Point{key: {N: 7, B: 3}})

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
	zeroKey := Key("reviewer", "bob")
	st.points[zeroKey] = []Point{{T: now.Add(-time.Hour), N: 0, B: 0}}
	st.Record(now.Add(time.Minute), map[string]Point{key: {N: 7, B: 3}})
	if _, ok := st.points[zeroKey]; ok {
		t.Fatalf("an all-zero series must be dropped, got %+v", st.points[zeroKey])
	}
}

func TestHistorySurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scale.json")
	now := time.Now()
	key := Key("scanner", "alice")

	first := New(path, nil)
	first.Record(now, map[string]Point{key: {N: 2, B: 1}})

	// A restart: a new store at the same PVC path restores the series, and
	// an unchanged roster records nothing — the line continues flat instead
	// of resetting to an empty sparkline.
	second := New(path, nil)
	second.Load()
	second.Record(now.Add(time.Minute), map[string]Point{key: {N: 2, B: 1}})
	if len(second.points[key]) != 1 {
		t.Fatalf("restart re-recorded an unchanged group: %+v", second.points[key])
	}
	if len(second.points) != 1 || !second.points[key][0].T.Equal(first.points[key][0].T) {
		t.Fatalf("restored series = %+v, want the pre-restart point %+v", second.points[key], first.points[key][0])
	}

	// A change across the restart is recorded at the first sample after it.
	second.Record(now.Add(2*time.Minute), map[string]Point{key: {N: 4, B: 1}})
	if len(second.points[key]) != 2 || second.points[key][1].N != 4 {
		t.Fatalf("post-restart change not recorded: %+v", second.points[key])
	}
}

func TestHistoryServesWindow(t *testing.T) {
	st := New(filepath.Join(t.TempDir(), "scale.json"), nil)
	now := time.Now()
	key := Key("scanner", "alice")
	st.points[key] = []Point{
		{T: now.Add(-23 * time.Hour), N: 2, B: 1},
		{T: now.Add(-10 * time.Hour), N: 6, B: 4},
		{T: now.Add(-1 * time.Hour), N: 3, B: 0},
	}
	live := map[string]int{key: 3}

	groups := st.History(now, live)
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
	fresher := st.History(now, map[string]int{key: 9})
	if fresher[key].Current != 9 || fresher[key].Max != 9 || fresher[key].Min != 2 {
		t.Fatalf("live count not folded in: %+v", fresher[key])
	}

	// A group with no live rows serves its last recorded count (zero after
	// the roster dropped it), so a returning agent's tooltip stays honest.
	gone := st.History(now, nil)
	if gone[key].Current != 3 {
		t.Fatalf("gone group current = %d, want the last recorded 3", gone[key].Current)
	}
}

func TestHistoryDownscalesLongSeries(t *testing.T) {
	st := New(filepath.Join(t.TempDir(), "scale.json"), nil)
	now := time.Now()
	key := Key("scanner", "alice")
	// A busy group flapping every sample for the whole window: far more
	// points than the cap.
	series := make([]Point, 0, 600)
	for i := 599; i >= 0; i-- {
		p := Point{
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
	groups := st.History(now, map[string]int{key: 5})
	if len(groups[key].Points) > serveMaxPoints+1 {
		t.Fatalf("served %d points, want at most %d", len(groups[key].Points), serveMaxPoints+1)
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

func TestStoreLoadsCorruptFileCleanly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scale.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	st := New(path, nil)
	st.Load()
	if len(st.points) != 0 {
		t.Fatalf("corrupt file loaded %+v, want an empty store", st.points)
	}
	// Recording still works and persists over the corrupt file.
	st.Record(time.Now(), map[string]Point{Key("scanner", "alice"): {N: 1, B: 0}})
	if len(st.points) != 1 {
		t.Fatalf("record after corrupt load: %+v", st.points)
	}
}

func TestNilStoreServesEmptyHistory(t *testing.T) {
	// A server built without the dependency (tests, stripped-down hives)
	// must answer an honest empty window, not panic.
	var st *Store
	st.Record(time.Now(), map[string]Point{Key("scanner", "alice"): {N: 1, B: 0}})
	resp := st.Response(time.Now(), map[string]Point{Key("scanner", "alice"): {N: 1, B: 0}})
	if !resp.OK || resp.WindowHours != 24 || resp.Groups != nil {
		t.Fatalf("nil-store response = %+v, want ok/24h/no groups", resp)
	}
}

func TestFileOverridableForTests(t *testing.T) {
	if got := File(); got != defaultFile {
		t.Fatalf("File() = %q, want the PVC default %q", got, defaultFile)
	}
	t.Setenv("HIVE_CLANKER_SCALE_FILE", "/tmp/scale-test.json")
	if got := File(); got != "/tmp/scale-test.json" {
		t.Fatalf("File() with override = %q, want the override", got)
	}
}
