package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// restoredBoard is a server that has just restarted and shows the saved board,
// and that board as the page got it.
func restoredBoard(t *testing.T, fx savedBoardFixture) (*Server, StageTrackerResponse) {
	t.Helper()
	listedAt := fx.now.Add(-5 * time.Minute)
	fx.before(t, listedAt, fx.now.Add(-30*time.Second))
	s := fx.server(t)
	s.UpdateStatus(fx.status(listedAt, fx.now.Add(-10*time.Second)))
	return s, fx.show(t, s, s.currentTrackerStatus(), fx.now)
}

// boardRows is each row of resp as the page gets it.
func boardRows(t *testing.T, resp StageTrackerResponse) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, it := range resp.Items {
		raw, err := json.Marshal(it)
		if err != nil {
			t.Fatal(err)
		}
		out[fmt.Sprintf("%s#%d", it.Kind, it.Number)] = string(raw)
	}
	return out
}

func listedIssue(number int, title string, labels []string, at time.Time) github.WebhookItemSnapshot {
	return github.WebhookItemSnapshot{Repo: "acme/console", Number: number, Title: title, State: "open", Labels: labels, UpdatedAt: at, FetchedAt: at}
}

// TestOneUpdateAfterARestartChangesOneRow: the restored board stays on screen
// and a row is replaced when its own data arrives, whichever way it comes. The
// other rows still show what they showed, with their age. Observed 2026-12-29
// on the hivecommons hive (v6): after a restart 101 of 105 rows were empty for
// 17 minutes and then filled within the same minute (hivecommons/hive#28250).
func TestOneUpdateAfterARestartChangesOneRow(t *testing.T) {
	for _, way := range []struct {
		name  string
		apply func(*Server, github.WebhookItemSnapshot) int
	}{
		{"a webhook or a re-read", func(s *Server, snap github.WebhookItemSnapshot) int {
			return s.applyWebhookItemSnapshots([]github.WebhookItemSnapshot{snap})
		}},
		{"its repository's list", func(s *Server, snap github.WebhookItemSnapshot) int {
			return s.ShowListedItems([]github.WebhookItemSnapshot{snap})
		}},
	} {
		t.Run(way.name, func(t *testing.T) {
			fx := newSavedBoardFixture(t)
			s, shown := restoredBoard(t, fx)
			readAt := fx.now.Add(-5 * time.Minute)
			for _, it := range shown.Items {
				if it.Simple.Unread || it.Simple.Checking || it.Simple.RestoredFrom == nil || !it.Simple.RestoredFrom.Equal(readAt) {
					t.Fatalf("%s #%d after the restart = %+v, want its saved state, read at %v", it.Kind, it.Number, *it.Simple, readAt)
				}
			}
			if n := way.apply(s, listedIssue(5, "Claimed and renamed", []string{"stage/020-claimed"}, fx.now)); n == 0 {
				t.Fatal("the update changed nothing")
			}
			got := fx.show(t, s, s.currentTrackerStatus(), fx.now.Add(time.Second))
			before, after := boardRows(t, shown), boardRows(t, got)
			var changed []string
			for key := range before {
				if before[key] != after[key] {
					changed = append(changed, key)
				}
			}
			if !slices.Equal(changed, []string{"issue#5"}) || len(before) != len(after) {
				t.Fatalf("changed rows = %v of %d (now %d), want issue#5 alone", changed, len(before), len(after))
			}
			if it := trackerItem(t, got, "issue", 5); it.Title != "Claimed and renamed" || it.Simple.RestoredFrom != nil || it.Simple.Unread || it.Simple.Checking {
				t.Fatalf("the updated row = %q %+v, want its fresh state", it.Title, *it.Simple)
			}
		})
	}
}

// TestListedItemsOnlyRenewARestoredBoard: a list renews rows it names and no
// more, never over a newer reading, and only until a listing is published.
func TestListedItemsOnlyRenewARestoredBoard(t *testing.T) {
	fx := newSavedBoardFixture(t)
	s, _ := restoredBoard(t, fx)
	labels := []string{"stage/020-claimed"}
	if n := s.applyWebhookItemSnapshots([]github.WebhookItemSnapshot{listedIssue(5, "From the webhook", labels, fx.now)}); n == 0 {
		t.Fatal("the webhook's reading changed nothing")
	}
	other := listedIssue(6, "Elsewhere", labels, fx.now)
	other.Repo = "acme/other"
	closed := listedIssue(6, "Closed", labels, fx.now)
	closed.State = "closed"
	for name, snap := range map[string]github.WebhookItemSnapshot{
		"older than the webhook's reading": listedIssue(5, "Older", labels, fx.now.Add(-time.Minute)),
		"as old as the webhook's reading":  listedIssue(5, "Same", labels, fx.now),
		"not on the board":                 listedIssue(77, "New", labels, fx.now),
		"another repository":               other,
		"closed":                           closed,
	} {
		if n := s.ShowListedItems([]github.WebhookItemSnapshot{snap}); n != 0 {
			t.Errorf("%s: renewed %d rows, want none", name, n)
		}
	}

	// A status built from the restored listing keeps the reading; the listing
	// itself replaces it.
	if n := s.ShowListedItems([]github.WebhookItemSnapshot{listedIssue(6, "From the list", labels, fx.now)}); n != 1 {
		t.Fatalf("renewed %d rows, want 1", n)
	}
	title := func() string {
		return trackerItem(t, fx.show(t, s, s.currentTrackerStatus(), fx.now), "issue", 6).Title
	}
	s.UpdateStatus(fx.status(fx.now.Add(-5*time.Minute), fx.now.Add(-10*time.Second)))
	if got := title(); got != "From the list" {
		t.Fatalf("title after another build of the restored listing = %q", got)
	}
	s.UpdateStatus(fx.status(fx.now, time.Time{}))
	if got := title(); got != "Asks" {
		t.Fatalf("title after the listing = %q, want the listing's own", got)
	}
	if n := s.ShowListedItems([]github.WebhookItemSnapshot{listedIssue(6, "Later", labels, fx.now.Add(time.Minute))}); n != 0 {
		t.Fatalf("renewed %d rows after the first listing, want none", n)
	}
	if (*Server)(nil).ShowListedItems([]github.WebhookItemSnapshot{other}) != 0 {
		t.Fatal("no server renewed a row")
	}
}

// TestSavedRowStaysUntilItsChecksAreRead: a listing does not carry checks, so a
// pull request it names keeps its saved status while nothing on it changed.
func TestSavedRowStaysUntilItsChecksAreRead(t *testing.T) {
	saved := StageTrackerItem{Kind: "pr", Title: "A change", Head: "abc", Labels: []string{"b", "a"}, CIActivity: consistencyActivity("passing")}
	for _, tc := range []struct {
		name string
		edit func(*StageTrackerItem)
		want bool
	}{
		{"nothing changed", nil, true},
		{"its checks were read", func(it *StageTrackerItem) { it.CIActivity = consistencyActivity("running") }, false},
		{"another head", func(it *StageTrackerItem) { it.Head = "def" }, false},
		{"another label", func(it *StageTrackerItem) { it.Labels = []string{"a", "hold"} }, false},
		{"another title", func(it *StageTrackerItem) { it.Title = "Another" }, false},
		{"a draft now", func(it *StageTrackerItem) { it.Modifiers = []string{"draft"} }, false},
		{"a worker is on it", func(it *StageTrackerItem) { it.LiveHolder = &StageTrackerLiveHolder{Login: "sam"} }, false},
		{"an issue", func(it *StageTrackerItem) { it.Kind = "issue" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			live := saved
			live.Labels, live.CIActivity = []string{"a", "b"}, consistencyActivity("unknown")
			if tc.edit != nil {
				tc.edit(&live)
			}
			if got := savedRowKnowsMore(saved, live); got != tc.want {
				t.Fatalf("knows more = %v, want %v", got, tc.want)
			}
		})
	}
	saved.CIActivity = nil
	if live := (StageTrackerItem{Kind: "pr", Title: "A change", Head: "abc", Labels: []string{"a", "b"}}); savedRowKnowsMore(saved, live) {
		t.Fatal("a saved row without checks was kept over a read one")
	}
}

// TestRestoredRowSaysItsAge: the hover names when the row was read, once, and a
// question is left as it is.
func TestRestoredRowSaysItsAge(t *testing.T) {
	at := time.Date(2026, 12, 29, 19, 7, 0, 0, time.UTC)
	facts := []stageTrackerSavedFact{{Kind: freshnessKindCI, At: at.Add(time.Minute)}, {Kind: freshnessKindOpen, At: at}}
	row := stageTrackerSavedRow{Facts: facts, Item: StageTrackerItem{Simple: &StageTrackerSimple{Stage: simpleStageCI, Why: "CI is running."}}}
	const want = "CI is running. Last read before the hive restarted, at 19:07 UTC."
	it := row.restored()
	if it.Simple.Why != want || !it.Simple.RestoredFrom.Equal(at) || !it.fromSavedBoard {
		t.Fatalf("restored = %+v", *it.Simple)
	}
	if again := (stageTrackerSavedRow{Facts: facts, Item: it}).restored(); again.Simple.Why != want {
		t.Fatalf("restored twice = %q", again.Simple.Why)
	}
	row.Item.Simple = &StageTrackerSimple{Stage: simpleStageReview, NeedsDecision: true, Why: "Sign off?"}
	if it = row.restored(); it.Simple.Why != "Sign off?" || it.Simple.RestoredFrom == nil {
		t.Fatalf("a restored question = %+v", *it.Simple)
	}
}

// TestRestartRefreshOrder: the merge queue and rows that wait for a person
// first, then Review, CI and the rest.
func TestRestartRefreshOrder(t *testing.T) {
	row := func(number int, kind, stage string, asks bool) StageTrackerItem {
		return StageTrackerItem{Repo: "acme/api", Number: number, Kind: kind, Simple: &StageTrackerSimple{Stage: stage, NeedsDecision: asks}}
	}
	var b stageTrackerBoardStore
	b.stillUnread([]StageTrackerItem{
		row(1, "issue", simpleStageOpen, false), row(2, "pr", simpleStageCI, false), row(3, "pr", simpleStageReview, false),
		row(4, "pr", simpleStageMerge, false), row(5, "issue", simpleStageActionable, true),
	})
	keys, _ := b.toRead()
	var got []string
	for _, k := range keys {
		got = append(got, fmt.Sprint(k.number))
	}
	if strings.Join(got, " ") != "4 5 3 2 1" {
		t.Fatalf("order = %v, want 4 5 3 2 1", got)
	}
}

// TestAHeldBackReadIsNoTry: the budget guards refused every re-read for the
// first ten minutes, and each refusal used up one of a row's two tries, so no
// row was ever read (hivecommons/hive#28250).
func TestAHeldBackReadIsNoTry(t *testing.T) {
	fx := newSavedBoardFixture(t)
	s := fx.server(t)
	s.UpdateStatus(fx.status(fx.now.Add(-time.Hour), fx.now.Add(-time.Minute)))
	held := true
	s.webhookRefresh = newWebhookTrackerRefresher()
	s.webhookRefresh.fetch = func(_ context.Context, repo string, number int, isPR bool) (github.WebhookItemSnapshot, error) {
		if held {
			return github.WebhookItemSnapshot{}, fmt.Errorf("reading #%d: %w", number, github.ErrRateLimitCaution)
		}
		return github.WebhookItemSnapshot{Repo: repo, Number: number, IsPR: isPR, State: "open", Title: "Read again", FetchedAt: time.Now(), UpdatedAt: time.Now()}, nil
	}
	tried := map[trackerRefreshKey]int{}
	for range restartRefreshTries + 2 {
		s.restartRefreshPass(context.Background(), 1, tried)
	}
	if len(tried) != 0 {
		t.Fatalf("tries after refusals = %v, want none", tried)
	}
	held = false
	s.restartRefreshPass(context.Background(), 1, tried)
	if got := fx.show(t, s, s.currentTrackerStatus(), time.Now().UTC()); trackerItem(t, got, "issue", 5).Title != "Read again" {
		t.Fatal("the row was not read once the guards let it through")
	}
}
