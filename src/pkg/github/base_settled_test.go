package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// A cancelled run is unknown for a base reading but stays red for a PR head.
func TestBaseConclusionIsRed(t *testing.T) {
	if baseConclusionIsRed("cancelled", false) {
		t.Fatal("a cancelled base run must be unknown, not red")
	}
	if !checkConclusionIsRed("cancelled") {
		t.Fatal("PR heads keep counting cancelled as red")
	}
	for _, c := range []string{"failure", "timed_out", "startup_failure"} {
		if !baseConclusionIsRed(c, false) {
			t.Fatalf("%s must be red on the base", c)
		}
	}
	if baseConclusionIsRed("success", false) || baseConclusionIsRed("skipped", false) {
		t.Fatal("success and skipped are not red")
	}
	// red_main_cancelled_is_red (#22658) makes a cancelled base run settled
	// and red.
	if !baseConclusionIsRed("cancelled", true) {
		t.Fatal("with red_main_cancelled_is_red a cancelled base run is red")
	}
	if baseConclusionIsRed("success", true) {
		t.Fatal("red_main_cancelled_is_red must not make success red")
	}
	cancelled := &gh.CheckRun{Status: gh.Ptr("completed"), Conclusion: gh.Ptr("cancelled")}
	if baseRunSettled(cancelled, false) || !baseRunSettled(cancelled, true) {
		t.Fatal("a cancelled base run is settled only with red_main_cancelled_is_red")
	}
}

func TestBaseSettledByName(t *testing.T) {
	var runs []map[string]any
	add := func(id int64, name, status, conclusion string, app int64) {
		runs = append(runs, map[string]any{"id": id, "name": name, "head_sha": "abc", "status": status, "conclusion": conclusion, "app": map[string]any{"id": app}})
	}
	// A completed merge_group run counts though the newer push run was
	// cancelled.
	add(1, "build", "completed", "success", 1)
	add(2, "build", "completed", "cancelled", 1)
	// A re-run still in progress leaves the earlier failure as the answer.
	add(3, "unit", "completed", "failure", 1)
	add(4, "unit", "in_progress", "", 1)
	// Only running or cancelled: unknown.
	add(5, "e2e", "in_progress", "", 1)
	add(6, "lint", "completed", "cancelled", 1)
	// One app green, another never settled: unknown.
	add(7, "docker", "completed", "success", 1)
	add(8, "docker", "queued", "", 2)
	// Red under any app is red.
	add(9, "vet", "completed", "success", 1)
	add(10, "vet", "completed", "failure", 2)
	got := map[string]bool{}
	for name, res := range baseSettledByName(decodeCheckRuns(t, runs), false) {
		got[name] = res.red
		if res.sha != "abc" || res.run == nil {
			t.Fatalf("%s: result %+v lacks its run", name, res)
		}
	}
	want := map[string]bool{"build": false, "unit": true, "vet": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("settled = %v, want %v", got, want)
	}
}

// lookbackServer serves acme/widget whose default branch main has commits
// c3 (tip), c2 and c1, each with the check runs in runs[sha]. "unit" is the
// required check. reads counts check-run listings per ref.
type lookbackServer struct {
	mu    sync.Mutex
	runs  map[string][]map[string]any
	reads map[string]int
	// perPage is the per_page of the last commits listing.
	perPage string
}

func (l *lookbackServer) set(sha string, runs ...map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range runs {
		r["head_sha"] = sha
	}
	l.runs[sha] = runs
}

func (l *lookbackServer) count(ref string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reads[ref]
}

func (l *lookbackServer) lastPerPage() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.perPage
}

func (l *lookbackServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	l.runs, l.reads = map[string][]map[string]any{}, map[string]int{}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widget", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "widget", "default_branch": "main"})
	})
	mux.HandleFunc("/repos/acme/widget/branches/main/protection/required_status_checks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"strict": false, "contexts": []string{"unit"}})
	})
	mux.HandleFunc("/repos/acme/widget/rules/branches/main", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[]"))
	})
	mux.HandleFunc("/repos/acme/widget/issues", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[]"))
	})
	mux.HandleFunc("/repos/acme/widget/commits", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("sha") != "main" {
			t.Errorf("commits listed for sha=%q, want the base branch", r.URL.Query().Get("sha"))
		}
		l.mu.Lock()
		l.perPage = r.URL.Query().Get("per_page")
		l.mu.Unlock()
		_ = json.NewEncoder(w).Encode([]map[string]any{{"sha": "c3"}, {"sha": "c2"}, {"sha": "c1"}})
	})
	for _, ref := range []string{"main", "c2", "c1"} {
		mux.HandleFunc("/repos/acme/widget/commits/"+ref+"/check-runs", func(w http.ResponseWriter, r *http.Request) {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.reads[ref]++
			sha := ref
			if ref == "main" {
				sha = "c3"
			}
			runs := l.runs[sha]
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
		})
	}
	return httptest.NewServer(mux)
}

func lookbackRun(id int64, name, status, conclusion, completedAt string) map[string]any {
	r := map[string]any{"id": id, "name": name, "status": status, "html_url": "https://github.test/acme/widget/runs/" + name, "app": map[string]any{"id": 1}}
	if status == "completed" {
		r["conclusion"] = conclusion
		r["completed_at"] = completedAt
	}
	return r
}

// Base-red on a busy base: a tip run that is still running or was cancelled
// takes the check's newest settled result from an older commit, and the walk
// stops once every unknown check is resolved.
func TestBaseCheckStatesForRefUsesNewestSettledResult(t *testing.T) {
	l := &lookbackServer{}
	srv := l.start(t)
	defer srv.Close()
	l.set("c3",
		lookbackRun(31, "E2E", "completed", "cancelled", "2026-12-09T10:00:00Z"),
		lookbackRun(32, "unit", "in_progress", "", ""),
		lookbackRun(33, "lint", "completed", "success", "2026-12-09T10:00:00Z"),
	)
	l.set("c2",
		lookbackRun(21, "E2E", "completed", "success", "2026-12-09T09:00:00Z"),
		lookbackRun(22, "unit", "completed", "failure", "2026-12-09T09:00:00Z"),
	)
	l.set("c1", lookbackRun(11, "E2E", "completed", "failure", "2026-12-09T08:00:00Z"))
	c := newTestClient(t, srv, "acme", []string{"widget"})

	for pass := 0; pass < 2; pass++ {
		got, err := c.baseCheckStatesForRef(context.Background(), "acme", "widget", "main")
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]baseCheckState{"E2E": baseCheckGreen, "unit": baseCheckRed, "lint": baseCheckGreen}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("pass %d: states = %v, want %v (cancelled is unknown; newest settled wins)", pass, got, want)
		}
	}
	if n := l.count("c2"); n != 1 {
		t.Fatalf("c2 listed %d times, want once (a fully completed commit is cached)", n)
	}
	if n := l.count("c1"); n != 0 {
		t.Fatalf("c1 listed %d times; the walk must stop once every check is resolved", n)
	}
}

// Red-main on a busy main: a running tip takes the newest settled red from
// an older commit (dated by that run), and a cancelled tip over a settled
// green clears the window instead of extending it.
func TestSweepRedMainUsesNewestSettledResult(t *testing.T) {
	l := &lookbackServer{}
	srv := l.start(t)
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	failed := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)

	l.set("c3", lookbackRun(32, "unit", "in_progress", "", ""))
	l.set("c2", lookbackRun(22, "unit", "completed", "failure", failed.Format(time.RFC3339)))
	res, err := c.SweepRedMain(context.Background(), failed.Add(time.Hour))
	if err != nil || res.Red != 1 {
		t.Fatalf("SweepRedMain = %+v, %v; want the settled red on c2 counted", res, err)
	}
	f := c.RedMainFact("widget", failed.Add(6*time.Hour+time.Second))
	if f == nil || f.Check != "unit" || !f.Since.Equal(failed) {
		t.Fatalf("fact = %+v, want unit red since the c2 run completed", f)
	}

	// The next merge cancels the tip's run, and c2's re-run went green: the
	// cancelled run is not red, so main is green again.
	l.set("c3", lookbackRun(33, "unit", "completed", "cancelled", failed.Add(2*time.Hour).Format(time.RFC3339)))
	l.set("c2", lookbackRun(23, "unit", "completed", "success", failed.Add(90*time.Minute).Format(time.RFC3339)))
	c.redMainMu.Lock()
	c.redMain.settled = nil // the re-run changed c2's verdict
	c.redMainMu.Unlock()
	if _, err := c.SweepRedMain(context.Background(), failed.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if f := c.RedMainFact("widget", failed.Add(7*time.Hour)); f != nil {
		t.Fatalf("a cancelled tip over a settled green kept main red: %+v", f)
	}

	// A cancelled tip alone never starts a window.
	fresh := newTestClient(t, srv, "acme", []string{"widget"})
	l.set("c2")
	l.set("c1")
	if res, err := fresh.SweepRedMain(context.Background(), failed.Add(3*time.Hour)); err != nil || res.Red != 0 {
		t.Fatalf("SweepRedMain = %+v, %v; a cancelled run must not count as red", res, err)
	}
}

// red_main_cancelled_is_red (#22658): with it set, a cancelled tip run is
// red for base-red and red-main instead of resolving to an older settled
// result; unset keeps it unknown.
func TestBaseReadsCountCancelledRedWhenEnabled(t *testing.T) {
	l := &lookbackServer{}
	srv := l.start(t)
	defer srv.Close()
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	l.set("c3", lookbackRun(31, "unit", "completed", "cancelled", at.Format(time.RFC3339)))
	l.set("c2", lookbackRun(21, "unit", "completed", "success", at.Add(-time.Hour).Format(time.RFC3339)))

	off := newTestClient(t, srv, "acme", []string{"widget"})
	got, err := off.baseCheckStatesForRef(context.Background(), "acme", "widget", "main")
	if err != nil {
		t.Fatal(err)
	}
	if got["unit"] != baseCheckGreen {
		t.Fatalf("default: unit = %v, want green from c2 (cancelled is unknown)", got["unit"])
	}

	on := newTestClient(t, srv, "acme", []string{"widget"})
	var asked []string
	on.SetRedMainCancelledIsRedFunc(func(repo string) bool {
		asked = append(asked, repo)
		return true
	})
	reads := l.count("c2")
	got, err = on.baseCheckStatesForRef(context.Background(), "acme", "widget", "main")
	if err != nil {
		t.Fatal(err)
	}
	if got["unit"] != baseCheckRed {
		t.Fatalf("cancelled_is_red: unit = %v, want red from the cancelled tip run", got["unit"])
	}
	if n := l.count("c2"); n != reads {
		t.Fatalf("c2 listed %d more times; a cancelled tip run is settled and needs no lookback", n-reads)
	}
	if len(asked) == 0 || asked[0] != "acme/widget" {
		t.Fatalf("resolver asked for %v, want acme/widget", asked)
	}
	res, err := on.SweepRedMain(context.Background(), at.Add(time.Hour))
	if err != nil || res.Red != 1 {
		t.Fatalf("SweepRedMain = %+v, %v; want the cancelled tip run counted red", res, err)
	}
	// PR heads are unaffected: cancelled stays red there either way.
	if !checkConclusionIsRed("cancelled") {
		t.Fatal("PR heads keep counting cancelled as red")
	}
}

// red_main_settled_lookback (#22658): the walk lists and reads at most the
// configured number of commits, the tip included.
func TestNewestSettledBaseChecksHonoursLookback(t *testing.T) {
	l := &lookbackServer{}
	srv := l.start(t)
	defer srv.Close()
	l.set("c3", lookbackRun(31, "unit", "in_progress", "", ""))
	l.set("c2")
	l.set("c1", lookbackRun(11, "unit", "completed", "failure", "2026-12-09T08:00:00Z"))

	short := newTestClient(t, srv, "acme", []string{"widget"})
	short.SetRedMainSettledLookbackFunc(func(repo string) int {
		if repo != "acme/widget" {
			t.Errorf("lookback asked for %q, want acme/widget", repo)
		}
		return 2
	})
	got, err := short.baseCheckStatesForRef(context.Background(), "acme", "widget", "main")
	if err != nil {
		t.Fatal(err)
	}
	if got["unit"] != baseCheckRunning {
		t.Fatalf("lookback 2: unit = %v, want still unknown (c1 is outside the window)", got["unit"])
	}
	if n := l.count("c1"); n != 0 {
		t.Fatalf("c1 listed %d times with a lookback of 2", n)
	}
	if pp := l.lastPerPage(); pp != "2" {
		t.Fatalf("commits per_page = %q, want 2", pp)
	}

	deflt := newTestClient(t, srv, "acme", []string{"widget"})
	got, err = deflt.baseCheckStatesForRef(context.Background(), "acme", "widget", "main")
	if err != nil {
		t.Fatal(err)
	}
	if got["unit"] != baseCheckRed {
		t.Fatalf("default lookback: unit = %v, want red from c1", got["unit"])
	}
	if pp := l.lastPerPage(); pp != "20" {
		t.Fatalf("default commits per_page = %q, want 20", pp)
	}

	// An out-of-range resolver value falls back to the default.
	bad := newTestClient(t, srv, "acme", []string{"widget"})
	bad.SetRedMainSettledLookbackFunc(func(string) int { return 0 })
	if n := bad.baseSettledLookback("acme", "widget"); n != 20 {
		t.Fatalf("lookback for 0 = %d, want the default 20", n)
	}
}

func decodeCheckRuns(t *testing.T, runs []map[string]any) []*gh.CheckRun {
	t.Helper()
	b, err := json.Marshal(runs)
	if err != nil {
		t.Fatal(err)
	}
	var out []*gh.CheckRun
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
