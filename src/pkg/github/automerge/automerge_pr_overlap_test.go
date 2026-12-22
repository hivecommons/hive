package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/proverlap"
)

// prOverlapAPI serves GET /pulls/{n}/files with patches and counts the
// reads per pull request.
type prOverlapAPI struct {
	mu    sync.Mutex
	files map[int][]*gh.CommitFile
	reads map[int]int
	fail  map[int]bool
	pages map[int]int // pull request -> pages to pretend exist
}

func newPROverlapServer(t *testing.T, api *prOverlapAPI) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.mu.Lock()
		defer api.mu.Unlock()
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/repos/acme/widget/pulls/"), "/")
		n, _ := strconv.Atoi(parts[0])
		if r.Method != http.MethodGet || len(parts) != 2 || parts[1] != "files" {
			t.Errorf("unexpected request %s %s: the comparison reads file lists only", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusTeapot)
			return
		}
		if api.reads == nil {
			api.reads = map[int]int{}
		}
		api.reads[n]++
		if api.fail[n] {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page == 0 {
			page = 1
		}
		if page < api.pages[n] {
			w.Header().Set("Link", `<http://`+r.Host+r.URL.Path+`?page=`+strconv.Itoa(page+1)+`>; rel="next"`)
		}
		_ = json.NewEncoder(w).Encode(api.files[n])
	}))
	t.Cleanup(srv.Close)
	return srv
}

func prOverlapFile(name, patch string) *gh.CommitFile {
	f := &gh.CommitFile{Filename: gh.Ptr(name)}
	if patch != "" {
		f.Patch = gh.Ptr(patch)
	}
	return f
}

// Every listed head is sighted, the file list of a head not yet compared is
// read exactly once whatever the number of open pull requests, and the
// store ends up able to relate the heads by lines without a per-pair read.
func TestObservePROverlapReadsEachHeadOnce(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	renamed := prOverlapFile("new.go", "")
	renamed.PreviousFilename = gh.Ptr("old.go")
	api := &prOverlapAPI{files: map[int][]*gh.CommitFile{
		30: {prOverlapFile("a.go", "@@ -10,4 +10,6 @@\n-x\n+y"), prOverlapFile("img.png", "")},
		31: {prOverlapFile("a.go", "@@ -12,2 +12,2 @@\n-x\n+y")},
		32: {prOverlapFile("a.go", "@@ -400,2 +400,2 @@\n-x\n+y"), renamed},
	}}
	srv := newPROverlapServer(t, api)
	c := newAutoMergeSweepClient(srv.URL)
	store, err := proverlap.NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	c.prOverlap = store
	prs := []*gh.PullRequest{mtPR(30, t0, ""), mtPR(31, t0, ""), mtPR(32, t0, ""), nil, {Number: gh.Ptr(33)}}
	for pass := 0; pass < 3; pass++ {
		c.observePROverlap(context.Background(), "acme/widget", "acme", "widget", prs)
	}
	api.mu.Lock()
	if !reflect.DeepEqual(api.reads, map[int]int{30: 1, 31: 1, 32: 1}) {
		t.Fatalf("file-list reads over three passes = %v, want one per head and none for a PR without a head", api.reads)
	}
	api.mu.Unlock()
	heads, pending := store.Heads("acme/widget", map[int]string{30: "sha30", 31: "sha31", 32: "sha32"})
	if len(heads) != 3 || pending != 0 {
		t.Fatalf("stored heads = %d pending %d, want 3 and 0", len(heads), pending)
	}
	if heads[0].Base != "v5" || heads[0].Truncated {
		t.Fatalf("head #30 = %+v, want base v5 and a complete list", heads[0])
	}
	wantFiles := []proverlap.FileChange{{Path: "a.go", Ranges: []proverlap.LineRange{{Start: 400, End: 401}}, RangesKnown: true}, {Path: "new.go"}, {Path: "old.go"}}
	if !reflect.DeepEqual(heads[2].Files, wantFiles) {
		t.Fatalf("files of #32 = %+v\nwant %+v (a rename lists both paths, lines unknown)", heads[2].Files, wantFiles)
	}
	report := proverlap.Analyze(heads, proverlap.Options{AdjacentLines: 0})
	if got := report.PRs[30].Overlaps; len(got) != 2 || got[0].With != 31 || got[0].Level != proverlap.LevelLines || got[1].With != 32 || got[1].Level != proverlap.LevelFile {
		t.Fatalf("overlaps of #30 = %+v, want #31 at same-lines and #32 at same-file", got)
	}
	// A new head is one more read, for that pull request only.
	moved := mtPR(31, t0, "")
	moved.Head.SHA = gh.Ptr("sha31b")
	c.observePROverlap(context.Background(), "acme/widget", "acme", "widget", []*gh.PullRequest{prs[0], moved, prs[2]})
	api.mu.Lock()
	defer api.mu.Unlock()
	if !reflect.DeepEqual(api.reads, map[int]int{30: 1, 31: 2, 32: 1}) {
		t.Fatalf("reads after one push = %v, want one more for #31 only", api.reads)
	}
	if rec, _ := store.Record("acme/widget", 31); rec.Heads != 2 || rec.Head.SHA != "sha31b" {
		t.Fatalf("record of #31 = %+v, want two heads and the new one compared", rec)
	}
}

// The budget bounds the reads of one pass; the rest are read on later
// passes. A head the planner already read costs neither a read nor budget,
// a failed read is retried, and the switch and a missing recorder read
// nothing.
func TestObservePROverlapBudgetCacheAndSwitch(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	api := &prOverlapAPI{files: map[int][]*gh.CommitFile{}, fail: map[int]bool{}, pages: map[int]int{}}
	var prs []*gh.PullRequest
	for n := 40; n < 45; n++ {
		api.files[n] = []*gh.CommitFile{prOverlapFile("f"+strconv.Itoa(n)+".go", "@@ -1,2 +1,2 @@")}
		prs = append(prs, mtPR(n, t0, ""))
	}
	srv := newPROverlapServer(t, api)
	total := func() int {
		api.mu.Lock()
		defer api.mu.Unlock()
		sum := 0
		for _, n := range api.reads {
			sum += n
		}
		return sum
	}
	c := newAutoMergeSweepClient(srv.URL)
	store, _ := proverlap.NewStore("")

	c.observePROverlap(context.Background(), "acme/widget", "acme", "widget", prs)
	if total() != 0 {
		t.Fatalf("no recorder: %d reads, want none", total())
	}
	c.prOverlap = store
	policy := PROverlapPolicy{Enabled: false, MaxFileReadsPerPass: 2}
	c.prOverlapPolicy = func() PROverlapPolicy { return policy }
	c.observePROverlap(context.Background(), "acme/widget", "acme", "widget", prs)
	if total() != 0 {
		t.Fatalf("switched off: %d reads, want none", total())
	}
	if _, ok := store.Record("acme/widget", 40); ok {
		t.Fatal("switched off: a head was recorded")
	}

	policy.Enabled = true
	// The planner read #44 already: it is observed from the cache.
	if _, err := c.mergeTrainFiles(context.Background(), "acme", "widget", 44, "sha44"); err != nil {
		t.Fatal(err)
	}
	before := total()
	api.fail[40] = true
	c.observePROverlap(context.Background(), "acme/widget", "acme", "widget", prs)
	if got := total() - before; got != 2 {
		t.Fatalf("first pass: %d reads, want the budget of 2", got)
	}
	_, pending := store.Heads("acme/widget", map[int]string{40: "sha40", 41: "sha41", 42: "sha42", 43: "sha43", 44: "sha44"})
	if pending != 3 {
		t.Fatalf("after the first pass %d heads are pending, want 3 (#40 failed, #41 and #44 compared)", pending)
	}
	api.fail[40] = false
	c.observePROverlap(context.Background(), "acme/widget", "acme", "widget", prs)
	c.observePROverlap(context.Background(), "acme/widget", "acme", "widget", prs)
	c.observePROverlap(context.Background(), "acme/widget", "acme", "widget", prs)
	if _, pending := store.Heads("acme/widget", map[int]string{40: "sha40", 41: "sha41", 42: "sha42", 43: "sha43", 44: "sha44"}); pending != 0 {
		t.Fatalf("after three more passes %d heads are pending, want none", pending)
	}
	if got := total() - before; got != 5 {
		t.Fatalf("reads to compare four heads with one failure = %d, want 5", got)
	}

	// A zero budget in the policy means the default, and the default policy
	// stands in for a missing hook.
	policy.MaxFileReadsPerPass = 0
	if got := c.prOverlapPolicyNow(); got.MaxFileReadsPerPass != DefaultPROverlapMaxFileReadsPerPass || !got.Enabled {
		t.Fatalf("policy with a zero budget = %+v", got)
	}
	c.prOverlapPolicy = nil
	if got := c.prOverlapPolicyNow(); got != DefaultPROverlapPolicy {
		t.Fatalf("policy without a hook = %+v", got)
	}
	var none *Engine
	none.observePROverlap(context.Background(), "acme/widget", "acme", "widget", prs)
	if got := none.prOverlapPolicyNow(); got != DefaultPROverlapPolicy {
		t.Fatalf("nil engine policy = %+v", got)
	}
}

// A file list longer than the pages the planner reads is marked truncated.
func TestMergeTrainHeadFilesMarksATruncatedList(t *testing.T) {
	api := &prOverlapAPI{files: map[int][]*gh.CommitFile{50: {prOverlapFile("a.go", "@@ -1,2 +1,2 @@")}, 51: {prOverlapFile("b.go", "")}},
		pages: map[int]int{50: mergeTrainFilesPages + 1, 51: mergeTrainFilesPages}}
	srv := newPROverlapServer(t, api)
	c := newAutoMergeSweepClient(srv.URL)
	long, err := c.mergeTrainHeadFiles(context.Background(), "acme", "widget", 50, "sha50")
	if err != nil || !long.truncated || len(long.files) != mergeTrainFilesPages {
		t.Fatalf("list past the page bound = %+v, %v; want truncated with %d entries", long, err, mergeTrainFilesPages)
	}
	exact, err := c.mergeTrainHeadFiles(context.Background(), "acme", "widget", 51, "sha51")
	if err != nil || exact.truncated || len(exact.files) != mergeTrainFilesPages {
		t.Fatalf("list that ends on the last page = %+v, %v; want complete", exact, err)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.reads[50] != mergeTrainFilesPages || api.reads[51] != mergeTrainFilesPages {
		t.Fatalf("page reads = %v, want %d each", api.reads, mergeTrainFilesPages)
	}
}

// The planner reports the heads it lists: planning trains feeds the
// comparison without a second read of any file list.
func TestPlanMergeTrainsFeedsPROverlap(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	api := &mergeTrainAPI{
		files: map[int][]string{60: {"a.go"}, 61: {"a.go"}, 62: {"z.go"}},
		state: map[int]string{60: "clean", 61: "clean", 62: "clean"},
	}
	srv := newMergeTrainServer(t, api)
	defer srv.Close()
	c, _ := newMergeTrainEngine(t, srv.URL, DefaultMergeTrainPolicy, nil)
	store, _ := proverlap.NewStore("")
	c.prOverlap = store
	prs := []*gh.PullRequest{mtPR(60, t0, ""), mtPR(61, t0.Add(time.Minute), ""), mtPR(62, t0.Add(2*time.Minute), "")}
	mtReady(c, "self", prs...)
	// A prefilter that refuses #62: the train planner leaves it out, the
	// comparison still records it.
	c.planMergeTrains(context.Background(), "self", "acme/widget", "acme", "widget", prs, func(pr *gh.PullRequest) string {
		if pr.GetNumber() == 62 {
			return "label:hold"
		}
		return ""
	})
	heads, pending := store.Heads("acme/widget", map[int]string{60: "sha60", 61: "sha61", 62: "sha62"})
	if len(heads) != 3 || pending != 0 {
		t.Fatalf("heads recorded by a planning pass = %d pending %d, want all three", len(heads), pending)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.lists != 3 {
		t.Fatalf("file-list reads = %d, want 3: the planner and the comparison share one read per head", api.lists)
	}
}
