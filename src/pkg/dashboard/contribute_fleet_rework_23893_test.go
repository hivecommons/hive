package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/forgestate"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#23893: a contributor card listed closed and merged PRs as
// "awaiting rework" while the Rework queue panel showed none, because:
// 1. openPRIndex did not vouch for the repo (e.g. UnlistedPRs > 0 / stale);
// 2. forgestate.Store.PR only holds open PRs, so closed/merged PRs returned known=false;
// 3. reworkCandidateGone had no bounded/cached live check and defaulted to keeping 072 records;
// 4. applyWebhookItemSnapshots never forgot closed/merged PRs from the stage store.

func TestFleetReworkDropsClosedAndMergedWhenUnvouchedAndUncached(t *testing.T) {
	hub, srv, store := reworkHub(t)
	srv.stageStore = store
	fixConn(hub, "repires", fixCaps(capFixPRInterrupt), time.Now())

	var prHits atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/repos/org/r/pulls/") {
			http.NotFound(w, r)
			return
		}
		prHits.Add(1)
		numStr := strings.TrimPrefix(r.URL.Path, "/repos/org/r/pulls/")
		n, _ := strconv.Atoi(numStr)
		w.Header().Set("Content-Type", "application/json")
		switch n {
		case 23809:
			_ = json.NewEncoder(w).Encode(map[string]any{"number": n, "state": "closed", "merged": false})
		case 23826:
			_ = json.NewEncoder(w).Encode(map[string]any{"number": n, "state": "closed", "merged": true})
		case 23836:
			_ = json.NewEncoder(w).Encode(map[string]any{"number": n, "state": "open", "merged": false})
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	srv.deps.GHClient = github.NewClientForTest(api.URL, "org", []string{"r"}, hub.logger)

	noteRework(store, "org/r", 23809, stagelabels.ReturnedToContributor, "repires") // closed, unmerged
	noteRework(store, "org/r", 23826, stagelabels.ReturnedToContributor, "repires") // merged
	noteRework(store, "org/r", 23836, stagelabels.ReturnedToContributor, "repires") // open

	// Unvouched repo listing (UnlistedPRs > 0) and no forge cache attached.
	setReworkStatus(srv, FrontendRepo{Name: "r", Full: "org/r", UnlistedPRs: 1, OpenPrs: []any{
		FrontendPR{PullRequest: github.PullRequest{Repo: "org/r", Number: 23836, Author: "repires"}},
	}})

	fc := snapshotFor(t, hub, "repires")
	if got := pendingNumbers(fc); fc.PendingRework != 1 || !slices.Equal(got, []int{23836}) {
		t.Fatalf("pending_rework=%d prs=%v, want only open #23836", fc.PendingRework, got)
	}
	if _, ok := store.Get(stagelabels.Key("org/r", 23809)); ok {
		t.Fatal("closed PR #23809 should have been forgotten from stage store")
	}
	if _, ok := store.Get(stagelabels.Key("org/r", 23826)); ok {
		t.Fatal("merged PR #23826 should have been forgotten from stage store")
	}
	if _, ok := store.Get(stagelabels.Key("org/r", 23836)); !ok {
		t.Fatal("open PR #23836 should remain in stage store")
	}

	hitsAfterFirst := prHits.Load()
	if hitsAfterFirst != 3 {
		t.Fatalf("first snapshot hits = %d, want 3 (one lookup per uncached PR)", hitsAfterFirst)
	}

	// Second snapshot must hit the cache and make 0 additional GitHub calls.
	fc2 := snapshotFor(t, hub, "repires")
	if got := pendingNumbers(fc2); fc2.PendingRework != 1 || !slices.Equal(got, []int{23836}) {
		t.Fatalf("second snapshot pending_rework=%d prs=%v, want only #23836", fc2.PendingRework, got)
	}
	if prHits.Load() != hitsAfterFirst {
		t.Fatalf("second snapshot made %d extra GitHub calls, want 0", prHits.Load()-hitsAfterFirst)
	}
}

func TestFleetReworkDropsUnknownStateWhenLookupFails(t *testing.T) {
	hub, srv, store := reworkHub(t)
	srv.stageStore = store
	fixConn(hub, "repires", fixCaps(capFixPRInterrupt), time.Now())

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"internal error"}`, http.StatusInternalServerError)
	}))
	defer api.Close()
	srv.deps.GHClient = github.NewClientForTest(api.URL, "org", []string{"r"}, hub.logger)

	noteRework(store, "org/r", 23809, stagelabels.ReturnedToContributor, "repires")
	hub.fixQueue().Enqueue("repires", fixqueue.Item{Repo: "org/r", Number: 23809, Title: "fix"})
	hub.rememberFixOwner("repires", fixqueue.Key("org/r", 23809))
	setReworkStatus(srv, FrontendRepo{Name: "r", Full: "org/r", CountsStale: true})

	fc := snapshotFor(t, hub, "repires")
	if fc.PendingRework != 0 || len(fc.PendingReworkPRs) != 0 {
		t.Fatalf("unknown open/closed PR must not appear as awaiting rework: %+v", fc.FleetRework)
	}
	// Transient lookup failure must not permanently discard a queued fix.
	if q := hub.fixQueue().Queued("repires"); len(q) != 1 || q[0].Number != 23809 {
		t.Fatalf("queued fixes = %+v, want #23809 kept for dispatch-time verification", q)
	}
}

func TestFleetRework404IsUnknownWhile410Forgets(t *testing.T) {
	hub, srv, store := reworkHub(t)
	srv.stageStore = store
	fixConn(hub, "repires", fixCaps(capFixPRInterrupt), time.Now())

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/r/pulls/23809":
			http.NotFound(w, r)
		case "/repos/org/r/pulls/23826":
			w.WriteHeader(http.StatusGone)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	srv.deps.GHClient = github.NewClientForTest(api.URL, "org", []string{"r"}, hub.logger)

	noteRework(store, "org/r", 23809, stagelabels.ReturnedToContributor, "repires")
	hub.fixQueue().Enqueue("repires", fixqueue.Item{Repo: "org/r", Number: 23809, Title: "404"})
	hub.rememberFixOwner("repires", fixqueue.Key("org/r", 23809))

	noteRework(store, "org/r", 23826, stagelabels.ReturnedToContributor, "repires")
	hub.fixQueue().Enqueue("repires", fixqueue.Item{Repo: "org/r", Number: 23826, Title: "410"})
	hub.rememberFixOwner("repires", fixqueue.Key("org/r", 23826))

	setReworkStatus(srv, FrontendRepo{Name: "r", Full: "org/r", UnlistedPRs: 1})

	fc := snapshotFor(t, hub, "repires")
	if fc.PendingRework != 0 || len(fc.PendingReworkPRs) != 0 {
		t.Fatalf("404 and 410 PRs must not appear as awaiting rework: %+v", fc.FleetRework)
	}
	if _, ok := store.Get(stagelabels.Key("org/r", 23809)); !ok {
		t.Fatal("404 lookup must not delete stage record")
	}
	if _, ok := store.Get(stagelabels.Key("org/r", 23826)); ok {
		t.Fatal("410 Gone lookup must forget stage record")
	}
	if q := hub.fixQueue().Queued("repires"); len(q) != 1 || q[0].Number != 23809 {
		t.Fatalf("queued fixes = %+v, want only #23809 kept on 404", q)
	}
}

func TestFleetReworkForgeStateSnapshotAndTombstoneDropClosedPRs(t *testing.T) {
	hub, srv, store := reworkHub(t)
	srv.stageStore = store
	fixConn(hub, "repires", fixCaps(capFixPRInterrupt), time.Now())

	var prGets atomic.Int32
	var listCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/org/r/pulls", func(w http.ResponseWriter, r *http.Request) {
		if listCalls.Add(1) > 1 {
			http.Error(w, `{"message":"boom"}`, http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"number": 23836, "state": "open", "updated_at": time.Now().UTC().Format(time.RFC3339)},
			{"number": 23826, "state": "open", "updated_at": time.Now().UTC().Format(time.RFC3339)},
		})
	})
	mux.HandleFunc("/repos/org/r/issues", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	})
	mux.HandleFunc("/repos/org/r/pulls/", func(w http.ResponseWriter, r *http.Request) {
		prGets.Add(1)
		http.NotFound(w, r)
	})
	api := httptest.NewServer(mux)
	defer api.Close()

	// #23809 is already closed (absent from fresh forge snapshot); #23826 and #23836 are open.
	noteRework(store, "org/r", 23809, stagelabels.ReturnedToContributor, "repires")
	noteRework(store, "org/r", 23826, stagelabels.ReturnedToContributor, "repires")
	noteRework(store, "org/r", 23836, stagelabels.ReturnedToContributor, "repires")

	client := github.NewClientForTest(api.URL, "org", []string{"r"}, hub.logger)
	// Reconcile after the stage store's LastSeen so the fresh forge snapshot
	// is strictly newer than the 072 observations.
	now := time.Now().Add(time.Second)
	fs, err := forgestate.New(forgestate.Options{
		Repos:   client.Repositories(),
		Fetcher: github.ForgeStateFetcher{Current: func() *github.Client { return client }},
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:     func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("forgestate.New: %v", err)
	}
	if err := fs.Reconcile(context.Background(), "r"); err != nil {
		t.Fatalf("initial reconcile: %v", err)
	}
	client.SetForgeState(fs)
	srv.deps.GHClient = client

	// Unvouched openPRIndex so forge cache decides.
	setReworkStatus(srv, FrontendRepo{Name: "r", Full: "org/r", UnlistedPRs: 1})

	fc := snapshotFor(t, hub, "repires")
	if got := pendingNumbers(fc); !slices.Equal(got, []int{23826, 23836}) {
		t.Fatalf("fresh forge snapshot: got %v, want [23826 23836]", got)
	}
	if prGets.Load() != 0 {
		t.Fatalf("fresh forge snapshot should make 0 single-PR GETs, got %d", prGets.Load())
	}

	// Now make forge cache stale via failed reconcile, and record a tombstone for #23826 via Observe.
	_ = fs.Reconcile(context.Background(), "r")
	now = now.Add(time.Minute)
	if _, err := fs.Observe("r", forgestate.Item{
		Kind: forgestate.KindPR, Number: 23826, State: "closed", Closed: true, Merged: true, UpdatedAt: now,
	}, forgestate.SourceWebhook, "deliv-1"); err != nil {
		t.Fatalf("fs.Observe closed: %v", err)
	}

	fc = snapshotFor(t, hub, "repires")
	if got := pendingNumbers(fc); !slices.Equal(got, []int{23836}) {
		t.Fatalf("stale forge snapshot with tombstone: got %v, want [23836]", got)
	}
	if prGets.Load() != 0 {
		t.Fatalf("tombstoned PR should make 0 single-PR GETs, got %d", prGets.Load())
	}
}

func TestApplyWebhookItemSnapshotsForgetsClosedStageRecords(t *testing.T) {
	hub, srv, store := reworkHub(t)
	srv.stageStore = store

	noteRework(store, "org/r", 23809, stagelabels.ReturnedToContributor, "repires")
	noteRework(store, "org/r", 23826, stagelabels.ReturnedToContributor, "repires")
	noteRework(store, "org/r", 23836, stagelabels.ReturnedToContributor, "repires")
	// Close-first superseded record must stay for copy polling.
	noteRework(store, "org/r", 23800, stagelabels.AdoptedByHive, "repires")
	store.MarkSupersededClosedFirst(stagelabels.Key("org/r", 23800), 23801, false, time.Now())
	// Non-rework records (e.g. 090 ready-for-human-merge admissions) must stay.
	store.Observe(stagelabels.Key("org/r", 23802), stagelabels.ReadyForHumanMerge, "human-merge")
	store.NoteAdmission(stagelabels.Key("org/r", 23802), "deadbeef", "operator-approval:writer", time.Now())

	hub.fixQueue().Enqueue("repires", fixqueue.Item{Repo: "org/r", Number: 23809, Title: "closed"})
	hub.rememberFixOwner("repires", fixqueue.Key("org/r", 23809))

	now := time.Now()
	srv.applyWebhookItemSnapshots([]github.WebhookItemSnapshot{
		{Repo: "org/r", Number: 23809, IsPR: true, State: "closed", Merged: false, UpdatedAt: now, FetchedAt: now},
		{Repo: "org/r", Number: 23826, IsPR: true, State: "closed", Merged: true, UpdatedAt: now, FetchedAt: now},
		{Repo: "org/r", Number: 23800, IsPR: true, State: "closed", Merged: false, UpdatedAt: now, FetchedAt: now},
		{Repo: "org/r", Number: 23802, IsPR: true, State: "closed", Merged: true, UpdatedAt: now, FetchedAt: now},
	})

	if _, ok := store.Get(stagelabels.Key("org/r", 23809)); ok {
		t.Fatal("closed PR #23809 should be forgotten from stage store")
	}
	if _, ok := store.Get(stagelabels.Key("org/r", 23826)); ok {
		t.Fatal("merged PR #23826 should be forgotten from stage store")
	}
	if _, ok := store.Get(stagelabels.Key("org/r", 23836)); !ok {
		t.Fatal("open PR #23836 should stay in stage store")
	}
	if rec, ok := store.Get(stagelabels.Key("org/r", 23800)); !ok || !rec.SupersededClosedFirst {
		t.Fatalf("close-first superseded record must stay: ok=%v rec=%+v", ok, rec)
	}
	if rec, ok := store.Get(stagelabels.Key("org/r", 23802)); !ok || rec.Admission("deadbeef") != "operator-approval:writer" {
		t.Fatalf("non-rework 090 admission record must stay: ok=%v rec=%+v", ok, rec)
	}
	if q := hub.fixQueue().Queued("repires"); len(q) != 0 {
		t.Fatalf("closed PR #23809 should leave fix queue, got %+v", q)
	}
}

func TestFleetCardAndReworkQueueAgreeForContributor(t *testing.T) {
	hub, srv, store := reworkHub(t)
	srv.stageStore = store
	fixConn(hub, "repires", fixCaps(capFixPRInterrupt), time.Now())

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/org/r/pulls/23836" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 23836, "state": "open", "merged": false})
			return
		}
		http.NotFound(w, r)
	}))
	defer api.Close()
	srv.deps.GHClient = github.NewClientForTest(api.URL, "org", []string{"r"}, hub.logger)

	noteRework(store, "org/r", 23809, stagelabels.ReturnedToContributor, "repires")
	noteRework(store, "org/r", 23826, stagelabels.ReturnedToContributor, "repires")
	noteRework(store, "org/r", 23836, stagelabels.ReturnedToContributor, "repires")

	setReworkStatus(srv, FrontendRepo{Name: "r", Full: "org/r", UnlistedPRs: 1, OpenPrs: []any{
		FrontendPR{PullRequest: github.PullRequest{Repo: "org/r", Number: 23809, Author: "repires", Labels: []string{stagelabels.ReturnedToContributor.Label()}}},
		FrontendPR{PullRequest: github.PullRequest{Repo: "org/r", Number: 23826, Author: "repires", Labels: []string{stagelabels.ReturnedToContributor.Label()}}},
		FrontendPR{PullRequest: github.PullRequest{Repo: "org/r", Number: 23836, Author: "repires", Labels: []string{stagelabels.ReturnedToContributor.Label()}}},
	}})

	now := time.Now()
	srv.applyWebhookItemSnapshots([]github.WebhookItemSnapshot{
		{Repo: "org/r", Number: 23809, IsPR: true, State: "closed", Merged: false, UpdatedAt: now, FetchedAt: now},
		{Repo: "org/r", Number: 23826, IsPR: true, State: "closed", Merged: true, UpdatedAt: now, FetchedAt: now},
	})

	fc := snapshotFor(t, hub, "repires")
	cardPRs := pendingNumbers(fc)

	rows, ok := srv.liveContributeReworkRows(context.Background(), nil)
	if !ok {
		t.Fatal("liveContributeReworkRows returned ok=false")
	}
	var queuePRs []int
	for _, row := range rows {
		if strings.EqualFold(row.OwedBy.Login, "repires") && row.Stage == stagelabels.ReturnedToContributor.Number() {
			queuePRs = append(queuePRs, row.Number)
		}
	}
	slices.Sort(cardPRs)
	slices.Sort(queuePRs)
	if !slices.Equal(cardPRs, []int{23836}) || !slices.Equal(cardPRs, queuePRs) {
		t.Fatalf("card pending=%v vs rework queue=%v, want both [23836]", cardPRs, queuePRs)
	}
}
