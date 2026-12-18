package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// forgeRef7 is issueRef7 on a non-GitHub forge: the Ref a selector routes
// away from the GitHub path (hivecommons/hive#22086).
func forgeRef7() stageengine.Ref {
	return stageengine.Ref{Owner: "acme", Repo: "widgets", Number: 7, Kind: stagelabels.IssueItem, Source: "forgejo"}
}

// forgeStageLabeler fakes a non-GitHub labeler behind the selector: it
// serves Labels from a mutable set, records every mutation, and tracks how
// many Labels calls were in flight at once (the writer's per-Ref lock must
// keep that at 1). suppress drives the suppressedLabeler report.
type forgeStageLabeler struct {
	mu       sync.Mutex
	labels   []string
	reads    int
	adds     [][]string
	removes  []string
	suppress bool

	inflight    atomic.Int32
	maxInflight atomic.Int32
}

func (f *forgeStageLabeler) Labels(ctx context.Context, owner, repo string, number int) ([]string, error) {
	n := f.inflight.Add(1)
	for {
		m := f.maxInflight.Load()
		if n <= m || f.maxInflight.CompareAndSwap(m, n) {
			break
		}
	}
	// Give a Labels racing past the writer's lock a chance to overlap.
	time.Sleep(time.Millisecond)
	f.inflight.Add(-1)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	out := make([]string, len(f.labels))
	copy(out, f.labels)
	return out, nil
}

func (f *forgeStageLabeler) AddLabels(ctx context.Context, owner, repo string, number int, labels []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.adds = append(f.adds, labels)
	f.labels = append(f.labels, labels...)
	return nil
}

func (f *forgeStageLabeler) RemoveLabel(ctx context.Context, owner, repo string, number int, label string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removes = append(f.removes, label)
	var keep []string
	for _, l := range f.labels {
		if l != label {
			keep = append(keep, l)
		}
	}
	f.labels = keep
	return nil
}

func (f *forgeStageLabeler) Suppressed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.suppress
}

// newNoHitClient serves a client whose GitHub endpoint must never be
// asked: any request is counted and teapotted.
func newNoHitClient(t *testing.T) (*Client, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusTeapot)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := NewClientForTest(srv.URL, "acme", []string{"widgets"}, testLogger())
	c.SetMutationBoundary(replayTestBoundary(t))
	return c, &hits
}

// A Ref the selector maps to a labeler is enforced through that labeler:
// the write is planned from the labeler's read, its mutations are its to
// serve, and the GitHub endpoint is never asked. Installing the selector
// after StageWriter() was already built takes effect all the same.
func TestStageWriterSelectorRoutesRefToLabeler(t *testing.T) {
	c, hits := newNoHitClient(t)
	fl := &forgeStageLabeler{labels: []string{"bug", "stage/010-actionable"}}
	ref := forgeRef7()
	w := c.StageWriter()
	c.SetStageLabelerFor(func(r stageengine.Ref) stagelabels.Labeler {
		if r.Key() == ref.Key() {
			return fl
		}
		return nil
	})
	out, err := w.Apply(context.Background(), ref, []string{"bug"}, stagelabels.Desired{Stage: stagelabels.PRInProgress})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Reread || strings.Join(out.Removed, ",") != "stage/010-actionable" || strings.Join(out.Added, ",") != "stage/030-pr-in-progress" {
		t.Fatalf("outcome %+v", out)
	}
	// The other ref on the same client keeps the GitHub path: the selector
	// answers nil for it, so it must reach the (teapot) endpoint.
	if _, err := w.Apply(context.Background(), issueRef7(), []string{"bug"}, stagelabels.Desired{Stage: stagelabels.PRInProgress}); err == nil {
		t.Fatal("GitHub-path ref must fall through to the GitHub endpoint")
	}
	fl.mu.Lock()
	defer fl.mu.Unlock()
	if fl.reads != 1 || len(fl.adds) != 1 || strings.Join(fl.removes, ",") != "stage/010-actionable" || strings.Join(fl.labels, ",") != "bug,stage/030-pr-in-progress" {
		t.Fatalf("labeler reads=%d adds=%v removes=%v labels=%v", fl.reads, fl.adds, fl.removes, fl.labels)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("GitHub endpoint hits = %d, want exactly the fall-through read", got)
	}
}

// A labeler that reports suppression keeps the outcome the GitHub path
// produces: nothing added or removed, Suppressed set.
func TestStageWriterSelectorMapsSuppression(t *testing.T) {
	c, hits := newNoHitClient(t)
	fl := &forgeStageLabeler{labels: []string{"bug", "stage/010-actionable"}, suppress: true}
	ref := forgeRef7()
	c.SetStageLabelerFor(func(r stageengine.Ref) stagelabels.Labeler {
		if r.Key() == ref.Key() {
			return fl
		}
		return nil
	})
	out, err := c.StageWriter().Apply(context.Background(), ref, []string{"bug"}, stagelabels.Desired{Stage: stagelabels.PRInProgress})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Suppressed || len(out.Added) != 0 || len(out.Removed) != 0 {
		t.Fatalf("outcome %+v", out)
	}
	if hits.Load() != 0 {
		t.Fatalf("GitHub endpoint hits = %d", hits.Load())
	}
}

// With no selector installed every write goes through stageLabeler exactly
// as before, and a selector that answers nil for a ref does the same for
// that ref: the GitHub fixture serves the write.
func TestStageWriterSelectorNilFallsBackToGitHub(t *testing.T) {
	f, c := newIssueLabelFixture(t, "bug", "stage/010-actionable")
	ctx := context.Background()
	w := c.StageWriter()
	if _, err := w.Apply(ctx, issueRef7(), []string{"bug"}, stagelabels.Desired{Stage: stagelabels.PRInProgress}); err != nil {
		t.Fatal(err)
	}
	c.SetStageLabelerFor(func(r stageengine.Ref) stagelabels.Labeler { return nil })
	f.readd("stage/020-claimed")
	if _, err := w.Apply(ctx, issueRef7(), []string{"bug"}, stagelabels.Desired{Stage: stagelabels.PRInProgress}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.Join(f.deletes, ",") != "stage/010-actionable,stage/020-claimed" || len(f.adds) != 1 || strings.Join(f.labels, ",") != "bug,stage/030-pr-in-progress" {
		t.Fatalf("deletes=%v adds=%v labels=%v", f.deletes, f.adds, f.labels)
	}
}

// Writes routed through a selector labeler keep the per-Ref serialisation:
// the labeler never serves two reads of one item at once, and the item
// ends with exactly one stage label, unduplicated.
func TestStageWriterSelectorSerialisesPerRef(t *testing.T) {
	c, _ := newNoHitClient(t)
	fl := &forgeStageLabeler{labels: []string{"bug", "stage/010-actionable"}}
	ref := forgeRef7()
	c.SetStageLabelerFor(func(r stageengine.Ref) stagelabels.Labeler {
		if r.Key() == ref.Key() {
			return fl
		}
		return nil
	})
	w := c.StageWriter()
	stages := []stagelabels.Stage{stagelabels.Claimed, stagelabels.PRInProgress, stagelabels.Actionable, stagelabels.CoveredByPR}
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Hint deliberately stale so every call re-reads and writes.
			if _, err := w.Apply(context.Background(), ref, []string{"bug"}, stagelabels.Desired{Stage: stages[i%len(stages)]}); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if got := fl.maxInflight.Load(); got > 1 {
		t.Fatalf("labeler served %d concurrent reads of one item", got)
	}
	fl.mu.Lock()
	defer fl.mu.Unlock()
	if got := stagelabels.StageLabels(fl.labels); len(got) != 1 {
		t.Fatalf("stage labels after the race: %v", fl.labels)
	}
	seen := map[string]int{}
	for _, l := range fl.labels {
		seen[l]++
		if seen[l] > 1 {
			t.Fatalf("label %s duplicated on the item: %v", l, fl.labels)
		}
	}
}

// A writer with no client and no selector still fails closed; one whose
// selector covers the ref serves the write with no GitHub client at all.
func TestStageWriterSelectorWorksWithoutClient(t *testing.T) {
	if _, err := (&stageWriter{}).Apply(context.Background(), forgeRef7(), nil, stagelabels.Desired{}); err != ErrNoGitHubClient {
		t.Fatalf("err = %v, want ErrNoGitHubClient", err)
	}
	w := &stageWriter{}
	fl := &forgeStageLabeler{labels: []string{"bug", "stage/010-actionable"}}
	sel := StageLabelerSelector(func(r stageengine.Ref) stagelabels.Labeler { return fl })
	w.labelerFor.Store(&sel)
	out, err := w.Apply(context.Background(), forgeRef7(), []string{"bug"}, stagelabels.Desired{Stage: stagelabels.PRInProgress})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(out.Added, ",") != "stage/030-pr-in-progress" || strings.Join(out.Removed, ",") != "stage/010-actionable" {
		t.Fatalf("outcome %+v", out)
	}
}
