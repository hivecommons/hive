// Package forgetest is the conformance suite every forge adapter must pass.
// An adapter's test supplies a Harness wired to a real or simulated host.
package forgetest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/forge/testdata/buzzsaw/fake"
	"github.com/hivecommons/hive/pkg/forge/testdata/buzzsaw/forge"
)

// Harness gives the suite control of the host behind the adapter.
type Harness struct {
	Forge forge.Forge
	Base  string
	// AddQueuedPR creates a PR with the given files on top of base and admits it.
	AddQueuedPR  func(number int, files map[string]string) string
	SetHold      func(number int, hold bool)
	ExternalPush func(files map[string]string)
	// FinishCI makes every pending commit's CI complete.
	FinishCI func()
	Merged   func(number int) bool
}

// Run executes the suite; newHarness must return a fresh host per call.
func Run(t *testing.T, newHarness func(t *testing.T) Harness) {
	ctx := context.Background()
	cases := []struct {
		name string
		fn   func(t *testing.T, h Harness)
	}{
		{"ListQueuedExactHeadsAndHold", func(t *testing.T, h Harness) {
			head1 := h.AddQueuedPR(1, map[string]string{"a": "1"})
			h.AddQueuedPR(2, map[string]string{"b": "1"})
			h.SetHold(2, true)
			got, err := h.Forge.ListQueued(ctx, h.Base)
			if err != nil || len(got) != 2 {
				t.Fatalf("ListQueued = %v, %v", got, err)
			}
			by := map[int]forge.PR{got[0].Number: got[0], got[1].Number: got[1]}
			if by[1].HeadSHA != head1 || by[1].Hold || !by[2].Hold {
				t.Fatalf("head or hold wrong: %+v", by)
			}
		}},
		{"TempRefMergesLandsAndMergesPRs", func(t *testing.T, h Harness) {
			h.AddQueuedPR(1, map[string]string{"a": "1"})
			h.AddQueuedPR(2, map[string]string{"b": "1"})
			prs := sorted(h)
			tip, _ := h.Forge.BaseTip(ctx, h.Base)
			sha, err := h.Forge.CreateTempRef(ctx, "buzzsaw/queue/t1", tip, prs)
			if err != nil {
				t.Fatal(err)
			}
			if now, _ := h.Forge.BaseTip(ctx, h.Base); now != tip {
				t.Fatal("creating a temp ref must not move base")
			}
			st, _ := h.Forge.RefStatus(ctx, "buzzsaw/queue/t1", sha)
			if st.State != forge.Pending {
				t.Fatalf("fresh commit must be pending, got %v", st.State)
			}
			h.FinishCI()
			if st, _ = h.Forge.RefStatus(ctx, "buzzsaw/queue/t1", sha); st.State != forge.Success {
				t.Fatalf("want success, got %v", st)
			}
			if err := h.Forge.FastForward(ctx, h.Base, sha); err != nil {
				t.Fatal(err)
			}
			if !h.Merged(1) || !h.Merged(2) {
				t.Fatal("fast-forward must leave both PRs merged")
			}
			if err := h.Forge.DeleteRef(ctx, "buzzsaw/queue/t1"); err != nil {
				t.Fatal(err)
			}
			if err := h.Forge.DeleteRef(ctx, "buzzsaw/queue/t1"); err != nil {
				t.Fatalf("DeleteRef must be idempotent: %v", err)
			}
		}},
		{"FailingCommitReportsFailure", func(t *testing.T, h Harness) {
			h.AddQueuedPR(1, map[string]string{"bad": fake.FailMarker})
			prs := sorted(h)
			tip, _ := h.Forge.BaseTip(ctx, h.Base)
			sha, err := h.Forge.CreateTempRef(ctx, "buzzsaw/queue/t2", tip, prs)
			if err != nil {
				t.Fatal(err)
			}
			h.FinishCI()
			if st, _ := h.Forge.RefStatus(ctx, "buzzsaw/queue/t2", sha); st.State != forge.Failure {
				t.Fatalf("want failure, got %v", st)
			}
		}},
		{"ConflictNamesPRAndCleansUp", func(t *testing.T, h Harness) {
			h.AddQueuedPR(1, map[string]string{"x": "one"})
			h.AddQueuedPR(2, map[string]string{"x": "two"})
			prs := sorted(h)
			tip, _ := h.Forge.BaseTip(ctx, h.Base)
			_, err := h.Forge.CreateTempRef(ctx, "buzzsaw/queue/t3", tip, prs)
			var ce *forge.ConflictError
			if !errors.As(err, &ce) || ce.PR != 2 {
				t.Fatalf("want ConflictError for PR 2, got %v", err)
			}
			if _, err := h.Forge.CreateTempRef(ctx, "buzzsaw/queue/t3", tip, prs[:1]); err != nil {
				t.Fatalf("a conflict must delete its temp ref: %v", err)
			}
		}},
		{"FastForwardRefusesWhenBaseMoved", func(t *testing.T, h Harness) {
			h.AddQueuedPR(1, map[string]string{"a": "1"})
			prs := sorted(h)
			tip, _ := h.Forge.BaseTip(ctx, h.Base)
			sha, _ := h.Forge.CreateTempRef(ctx, "buzzsaw/queue/t4", tip, prs)
			h.ExternalPush(map[string]string{"ext": "1"})
			if err := h.Forge.FastForward(ctx, h.Base, sha); !errors.Is(err, forge.ErrBaseMoved) {
				t.Fatalf("want ErrBaseMoved, got %v", err)
			}
		}},
		{"BaseTipAdvancesToLandedCommit", func(t *testing.T, h Harness) {
			h.AddQueuedPR(1, map[string]string{"a": "1"})
			prs := sorted(h)
			tip, _ := h.Forge.BaseTip(ctx, h.Base)
			sha, err := h.Forge.CreateTempRef(ctx, "buzzsaw/queue/t5", tip, prs)
			if err != nil {
				t.Fatal(err)
			}
			h.FinishCI()
			if err := h.Forge.FastForward(ctx, h.Base, sha); err != nil {
				t.Fatal(err)
			}
			if now, _ := h.Forge.BaseTip(ctx, h.Base); now != sha {
				t.Fatalf("base tip = %s, want landed %s", now, sha)
			}
			if got, _ := h.Forge.ListQueued(ctx, h.Base); len(got) != 0 {
				t.Fatalf("landed PR still queued: %v", got)
			}
		}},
		{"ListRefsFindsTempBranchesWhenSupported", func(t *testing.T, h Harness) {
			l, ok := h.Forge.(forge.RefLister)
			if !ok {
				t.Skip("adapter does not list branches")
			}
			h.AddQueuedPR(1, map[string]string{"a": "1"})
			tip, _ := h.Forge.BaseTip(ctx, h.Base)
			if _, err := h.Forge.CreateTempRef(ctx, "buzzsaw/queue/lr-1", tip, sorted(h)); err != nil {
				t.Fatal(err)
			}
			got, err := l.ListRefs(ctx, "buzzsaw/queue/")
			if err != nil || len(got) != 1 || got[0] != "buzzsaw/queue/lr-1" {
				t.Fatalf("ListRefs = %v, %v", got, err)
			}
			if got, _ := l.ListRefs(ctx, "other/"); len(got) != 0 {
				t.Fatalf("prefix must filter, got %v", got)
			}
		}},
		{"DequeueRemovesAdmissionAndComments", func(t *testing.T, h Harness) {
			h.AddQueuedPR(1, map[string]string{"a": "1"})
			if err := h.Forge.Comment(ctx, 1, "hello"); err != nil {
				t.Fatal(err)
			}
			if err := h.Forge.Dequeue(ctx, 1, "test"); err != nil {
				t.Fatal(err)
			}
			if got, _ := h.Forge.ListQueued(ctx, h.Base); len(got) != 0 {
				t.Fatalf("dequeued PR still listed: %v", got)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { c.fn(t, newHarness(t)) })
	}
}

// sorted returns the queued PRs by number: ListQueued order is unspecified.
func sorted(h Harness) []forge.PR {
	prs, _ := h.Forge.ListQueued(context.Background(), h.Base)
	sort.Slice(prs, func(i, j int) bool { return prs[i].Number < prs[j].Number })
	return prs
}

// FakeHarness wires a Harness to the in-memory model behind a host mock. now is
// the clock the model reads, so FinishCI can complete every pending build.
func FakeHarness(f *fake.Forge, adapter forge.Forge, now *time.Time) Harness {
	return Harness{
		Forge: adapter, Base: "main",
		AddQueuedPR: func(n int, files map[string]string) string {
			h := f.AddPR(n, "main", files, 0)
			f.Enqueue(n)
			return h
		},
		SetHold:      func(n int, hold bool) { f.SetHold(n, hold) },
		ExternalPush: func(files map[string]string) { f.ExternalPush("main", files) },
		FinishCI:     func() { *now = now.Add(time.Hour) },
		Merged:       func(n int) bool { return f.Merged(n, "main") },
	}
}

// ServeBranch answers a "get branch" call for a host mock: {"commit":{"id":sha}}.
func ServeBranch(w http.ResponseWriter, f *fake.Forge, name string) {
	sha, ok := f.RefSHA(name)
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"commit": map[string]string{"id": sha}})
}

// ServeBranchList answers a "list branches" call with every ref as {key: name}.
// It ignores pagination and any server side filter; the adapter filters again.
func ServeBranchList(w http.ResponseWriter, f *fake.Forge, key string) {
	list := []map[string]string{}
	for _, r := range f.Refs() {
		list = append(list, map[string]string{key: r})
	}
	WriteJSON(w, http.StatusOK, list)
}

// ServeDeleteBranch answers a "delete branch" call: 204, or 404 when absent.
func ServeDeleteBranch(w http.ResponseWriter, f *fake.Forge, name string) {
	if _, ok := f.RefSHA(name); !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_ = f.DeleteRef(context.Background(), name)
	w.WriteHeader(http.StatusNoContent)
}

// WriteJSON writes a status code and an optional JSON body for a host mock.
func WriteJSON(w http.ResponseWriter, code int, v any) {
	w.WriteHeader(code)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

// liveTimeout bounds one request to a live host.
const liveTimeout = 60 * time.Second

// LiveCall sends one JSON request to a live host for the live test tiers and
// returns the HTTP status. Any status of 300 or more other than 404 fails the
// test. A *[]byte out receives the raw body; anything else is JSON decoded.
func LiveCall(t *testing.T, method, full, hdrName, hdrVal string, in, out any) int {
	t.Helper()
	var rd io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, full, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(hdrName, hdrVal)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: liveTimeout}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, full, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode < 300 {
		if raw, ok := out.(*[]byte); ok {
			*raw = body
		} else {
			_ = json.Unmarshal(body, out)
		}
	}
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound {
		t.Fatalf("%s %s: HTTP %d: %s", method, full, resp.StatusCode, body)
	}
	return resp.StatusCode
}
