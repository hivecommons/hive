package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The board after a restart (hivecommons/hive#28006). Every test runs two
// servers over one file, as two processes share the data volume.

const savedBoardHead = "abc1230000000000000000000000000000000000"

type savedBoardFixture struct {
	path  string
	store *stagelabels.Store
	now   time.Time
}

func newSavedBoardFixture(t *testing.T) savedBoardFixture {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	return savedBoardFixture{path: filepath.Join(t.TempDir(), "board.json"), now: now,
		store: stagelabels.NewStore("", func() time.Time { return now.Add(-time.Hour) })}
}

func (fx savedBoardFixture) server(t *testing.T) *Server {
	t.Helper()
	s := newTestServer()
	// No write may land in the directory while the test removes it, and no
	// build may run into the next test: it reads package-level paths that
	// other tests redirect (hivecommons/hive#28592).
	t.Cleanup(func() {
		s.EnableStageTrackerSavedBoard("")
		s.savedBoard.buildMu.Lock()
		defer s.savedBoard.buildMu.Unlock()
		s.savedBoard.writeMu.Lock()
		defer s.savedBoard.writeMu.Unlock()
	})
	s.stageStore = fx.store
	s.deps = &Dependencies{Config: testConfigForAskPolicy()}
	s.EnableStageTrackerSavedBoard(fx.path)
	return s
}

// status is the listing at listedAt; restoredAt marks it as the one a new
// process restored.
func (fx savedBoardFixture) status(listedAt, restoredAt time.Time) *StatusPayload {
	status := minimalPayload()
	status.HiveID = "hv-test"
	status.ListedAt = listedAt
	if !restoredAt.IsZero() {
		status.RestartRefresh = &FrontendRestartRefresh{RestoredAt: restoredAt.Format(time.RFC3339)}
	}
	created := fx.now.Add(-48 * time.Hour)
	status.Repos = []FrontendRepo{{Name: "console", Full: "acme/console",
		ActionableIssues: []any{
			github.Issue{Repo: "acme/console", Number: 5, Title: "Claimed", Author: "mina", Labels: []string{"stage/020-claimed"}, CreatedAt: created, UpdatedAt: created},
			github.Issue{Repo: "acme/console", Number: 6, Title: "Asks", Author: "mina", Labels: []string{"stage/045-needs-decision", "needs-human"}, CreatedAt: created, UpdatedAt: created},
		},
		OpenPrs: []any{
			github.PullRequest{Repo: "acme/console", Number: 9, Title: "A change", Author: "sam", HeadSHA: savedBoardHead, Labels: []string{"stage/050-review-pending"}, CreatedAt: created, UpdatedAt: created},
		},
	}}
	return status
}

// show is the page's payload of s for status at now.
func (fx savedBoardFixture) show(t *testing.T, s *Server, status *StatusPayload, now time.Time) StageTrackerResponse {
	t.Helper()
	c, ok := s.encodeStageTracker(status, now, time.Minute)
	if !ok {
		t.Fatal("the tracker was not encoded")
	}
	var resp StageTrackerResponse
	if err := json.Unmarshal(c.body, &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

// before runs the process that is about to restart: it showed the board at at,
// from a listing taken at listedAt, and saved it.
func (fx savedBoardFixture) before(t *testing.T, listedAt, at time.Time) StageTrackerResponse {
	t.Helper()
	s := fx.server(t)
	resp := fx.show(t, s, fx.status(listedAt, time.Time{}), at)
	s.flushStageTrackerBoard()
	if _, err := os.Stat(fx.path); err != nil {
		t.Fatalf("no board was saved: %v", err)
	}
	return resp
}

func savedBoardStates(resp StageTrackerResponse) string {
	var out []string
	for _, it := range resp.Items {
		s := it.Simple
		out = append(out, fmt.Sprintf("%s#%d %s/%s asks=%v checking=%v unread=%v", it.Kind, it.Number, s.Stage, s.Fact, s.NeedsDecision, s.Checking, s.Unread))
	}
	return strings.Join(out, "\n")
}

// TestRestartShowsTheSavedBoardAtOnce: with a board 30 seconds old, a new
// process that has read nothing shows every row, count and ask as they were,
// and no notice.
func TestRestartShowsTheSavedBoardAtOnce(t *testing.T) {
	fx := newSavedBoardFixture(t)
	listedAt := fx.now.Add(-5 * time.Minute)
	want := fx.before(t, listedAt, fx.now.Add(-30*time.Second))
	if len(want.Items) != 3 || want.WaitingOnHuman.Count == 0 {
		t.Fatalf("the fixture board has %d rows and %d waits, want 3 rows and a wait", len(want.Items), want.WaitingOnHuman.Count)
	}
	s := fx.server(t)
	got := fx.show(t, s, fx.status(listedAt, fx.now), fx.now)
	if a, b := savedBoardStates(got), savedBoardStates(want); a != b {
		t.Fatalf("after the restart:\n%s\nbefore:\n%s", a, b)
	}
	if got.Restart != nil {
		t.Fatalf("notice = %+v, want none: every row is current", *got.Restart)
	}
	if got.Health == nil || got.Health.Line != want.Health.Line {
		t.Fatalf("health = %+v, want %q", got.Health, want.Health.Line)
	}
	if got.WaitingOnHuman.Count != want.WaitingOnHuman.Count || got.YourTurn.Count != want.YourTurn.Count || got.NeedsHuman != want.NeedsHuman || got.Rows != want.Rows {
		t.Fatalf("counts = waiting %d, needs human %d, rows %d; before %d, %d, %d", got.WaitingOnHuman.Count, got.NeedsHuman, got.Rows, want.WaitingOnHuman.Count, want.NeedsHuman, want.Rows)
	}
	if keys, window := s.savedBoard.toRead(); len(keys) != 0 || !window {
		t.Fatalf("still to read = %v (window %v), want nothing", keys, window)
	}
}

// TestSavedRowsAreNotActedOn: what the hive's own readers use, the build and
// the cached rows, holds no row of the previous process.
func TestSavedRowsAreNotActedOn(t *testing.T) {
	fx := newSavedBoardFixture(t)
	listedAt := fx.now.Add(-5 * time.Minute)
	fx.before(t, listedAt, fx.now.Add(-30*time.Second))
	s := fx.server(t)
	status := fx.status(listedAt, fx.now)
	c, _ := s.encodeStageTracker(status, fx.now, time.Minute)
	for _, items := range [][]StageTrackerItem{c.items, s.buildStageTracker(status, fx.store, fx.now).Items} {
		for _, it := range items {
			if !it.Simple.Unread || it.Simple.NeedsDecision || it.fromSavedBoard {
				t.Fatalf("%s #%d reads as current to the hive itself: %+v", it.Kind, it.Number, *it.Simple)
			}
		}
	}
	// The readers that look one row up in the last tracker served (the
	// merged ledger's enrichment, the delegated decision, the item's audit
	// history) read the built rows too: the body they could have decoded
	// carries the saved board, and #9's saved row reads as settled.
	var served StageTrackerResponse
	if err := json.Unmarshal(c.body, &served); err != nil {
		t.Fatal(err)
	}
	var servedPR *StageTrackerSimple
	for i := range served.Items {
		if served.Items[i].Kind == "pr" && served.Items[i].Number == 9 {
			servedPR = served.Items[i].Simple
		}
	}
	if servedPR == nil || servedPR.Unread {
		t.Fatalf("the fixture's pull request is not shown from the saved board: %+v", servedPR)
	}
	var servedAsk *StageTrackerSimple
	for i := range served.Items {
		if served.Items[i].Kind == "issue" && served.Items[i].Number == 6 {
			servedAsk = served.Items[i].Simple
		}
	}
	if servedAsk == nil || !servedAsk.NeedsDecision {
		t.Fatalf("the fixture's ask is not shown from the saved board: %+v", servedAsk)
	}
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache = c
	s.stageTrackerCacheMu.Unlock()
	if it, ok := s.stageTrackerCachedPR("acme/console", 9); !ok || it.Simple == nil || !it.Simple.Unread {
		t.Fatalf("the cached pull request is the saved row: found=%v %+v", ok, it.Simple)
	}
	if it, _ := s.stageTrackerCachedItem("acme/console", 9); it == nil || it.Simple == nil || !it.Simple.Unread {
		t.Fatalf("the cached item is the saved row: %+v", it.Simple)
	}
	// The operators' own lookup (the hold, decision and give-back paths) goes
	// through the served payload, whose body carries the saved board: it reads
	// the built rows too.
	s.status = status
	if it, ok := s.stageTrackerItemFor("acme/console", 9); !ok || it.Simple == nil || !it.Simple.Unread {
		t.Fatalf("the item the operators' paths look up is the saved row: found=%v %+v", ok, it.Simple)
	}
	if it, ok := s.stageTrackerItemFor("acme/console", 6); !ok || it.Simple == nil || it.Simple.NeedsDecision {
		t.Fatalf("the ask the operators' paths look up is the saved row: found=%v %+v", ok, it.Simple)
	}
}

// TestSavedFactPastItsLimitIsNotCurrent: the age of a fact runs from when it
// was read, not from the restart. The open state was read 14 minutes before
// the board was saved, so two minutes later it is past its 15 minutes.
func TestSavedFactPastItsLimitIsNotCurrent(t *testing.T) {
	fx := newSavedBoardFixture(t)
	listedAt := fx.now.Add(-16 * time.Minute)
	fx.before(t, listedAt, fx.now.Add(-2*time.Minute))
	s := fx.server(t)
	got := fx.show(t, s, fx.status(listedAt, fx.now), fx.now)
	for _, it := range got.Items {
		if !it.Simple.Unread || it.Simple.NeedsDecision {
			t.Fatalf("%s #%d is shown as current: %+v", it.Kind, it.Number, *it.Simple)
		}
	}
	if got.Restart == nil || got.Restart.Unread != len(got.Items) {
		t.Fatalf("notice = %+v, want every row unread", got.Restart)
	}
	// The row that asked is read first, then the pull request.
	keys, _ := s.savedBoard.toRead()
	if len(keys) != 3 || keys[0].number != 6 || !keys[1].pr {
		t.Fatalf("read order = %+v, want the ask, the pull request, the rest", keys)
	}
}

// TestRestartForgetsConnectedWorkers: a restarted hive has heard from no
// worker, so a pull request one was fixing or reviewing, and the issue it
// closes, are read again instead of shown as they were.
func TestRestartForgetsConnectedWorkers(t *testing.T) {
	for _, tc := range []struct{ name, stage, role, kind string }{
		{"fixing", "stage/070-fixing", "scanner", "fix-pr"},
		{"reviewing", "stage/050-review-pending", trackerReviewPresenceRole, trackerReviewPresenceKind},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newSavedBoardFixture(t)
			listedAt := fx.now.Add(-5 * time.Minute)
			status := func(restoredAt time.Time) *StatusPayload {
				out := fx.status(listedAt, restoredAt)
				pr := out.Repos[0].OpenPrs[0].(github.PullRequest)
				pr.Labels, pr.LinkedIssues = []string{tc.stage}, []github.PRLinkedIssue{{Number: 5}}
				out.Repos[0].OpenPrs[0] = pr
				return out
			}
			old, held := fx.server(t), status(time.Time{})
			held.ClankerAgents = []FrontendClankerAgent{{Login: "bob", Role: tc.role,
				Items: []FrontendClankerAgentItem{{Repo: "acme/console", Number: 9, Kind: tc.kind, State: "working", HeadSHA: savedBoardHead}}}}
			was := fx.show(t, old, held, fx.now.Add(-30*time.Second))
			if pr := trackerItem(t, was, "pr", 9); pr.LiveHolder == nil && (pr.Work == nil || pr.Work.Review == nil || !pr.Work.Review.Active) {
				t.Fatalf("the worker is not on the row before the restart: %+v", pr)
			}
			old.flushStageTrackerBoard()
			got := fx.show(t, fx.server(t), status(fx.now), fx.now)
			for _, it := range got.Items {
				if read := !it.Simple.Checking && !it.Simple.Unread; read != (it.Number == 6) {
					t.Errorf("%s #%d shown as current = %v after the restart:\n%s", it.Kind, it.Number, read, savedBoardStates(got))
				}
			}
		})
	}
}

// TestSavedRowCurrent: each reason a saved row is not shown, and each limit.
func TestSavedRowCurrent(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	savedAt := now.Add(-30 * time.Second)
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	open := stageTrackerSavedFact{Kind: freshnessKindOpen, At: ago(5), WithItem: true}
	later := savedAt.Add(time.Second)
	for _, tc := range []struct {
		name  string
		facts []stageTrackerSavedFact
		row   func(*StageTrackerItem)
		live  func(*StageTrackerItem)
		f     func(*trackerFreshness)
		want  bool
	}{
		{name: "within every limit", facts: []stageTrackerSavedFact{open, {Kind: freshnessKindCI, At: ago(9)}, {Kind: freshnessKindReview, At: ago(59)}, {Kind: freshnessKindClaim, At: ago(29)}}, want: true},
		{name: "ci past its limit", facts: []stageTrackerSavedFact{open, {Kind: freshnessKindCI, At: ago(11)}}},
		{name: "review past its limit", facts: []stageTrackerSavedFact{open, {Kind: freshnessKindReview, At: ago(61)}}},
		{name: "claim past its limit", facts: []stageTrackerSavedFact{open, {Kind: freshnessKindClaim, At: ago(31)}}},
		{name: "the listing's bound covers what it read", facts: []stageTrackerSavedFact{{Kind: freshnessKindOpen, At: ago(20), WithItem: true}}, f: func(f *trackerFreshness) { f.listingFloor = 30 * time.Minute }, want: true},
		{name: "not what it did not", facts: []stageTrackerSavedFact{open, {Kind: freshnessKindCI, At: ago(20)}}, f: func(f *trackerFreshness) { f.listingFloor = 30 * time.Minute }},
		{name: "a limit turned off", facts: []stageTrackerSavedFact{{Kind: freshnessKindOpen, At: ago(60 * 24)}}, f: func(f *trackerFreshness) { f.limits.openState = 0 }},
		{name: "read again since the restart, unchanged", facts: []stageTrackerSavedFact{{Kind: freshnessKindOpen, At: ago(20)}}, f: func(f *trackerFreshness) { f.restoredAt = ago(6) }, want: true},
		{name: "read again since the restart, renamed", facts: []stageTrackerSavedFact{{Kind: freshnessKindOpen, At: ago(20)}}, f: func(f *trackerFreshness) { f.restoredAt = ago(6) }, live: func(it *StageTrackerItem) { it.Title = "Another" }},
		{name: "only read before the restart", facts: []stageTrackerSavedFact{{Kind: freshnessKindOpen, At: ago(20)}}, f: func(f *trackerFreshness) { f.restoredAt = ago(1) }},
		{name: "no facts"},
		{name: "a time from the future", facts: []stageTrackerSavedFact{{Kind: freshnessKindOpen, At: now.Add(time.Hour)}}},
		{name: "another head", facts: []stageTrackerSavedFact{open}, live: func(it *StageTrackerItem) { it.Head = "def" }},
		{name: "a newer head than the listing has", facts: []stageTrackerSavedFact{{Kind: freshnessKindOpen, At: ago(1)}}, live: func(it *StageTrackerItem) { it.Head = "def" }, want: true},
		{name: "a person acted since", facts: []stageTrackerSavedFact{open}, live: func(it *StageTrackerItem) { it.LastOperatorAction = &StageTrackerOperatorAction{At: later} }},
		{name: "the stage moved since", facts: []stageTrackerSavedFact{open}, live: func(it *StageTrackerItem) { it.StageSince = &later }},
		{name: "a named time has passed", facts: []stageTrackerSavedFact{open}, row: func(it *StageTrackerItem) { it.Simple.WaitUntil = &savedAt }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := freshnessAt(now, ago(5))
			if tc.f != nil {
				tc.f(&f)
			}
			row := freshnessRow(trackerNumberReviewPending, StageTrackerSimple{Stage: simpleStageReview}, tc.row)
			live := freshnessRow(trackerNumberReviewPending, StageTrackerSimple{Stage: simpleStageReview}, tc.live)
			if got := f.savedRowCurrent(stageTrackerSavedRow{Item: row, Facts: tc.facts}, savedAt, live); got != tc.want {
				t.Fatalf("current = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestUnusableSavedBoardIsTodaysBehaviour: with no file, a damaged one, one of
// another hive or one that is too large, every row waits to be read, as before.
func TestUnusableSavedBoardIsTodaysBehaviour(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, path string){
		"missing":   func(t *testing.T, path string) { must(t, os.Remove(path)) },
		"empty":     func(t *testing.T, path string) { must(t, os.WriteFile(path, nil, 0o600)) },
		"cut short": func(t *testing.T, path string) { must(t, os.Truncate(path, 200)) },
		"another hive": func(t *testing.T, path string) {
			data, err := os.ReadFile(path)
			must(t, err)
			must(t, os.WriteFile(path, bytes.Replace(data, []byte("hv-test"), []byte("hv-else"), 1), 0o600))
		},
		"another format": func(t *testing.T, path string) {
			data, err := os.ReadFile(path)
			must(t, err)
			must(t, os.WriteFile(path, bytes.Replace(data, []byte(`"schema":1`), []byte(`"schema":0`), 1), 0o600))
		},
		"too large": func(t *testing.T, path string) { must(t, os.Truncate(path, stageTrackerSavedBoardMaxBytes+1)) },
	} {
		t.Run(name, func(t *testing.T) {
			fx := newSavedBoardFixture(t)
			listedAt := fx.now.Add(-5 * time.Minute)
			fx.before(t, listedAt, fx.now.Add(-30*time.Second))
			spoil(t, fx.path)
			got := fx.show(t, fx.server(t), fx.status(listedAt, fx.now), fx.now)
			if got.Restart == nil || got.Restart.Unread != 3 {
				t.Fatalf("notice = %+v, want three unread rows", got.Restart)
			}
			for _, it := range got.Items {
				if !it.Simple.Unread {
					t.Fatalf("%s #%d = %+v, want it unread", it.Kind, it.Number, *it.Simple)
				}
			}
		})
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// TestSavedBoardStaysHonestAcrossTwoRestarts: a row carried over from the
// process before keeps the age it came with when it is saved again.
func TestSavedBoardStaysHonestAcrossTwoRestarts(t *testing.T) {
	fx := newSavedBoardFixture(t)
	listedAt := fx.now.Add(-12 * time.Minute)
	fx.before(t, listedAt, fx.now.Add(-2*time.Minute))
	second := fx.server(t)
	fx.show(t, second, fx.status(listedAt, fx.now), fx.now)
	second.flushStageTrackerBoard()
	at := fx.now.Add(time.Minute)
	if got := fx.show(t, fx.server(t), fx.status(listedAt, at), at); got.Restart != nil {
		t.Fatalf("13 minutes after the reading: notice %+v, want the rows shown", *got.Restart)
	}
	at = fx.now.Add(4 * time.Minute)
	if got := fx.show(t, fx.server(t), fx.status(listedAt, at), at); got.Restart == nil || got.Restart.Unread != 3 {
		t.Fatalf("16 minutes after the reading: notice %+v, want every row unread", got.Restart)
	}
}

// TestSavedBoardFile: the write replaces the file in one step, leaves nothing
// beside it, is for the hive alone, and never grows past the bound. The rows
// that wait for a person are the last to be left out.
func TestSavedBoardFile(t *testing.T) {
	fx := newSavedBoardFixture(t)
	must(t, os.WriteFile(fx.path, []byte("the previous board"), 0o600))
	reader, err := os.Open(fx.path)
	must(t, err)
	defer reader.Close()
	fx.before(t, fx.now.Add(-time.Minute), fx.now)
	// A reader that had the file open still reads the old board whole: the
	// new one came in by rename.
	old := make([]byte, 64)
	if n, _ := reader.Read(old); string(old[:n]) != "the previous board" {
		t.Fatalf("the file was changed in place: %q", old[:n])
	}
	entries, err := os.ReadDir(filepath.Dir(fx.path))
	must(t, err)
	if len(entries) != 1 {
		t.Fatalf("files = %v, want the board alone", entries)
	}
	info, err := os.Stat(fx.path)
	must(t, err)
	if info.Mode().Perm() != stageTrackerSavedBoardMode {
		t.Fatalf("mode = %v", info.Mode())
	}

	w := stageTrackerBoardWrite{hiveID: "hv-test", at: fx.now}
	for i := range 50 {
		row := freshnessRow(trackerNumberClaimed, StageTrackerSimple{Stage: simpleStageClaimed}, func(it *StageTrackerItem) {
			it.Kind, it.Number, it.Title = "issue", i, strings.Repeat("x", 500)
		})
		row.Simple.NeedsDecision = i == 49
		w.rows = append(w.rows, stageTrackerSavedRow{Item: row, Facts: []stageTrackerSavedFact{{Kind: freshnessKindOpen, At: fx.now}}})
	}
	const bound = 10_000
	data, dropped, err := encodeStageTrackerBoard(w, bound)
	must(t, err)
	if len(data) > bound || dropped == 0 {
		t.Fatalf("size = %d with %d rows left out, want at most %d", len(data), dropped, bound)
	}
	must(t, os.WriteFile(fx.path, data, 0o600))
	rows, _, err := loadStageTrackerBoard(fx.path, "hv-test")
	must(t, err)
	if len(rows)+dropped != 50 || !slices.ContainsFunc(w.rows, func(r stageTrackerSavedRow) bool {
		_, ok := rows[stageTrackerSavedKey(r.Item)]
		return ok && r.Item.Simple.NeedsDecision
	}) {
		t.Fatalf("%d rows kept, want the one that asks among them", len(rows))
	}
}

// TestSavedBoardBuildStopsWithTheFile: the build armed by a status publish runs
// while the file is wanted, and not once it was turned off in the meantime. A
// build that ran anyway raced whichever test came next (hivecommons/hive#28592).
func TestSavedBoardBuildStopsWithTheFile(t *testing.T) {
	for _, tc := range []struct {
		name string
		off  bool
		want int
	}{{"file on", false, 1}, {"file turned off after arming", true, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newSavedBoardFixture(t)
			s := fx.server(t)
			builds := 0
			s.stageTrackerBuildFn = func(*StatusPayload, *stagelabels.Store, time.Time) StageTrackerResponse {
				builds++
				return StageTrackerResponse{}
			}
			s.UpdateStatus(fx.status(fx.now, time.Time{}))
			s.savedBoard.mu.Lock()
			armed := s.savedBoard.building
			s.savedBoard.mu.Unlock()
			if !armed {
				t.Fatal("the publish armed no build")
			}
			if tc.off {
				s.EnableStageTrackerSavedBoard("")
			}
			// The timer's own callback, without waiting for the interval.
			s.buildStageTrackerBoard()
			if builds != tc.want {
				t.Fatalf("builds = %d, want %d", builds, tc.want)
			}
		})
	}
}

// TestIssueSaysWhatItsPullRequestSays: an issue drawn on its pull request's row
// never shows a state older than the pull request's own.
func TestIssueSaysWhatItsPullRequestSays(t *testing.T) {
	merge := &StageTrackerSimple{Stage: simpleStageMerge}
	pr := StageTrackerItem{Kind: "pr", Repo: "acme/api", Number: 9, Simple: merge}
	issue := func(edit func(*StageTrackerItem)) StageTrackerItem {
		it := StageTrackerItem{Kind: "issue", Repo: "acme/api", Number: 5, fromSavedBoard: true,
			Simple: &StageTrackerSimple{Stage: simpleStageReview, PR: 9}, LinkedPRs: []StageTrackerLinkedPR{{Number: 9, DrawnUnder: 5}}}
		if edit != nil {
			edit(&it)
		}
		return it
	}
	prs := map[string]*StageTrackerItem{stageTrackerItemKey("acme/api", 9): &pr}
	it := issue(nil)
	if !stageTrackerFollowPR(&it, prs) || it.Simple.Stage != simpleStageMerge || it.Simple.PR != 9 {
		t.Fatalf("row = %+v, want the pull request's newer state", *it.Simple)
	}
	if it = issue(nil); stageTrackerFollowPR(&it, nil) {
		t.Fatal("an issue is shown while its pull request is not current")
	}
	if it = issue(func(it *StageTrackerItem) { it.LinkedPRs[0].DrawnUnder = 4 }); stageTrackerFollowPR(&it, prs) {
		t.Fatal("an issue took the state of a pull request drawn on another row")
	}
	if it = issue(func(it *StageTrackerItem) { it.Simple.PR = 0 }); !stageTrackerFollowPR(&it, prs) || it.Simple.Stage != simpleStageReview {
		t.Fatalf("row = %+v, want its own saved state", *it.Simple)
	}
}

// TestRestartRefreshReadsTheRest: rows with nothing current are read at once, a
// few at a time, and show their status as soon as they are; an item that cannot
// be read is given up after its tries; the first listing ends it.
func TestRestartRefreshReadsTheRest(t *testing.T) {
	fx := newSavedBoardFixture(t)
	s := fx.server(t)
	s.deps.Config.Dashboard.StageTracker.RestartRefreshParallel = 2
	s.UpdateStatus(fx.status(fx.now.Add(-time.Hour), fx.now.Add(-time.Minute)))
	var mu sync.Mutex
	asked, running, most := map[int]int{}, 0, 0
	// The first two reads wait for each other, so they overlap.
	both := make(chan struct{})
	var once sync.Once
	s.webhookRefresh = newWebhookTrackerRefresher()
	s.webhookRefresh.fetch = func(_ context.Context, repo string, number int, isPR bool) (github.WebhookItemSnapshot, error) {
		mu.Lock()
		asked[number]++
		running++
		if most = max(most, running); most == 2 {
			once.Do(func() { close(both) })
		}
		mu.Unlock()
		<-both
		mu.Lock()
		running--
		mu.Unlock()
		if number == 5 {
			return github.WebhookItemSnapshot{}, errors.New("refused")
		}
		snap := github.WebhookItemSnapshot{Repo: repo, Number: number, IsPR: isPR, State: "open", Title: "Read again", FetchedAt: time.Now(), UpdatedAt: time.Now()}
		if isPR {
			// Closed while the hive was down.
			snap.State = "closed"
		} else {
			snap.Labels = []string{"stage/045-needs-decision", "needs-human"}
		}
		return snap, nil
	}
	tried := map[trackerRefreshKey]int{}
	for range restartRefreshTries + 1 {
		if !s.restartRefreshPass(context.Background(), 2, tried) {
			t.Fatal("the refresh ended before the first listing")
		}
	}
	if asked[9] != 1 || asked[6] != 1 || asked[5] != restartRefreshTries || most != 2 {
		t.Fatalf("reads = %v, %d at a time", asked, most)
	}
	got := fx.show(t, s, s.currentTrackerStatus(), time.Now().UTC())
	if slices.ContainsFunc(got.Items, func(it StageTrackerItem) bool { return it.Number == 9 }) {
		t.Fatal("the pull request that closed meanwhile is still listed")
	}
	if it := trackerItem(t, got, "issue", 6); it.Simple.Unread || it.Simple.Checking {
		t.Fatalf("the row that was read again = %+v, want its status", *it.Simple)
	}
	s.UpdateStatus(fx.status(time.Now(), time.Time{}))
	if s.restartRefreshPass(context.Background(), 2, tried) {
		t.Fatal("the refresh goes on after the first listing")
	}
}

// TestSavedBoardSettings: zero is the default, negative is off.
func TestSavedBoardSettings(t *testing.T) {
	cfg := &config.Config{}
	if cfg.StageTrackerBoardSaveInterval() != 10*time.Second || cfg.StageTrackerRestartRefreshParallel() != 4 {
		t.Fatalf("defaults = %v, %d", cfg.StageTrackerBoardSaveInterval(), cfg.StageTrackerRestartRefreshParallel())
	}
	cfg.Dashboard.StageTracker.BoardSaveIntervalS, cfg.Dashboard.StageTracker.RestartRefreshParallel = -1, -1
	if cfg.StageTrackerBoardSaveInterval() != 0 || cfg.StageTrackerRestartRefreshParallel() != 0 {
		t.Fatalf("off = %v, %d", cfg.StageTrackerBoardSaveInterval(), cfg.StageTrackerRestartRefreshParallel())
	}
	fx := newSavedBoardFixture(t)
	fx.before(t, fx.now.Add(-time.Minute), fx.now)
	s := fx.server(t)
	s.deps.Config.Dashboard.StageTracker.BoardSaveIntervalS = -1
	if got := fx.show(t, s, fx.status(fx.now.Add(-time.Minute), fx.now), fx.now); got.Restart == nil {
		t.Fatal("a board is shown although saving is off")
	}
}
