package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// throughputFlowFixture builds one cohort covering every band: issues
// opened in the window by each source, closed merged (ledger-linked),
// closed unmerged, open on the board at several stages and waits, and one
// open off the board — plus the noise the builder must skip (opened
// before the window, a PR row, another repo's items).
func throughputFlowFixture(now time.Time) throughputFlowInputs {
	inWindow := func(d time.Duration) time.Time { return now.Add(d) }
	rollup := IssueActivityRollup{Since: inWindow(-40 * 24 * time.Hour), Issues: map[string]ghpkg.IssueActivity{}}
	add := func(repo string, n int, kind string, created, closed time.Time) {
		a := ghpkg.IssueActivity{Repo: repo, Number: n, Kind: kind, CreatedAt: created}
		if !closed.IsZero() {
			a.ClosedAt = closed
		}
		rollup.Issues[ghpkg.IssueActivityKey(repo, n)] = a
	}
	// In the window (last 7 days).
	add("o/r", 1, "agent", inWindow(-2*24*time.Hour), inWindow(-24*time.Hour)) // merged via ledger
	add("o/r", 2, "human", inWindow(-3*24*time.Hour), inWindow(-24*time.Hour)) // closed without a merge
	add("o/r", 3, "bot", inWindow(-4*24*time.Hour), time.Time{})               // open, off the board
	add("o/r", 4, "human", inWindow(-5*24*time.Hour), time.Time{})             // open, claimed, moving
	add("o/r", 5, "agent", inWindow(-5*24*time.Hour), time.Time{})             // open, review, waiting on a person
	add("o/r", 6, "agent", inWindow(-6*24*time.Hour), time.Time{})             // open, pr, held
	add("o/r", 7, "human", inWindow(-6*24*time.Hour), time.Time{})             // open, merge queue
	add("o/r", 8, "agent", inWindow(-24*time.Hour), time.Time{})               // open, ci
	add("o/r", 9, "agent", inWindow(-24*time.Hour), time.Time{})               // merged via ledger, rollup close still unset (stale)
	// Noise: before the window, in the future, another repo.
	add("o/r", 20, "human", inWindow(-9*24*time.Hour), time.Time{})
	add("o/r", 21, "human", inWindow(24*time.Hour), time.Time{})
	add("x/y", 30, "human", inWindow(-24*time.Hour), time.Time{})

	items := []StageTrackerItem{
		{Repo: "o/r", Number: 4, Kind: "issue", Stage: 20},
		{Repo: "o/r", Number: 5, Kind: "issue", Stage: 50, NeedsHuman: true},
		{Repo: "o/r", Number: 6, Kind: "issue", Stage: 30, OnHold: true},
		{Repo: "o/r", Number: 7, Kind: "issue", Stage: 100},
		{Repo: "o/r", Number: 8, Kind: "issue", Stage: 70},
		// A PR row and another repo's row: never part of the issue board index.
		{Repo: "o/r", Number: 11, Kind: "pr", Stage: 50},
		{Repo: "x/y", Number: 30, Kind: "issue", Stage: 20},
	}
	merged := []MergedLedgerEntry{
		{Repo: "o/r", Number: 101, Issue: 1, MergedAt: inWindow(-24 * time.Hour)},
		{Repo: "o/r", Number: 102, Issue: 9, MergedAt: inWindow(-12 * time.Hour)},
		// A merge nested under an issue that is not in the cohort.
		{Repo: "o/r", Number: 103, Issue: 20, MergedAt: inWindow(-24 * time.Hour)},
	}
	return throughputFlowInputs{Rollup: rollup, Items: items, Merged: merged}
}

func TestBuildThroughputFlowBandsAndInvariant(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	flow := buildThroughputFlow(throughputFlowFixture(now), now, 168, "")

	sum := func(bands []ThroughputFlowBand) int {
		n := 0
		for _, b := range bands {
			n += b.Count
		}
		return n
	}
	// The issue's one rule: left total = middle = sum of the right-hand
	// bands, in both views, and every edge column sums to the same number.
	if flow.Cohort != 9 {
		t.Fatalf("cohort = %d, want 9 (only issues opened in the window)", flow.Cohort)
	}
	if got := sum(flow.Outcome.Sources); got != flow.Cohort {
		t.Errorf("outcome sources sum = %d, want cohort %d", got, flow.Cohort)
	}
	if got := sum(flow.Outcome.Outcomes); got != flow.Cohort {
		t.Errorf("outcome bands sum = %d, want cohort %d", got, flow.Cohort)
	}
	if got := sum(flow.Stage.Stages); got != flow.Cohort {
		t.Errorf("stage bands sum = %d, want cohort %d", got, flow.Cohort)
	}
	if got := sum(flow.Stage.Fates); got != flow.Cohort {
		t.Errorf("fate bands sum = %d, want cohort %d", got, flow.Cohort)
	}
	edgeSum := func(edges []ThroughputFlowEdge) int {
		n := 0
		for _, e := range edges {
			n += e.Count
		}
		return n
	}
	if got := edgeSum(flow.Outcome.Edges); got != flow.Cohort {
		t.Errorf("outcome edges sum = %d, want cohort %d", got, flow.Cohort)
	}
	if got := edgeSum(flow.Stage.Edges); got != flow.Cohort {
		t.Errorf("stage→fate edges sum = %d, want cohort %d", got, flow.Cohort)
	}

	band := func(bands []ThroughputFlowBand, key string) int {
		for _, b := range bands {
			if b.Key == key {
				return b.Count
			}
		}
		t.Fatalf("band %q missing", key)
		return 0
	}
	// Sources: 4 agent (1, 5, 6, 8→wait 9 is agent too), 4 human (2, 4, 7, 30-noise excluded)…
	// agent: #1, #5, #6, #8, #9 = 5; human: #2, #4, #7 = 3; bot: #3 = 1.
	if got := band(flow.Outcome.Sources, "agent"); got != 5 {
		t.Errorf("agent source = %d, want 5", got)
	}
	if got := band(flow.Outcome.Sources, "human"); got != 3 {
		t.Errorf("human source = %d, want 3", got)
	}
	if got := band(flow.Outcome.Sources, "bot"); got != 1 {
		t.Errorf("bot source = %d, want 1", got)
	}
	// Outcomes: merged #1 and #9 (the ledger link wins even when the
	// rollup has not seen the close yet), closed #2, open the rest.
	if got := band(flow.Outcome.Outcomes, "merged"); got != 2 {
		t.Errorf("merged outcome = %d, want 2", got)
	}
	if got := band(flow.Outcome.Outcomes, "closed"); got != 1 {
		t.Errorf("closed outcome = %d, want 1", got)
	}
	if got := band(flow.Outcome.Outcomes, "open"); got != 6 {
		t.Errorf("open outcome = %d, want 6", got)
	}
	// Stages: open #3 (off board), claimed #4, review #5, pr #6,
	// merge_queue #7, ci #8, merged #1+#9, closed #2.
	for key, want := range map[string]int{
		"open": 1, "claimed": 1, "pr": 1, "ci": 1, "review": 1,
		"merge_queue": 1, "merged": 2, "closed": 1,
	} {
		if got := band(flow.Stage.Stages, key); got != want {
			t.Errorf("stage %s = %d, want %d", key, got, want)
		}
	}
	// Fates: waiting #5, held #6, moving #4+#7+#8, off_board #3,
	// merged #1+#9, closed #2.
	for key, want := range map[string]int{
		"waiting_person": 1, "held": 1, "moving": 3, "off_board": 1,
		"merged": 2, "closed": 1,
	} {
		if got := band(flow.Stage.Fates, key); got != want {
			t.Errorf("fate %s = %d, want %d", key, got, want)
		}
	}
}

// TestBuildThroughputFlowNeedsHumanOutranksHold pins the wait precedence:
// an item that is both held and waiting on a person reads as waiting —
// the person is what advances it.
func TestBuildThroughputFlowNeedsHumanOutranksHold(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	in := throughputFlowFixture(now)
	in.Rollup.Issues[ghpkg.IssueActivityKey("o/r", 6)] = ghpkg.IssueActivity{Repo: "o/r", Number: 6, Kind: "agent", CreatedAt: now.Add(-6 * 24 * time.Hour)}
	for i := range in.Items {
		if in.Items[i].Number == 6 {
			in.Items[i].NeedsHuman = true
			in.Items[i].OnHold = true
		}
	}
	flow := buildThroughputFlow(in, now, 168, "")
	waiting, held := 0, 0
	for _, b := range flow.Stage.Fates {
		switch b.Key {
		case "waiting_person":
			waiting = b.Count
		case "held":
			held = b.Count
		}
	}
	if waiting != 2 || held != 0 {
		t.Errorf("waiting=%d held=%d, want waiting=2 held=0", waiting, held)
	}
}

// TestBuildThroughputFlowRepoFilter pins the repo filter: another repo's
// issues, board rows and merge links never count.
func TestBuildThroughputFlowRepoFilter(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	flow := buildThroughputFlow(throughputFlowFixture(now), now, 168, "o/r")
	if flow.Cohort != 9 {
		t.Fatalf("cohort with repo filter = %d, want 9 (x/y items excluded by the rollup filter)", flow.Cohort)
	}
	flow = buildThroughputFlow(throughputFlowFixture(now), now, 168, "x/y")
	if flow.Cohort != 1 {
		t.Fatalf("cohort for x/y = %d, want 1", flow.Cohort)
	}
	if got := bandCount(flow.Outcome.Outcomes, "open"); got != 1 {
		t.Errorf("x/y open = %d, want 1 (its board row is claimed)", got)
	}
	if got := bandCount(flow.Stage.Stages, "claimed"); got != 1 {
		t.Errorf("x/y claimed = %d, want 1 (the o/r board rows must not leak in)", got)
	}
}

// TestBuildThroughputFlowCoverage pins the coverage statement: a window
// the rollup covers completely, one that starts before its record, and no
// record at all.
func TestBuildThroughputFlowCoverage(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	in := throughputFlowFixture(now)

	flow := buildThroughputFlow(in, now, 168, "")
	if !flow.Coverage.Complete || flow.Coverage.Note == "" {
		t.Errorf("7d window inside a 40d record must be complete, got %+v", flow.Coverage)
	}

	flow = buildThroughputFlow(in, now, 720, "")
	if !flow.Coverage.Complete {
		t.Errorf("30d window inside a 40d record must be complete, got %+v", flow.Coverage)
	}

	// A record that starts inside the window is partial, and says so.
	in.Rollup.Since = now.Add(-3 * 24 * time.Hour)
	flow = buildThroughputFlow(in, now, 168, "")
	if flow.Coverage.Complete || !strings.Contains(flow.Coverage.Note, "may be missing") {
		t.Errorf("window starting before the record must say items may be missing, got %+v", flow.Coverage)
	}

	// No record at all: the chart says so rather than drawing a zero.
	in.Rollup.Since = time.Time{}
	flow = buildThroughputFlow(in, now, 168, "")
	if flow.Coverage.Complete || !strings.Contains(flow.Coverage.Note, "No issue record yet") {
		t.Errorf("missing record must be named, got %+v", flow.Coverage)
	}
}

// TestThroughputFlowStageBand pins the stage-number → band mapping against
// the board's own ladder.
func TestThroughputFlowStageBand(t *testing.T) {
	cases := []struct {
		stage int
		want  string
	}{
		{0, "open"}, {5, "open"}, {10, "open"}, {15, "open"}, {18, "open"},
		{20, "claimed"}, {25, "claimed"},
		{30, "pr"}, {40, "pr"}, {45, "pr"},
		{50, "review"},
		{60, "ci"}, {70, "ci"}, {71, "ci"}, {72, "ci"}, {74, "ci"},
		{80, "merge_queue"}, {85, "merge_queue"}, {90, "merge_queue"}, {95, "merge_queue"}, {100, "merge_queue"},
	}
	for _, c := range cases {
		if got := throughputFlowStageBand(c.stage); got != c.want {
			t.Errorf("stage %d → %q, want %q", c.stage, got, c.want)
		}
	}
}

// TestHandleThroughputFlow serves the endpoint end to end: params are
// validated, the answer is the builder's, and a bad repo is refused. The
// rollup is written against the real clock — the handler reads time.Now()
// itself, so a fixture dated to a fixed instant would age out of the
// window.
func TestHandleThroughputFlow(t *testing.T) {
	rollupFile := filepath.Join(t.TempDir(), "issue-activity.json")
	if err := saveIssueActivityRollup(rollupFile, throughputFlowFixture(time.Now()).Rollup); err != nil {
		t.Fatal(err)
	}
	oldPath := issueActivityPath
	issueActivityPath = rollupFile
	defer func() { issueActivityPath = oldPath }()

	s := &Server{mux: http.NewServeMux()}
	s.mux.HandleFunc("GET /api/throughput-flow", s.handleThroughputFlow)

	get := func(query string) (*httptest.ResponseRecorder, ThroughputFlow) {
		req := httptest.NewRequest("GET", "/api/throughput-flow?"+query, nil)
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, req)
		var flow ThroughputFlow
		if rec.Code == 200 {
			if err := json.Unmarshal(rec.Body.Bytes(), &flow); err != nil {
				t.Fatalf("decoding %s: %v", query, err)
			}
		}
		return rec, flow
	}

	rec, flow := get("hours=168")
	if rec.Code != 200 {
		t.Fatalf("hours=168: %d %s", rec.Code, rec.Body.String())
	}
	if flow.Hours != 168 || flow.Cohort != 9 {
		t.Errorf("hours=168: hours=%d cohort=%d, want 168 and 9", flow.Hours, flow.Cohort)
	}
	if !flow.Coverage.Complete {
		t.Error("fixture rollup covers the 7d window completely")
	}

	// The default window, clamping, and the persisted shape.
	rec, flow = get("")
	if rec.Code != 200 || flow.Hours != 24 {
		t.Errorf("no hours: code=%d hours=%d, want 200 and 24", rec.Code, flow.Hours)
	}
	rec, _ = get("hours=99999")
	if rec.Code != 200 {
		t.Errorf("hours=99999: %d, want 200 (clamped to 30d)", rec.Code)
	}
	rec, _ = get("hours=abc")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("hours=abc: %d, want 400", rec.Code)
	}
	rec, _ = get("hours=0")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("hours=0: %d, want 400", rec.Code)
	}
	rec, _ = get("hours=24&repo=nope")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("repo without owner: %d, want 400", rec.Code)
	}
	rec, flow = get("hours=168&repo=o/r")
	if rec.Code != 200 || flow.Repo != "o/r" || flow.Cohort != 9 {
		t.Errorf("repo filter: code=%d repo=%q cohort=%d", rec.Code, flow.Repo, flow.Cohort)
	}
}

// TestThroughputFlowCachedAnswer pins the cache: a second call inside the
// TTL returns the memoised answer (same GeneratedAt), so a poll storm
// cannot recompute the cohort.
func TestThroughputFlowCachedAnswer(t *testing.T) {
	rollupFile := filepath.Join(t.TempDir(), "issue-activity.json")
	if err := saveIssueActivityRollup(rollupFile, IssueActivityRollup{Issues: map[string]ghpkg.IssueActivity{}}); err != nil {
		t.Fatal(err)
	}
	oldPath := issueActivityPath
	issueActivityPath = rollupFile
	defer func() { issueActivityPath = oldPath }()

	s := &Server{mux: http.NewServeMux()}
	s.mux.HandleFunc("GET /api/throughput-flow", s.handleThroughputFlow)
	fetch := func() ThroughputFlow {
		req := httptest.NewRequest("GET", "/api/throughput-flow?hours=24", nil)
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("code %d: %s", rec.Code, rec.Body.String())
		}
		var flow ThroughputFlow
		if err := json.Unmarshal(rec.Body.Bytes(), &flow); err != nil {
			t.Fatal(err)
		}
		return flow
	}
	first := fetch()
	second := fetch()
	if !first.GeneratedAt.Equal(second.GeneratedAt) {
		t.Error("second call inside the TTL must serve the cached answer")
	}
	// A different key is a different answer.
	req := httptest.NewRequest("GET", "/api/throughput-flow?hours=168", nil)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("other key: %d", rec.Code)
	}
}

func bandCount(bands []ThroughputFlowBand, key string) int {
	for _, b := range bands {
		if b.Key == key {
			return b.Count
		}
	}
	return 0
}
