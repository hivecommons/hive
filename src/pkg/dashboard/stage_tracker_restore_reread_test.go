package dashboard

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// The post-restart re-read of the rows past their freshness limit
// (hivecommons/hive#28006): the restored board keeps each fact's true age,
// so only those rows wait, and they are re-read ahead of the first
// enumeration — in Review, in the merge queue and waiting for a person
// before the rest, a few at a time.

// restoreRereadRow is one board row at stage with an ask.
func restoreRereadRow(number int, stage string, edit func(*StageTrackerItem)) StageTrackerItem {
	simple := StageTrackerSimple{Stage: stage, NeedsDecision: true}
	it := StageTrackerItem{Repo: "acme/api", Number: number, Kind: "pr", Simple: &simple}
	if edit != nil {
		edit(&it)
	}
	return it
}

// restoreRereadResp is a restored board whose rows are all unread.
func restoreRereadResp(rows ...StageTrackerItem) *StageTrackerResponse {
	for i := range rows {
		if rows[i].Simple != nil {
			rows[i].Simple.Unread = true
		}
	}
	f := freshnessAt(time.Now(), time.Now().Add(-time.Hour))
	f.restoredAt = time.Now().Add(-time.Minute)
	return &StageTrackerResponse{Items: rows, freshness: f}
}

// TestRestoreRereadKeysReadTheWaitingRowsFirst: the rows the restored board
// shows past their limit are re-read in Review, then in the merge queue,
// then waiting for a person, then the rest; a current row, a row with no
// resolved state and no board at all are left to the listing.
func TestRestoreRereadKeysReadTheWaitingRowsFirst(t *testing.T) {
	rows := []StageTrackerItem{
		restoreRereadRow(1, simpleStageClaimed, nil),                                            // the rest
		restoreRereadRow(2, simpleStageMerge, nil),                                              // the merge queue
		restoreRereadRow(3, simpleStageReview, nil),                                             // review
		restoreRereadRow(4, simpleStageCI, func(it *StageTrackerItem) { it.NeedsHuman = true }), // a person
		restoreRereadRow(5, simpleStageClaimed, nil),                                            // the rest
		restoreRereadRow(6, simpleStageReview, nil),                                             // current, not re-read
		{Repo: "acme/api", Number: 7, Kind: "pr"},                                               // no resolved state
	}
	resp := restoreRereadResp(rows...)
	// The current row is not re-read: it is within its limits.
	rows[5].Simple.Unread = false
	keys := stageTrackerRestoreRereadKeys(resp)
	want := []int{3, 2, 4, 1, 5}
	if len(keys) != len(want) {
		t.Fatalf("re-read %d rows, want %d: %+v", len(keys), len(want), keys)
	}
	for i, n := range want {
		if keys[i].number != n || keys[i].repo != "acme/api" || !keys[i].pr {
			t.Fatalf("re-read %d = %+v, want acme/api#%d (pr)", i, keys[i], n)
		}
	}
	if keys := stageTrackerRestoreRereadKeys(nil); len(keys) != 0 {
		t.Fatalf("a nil board re-read %+v", keys)
	}
}

// TestRestoreRereadsAreScheduledOncePerWindow: a second build of the same
// restored board does not re-read the same rows again, and a build from a
// fresh enumeration re-arms the scheduler.
func TestRestoreRereadsAreScheduledOncePerWindow(t *testing.T) {
	s := newTestServer()
	fetched := make(chan trackerRefreshKey, 16)
	s.webhookRefresh = &webhookTrackerRefresher{
		fetch: func(ctx context.Context, repo string, number int, isPR bool) (github.WebhookItemSnapshot, error) {
			fetched <- trackerRefreshKey{repo: repo, number: number, pr: isPR}
			return github.WebhookItemSnapshot{}, errors.New("refused")
		},
	}
	resp := restoreRereadResp(restoreRereadRow(1, simpleStageReview, nil), restoreRereadRow(2, simpleStageClaimed, nil))
	s.stageTrackerScheduleRestoreRereads(resp)
	s.stageTrackerScheduleRestoreRereads(resp)
	waitForRestoreRereadKeys(t, fetched, 2)
	select {
	case key := <-fetched:
		t.Fatalf("the second schedule re-read %+v", key)
	case <-time.After(200 * time.Millisecond):
	}
	// A fresh enumeration ends the window and re-arms the scheduler: the
	// next restored board schedules again.
	fresh := freshnessAt(time.Now(), time.Now())
	s.stageTrackerScheduleRestoreRereads(&StageTrackerResponse{freshness: fresh})
	s.stageTrackerScheduleRestoreRereads(resp)
	waitForRestoreRereadKeys(t, fetched, 2)
}

// TestRestoreRereadsStopWhenTheWindowEnds: the re-reads stop once a fresh
// enumeration has replaced the restored snapshot; until then they run a few
// at a time, and every read that succeeds is applied through the refresher's
// apply hook, exactly as a webhook re-read is.
func TestRestoreRereadsStopWhenTheWindowEnds(t *testing.T) {
	s := newTestServer()
	fetched := make(chan trackerRefreshKey, 16)
	applied := make(chan github.WebhookItemSnapshot, 16)
	// release holds the first batch's reads in flight until the test has
	// ended the window, so the stop is observed deterministically.
	release := make(chan struct{})
	s.webhookRefresh = &webhookTrackerRefresher{
		fetch: func(ctx context.Context, repo string, number int, isPR bool) (github.WebhookItemSnapshot, error) {
			fetched <- trackerRefreshKey{repo: repo, number: number, pr: isPR}
			if number <= restoreRereadBatch {
				<-release
			}
			if number == 2 {
				return github.WebhookItemSnapshot{}, errors.New("refused")
			}
			return github.WebhookItemSnapshot{Repo: repo, Number: number, IsPR: isPR, State: "open"}, nil
		},
		apply: func(snaps []github.WebhookItemSnapshot) {
			for _, snap := range snaps {
				applied <- snap
			}
		},
	}
	// The served status is the restored snapshot: the window is open.
	s.statusMu.Lock()
	s.status = minimalPayload()
	s.status.RestartRefresh = &FrontendRestartRefresh{RestoredAt: time.Now().Add(-time.Minute).Format(time.RFC3339)}
	s.statusMu.Unlock()

	// Six rows past their limit: the first batch is read, then a fresh
	// enumeration replaces the snapshot and the rest is left to it.
	var rows []StageTrackerItem
	for number := 1; number <= 6; number++ {
		rows = append(rows, restoreRereadRow(number, simpleStageClaimed, nil))
	}
	done := make(chan struct{})
	go func() {
		s.stageTrackerRestoreReread(stageTrackerRestoreRereadKeys(restoreRereadResp(rows...)))
		close(done)
	}()
	waitForRestoreRereadKeys(t, fetched, restoreRereadBatch)
	s.statusMu.Lock()
	s.status.RestartRefresh = nil
	s.statusMu.Unlock()
	close(release)
	<-done
	select {
	case key := <-fetched:
		t.Fatalf("the re-reads continued past the window's end: %+v", key)
	case <-time.After(200 * time.Millisecond):
	}
	// Every read that succeeded was applied; the refused one was not.
	got := []int{}
	for {
		select {
		case snap := <-applied:
			if snap.Number == 2 {
				t.Fatalf("a refused read was applied: %+v", snap)
			}
			got = append(got, snap.Number)
		case <-time.After(200 * time.Millisecond):
			slices.Sort(got)
			if !slices.Equal(got, []int{1, 3, 4}) {
				t.Fatalf("applied snaps = %v, want the first batch's successful reads", got)
			}
			return
		}
	}
}

// waitForRestoreRereadKeys waits for n fetches.
func waitForRestoreRereadKeys(t *testing.T, fetched <-chan trackerRefreshKey, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		select {
		case <-fetched:
		case <-time.After(2 * time.Second):
			t.Fatalf("waiting for fetch %d of %d", i+1, n)
		}
	}
}

// TestStatusItemFetchedAt: the snapshot carries each item's recorded read
// time, and nothing without one.
func TestStatusItemFetchedAt(t *testing.T) {
	if got := statusItemFetchedAt(nil); got != nil {
		t.Fatalf("a nil actionable gave %v", got)
	}
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	actionable := &github.ActionableResult{
		ItemPatches: map[string]github.ItemPatchMeta{
			github.ItemPatchKey("acme/api", 7, true): {FetchedAt: at},
			"acme/api#9:issue":                       {},
		},
	}
	got := statusItemFetchedAt(actionable)
	if len(got) != 1 || !got[github.ItemPatchKey("acme/api", 7, true)].Equal(at) {
		t.Fatalf("ItemFetchedAt = %v, want the one recorded read time", got)
	}
}
