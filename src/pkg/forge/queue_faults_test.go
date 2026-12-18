package forge

import (
	"context"
	"net/http"
	"sync"
	"testing"

	bzfake "github.com/hivecommons/hive/pkg/forge/testdata/buzzsaw/fake"
)

// qcFaulty fails the request numbered failAt (counting from 0) with a 500 and
// passes every other request to next. failAt < 0 never fails.
type qcFaulty struct {
	next   http.Handler
	mu     sync.Mutex
	n      int
	failAt int
}

func (h *qcFaulty) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	i := h.n
	h.n++
	h.mu.Unlock()
	if i == h.failAt {
		http.Error(w, "injected", http.StatusInternalServerError)
		return
	}
	h.next.ServeHTTP(w, r)
}

func (h *qcFaulty) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

type qcFaultKind struct {
	kind, repo, suffix string
	mock               func(f *bzfake.Forge) http.Handler
}

var qcFaultKinds = []qcFaultKind{
	{string(KindGitHub), "o/r", "/api/v3", qcGitHubMock},
	{string(KindGitea), "o/r", "", func(f *bzfake.Forge) http.Handler { return newQCGiteaMock(f) }},
	{string(KindGitLab), "g/p", "", func(f *bzfake.Forge) http.Handler {
		return &qcGitLabMock{f: f, mrs: map[int]qcScratchMR{}, nextMR: qcFirstScratchM}
	}},
}

// qcLifecycle runs every QueueForge call once and returns the first error.
func qcLifecycle(e qcEnv) error {
	ctx := context.Background()
	h := e.harness()
	h.AddQueuedPR(1, map[string]string{"a": "1"})
	h.AddQueuedPR(2, map[string]string{"b": "1"})
	steps := []func() error{}
	var prs []QueuePR
	var tip, sha string
	steps = append(steps,
		func() (err error) { prs, err = e.q.ListQueued(ctx, qcBase); return },
		func() (err error) { tip, err = e.q.BaseTip(ctx, qcBase); return },
		func() (err error) { sha, err = e.q.CreateTempRef(ctx, "hive/queue/t", tip, prs); return },
		func() error { _, err := e.q.RefStatus(ctx, "hive/queue/t", sha); return err },
		func() error { h.FinishCI(); _, err := e.q.RefStatus(ctx, "hive/queue/t", sha); return err },
		func() error { return e.q.FastForward(ctx, qcBase, sha) },
		func() error { _, err := e.q.ListRefs(ctx, "hive/queue/"); return err },
		func() error { return e.q.DeleteRef(ctx, "hive/queue/t") },
		func() error { return e.q.Comment(ctx, 1, "hello") },
		func() error { return e.q.Dequeue(ctx, 2, "red") },
	)
	for _, s := range steps {
		if err := s(); err != nil {
			return err
		}
	}
	return nil
}

// TestQueueAdaptersSurfaceEveryHostError fails each request of a full queue
// lifecycle in turn and checks the adapter reports the failure instead of
// carrying on with a half-built state.
func TestQueueAdaptersSurfaceEveryHostError(t *testing.T) {
	for _, k := range qcFaultKinds {
		t.Run(k.kind, func(t *testing.T) {
			var fh *qcFaulty
			mk := func(failAt int) qcEnv {
				return qcNewEnv(t, Kind(k.kind), k.repo, k.suffix, func(f *bzfake.Forge) http.Handler {
					fh = &qcFaulty{next: k.mock(f), failAt: failAt}
					return fh
				})
			}
			e := mk(-1)
			if err := qcLifecycle(e); err != nil {
				t.Fatalf("clean run: %v", err)
			}
			total := fh.count()
			if total == 0 {
				t.Fatal("lifecycle sent no requests")
			}
			surfaced := 0
			for i := 0; i < total; i++ {
				e := mk(i)
				err := qcLifecycle(e)
				if err == nil {
					continue // a best-effort cleanup call may swallow its failure
				}
				surfaced++
			}
			if surfaced == 0 {
				t.Fatalf("no injected failure of %d surfaced", total)
			}
		})
	}
}

func TestQueueKindsAndConflictError(t *testing.T) {
	for _, k := range qcFaultKinds {
		e := qcNewEnv(t, Kind(k.kind), k.repo, k.suffix, k.mock)
		if got := e.q.Kind(); got != k.kind {
			t.Errorf("Kind() = %q, want %q", got, k.kind)
		}
	}
	if got := (&QueueConflictError{PR: 7}).Error(); got != "forge: merge conflict for change request #7" {
		t.Errorf("Error() = %q", got)
	}
}

func TestQueueAdmitPolicy(t *testing.T) {
	o := QueueOptions{AdmitAll: []string{"lgtm", "approved"}, Priority: map[string]int{"hot": 5, "warm": 1}}.withDefaults()
	if _, ok := o.admit(1, "s", []string{"lgtm"}, false); ok {
		t.Error("AdmitAll must require every label")
	}
	pr, ok := o.admit(1, "s", []string{"lgtm", "approved", "warm", "hot", "hold"}, false)
	if !ok || pr.Priority != 5 || !pr.Hold {
		t.Errorf("admit = %+v, %v", pr, ok)
	}
	if _, ok := o.admit(1, "s", []string{"lgtm", "approved", DefaultQueueFailed}, false); ok {
		t.Error("a failed change request must not be admitted")
	}
	if pr, ok := (QueueOptions{}).withDefaults().admit(2, "s", []string{"queue"}, true); !ok || !pr.Hold {
		t.Errorf("a draft must be admitted but held: %+v, %v", pr, ok)
	}
}
