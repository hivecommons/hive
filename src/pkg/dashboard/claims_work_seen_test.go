package dashboard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func stubClaimTimeline(t *testing.T, read func(since time.Time) ([]ghpkg.IssueEvent, error)) {
	t.Helper()
	old := claimTimelineRead
	t.Cleanup(func() { claimTimelineRead = old })
	claimTimelineRead = func(_ context.Context, _ *Server, _ string, _ int, since time.Time) ([]ghpkg.IssueEvent, error) {
		return read(since)
	}
}

// Work on the issue keeps the claim, and only inside the last window.
func TestClaimIsKeptByWorkOnTheIssueNotByPresence(t *testing.T) {
	window := config.DefaultClaimNoEvidenceRelease
	t0 := time.Now()
	now := t0.Add(window + time.Minute)
	recent := now.Add(-5 * time.Minute)
	for name, tc := range map[string]struct {
		events []ghpkg.IssueEvent
		err    error
		kept   bool
	}{
		"a progress comment by the holder":  {events: []ghpkg.IssueEvent{{Event: "commented", Actor: "worker", At: recent}}, kept: true},
		"a commit that names the issue":     {events: []ghpkg.IssueEvent{{Event: "referenced", Actor: "worker", At: recent}}, kept: true},
		"somebody else's comment":           {events: []ghpkg.IssueEvent{{Event: "commented", Actor: "bob", At: recent}}},
		"a label by the holder":             {events: []ghpkg.IssueEvent{{Event: "labeled", Actor: "worker", At: recent}}},
		"nothing at all":                    {},
		"a timeline that could not be read": {err: errors.New("503"), kept: true},
		"the holder's comment is long past": {events: []ghpkg.IssueEvent{{Event: "commented", Actor: "worker", At: t0}}},
	} {
		t.Run(name, func(t *testing.T) {
			hub, _, l, _ := evidenceHub(t, 26650, t0, now)
			stubClaimTimeline(t, func(time.Time) ([]ghpkg.IssueEvent, error) { return tc.events, tc.err })
			hub.releaseEvidencelessClaims(now)
			if _, held := l.Lookup("myorg/repo1", 26650); held != tc.kept {
				t.Fatalf("held = %v, want %v", held, tc.kept)
			}
		})
	}
}

// A connected worker that stopped reporting on the task loses it sooner.
func TestSilentWorkerIsReleasedBeforeTheWindow(t *testing.T) {
	t0 := time.Now()
	now := t0.Add(config.ClaimNoHeartbeatRelease + time.Minute)
	stubClaimTimeline(t, func(time.Time) ([]ghpkg.IssueEvent, error) { return nil, nil })
	for name, tc := range map[string]struct {
		heard time.Time
		kept  bool
	}{"reported just now": {now, true}, "silent since it was assigned": {t0, false}, "never recorded": {time.Time{}, true}} {
		t.Run(name, func(t *testing.T) {
			hub, _, l, conn := evidenceHub(t, 26651, t0, now)
			conn.mu.Lock()
			conn.lastLeaseRenew = tc.heard
			conn.mu.Unlock()
			hub.releaseEvidencelessClaims(now)
			if _, held := l.Lookup("myorg/repo1", 26651); held != tc.kept {
				t.Fatalf("held = %v, want %v", held, tc.kept)
			}
		})
	}
}

func TestTwoWorkersWithoutAPullRequestAskTheOwner(t *testing.T) {
	fake := &stallFallbackGH{}
	s, hub, it := issueFindingServer(t, fake)
	const key = "myorg/repo1#7"
	s.UpdateStatus(statusWith(it.Repo, map[string]any{"number": float64(it.Number), "title": "x"}))
	hub.completedMu.Lock()
	hub.idleCompletions[key] = idleCompletionRecord{RecordedAt: time.Now(), Reason: "the test environment is missing"}
	hub.completedMu.Unlock()
	now := time.Now()
	hub.simpleBookVanishedTurn(key, now)
	if hub.simpleIssueSpent(key, now) {
		t.Fatal("one worker is not a loop")
	}
	hub.simpleBookVanishedTurn(key, now)
	s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, now)
	items := []StageTrackerItem{it}
	s.stageTrackerApplyWorkerFindings(items, now)
	row, _ := stageTrackerResolveRow(items[0])
	if len(fake.record()) != 2 || !row.NeedsDecision || !strings.Contains(row.Why, "2 workers in a row left this without a pull request. The last one said: the test environment is missing.") {
		t.Fatalf("writes = %v row = %+v", fake.record(), row)
	}
}

func TestPersonClaimAsksAfterTheWindow(t *testing.T) {
	s := newQueueServer(t, statusWith("acme/repo"))
	now := time.Now()
	row := func(age time.Duration, edit func(*StageTrackerItem)) StageTrackerItem {
		since := now.Add(-age)
		it := StageTrackerItem{Kind: "issue", Repo: "acme/repo", Number: 3, Stage: stagelabels.Claimed.Number(),
			Claimant: &StageTrackerClaimant{Kind: claimantKindPerson, Login: "alice", Since: &since, Source: claimantSourceClaimLedger}}
		if edit != nil {
			edit(&it)
		}
		resp := &StageTrackerResponse{GeneratedAt: now, Items: []StageTrackerItem{it}}
		s.stageTrackerApplyConsistency(resp)
		return resp.Items[0]
	}
	it := row(10*time.Hour, nil)
	got := it.Simple
	if !got.NeedsDecision || got.Why != "alice claimed this 10h ago with no PR. Release it?" || got.Approve != claimActionRelease || !stageTrackerOffersDecision(it.DecisionNeeded) {
		t.Fatalf("row = %+v decision = %+v", got, it.DecisionNeeded)
	}
	for name, quiet := range map[string]StageTrackerItem{
		"inside the window": row(5*time.Minute, nil),
		"with an open pull request": row(10*time.Hour, func(it *StageTrackerItem) {
			it.LinkedPRs = []StageTrackerLinkedPR{{Number: 8, State: "open", Stage: 50}}
		}),
		"a worker's claim": row(10*time.Hour, func(it *StageTrackerItem) { it.Claimant.Kind = claimantKindClanker }),
	} {
		if quiet.Simple.Approve == claimActionRelease {
			t.Errorf("%s: asked %q", name, quiet.Simple.Why)
		}
	}
}

func TestLaneRenewalNeedsWorkOnTheIssue(t *testing.T) {
	s := newQueueServer(t, statusWith("acme/repo", map[string]any{"number": float64(1), "title": "x"}))
	s.deps.Config.Agents = map[string]config.AgentConfig{"scanner": {Role: "scanner", Enabled: true}}
	store := s.clankerLaneClaims()
	start := time.Now()
	clock := start
	store.now = func() time.Time { return clock }
	store.Claim("scanner", "acme/repo", 1, string(clankerLaneIssues), "bob#w1")
	stubClaimTimeline(t, func(time.Time) ([]ghpkg.IssueEvent, error) { return nil, nil })
	if s.releaseQuietLaneClaim(store, "scanner", "acme/repo", 1, "bob#w1") {
		t.Fatal("released inside the window")
	}
	for clock.Before(start.Add(config.DefaultClaimNoEvidenceRelease)) {
		clock = clock.Add(store.claimTTL() / 2)
		store.Renew("scanner", "acme/repo", 1, "bob#w1")
	}
	if !s.releaseQuietLaneClaim(store, "scanner", "acme/repo", 1, "bob#w1") {
		t.Fatal("a renewed claim with no work outlived the window")
	}
	if _, held := store.claimRecord("scanner", "acme/repo", 1); held {
		t.Fatal("the lane claim is still held")
	}
}

// The hive's own agent keeps a claim by working on the issue, not by running.
func TestQuietAgentClaimIsReleased(t *testing.T) {
	for name, tc := range map[string]struct {
		pr   bool
		age  time.Duration
		kept bool
	}{
		"inside the window":          {age: config.DefaultClaimNoEvidenceRelease - time.Minute, kept: true},
		"past it with no work":       {age: config.DefaultClaimNoEvidenceRelease + time.Minute},
		"past it, with pull request": {pr: true, age: config.DefaultClaimNoEvidenceRelease + time.Minute, kept: true},
	} {
		t.Run(name, func(t *testing.T) {
			hub, _, l := claimsHub(t)
			l.MarkListed("myorg/repo1", 5, "scanner")
			if _, started, err := l.ClaimOnStart("myorg/repo1", 5, "scanner", tc.pr); err != nil || !started {
				t.Fatalf("start = %v, %v", started, err)
			}
			hub.releaseEvidencelessClaims(time.Now().Add(tc.age))
			if _, held := l.Lookup("myorg/repo1", 5); held != tc.kept {
				t.Fatalf("held = %v, want %v", held, tc.kept)
			}
		})
	}
}

// Released by hand, a person's claim must not come back from the assignment
// that is still on the issue.
func TestReleasingAPersonsClaimIsRemembered(t *testing.T) {
	_, s, l := claimsHub(t)
	assigned := time.Now().Add(-10 * time.Hour)
	if _, err := l.Claim(claims.Request{Repo: "o/r", Issue: 26270, Holder: "andy", Kind: claims.KindHuman}); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodDelete, "/api/claims/o/r/26270", strings.NewReader(`{"force":true}`))
	r.SetPathValue("owner", "o")
	r.SetPathValue("repo", "r")
	r.SetPathValue("number", "26270")
	r.Header.Set("X-Hive-User", "andy")
	w := httptest.NewRecorder()
	s.handleClaimRelease(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"released":true`) {
		t.Fatalf("release = %d %s", w.Code, w.Body.String())
	}
	if !l.HandedBackSince("o/r", 26270, "andy", assigned) {
		t.Fatal("the old assignment would claim the issue again")
	}
}

func TestActionableRowNeitherOfferedNorAskingIsCounted(t *testing.T) {
	row := func(w *StageTrackerWithheld) StageTrackerItem {
		return StageTrackerItem{Kind: "issue", Repo: "o/r", Number: 1, Stage: stagelabels.Actionable.Number(), Withheld: w}
	}
	for name, tc := range map[string]struct {
		it   StageTrackerItem
		want int
	}{
		"on offer":         {row(nil), 0},
		"withheld, silent": {row(&StageTrackerWithheld{Reason: withheldReasonInFlight}), 1},
	} {
		resp := &StageTrackerResponse{Items: []StageTrackerItem{tc.it}}
		(&Server{}).stageTrackerApplyConsistency(resp)
		if got := resp.Consistency.ByRule[conflictRuleActionableIdle]; got != tc.want {
			t.Errorf("%s: counted %d, want %d", name, got, tc.want)
		}
	}
}

// The lane and the row read one answer: an issue the lane withholds for a label
// asks on its row, and one it offers does not.
func TestLaneAndRowAgreeOnAnActionableIssue(t *testing.T) {
	for name, tc := range map[string]struct {
		labels []any
		reason string
	}{
		"on offer":            {nil, ""},
		"partially addressed": {[]any{ghpkg.PartiallyAddressedLabel}, withheldReasonPartiallyAddressed},
		"standing tracker":    {[]any{"meta-tracker"}, withheldReasonMetaTracker},
	} {
		t.Run(name, func(t *testing.T) {
			s := newQueueServer(t, statusWith("acme/repo", map[string]any{"number": float64(1), "title": "x", "labels": tc.labels}))
			_, withheld, _ := s.clankerIssueLaneItems("scanner")
			lane := ""
			for _, w := range withheld {
				if w.Reason != withheldReasonRoleMismatch {
					lane = w.Reason
				}
			}
			resp := &StageTrackerResponse{Items: []StageTrackerItem{{Kind: "issue", Repo: "acme/repo", Number: 1, Stage: stagelabels.Actionable.Number()}}}
			s.stageTrackerApplyWithheld(resp.Items, s.status, func(r string) string { return r })
			s.stageTrackerApplyConsistency(resp)
			row, reason := resp.Items[0], ""
			if row.Withheld != nil {
				reason = row.Withheld.Reason
			}
			if lane != tc.reason || reason != tc.reason || row.Simple.NeedsDecision != (tc.reason != "") {
				t.Fatalf("lane = %q row = %q asks = %v, want %q", lane, reason, row.Simple.NeedsDecision, tc.reason)
			}
			if n := resp.Consistency.ByRule[conflictRuleActionableIdle]; n != 0 {
				t.Fatalf("counted %d idle rows", n)
			}
		})
	}
}

// An agent posts under the hive's own login, so its commits keep the claim and
// the hive's comments do not.
func TestAgentClaimIsKeptByItsCommitsNotTheHivesComments(t *testing.T) {
	const bot = "hive-test[bot]"
	for event, kept := range map[string]bool{"referenced": true, "commented": false, "cross-referenced": false} {
		t.Run(event, func(t *testing.T) {
			hub, s, l := claimsHub(t)
			s.deps.GHClient = ghpkg.NewClientForTest("http://127.0.0.1:1", "myorg", []string{"repo1"}, s.logger)
			s.deps.GHClient.SetAppBotLogin(bot)
			now := time.Now().Add(config.DefaultClaimNoEvidenceRelease + time.Minute)
			stubClaimTimeline(t, func(time.Time) ([]ghpkg.IssueEvent, error) {
				return []ghpkg.IssueEvent{{Actor: bot, Event: event, At: now.Add(-time.Minute)}}, nil
			})
			l.MarkListed("myorg/repo1", 5, "scanner")
			if _, started, err := l.ClaimOnStart("myorg/repo1", 5, "scanner", false); err != nil || !started {
				t.Fatalf("start = %v, %v", started, err)
			}
			hub.releaseEvidencelessClaims(now)
			if _, held := l.Lookup("myorg/repo1", 5); held != kept {
				t.Fatalf("held = %v, want %v", held, kept)
			}
		})
	}
}

// One quiet worker is one turn, through the real release paths: the owner is
// told two workers left an issue only when two did.
func TestOneQuietWorkerIsOneTurn(t *testing.T) {
	stubClaimTimeline(t, func(time.Time) ([]ghpkg.IssueEvent, error) { return nil, nil })
	window := config.DefaultClaimNoEvidenceRelease
	count := func(s *Server, repo string, n int) int {
		rec, _ := s.contributeHub.stageStoreOrShared().Get(stagelabels.Key(repo, n))
		return rec.ReworkRequeue.Count
	}
	t.Run("relay", func(t *testing.T) {
		t0 := time.Now()
		now := t0.Add(window + time.Minute)
		hub, s, _, _ := evidenceHub(t, 24491, t0, now)
		simpleMode(s, true)
		hub.stageStore = stagelabels.NewStore("", nil)
		s.stageStore = hub.stageStore
		hub.stageStore.Observe(stagelabels.Key("myorg/repo1", 24491), stagelabels.Claimed, "")
		setStatusIssues(s, intgIssue(24491, "x", "someone", nil))
		if n := hub.releaseEvidencelessClaims(now); n != 1 {
			t.Fatalf("released %d claims, want 1", n)
		}
		if n := count(s, "myorg/repo1", 24491); n != 1 {
			t.Fatalf("one worker counted as %d turns", n)
		}
	})
	t.Run("lane worker", func(t *testing.T) {
		s := newQueueServer(t, statusWith("acme/repo", map[string]any{"number": float64(1), "title": "x"}))
		simpleMode(s, true)
		s.deps.Config.Agents = map[string]config.AgentConfig{"scanner": {Role: "scanner", Enabled: true}}
		s.stageStore = stagelabels.NewStore("", nil)
		s.contributeHub.stageStore = s.stageStore
		s.stageStore.Observe(stagelabels.Key("acme/repo", 1), stagelabels.Actionable, "")
		store := s.clankerLaneClaims()
		clock := time.Now()
		store.now = func() time.Time { return clock }
		store.Claim("scanner", "acme/repo", 1, string(clankerLaneIssues), "bob#w1")
		s.simpleLaneClaimed(context.Background(), "acme/repo", 1, clock)
		for end := clock.Add(window); clock.Before(end); clock = clock.Add(store.claimTTL() / 2) {
			store.Renew("scanner", "acme/repo", 1, "bob#w1")
		}
		if !s.releaseQuietLaneClaim(store, "scanner", "acme/repo", 1, "bob#w1") {
			t.Fatal("the quiet claim was kept")
		}
		if n := count(s, "acme/repo", 1); n != 1 {
			t.Fatalf("one worker counted as %d turns", n)
		}
	})
}
