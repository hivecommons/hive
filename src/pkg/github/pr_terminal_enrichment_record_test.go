package github

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"
)

// recordFakeGitHub answers the two reads one historical PR enrichment makes,
// the merger (PR read) and the reviews, and counts each per PR number. Every
// PR has one review by someone else. failMergedBy and failReviews make that
// PR's read fail.
type recordFakeGitHub struct {
	mu           sync.Mutex
	mergedBy     map[int]int
	reviews      map[int]int
	failMergedBy map[int]bool
	failReviews  map[int]bool
}

var recordFakePath = regexp.MustCompile(`/pulls/(\d+)(/reviews)?$`)

var recordFakeReviewAt = time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)

func newRecordFakeGitHub(t *testing.T) (*recordFakeGitHub, *httptest.Server) {
	t.Helper()
	f := &recordFakeGitHub{}
	f.reset()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := recordFakePath.FindStringSubmatch(r.URL.Path)
		if m == nil {
			http.NotFound(w, r)
			return
		}
		n, _ := strconv.Atoi(m[1])
		isReviews := m[2] != ""
		f.mu.Lock()
		var fail bool
		if isReviews {
			f.reviews[n]++
			fail = f.failReviews[n]
		} else {
			f.mergedBy[n]++
			fail = f.failMergedBy[n]
		}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case fail:
			http.Error(w, "temporary", http.StatusForbidden)
		case isReviews:
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id": 1000 + n, "state": "APPROVED", "user": map[string]any{"login": "a-reviewer"},
				"submitted_at": recordFakeReviewAt.Format(time.RFC3339),
			}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"number": n, "merged_by": map[string]any{"login": "a-maintainer"}})
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

// reset forgets the counts and failures, for the next phase (the restarted
// process) to be measured on its own.
func (f *recordFakeGitHub) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mergedBy, f.reviews = map[int]int{}, map[int]int{}
	f.failMergedBy, f.failReviews = map[int]bool{}, map[int]bool{}
}

func (f *recordFakeGitHub) calls(n int) (mergedBy, reviews int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mergedBy[n], f.reviews[n]
}

func (f *recordFakeGitHub) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	sum := 0
	for _, v := range f.mergedBy {
		sum += v
	}
	for _, v := range f.reviews {
		sum += v
	}
	return sum
}

// recordProcess is one hive process over a data dir: a fresh client with cold
// in-memory caches, the accounting sinks installed (counting what reaches
// them) and the worker's queue in place, as boot leaves it.
type recordProcess struct {
	c        *Client
	mu       sync.Mutex
	terminal []PRTerminalObservation
	reviews  []PRReviewObservation
}

func newRecordProcess(t *testing.T, srvURL, statePath string) *recordProcess {
	t.Helper()
	t.Cleanup(resetPRDetailCacheForTest(nil, 0))
	p := &recordProcess{c: NewClientForTest(srvURL, "torch-spyre", []string{"spyre-inference"}, testLogger())}
	p.c.SetPRTerminalEnrichmentStatePath(statePath)
	deferTerminalTasks(p.c)
	p.c.SetPRReviewObservedHook(func(obs PRReviewObservation) {
		p.mu.Lock()
		p.reviews = append(p.reviews, obs)
		p.mu.Unlock()
	})
	p.c.SetPRTerminalObservedHook(func(obs PRTerminalObservation) {
		p.mu.Lock()
		p.terminal = append(p.terminal, obs)
		p.mu.Unlock()
	})
	return p
}

// scan queues tasks as one settle scan would and runs a batch over them.
func (p *recordProcess) scan(tasks ...terminalEnrichmentTask) {
	for _, task := range tasks {
		p.c.observeTerminalPR(context.Background(), task)
	}
	p.c.enrichTerminalPRBatch(context.Background(), terminalEnrichmentTestTimeout, terminalEnrichmentBatch)
}

func (p *recordProcess) seen() (terminal, reviews int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.terminal), len(p.reviews)
}

func mergedHistoricalTask(number int, mergedAt, updatedAt time.Time) terminalEnrichmentTask {
	task := historicalTask(number, updatedAt)
	task.observation.State = PRStateMerged
	task.observation.ObservedAt = mergedAt
	return task
}

func recordTestTime() time.Time { return time.Now().UTC().Add(-time.Hour).Truncate(time.Second) }

// A restart replays the 72-hour settle window and runs every sink for every
// replayed PR, as it always has. Before the record, each replayed PR also
// cost its merger and review reads again (about two calls a PR, a few hundred
// PRs a restart); now an unchanged PR's reads come from the record.
func TestTerminalEnrichmentRecordAnswersReadsAfterRestart(t *testing.T) {
	forge, srv := newRecordFakeGitHub(t)
	statePath := filepath.Join(t.TempDir(), "pr-terminal-enrichment.json")
	at := recordTestTime()
	merged, closed := mergedHistoricalTask(1, at, at), historicalTask(2, at)

	before := newRecordProcess(t, srv.URL, statePath)
	before.scan(merged, closed)
	if m1, r1 := forge.calls(1); m1 != 1 || r1 != 1 {
		t.Fatalf("fixture: merged PR reads = merger %d, reviews %d; want 1 and 1", m1, r1)
	}
	if _, r2 := forge.calls(2); r2 != 1 {
		t.Fatalf("fixture: closed PR review reads = %d, want 1", r2)
	}
	// Within the process a rescan runs every sink again, answered by the
	// in-memory caches.
	before.scan(merged, closed)
	if terminal, reviews := before.seen(); terminal != 4 || reviews != 4 {
		t.Fatalf("in-process rescan did not re-run the sinks: terminal=%d reviews=%d, want 4 and 4", terminal, reviews)
	}
	forge.reset()

	after := newRecordProcess(t, srv.URL, statePath)
	after.scan(merged, closed)
	if got := forge.total(); got != 0 {
		t.Fatalf("restart replay made %d merger/review calls for PRs whose reads were recorded, want 0", got)
	}
	if terminal, reviews := after.seen(); terminal != 2 || reviews != 2 {
		t.Fatalf("restart replay skipped sinks: terminal=%d reviews=%d, want 2 and 2", terminal, reviews)
	}
	after.mu.Lock()
	for _, obs := range after.terminal {
		if obs.Number == 1 && (obs.Actor != "a-maintainer" || obs.Attribution != "human") {
			t.Errorf("recorded merger not replayed: %+v", obs)
		}
	}
	for _, r := range after.reviews {
		if r.ReviewID != int64(1000+r.Number) || r.Reviewer != "a-reviewer" || r.Repo != "spyre-inference" ||
			r.Attribution != "human" || r.State != "APPROVED" || !r.SubmittedAt.Equal(recordFakeReviewAt) {
			t.Errorf("recorded review not replayed as read: %+v", r)
		}
	}
	after.mu.Unlock()
	after.scan(merged, closed)
	if terminal, reviews := after.seen(); terminal != 4 || reviews != 4 || forge.total() != 0 {
		t.Fatalf("rescan after restart: terminal=%d reviews=%d calls=%d, want 4, 4, 0", terminal, reviews, forge.total())
	}
}

// Only successful reads are recorded. An unknown merger (its read failed) and
// a review listing that failed are read again on the next boot; the read
// that did succeed for the same PR is not.
func TestTerminalEnrichmentRecordKeepsOnlySuccessfulReads(t *testing.T) {
	forge, srv := newRecordFakeGitHub(t)
	statePath := filepath.Join(t.TempDir(), "pr-terminal-enrichment.json")
	at := recordTestTime()
	unknownMerger, failedReviews := mergedHistoricalTask(1, at, at), mergedHistoricalTask(2, at, at)

	before := newRecordProcess(t, srv.URL, statePath)
	forge.failMergedBy[1] = true
	forge.failReviews[2] = true
	before.scan(unknownMerger, failedReviews)
	forge.reset()

	after := newRecordProcess(t, srv.URL, statePath)
	after.scan(unknownMerger, failedReviews)
	if m1, r1 := forge.calls(1); m1 == 0 || r1 != 0 {
		t.Fatalf("#1 after restart: merger reads %d (want > 0, it was unknown), review reads %d (want 0, recorded)", m1, r1)
	}
	if m2, r2 := forge.calls(2); m2 != 0 || r2 == 0 {
		t.Fatalf("#2 after restart: merger reads %d (want 0, recorded), review reads %d (want > 0, it failed)", m2, r2)
	}
	if terminal, reviews := after.seen(); terminal != 2 || reviews != 2 {
		t.Fatalf("restart replay sinks: terminal=%d reviews=%d, want 2 and 2", terminal, reviews)
	}
}

// An entry answers only for the listing it was read under. A PR reopened and
// closed again (new closed_at), one updated since (a review after the merge
// moves updated_at) and one whose listing was corrected without moving
// updated_at (a new URL here) are read again.
func TestTerminalEnrichmentRecordChangedListingReadsAgain(t *testing.T) {
	forge, srv := newRecordFakeGitHub(t)
	statePath := filepath.Join(t.TempDir(), "pr-terminal-enrichment.json")
	first := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	later := first.Add(2 * time.Hour)
	corrected := historicalTask(3, first)
	before := newRecordProcess(t, srv.URL, statePath)
	before.scan(historicalTask(1, first), mergedHistoricalTask(2, first, first), corrected)
	forge.reset()

	corrected.observation.URL = "corrected"
	after := newRecordProcess(t, srv.URL, statePath)
	after.scan(historicalTask(1, later), mergedHistoricalTask(2, first, later), corrected)
	for _, n := range []int{1, 2, 3} {
		if _, reviews := forge.calls(n); reviews == 0 {
			t.Errorf("#%d: changed listing answered from the record, want a fresh review read", n)
		}
	}
	if m2, _ := forge.calls(2); m2 == 0 {
		t.Error("#2: changed listing answered the merger from the record, want a fresh read")
	}
}

// Fail open: no record, a corrupt one, one in another format, or one larger
// than the read cap means every replayed PR is read again, as before.
func TestTerminalEnrichmentRecordMissingOrUnreadableReadsEverything(t *testing.T) {
	at := recordTestTime()
	tasks := []terminalEnrichmentTask{mergedHistoricalTask(1, at, at), historicalTask(2, at)}
	cases := map[string]func(t *testing.T, path string, good []byte){
		"missing": func(t *testing.T, path string, _ []byte) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		},
		"corrupt": func(t *testing.T, path string, good []byte) {
			writeRecordTestFile(t, path, good[:len(good)/2])
		},
		"unknown version": func(t *testing.T, path string, good []byte) {
			var file terminalEnrichmentRecordFile
			if err := json.Unmarshal(good, &file); err != nil {
				t.Fatal(err)
			}
			file.Version = terminalEnrichmentRecordVersion + 1
			data, err := json.Marshal(file)
			if err != nil {
				t.Fatal(err)
			}
			writeRecordTestFile(t, path, data)
		},
		"over the size cap": func(t *testing.T, path string, good []byte) {
			// Still valid JSON, so only the cap can reject it.
			writeRecordTestFile(t, path, append(bytes.Repeat([]byte(" "), terminalEnrichmentRecordMaxBytes), good...))
		},
	}
	for name, spoil := range cases {
		t.Run(name, func(t *testing.T) {
			forge, srv := newRecordFakeGitHub(t)
			statePath := filepath.Join(t.TempDir(), "pr-terminal-enrichment.json")
			newRecordProcess(t, srv.URL, statePath).scan(tasks...)
			good, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			spoil(t, statePath, good)
			forge.reset()
			after := newRecordProcess(t, srv.URL, statePath)
			after.scan(tasks...)
			m1, r1 := forge.calls(1)
			_, r2 := forge.calls(2)
			if m1 == 0 || r1 == 0 || r2 == 0 {
				t.Fatalf("%s record answered reads: #1 merger %d reviews %d, #2 reviews %d; want all > 0", name, m1, r1, r2)
			}
			if terminal, reviews := after.seen(); terminal != 2 || reviews != 2 {
				t.Fatalf("sinks: terminal=%d reviews=%d, want 2 and 2", terminal, reviews)
			}
		})
	}
}

// An unchanged record is not rewritten: a restart whose replay is answered
// entirely from the record leaves the file as it was.
func TestTerminalEnrichmentRecordUnchangedIsNotRewritten(t *testing.T) {
	_, srv := newRecordFakeGitHub(t)
	statePath := filepath.Join(t.TempDir(), "pr-terminal-enrichment.json")
	at := recordTestTime()
	tasks := []terminalEnrichmentTask{mergedHistoricalTask(1, at, at), historicalTask(2, at)}
	newRecordProcess(t, srv.URL, statePath).scan(tasks...)
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(statePath, old, old); err != nil {
		t.Fatal(err)
	}
	newRecordProcess(t, srv.URL, statePath).scan(tasks...)
	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(old) {
		t.Fatalf("unchanged record was rewritten: mtime %v, want %v", info.ModTime(), old)
	}
	if leftovers, _ := filepath.Glob(statePath + ".*.tmp"); len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
}

// The record stays bounded: a PR whose terminal event is older than the
// settle window is never replayed again, so its entry is dropped.
func TestTerminalEnrichmentRecordPrunesPastSettleWindow(t *testing.T) {
	_, srv := newRecordFakeGitHub(t)
	statePath := filepath.Join(t.TempDir(), "pr-terminal-enrichment.json")
	old := time.Now().UTC().Add(-mergedClaimScanWindow - time.Hour).Truncate(time.Second)
	seed, err := json.Marshal(terminalEnrichmentRecordFile{Version: terminalEnrichmentRecordVersion, PRs: map[string]terminalEnrichmentEntry{
		"torch-spyre/spyre-inference#7": {State: PRStateMerged, ObservedAt: old, UpdatedAt: old, MergedBy: "a-maintainer"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	writeRecordTestFile(t, statePath, seed)
	recent := historicalTask(1, recordTestTime())
	newRecordProcess(t, srv.URL, statePath).scan(recent)

	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var got terminalEnrichmentRecordFile
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if _, kept := got.PRs["torch-spyre/spyre-inference#7"]; kept {
		t.Fatalf("entry older than the settle window was kept: %s", raw)
	}
	if e, ok := got.PRs[recent.key()]; !ok || e.Reviews == nil || len(*e.Reviews) != 1 {
		t.Fatalf("successful review read was not recorded: %s", raw)
	}
}

func writeRecordTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}
