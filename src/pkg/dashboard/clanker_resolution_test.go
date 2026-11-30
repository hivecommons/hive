package dashboard

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/hub/spoke"
)

var clankerT0 = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

func trackedRecord() ClankerPRRecord {
	return ClankerPRRecord{Username: "mallory", Repo: "acme/widget", PR: 7, State: clankerPRStateOpen, ReworkTracked: true}
}

// hivecommons/hive#20604: what one new head on a clanker PR was.
func TestApplyClankerHeadClassifiesPushes(t *testing.T) {
	at := func(m int) time.Time { return clankerT0.Add(time.Duration(m) * time.Minute) }

	t.Run("first head is not a rework", func(t *testing.T) {
		rec := trackedRecord()
		kind, changed := applyClankerHead(&rec, clankerHeadObservation{Head: "a", CIFailed: true, At: at(0)})
		if kind != "" || !changed || rec.Head != "a" || !rec.HeadCIFailed {
			t.Fatalf("kind=%q changed=%v rec=%+v", kind, changed, rec)
		}
	})

	t.Run("push after red CI is a CI rework", func(t *testing.T) {
		rec := trackedRecord()
		applyClankerHead(&rec, clankerHeadObservation{Head: "a", At: at(0)})
		applyClankerHead(&rec, clankerHeadObservation{Head: "a", CIFailed: true, At: at(5)})
		kind, _ := applyClankerHead(&rec, clankerHeadObservation{Head: "b", CIPending: true, At: at(10)})
		if kind != clankerPushReworkCI || rec.ReworkCI != 1 || rec.ReworkReview != 0 {
			t.Fatalf("kind=%q rec=%+v", kind, rec)
		}
		// A red head stays red for that head: a later green read of the same
		// head does not un-count anything, and a re-observation adds nothing.
		applyClankerHead(&rec, clankerHeadObservation{Head: "b", At: at(15)})
		if rec.ReworkCI != 1 {
			t.Fatalf("re-observation counted: %+v", rec)
		}
	})

	t.Run("push after a review kickback is a review rework", func(t *testing.T) {
		rec := trackedRecord()
		applyClankerHead(&rec, clankerHeadObservation{Head: "a", Kickback: true, CIFailed: true, At: at(0)})
		kind, _ := applyClankerHead(&rec, clankerHeadObservation{Head: "b", At: at(10)})
		// One push answering both counts once, as review.
		if kind != clankerPushReworkReview || rec.ReworkReview != 1 || rec.ReworkCI != 0 {
			t.Fatalf("kind=%q rec=%+v", kind, rec)
		}
	})

	t.Run("push nobody asked for is plain", func(t *testing.T) {
		rec := trackedRecord()
		applyClankerHead(&rec, clankerHeadObservation{Head: "a", At: at(0)})
		kind, _ := applyClankerHead(&rec, clankerHeadObservation{Head: "b", At: at(10)})
		if kind != clankerPushPlain || rec.ReworkCI+rec.ReworkReview != 0 {
			t.Fatalf("kind=%q rec=%+v", kind, rec)
		}
	})

	t.Run("hive update-branch is a rebase, not a rework", func(t *testing.T) {
		rec := trackedRecord()
		applyClankerHead(&rec, clankerHeadObservation{Head: "a", CIFailed: true, At: at(0)})
		rec.HiveUpdatedFrom, rec.HiveUpdatedAt = "a", at(1)
		kind, _ := applyClankerHead(&rec, clankerHeadObservation{Head: "hive-merge", CIPending: true, At: at(3)})
		if kind != clankerPushHiveRebase || rec.ReworkCI != 0 || rec.HiveUpdatedFrom != "" {
			t.Fatalf("kind=%q rec=%+v", kind, rec)
		}
		// The red the clanker owed carries over the rebase while the
		// rebased head's CI runs: their next push still answers it.
		if !rec.HeadCIFailed || !rec.HeadInherited {
			t.Fatalf("flags not carried: %+v", rec)
		}
		kind, _ = applyClankerHead(&rec, clankerHeadObservation{Head: "c", At: at(20)})
		if kind != clankerPushReworkCI || rec.ReworkCI != 1 {
			t.Fatalf("kind=%q rec=%+v", kind, rec)
		}
	})

	t.Run("rebase that turns CI green clears the owed red", func(t *testing.T) {
		rec := trackedRecord()
		applyClankerHead(&rec, clankerHeadObservation{Head: "a", CIFailed: true, At: at(0)})
		rec.HiveUpdatedFrom, rec.HiveUpdatedAt = "a", at(1)
		applyClankerHead(&rec, clankerHeadObservation{Head: "hive-merge", CIPending: true, At: at(3)})
		applyClankerHead(&rec, clankerHeadObservation{Head: "hive-merge", CIGreen: true, At: at(10)})
		if rec.HeadCIFailed || rec.HeadInherited {
			t.Fatalf("settled green head still owes CI: %+v", rec)
		}
		kind, _ := applyClankerHead(&rec, clankerHeadObservation{Head: "c", At: at(20)})
		if kind != clankerPushPlain || rec.ReworkCI != 0 {
			t.Fatalf("kind=%q rec=%+v", kind, rec)
		}
	})

	t.Run("a non-CI observation after a rebase keeps the owed red", func(t *testing.T) {
		rec := trackedRecord()
		applyClankerHead(&rec, clankerHeadObservation{Head: "a", CIFailed: true, At: at(0)})
		rec.HiveUpdatedFrom, rec.HiveUpdatedAt = "a", at(1)
		applyClankerHead(&rec, clankerHeadObservation{Head: "hive-merge", At: at(3)})
		// The lane stopped on something that is not about CI: unknown.
		applyClankerHead(&rec, clankerHeadObservation{Head: "hive-merge", At: at(10)})
		if !rec.HeadCIFailed || !rec.HeadInherited {
			t.Fatalf("unknown CI cleared the owed red: %+v", rec)
		}
		kind, _ := applyClankerHead(&rec, clankerHeadObservation{Head: "c", At: at(20)})
		if kind != clankerPushReworkCI || rec.ReworkCI != 1 {
			t.Fatalf("kind=%q rec=%+v", kind, rec)
		}
	})

	t.Run("a standing change request counts once", func(t *testing.T) {
		rec := trackedRecord()
		// A GitHub change request stands across pushes (head unknown).
		applyClankerHead(&rec, clankerHeadObservation{Head: "a", Kickback: true, At: at(0)})
		applyClankerHead(&rec, clankerHeadObservation{Head: "b", Kickback: true, At: at(5)})
		if rec.ReworkReview != 1 {
			t.Fatalf("first answer not counted: %+v", rec)
		}
		// Still standing; the next push answers a red CI, not the review.
		applyClankerHead(&rec, clankerHeadObservation{Head: "b", Kickback: true, CIFailed: true, At: at(8)})
		kind, _ := applyClankerHead(&rec, clankerHeadObservation{Head: "c", Kickback: true, At: at(10)})
		if kind != clankerPushReworkCI || rec.ReworkReview != 1 || rec.ReworkCI != 1 {
			t.Fatalf("kind=%q rec=%+v", kind, rec)
		}
		// A fresh change request against c is a new kickback.
		applyClankerHead(&rec, clankerHeadObservation{Head: "c", Kickback: true, KickbackHead: "c", At: at(12)})
		kind, _ = applyClankerHead(&rec, clankerHeadObservation{Head: "d", At: at(15)})
		if kind != clankerPushReworkReview || rec.ReworkReview != 2 {
			t.Fatalf("kind=%q rec=%+v", kind, rec)
		}
	})

	t.Run("a kickback withdrawn without a push is not answered by the next one", func(t *testing.T) {
		rec := trackedRecord()
		applyClankerHead(&rec, clankerHeadObservation{Head: "a", Kickback: true, At: at(0)})
		applyClankerHead(&rec, clankerHeadObservation{Head: "a", At: at(5)})
		kind, _ := applyClankerHead(&rec, clankerHeadObservation{Head: "b", At: at(10)})
		if kind != clankerPushPlain || rec.ReworkReview != 0 {
			t.Fatalf("kind=%q rec=%+v", kind, rec)
		}
	})

	t.Run("hive-pushed head is a rebase", func(t *testing.T) {
		rec := trackedRecord()
		applyClankerHead(&rec, clankerHeadObservation{Head: "a", Kickback: true, At: at(0)})
		kind, _ := applyClankerHead(&rec, clankerHeadObservation{Head: "hive1", HivePushed: true, At: at(5)})
		if kind != clankerPushHiveRebase || rec.ReworkReview != 0 {
			t.Fatalf("kind=%q rec=%+v", kind, rec)
		}
	})

	t.Run("a stale hive update does not swallow a later clanker push", func(t *testing.T) {
		rec := trackedRecord()
		applyClankerHead(&rec, clankerHeadObservation{Head: "a", CIFailed: true, At: at(0)})
		rec.HiveUpdatedFrom, rec.HiveUpdatedAt = "a", at(1)
		kind, _ := applyClankerHead(&rec, clankerHeadObservation{Head: "b", At: at(1).Add(clankerHiveUpdateWindow + time.Minute)})
		if kind != clankerPushReworkCI {
			t.Fatalf("kind=%q", kind)
		}
	})

	t.Run("untracked record never counts", func(t *testing.T) {
		rec := trackedRecord()
		rec.ReworkTracked = false
		applyClankerHead(&rec, clankerHeadObservation{Head: "a", CIFailed: true, At: at(0)})
		kind, _ := applyClankerHead(&rec, clankerHeadObservation{Head: "b", At: at(5)})
		if kind != clankerPushReworkCI || rec.ReworkCI != 0 {
			t.Fatalf("kind=%q rec=%+v", kind, rec)
		}
	})
}

// A task re-assigned to another clanker is credited to the clanker whose PR
// merged, from that clanker's own grab.
func TestClankerLedgerReassignmentCreditsMergingClanker(t *testing.T) {
	l := newClankerLedger("", clankerT0)
	l.NoteGrab("alice", "acme/widget", 5, clankerT0)
	l.NoteGrab("bob", "acme/widget", 5, clankerT0.Add(3*time.Hour))
	// bob's grab is the start of his own PR even though he completed a
	// later task (the fallback assignment is later still).
	if !l.LinkPR("bob", "acme/widget", 5, "https://github.com/acme/widget/pull/9", clankerT0.Add(5*time.Hour), clankerT0.Add(6*time.Hour)) {
		t.Fatal("link not recorded")
	}
	l.Resolve("acme/widget", 9, clankerPRStateMerged, clankerT0.Add(7*time.Hour))
	stats := l.AllStats(clankerT0.Add(8 * time.Hour))
	bob, ok := stats["bob"]
	if !ok || bob.AllTime.N != 1 || bob.AllTime.MTTRMedianSeconds != int64((4*time.Hour).Seconds()) {
		t.Fatalf("bob = %+v", bob)
	}
	if _, ok := stats["alice"]; ok {
		t.Fatalf("alice credited with bob's merge: %+v", stats)
	}
	// alice's own earlier PR on the issue closed: counted, not in a median.
	l.LinkPR("alice", "acme/widget", 5, "https://github.com/acme/widget/pull/8", clankerT0.Add(time.Hour), clankerT0.Add(2*time.Hour))
	l.Resolve("acme/widget", 8, clankerPRStateClosed, clankerT0.Add(3*time.Hour))
	alice := l.AllStats(clankerT0.Add(8 * time.Hour))["alice"]
	if alice.AllTime.N != 0 || alice.AllTime.Closed != 1 {
		t.Fatalf("alice = %+v", alice)
	}
}

func TestClankerLedgerGrabLookbackAndFallback(t *testing.T) {
	l := newClankerLedger("", clankerT0)
	l.NoteGrab("bob", "acme/widget", 5, clankerT0)
	// A much later grab replaces one past the lookback.
	later := clankerT0.Add(clankerGrabLookback + time.Hour)
	l.NoteGrab("bob", "acme/widget", 5, later)
	l.LinkPR("bob", "acme/widget", 5, "https://github.com/acme/widget/pull/9", later.Add(time.Hour), later.Add(2*time.Hour))
	if got := l.prs[clankerKey("acme/widget", 9)].GrabbedAt; !got.Equal(later) {
		t.Fatalf("grab = %v, want %v", got, later)
	}
	// No recorded grab: the completing task's own assignment is the start.
	l.LinkPR("bob", "acme/widget", 6, "https://github.com/acme/widget/pull/10", clankerT0.Add(time.Hour), clankerT0.Add(2*time.Hour))
	if got := l.prs[clankerKey("acme/widget", 10)].GrabbedAt; !got.Equal(clankerT0.Add(time.Hour)) {
		t.Fatalf("fallback grab = %v", got)
	}
	// A PR linked twice keeps its first record.
	if l.LinkPR("bob", "acme/widget", 6, "https://github.com/acme/widget/pull/10", clankerT0, clankerT0.Add(3*time.Hour)) {
		t.Fatal("relinked")
	}
	if l.LinkPR("bob", "acme/widget", 6, "not a url", clankerT0, clankerT0) {
		t.Fatal("linked a non-PR URL")
	}
}

func TestClankerResolutionTransitions(t *testing.T) {
	cases := []struct {
		from, to string
		ok       bool
	}{
		{clankerPRStateOpen, clankerPRStateMerged, true},
		{clankerPRStateOpen, clankerPRStateClosed, true},
		{clankerPRStateOpen, clankerPRStateAbandoned, true},
		{clankerPRStateClosed, clankerPRStateMerged, true},
		{clankerPRStateMerged, clankerPRStateClosed, false},
		{clankerPRStateMerged, clankerPRStateAbandoned, false},
		{clankerPRStateClosed, clankerPRStateAbandoned, true},
		{clankerPRStateAbandoned, clankerPRStateMerged, false},
		{clankerPRStateOpen, "bogus", false},
	}
	for _, tc := range cases {
		if got := clankerResolutionAllowed(tc.from, tc.to); got != tc.ok {
			t.Errorf("%s -> %s = %v, want %v", tc.from, tc.to, got, tc.ok)
		}
	}
}

func TestClankerLedgerPersistsAndObservesHeads(t *testing.T) {
	path := filepath.Join(t.TempDir(), clankerResolutionFileName)
	l := newClankerLedger(path, clankerT0)
	l.LinkPR("bob", "acme/widget", 5, "https://github.com/acme/widget/pull/9", clankerT0, clankerT0.Add(time.Hour))
	l.ObserveHead("acme/widget", 9, clankerHeadObservation{Head: "a", CIFailed: true, At: clankerT0.Add(2 * time.Hour)})
	if kind := l.ObserveHead("ACME/Widget", 9, clankerHeadObservation{Head: "b", At: clankerT0.Add(3 * time.Hour)}); kind != clankerPushReworkCI {
		t.Fatalf("kind = %q", kind)
	}
	// Untracked PRs are ignored.
	if kind := l.ObserveHead("acme/widget", 99, clankerHeadObservation{Head: "x"}); kind != "" {
		t.Fatalf("untracked PR observed: %q", kind)
	}
	l.HiveBranchUpdated("acme/widget", 9, "b", clankerT0.Add(4*time.Hour))
	l.Resolve("acme/widget", 9, clankerPRStateMerged, clankerT0.Add(5*time.Hour))
	// A resolved PR ignores later heads.
	l.ObserveHead("acme/widget", 9, clankerHeadObservation{Head: "z", At: clankerT0.Add(6 * time.Hour)})

	reloaded := newClankerLedger(path, clankerT0.Add(24*time.Hour))
	rec := reloaded.prs[clankerKey("acme/widget", 9)]
	if rec == nil || rec.ReworkCI != 1 || rec.State != clankerPRStateMerged || rec.Head != "b" || !reloaded.reworkSince.Equal(clankerT0) {
		t.Fatalf("reloaded = %+v since=%v", rec, reloaded.reworkSince)
	}
	rows := reloaded.Rows("BOB", clankerPRRowsMax)
	if len(rows) != 1 || rows[0].MTTRSeconds != int64((5*time.Hour).Seconds()) || rows[0].ReworkCI != 1 || !rows[0].ReworkTracked || rows[0].ResolvedAt == "" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestClankerLedgerBackfill(t *testing.T) {
	now := clankerT0.Add(10 * 24 * time.Hour)
	run := func(user, repo string, issue int, pr string, ts time.Time, dur time.Duration) TaskRunRecord {
		return TaskRunRecord{TS: ts.Format(time.RFC3339), Username: user, Repo: repo, Number: issue, Outcome: outcomeCompleted, PRURL: pr, PRVerified: true, DurationS: dur.Seconds()}
	}
	in := clankerBackfillInput{
		Runs: []TaskRunRecord{
			run("bob", "acme/widget", 5, "https://github.com/acme/widget/pull/9", clankerT0.Add(2*time.Hour), time.Hour),
			run("bob", "acme/widget", 6, "https://github.com/acme/widget/pull/10", clankerT0.Add(2*time.Hour), time.Hour),
			run("bob", "acme/widget", 7, "https://github.com/acme/widget/pull/11", clankerT0.Add(2*time.Hour), time.Hour),
			// A fix-pr run names the PR itself: not a link.
			run("bob", "acme/widget", 9, "https://github.com/acme/widget/pull/9", clankerT0.Add(3*time.Hour), time.Hour),
			// Open and recent: kept open for the live hooks.
			run("bob", "acme/widget", 8, "https://github.com/acme/widget/pull/12", now.Add(-time.Hour), time.Hour),
			// Old and outcome unknown: skipped.
			run("bob", "acme/widget", 4, "https://github.com/acme/widget/pull/3", now.Add(-clankerBackfillWindow-time.Hour), time.Hour),
			// No PR, or failed: skipped.
			{TS: clankerT0.Format(time.RFC3339), Username: "bob", Repo: "acme/widget", Number: 2, Outcome: outcomeFailed},
		},
		Assigns: []AuditEntry{
			{Timestamp: clankerT0.Format(time.RFC3339), User: "bob", Action: "relay_task_assigned", Repo: "acme/widget", Target: 5},
		},
		Merged:    []MergedLedgerEntry{{Repo: "acme/widget", Number: 9, MergedAt: clankerT0.Add(4 * time.Hour)}},
		Closed:    []AuditEntry{{Timestamp: clankerT0.Add(5 * time.Hour).Format(time.RFC3339), Action: github.AuditActionPRClosed, Repo: "widget", Detail: "repo=widget, number=10"}},
		Abandoned: map[string]time.Time{clankerKey("acme/widget", 11): clankerT0.Add(6 * time.Hour)},
		Qualify: func(r string) string {
			if r == "widget" {
				return "acme/widget"
			}
			return r
		},
	}
	l := newClankerLedger("", now)
	if !l.needsBackfill() {
		t.Fatal("fresh ledger should need a backfill")
	}
	if added := l.backfill(in, now); added != 4 {
		t.Fatalf("added = %d, want 4", added)
	}
	if l.needsBackfill() {
		t.Fatal("backfill not marked")
	}
	pr9 := l.prs[clankerKey("acme/widget", 9)]
	if pr9.State != clankerPRStateMerged || !pr9.GrabbedAt.Equal(clankerT0) || pr9.ReworkTracked || !pr9.Backfilled {
		t.Fatalf("pr9 = %+v (grab must be the audit assignment)", pr9)
	}
	if pr10 := l.prs[clankerKey("acme/widget", 10)]; pr10.State != clankerPRStateClosed || !pr10.GrabbedAt.Equal(clankerT0.Add(time.Hour)) {
		t.Fatalf("pr10 = %+v (grab must be the run start)", pr10)
	}
	if pr11 := l.prs[clankerKey("acme/widget", 11)]; pr11.State != clankerPRStateAbandoned {
		t.Fatalf("pr11 = %+v", pr11)
	}
	if pr12 := l.prs[clankerKey("acme/widget", 12)]; pr12 == nil || pr12.State != clankerPRStateOpen {
		t.Fatalf("pr12 = %+v", pr12)
	}
	if _, ok := l.prs[clankerKey("acme/widget", 3)]; ok {
		t.Fatal("old unknown-outcome link backfilled")
	}
	st := l.AllStats(now)["bob"]
	if st.AllTime.N != 1 || st.AllTime.ReworkN != 0 || st.AllTime.Closed != 2 || st.AllTime.MTTRMedianSeconds != int64((4*time.Hour).Seconds()) {
		t.Fatalf("stats = %+v", st.AllTime)
	}
}

func installTestClankerLedger(s *Server, now time.Time) *clankerLedger {
	s.clankerOnce.Do(func() { s.clanker = newClankerLedger("", now) })
	return s.clanker
}

// The leaderboard and contributors APIs carry the stats in their existing
// responses: aggregates on the public leaderboard, per-PR rows only on the
// authenticated contributors list.
func TestClankerStatsAPIShape(t *testing.T) {
	s := newDossierTestServer(t)
	if err := os.MkdirAll(getContributorsDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, profile := range map[string]string{
		"bob":   `{"github_username":"bob","contributor_id":"c-bob","trust_tier":"contributor","total_tasks_completed":3}`,
		"carol": `{"github_username":"carol","contributor_id":"c-carol","trust_tier":"contributor","total_tasks_completed":1}`,
	} {
		if err := os.WriteFile(filepath.Join(getContributorsDir(), name+".json"), []byte(profile), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	l := installTestClankerLedger(s, now.Add(-time.Hour))
	for i, hours := range []int{2, 4, 6} {
		pr := 20 + i
		l.LinkPR("bob", "acme/widget", 100+i, "https://github.com/acme/widget/pull/"+strconv.Itoa(pr), now.Add(-time.Duration(hours+1)*time.Hour), now.Add(-time.Duration(hours)*time.Hour))
		l.Resolve("acme/widget", pr, clankerPRStateMerged, now.Add(-time.Minute))
	}

	w := httptest.NewRecorder()
	s.handleLeaderboardAPI(w, httptest.NewRequest("GET", "/api/leaderboard", nil))
	var lb struct {
		Leaderboard []struct {
			Username     string          `json:"github_username"`
			ClankerStats json.RawMessage `json:"clanker_stats"`
		} `json:"leaderboard"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &lb); err != nil {
		t.Fatal(err)
	}
	seen := map[string]json.RawMessage{}
	for _, row := range lb.Leaderboard {
		seen[row.Username] = row.ClankerStats
	}
	var bob spoke.ClankerStats
	if err := json.Unmarshal(seen["bob"], &bob); err != nil {
		t.Fatalf("bob clanker_stats: %v (%s)", err, w.Body.String())
	}
	if bob.AllTime.N != 3 || !bob.AllTime.LowSample || bob.Last30d.N != 3 || bob.AllTime.MTTRMedianSeconds != int64((5*time.Hour-time.Minute).Seconds()) {
		t.Fatalf("bob stats = %+v", bob)
	}
	if len(seen["carol"]) != 0 {
		t.Fatalf("carol has no resolved PR, got %s", seen["carol"])
	}
	var raw map[string][]map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &raw)
	for _, row := range raw["leaderboard"] {
		if st, ok := row["clanker_stats"].(map[string]any); ok {
			if _, leaked := st["prs"]; leaked {
				t.Fatal("public leaderboard carries per-PR rows")
			}
		}
	}

	w = httptest.NewRecorder()
	s.handleContributorsList(w, httptest.NewRequest("GET", "/api/contributors", nil))
	var list struct {
		ClankerStats map[string]ClankerStatsEntry `json:"clanker_stats"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	entry, ok := list.ClankerStats["bob"]
	if !ok || entry.AllTime.N != 3 || len(entry.PRs) != 3 || entry.PRs[0].State != clankerPRStateMerged || entry.ReworkSince == "" {
		t.Fatalf("contributors clanker_stats = %+v (%s)", list.ClankerStats, w.Body.String())
	}
	if _, ok := list.ClankerStats["carol"]; ok {
		t.Fatal("carol listed without a resolved PR")
	}
}

// The server hooks: the hub's head sink, the merged ledger's new merges,
// the audit log's pr_closed and adoptions all reach the ledger.
func TestClankerLedgerServerHooks(t *testing.T) {
	s := newDossierTestServer(t)
	now := time.Now().UTC()
	l := installTestClankerLedger(s, now)
	h := s.contributeHub
	user := "bob"
	h.noteClankerGrab(user, &WSTaskAssign{Kind: "issue", Repo: "acme/widget", Number: 5}, now.Add(-2*time.Hour))
	// A fix-pr assignment is not a grab.
	h.noteClankerGrab(user, &WSTaskAssign{Kind: taskKindFixPR, Repo: "acme/widget", Number: 6}, now.Add(-2*time.Hour))
	if len(l.grabs) != 1 {
		t.Fatalf("grabs = %v", l.grabs)
	}
	h.noteClankerPRLinked(user, &WSTaskAssign{Kind: "issue", Repo: "acme/widget", Number: 5}, "https://github.com/acme/widget/pull/9", now.Add(-time.Hour))
	h.noteClankerPRLinked(user, &WSTaskAssign{Kind: "issue", Repo: "acme/widget", Number: 7}, "https://github.com/acme/widget/pull/10", now.Add(-time.Hour))
	h.noteClankerPRLinked(user, &WSTaskAssign{Kind: "issue", Repo: "acme/widget", Number: 8}, "https://github.com/acme/widget/pull/11", now.Add(-time.Hour))
	h.ContributorHead(context.Background(), automerge.ContributorHead{Repo: "acme/widget", Number: 9, HeadSHA: "a", ReviewKickback: true, At: now})
	h.HiveBranchUpdated(context.Background(), "acme/widget", 9, "a", now)
	h.ContributorHead(context.Background(), automerge.ContributorHead{Repo: "acme/widget", Number: 9, HeadSHA: "b", At: now.Add(time.Minute)})
	if rec := l.prs[clankerKey("acme/widget", 9)]; rec.ReworkReview != 0 {
		t.Fatalf("hive rebase counted: %+v", rec)
	}
	h.ContributorHead(context.Background(), automerge.ContributorHead{Repo: "acme/widget", Number: 9, HeadSHA: "c", At: now.Add(2 * time.Minute)})
	if rec := l.prs[clankerKey("acme/widget", 9)]; rec.ReworkReview != 1 || !rec.GrabbedAt.Equal(now.Add(-2*time.Hour)) {
		t.Fatalf("rec = %+v", rec)
	}

	s.mergedLedger().Record(MergedLedgerEntry{Repo: "acme/widget", Number: 9, MergedAt: now.Add(time.Hour)}, now.Add(time.Hour))
	s.noteClankerClosedAudit(AuditEntry{Timestamp: now.Format(time.RFC3339), Action: github.AuditActionPRClosed, Repo: "acme/widget", Target: 10})
	h.Abandoned(context.Background(), automerge.ContributorAbandon{Author: user, Repo: "acme/widget", PR: 11, Reason: automerge.AbandonReasonOffline, At: now})
	for pr, want := range map[int]string{9: clankerPRStateMerged, 10: clankerPRStateClosed, 11: clankerPRStateAbandoned} {
		if got := l.prs[clankerKey("acme/widget", pr)].State; got != want {
			t.Errorf("PR %d state = %q, want %q", pr, got, want)
		}
	}
	st := clankerStatsFor(s.clankerStatsByUser(now.Add(2*time.Hour)), "Bob")
	if st == nil || st.AllTime.N != 1 || st.AllTime.Closed != 2 || st.AllTime.ReworkReview != 1 || st.AllTime.MTTRMedianSeconds != int64((3*time.Hour).Seconds()) {
		t.Fatalf("stats = %+v", st)
	}
}

func TestAuditLogPRClosedHook(t *testing.T) {
	a := newAuditLog()
	var got []AuditEntry
	a.SetPRClosedHook(func(e AuditEntry) { got = append(got, e) })
	a.LogRecord("system", github.AuditActionPRClosed, "repo=widget, number=4", "governor", "acme/widget", 4)
	a.LogRecord("system", "something_else", "", "governor", "acme/widget", 5)
	if len(got) != 1 || got[0].Target != 4 {
		t.Fatalf("closed hook saw %+v", got)
	}
}

// A PR whose merge (or adoption) was recorded before the clanker's
// task_complete linked it is settled at link time.
func TestClankerLateLinkResolves(t *testing.T) {
	s := newDossierTestServer(t)
	now := time.Now().UTC()
	l := installTestClankerLedger(s, now)
	s.mergedLedger().Record(MergedLedgerEntry{Repo: "acme/widget", Number: 9, MergedAt: now.Add(-time.Minute)}, now)
	h := s.contributeHub
	h.noteClankerPRLinked("bob", &WSTaskAssign{Kind: "issue", Repo: "acme/widget", Number: 5}, "https://github.com/acme/widget/pull/9", now.Add(-time.Hour))
	if rec := l.prs[clankerKey("acme/widget", 9)]; rec == nil || rec.State != clankerPRStateMerged || !rec.ResolvedAt.Equal(now.Add(-time.Minute)) {
		t.Fatalf("late link not resolved: %+v", rec)
	}
	// Not merged yet: stays open.
	h.noteClankerPRLinked("bob", &WSTaskAssign{Kind: "issue", Repo: "acme/widget", Number: 6}, "https://github.com/acme/widget/pull/10", now.Add(-time.Hour))
	if rec := l.prs[clankerKey("acme/widget", 10)]; rec == nil || rec.State != clankerPRStateOpen {
		t.Fatalf("unmerged link resolved: %+v", rec)
	}
	if _, ok := s.mergedLedger().Entry("acme/widget", 10); ok {
		t.Fatal("Entry found an unmerged PR")
	}
}

// Every hive update-branch reaches the ledger; an unpinned one is taken as
// made against the last head the stage pass saw.
func TestNoteHiveBranchUpdatedUnpinned(t *testing.T) {
	s := newDossierTestServer(t)
	now := time.Now().UTC()
	l := installTestClankerLedger(s, now)
	l.LinkPR("bob", "acme/widget", 5, "https://github.com/acme/widget/pull/9", now.Add(-time.Hour), now)
	l.ObserveHead("acme/widget", 9, clankerHeadObservation{Head: "a", Kickback: true, At: now})
	s.NoteHiveBranchUpdated("acme/widget", 9, "", now.Add(time.Minute))
	if kind := l.ObserveHead("acme/widget", 9, clankerHeadObservation{Head: "b", Kickback: true, At: now.Add(2 * time.Minute)}); kind != clankerPushHiveRebase {
		t.Fatalf("kind = %q", kind)
	}
	if rec := l.prs[clankerKey("acme/widget", 9)]; rec.ReworkReview != 0 {
		t.Fatalf("hive base sync counted as rework: %+v", rec)
	}
	var nilServer *Server
	nilServer.NoteHiveBranchUpdated("acme/widget", 9, "", now)
}

func TestClankerRowsByUser(t *testing.T) {
	l := newClankerLedger("", clankerT0)
	l.LinkPR("Bob", "acme/widget", 5, "https://github.com/acme/widget/pull/9", clankerT0, clankerT0.Add(time.Hour))
	l.LinkPR("bob", "acme/widget", 6, "https://github.com/acme/widget/pull/10", clankerT0, clankerT0.Add(2*time.Hour))
	l.LinkPR("carol", "acme/widget", 7, "https://github.com/acme/widget/pull/11", clankerT0, clankerT0.Add(time.Hour))
	rows := l.RowsByUser(1)
	if len(rows["bob"]) != 1 || rows["bob"][0].PR != 10 || len(rows["carol"]) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	if got := l.Rows("BOB", 0); len(got) != 2 {
		t.Fatalf("Rows = %+v", got)
	}
	var nilLedger *clankerLedger
	if len(nilLedger.RowsByUser(1)) != 0 {
		t.Fatal("nil ledger rows")
	}
}
