package dashboard

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// alice's own pull requests #9 and #10 refer to issue #5, opened long ago.
func idleDraftHub(t *testing.T, prs ...int) (*ContributeWSHub, *Server, *claims.Ledger, map[int]draftActivity) {
	t.Helper()
	hub, s, l, _ := personClaimHub(t)
	var events []ghpkg.IssueEvent
	for _, n := range prs {
		events = append(events, ghpkg.IssueEvent{Actor: "alice", Event: "cross-referenced", SourcePR: n, SourceRepo: "myorg/repo1", SourceOpen: true, SourceAuthor: "alice", At: time.Now().Add(-5 * time.Hour)})
	}
	personClaimForge(hub, map[int][]ghpkg.IssueEvent{5: events})
	state := map[int]draftActivity{}
	hub.idleDraftHook = func(_ context.Context, _ string, number int, _ string, _ time.Time) (draftActivity, error) {
		a, ok := state[number]
		if !ok {
			return a, errors.New("GitHub is away")
		}
		return a, nil
	}
	return hub, s, l, state
}

// A draft holds its author's claim while they work on it, and for
// governor.claims.idle_draft_release_s after that. Everything else that is open
// holds it as before.
func TestAnIdleDraftStopsHoldingItsIssue(t *testing.T) {
	ago := func(d time.Duration) time.Time { return time.Now().Add(-d) }
	idle, fresh := draftActivity{Draft: true, MovedAt: ago(61 * time.Minute)}, draftActivity{Draft: true, MovedAt: ago(59 * time.Minute)}
	for name, tc := range map[string]struct {
		prs    map[int]draftActivity
		limitS int
		claim  time.Duration
		drafts []int // the drafts it is released for; nil keeps the claim
	}{
		"idle past the limit":            {prs: map[int]draftActivity{9: idle}, drafts: []int{9}},
		"inside the limit":               {prs: map[int]draftActivity{9: fresh}},
		"both idle":                      {prs: map[int]draftActivity{9: idle, 10: idle}, drafts: []int{9, 10}},
		"one still moves":                {prs: map[int]draftActivity{9: idle, 10: fresh}},
		"ready for review":               {prs: map[int]draftActivity{9: {MovedAt: ago(5 * time.Hour)}}},
		"a longer limit":                 {prs: map[int]draftActivity{9: idle}, limitS: 7200},
		"switched off":                   {prs: map[int]draftActivity{9: idle}, limitS: -1},
		"the claim is younger than that": {prs: map[int]draftActivity{9: idle}, claim: 45 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			hub, s, l, state := idleDraftHub(t, func() (n []int) {
				for number := range tc.prs {
					n = append(n, number)
				}
				return n
			}()...)
			for n, a := range tc.prs {
				state[n] = a
			}
			if s.deps.Config == nil {
				s.deps.Config = &config.Config{}
			}
			s.deps.Config.Governor.Claims.IdleDraftReleaseS = tc.limitS
			age := tc.claim
			if age == 0 {
				age = 3 * time.Hour
			}
			personClaim(t, l, 5, age)
			hub.releaseEvidencelessClaims(time.Now())
			if _, held := l.Lookup("myorg/repo1", 5); held != (tc.drafts == nil) {
				t.Fatalf("held = %v, want %v", held, tc.drafts == nil)
			}
			rel, released := l.IdleDraftRelease("myorg/repo1", 5)
			if released != (tc.drafts != nil) || !slices.Equal(rel.Drafts, tc.drafts) {
				t.Fatalf("remembered release = %+v, %v; want drafts %v", rel, released, tc.drafts)
			}
			if released && (rel.Holder != "alice" || rel.Idle != time.Hour) {
				t.Fatalf("remembered release = %+v, want alice's after an hour", rel)
			}
		})
	}
}

func TestADraftThatCannotBeReadKeepsTheClaim(t *testing.T) {
	hub, _, l, _ := idleDraftHub(t, 9)
	personClaim(t, l, 5, 3*time.Hour)
	hub.releaseEvidencelessClaims(time.Now())
	if _, held := l.Lookup("myorg/repo1", 5); !held {
		t.Fatal("released although the draft could not be read")
	}
}

// Only the claimant's own words and pushes are work on a draft: the hive's
// comments and labels on it are not.
func TestDraftWorkSign(t *testing.T) {
	for name, tc := range map[string]struct {
		event ghpkg.IssueEvent
		want  bool
	}{
		"their comment":       {ghpkg.IssueEvent{Event: "commented", Actor: "Alice", Body: "next: tests"}, true},
		"their force push":    {ghpkg.IssueEvent{Event: "head_ref_force_pushed", Actor: "alice"}, true},
		"somebody's comment":  {ghpkg.IssueEvent{Event: "commented", Actor: "bob", Body: "any news?"}, false},
		"the hive, as them":   {ghpkg.IssueEvent{Event: "commented", Actor: "alice", Body: "<!-- hive:status -->"}, false},
		"a label they put on": {ghpkg.IssueEvent{Event: "labeled", Actor: "alice"}, false},
	} {
		if got := draftWorkSign(tc.event, "alice"); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// The next worker is told where to start and what not to touch, and the rows say
// who held the issue.
func TestAReleasedDraftIsNamedToTheWorkerAndOnTheRows(t *testing.T) {
	hub, s, l, state := idleDraftHub(t, 9)
	state[9] = draftActivity{Draft: true, MovedAt: time.Now().Add(-2 * time.Hour)}
	personClaim(t, l, 5, 3*time.Hour)
	hub.releaseEvidencelessClaims(time.Now())
	rel, ok := l.IdleDraftRelease("myorg/repo1", 5)
	if !ok {
		t.Fatal("setup: not released")
	}
	prompt := releasedDraftPromptSection("myorg/repo1", 5, rel)
	for _, want := range []string{"alice held this issue", "git fetch origin pull/9/head", "Never push to the branch of the draft", "closes #5"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt does not say %q: %s", want, prompt)
		}
	}
	s.contributeHub = hub
	rows := func() []StageTrackerItem {
		return []StageTrackerItem{
			{Repo: "myorg/repo1", Number: 5, Kind: "issue", Simple: &StageTrackerSimple{Stage: simpleStageActionable, Outcome: &StageTrackerOutcome{}}},
			{Repo: "myorg/repo1", Number: 9, Kind: "pr", Simple: &StageTrackerSimple{Stage: simpleStagePR, Word: simpleFactDraft, Owed: "It is a draft."}},
			{Repo: "myorg/repo1", Number: 6, Kind: "issue", Simple: &StageTrackerSimple{Stage: simpleStageActionable}},
		}
	}
	const line = "Released from alice: draft #9 had no push or comment for 1h. A worker may start from there."
	items := rows()
	s.stageTrackerSayReleasedDrafts(items)
	if items[0].Simple.Why != line || items[0].Simple.Outcome.Line != line || items[1].Simple.Owed != "It is a draft. "+line || items[2].Simple.Why != "" {
		t.Fatalf("rows say %q, %q, %q", items[0].Simple.Why, items[1].Simple.Owed, items[2].Simple.Why)
	}
	// A worker on it, or alice again: the row says that instead.
	items = rows()
	items[0].Work = &StageTrackerWork{Active: true}
	s.stageTrackerSayReleasedDrafts(items)
	if items[0].Simple.Why != "" {
		t.Fatalf("a row somebody works on says %q", items[0].Simple.Why)
	}
	personClaim(t, l, 5, 0)
	items = rows()
	s.stageTrackerSayReleasedDrafts(items)
	if items[0].Simple.Why != "" {
		t.Fatalf("a row alice claimed again says %q", items[0].Simple.Why)
	}
}

func TestIdleDraftReleaseIsAFeaturesSetting(t *testing.T) {
	s := covApiServer(t)
	put := func(v string) int {
		return doPut(s, "/api/config/governor/features", map[string]any{"claimsIdleDraftRelease": v}).Code
	}
	got := &s.deps.Config.Governor.Claims.IdleDraftReleaseS
	for _, tc := range []struct {
		in   string
		want int
	}{{"90m", 5400}, {"off", -1}, {"", 0}} {
		if code := put(tc.in); code != http.StatusOK || *got != tc.want {
			t.Fatalf("PUT %q: status %d, idle_draft_release_s = %d, want 200 and %d", tc.in, code, *got, tc.want)
		}
	}
	if code := put("1m"); code != http.StatusBadRequest || *got != 0 {
		t.Fatalf("PUT 1m: status %d, idle_draft_release_s = %d, want 400 and no change", code, *got)
	}
}
