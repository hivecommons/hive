package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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

// A draft in another repository, and one that only links an issue this one is
// blocked on, are judged by the same limit. They used to keep the claim for as
// long as they were open (hivecommons/hive#28256).
func TestAnIdleDraftElsewhereStopsHoldingTheIssue(t *testing.T) {
	ago := func(d time.Duration) time.Time { return time.Now().Add(-d) }
	link := func(repo string, number int) ghpkg.IssueEvent {
		return ghpkg.IssueEvent{Actor: "alice", Event: "cross-referenced", SourcePR: number, SourceRepo: repo, SourceOpen: true, SourceAuthor: "alice", At: ago(5 * time.Hour)}
	}
	blockedOn := ghpkg.IssueEvent{Actor: "hive-test[bot]", Event: "commented", At: ago(5 * time.Hour), Body: "<!-- hive:blocked-on issue=myorg/repo1#23 -->"}
	idle, fresh := draftActivity{Draft: true, MovedAt: ago(61 * time.Minute)}, draftActivity{Draft: true, MovedAt: ago(59 * time.Minute)}
	for name, tc := range map[string]struct {
		issue, blocker []ghpkg.IssueEvent
		state          map[string]draftActivity
		limitS         int
		held           bool
		drafts         []int
	}{
		"another repository, idle":         {issue: []ghpkg.IssueEvent{link("myorg/docs", 9)}, state: map[string]draftActivity{"myorg/docs#9": idle}},
		"another repository, moving":       {issue: []ghpkg.IssueEvent{link("myorg/docs", 9)}, state: map[string]draftActivity{"myorg/docs#9": fresh}, held: true},
		"another repository, ready":        {issue: []ghpkg.IssueEvent{link("myorg/docs", 9)}, state: map[string]draftActivity{"myorg/docs#9": {}}, held: true},
		"another repository, unreadable":   {issue: []ghpkg.IssueEvent{link("myorg/docs", 9)}, held: true},
		"another repository, switched off": {issue: []ghpkg.IssueEvent{link("myorg/docs", 9)}, state: map[string]draftActivity{"myorg/docs#9": idle}, limitS: -1, held: true},
		"the same number in both":          {issue: []ghpkg.IssueEvent{link("myorg/docs", 9), link("myorg/repo1", 9)}, state: map[string]draftActivity{"myorg/docs#9": fresh, "myorg/repo1#9": idle}, held: true},
		"the blocking issue, idle":         {issue: []ghpkg.IssueEvent{blockedOn}, blocker: []ghpkg.IssueEvent{link("myorg/repo1", 9)}, state: map[string]draftActivity{"myorg/repo1#9": idle}},
		"the blocking issue, moving":       {issue: []ghpkg.IssueEvent{blockedOn}, blocker: []ghpkg.IssueEvent{link("myorg/repo1", 9)}, state: map[string]draftActivity{"myorg/repo1#9": fresh}, held: true},
		"the blocking issue, switched off": {issue: []ghpkg.IssueEvent{blockedOn}, blocker: []ghpkg.IssueEvent{link("myorg/repo1", 9)}, state: map[string]draftActivity{"myorg/repo1#9": idle}, limitS: -1, held: true},
		"one of each, both idle":           {issue: []ghpkg.IssueEvent{blockedOn, link("myorg/repo1", 10)}, blocker: []ghpkg.IssueEvent{link("myorg/repo1", 9)}, state: map[string]draftActivity{"myorg/repo1#9": idle, "myorg/repo1#10": idle}, drafts: []int{10}},
	} {
		t.Run(name, func(t *testing.T) {
			hub, s, l, _ := personClaimHub(t)
			personClaimForge(hub, map[int][]ghpkg.IssueEvent{5: tc.issue, 23: tc.blocker})
			hub.idleDraftHook = func(_ context.Context, repo string, number int, _ string, _ time.Time) (draftActivity, error) {
				a, ok := tc.state[fmt.Sprintf("%s#%d", repo, number)]
				if !ok {
					return a, errors.New("GitHub is away")
				}
				return a, nil
			}
			if s.deps.Config == nil {
				s.deps.Config = &config.Config{}
			}
			s.deps.Config.Governor.Claims.IdleDraftReleaseS = tc.limitS
			personClaim(t, l, 5, 3*time.Hour)
			hub.releaseEvidencelessClaims(time.Now())
			if _, held := l.Lookup("myorg/repo1", 5); held != tc.held {
				t.Fatalf("held = %v, want %v", held, tc.held)
			}
			// Only a draft for the issue itself is handed to the next worker.
			if rel, _ := l.IdleDraftRelease("myorg/repo1", 5); !slices.Equal(rel.Drafts, tc.drafts) {
				t.Fatalf("drafts to start from = %v, want %v", rel.Drafts, tc.drafts)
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

// A draft the ledger records for the issue is judged only when the issue's
// timeline shows it. One it does not show keeps the claim: released unnamed, the
// next worker's `gh pr create` would be refused for it.
func TestARecordedDraftIsJudgedOrKeepsTheClaim(t *testing.T) {
	for name, tc := range map[string]struct {
		onTimeline []int
		held       bool
	}{
		"shown and idle": {onTimeline: []int{9}},
		"not shown":      {held: true},
	} {
		t.Run(name, func(t *testing.T) {
			hub, s, l, state := idleDraftHub(t, tc.onTimeline...)
			state[9] = draftActivity{Draft: true, MovedAt: time.Now().Add(-2 * time.Hour)}
			s.deps.IssueClaimed = func(string, int) (ghpkg.IssueClaim, bool) {
				return ghpkg.IssueClaim{Repo: "myorg/repo1", PRNumber: 9, PRAuthor: "alice", ExternalAuthor: true, NeverMerges: true}, true
			}
			personClaim(t, l, 5, 3*time.Hour)
			hub.releaseEvidencelessClaims(time.Now())
			if _, held := l.Lookup("myorg/repo1", 5); held != tc.held {
				t.Fatalf("held = %v, want %v", held, tc.held)
			}
		})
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

// releasedFromDraft makes the ledger of s remember that alice's claim on
// myorg/repo1#issue ended for her idle draft.
func releasedFromDraft(t *testing.T, s *Server, issue, draft int) {
	t.Helper()
	if s.deps.IssueClaims == nil {
		l, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
		if err != nil {
			t.Fatal(err)
		}
		s.deps.IssueClaims = l
	}
	ended := claims.Claim{Repo: "myorg/repo1", Issue: issue, Holder: "alice", Kind: claims.KindHuman}
	s.deps.IssueClaims.NoteHandedBack(ended)
	s.deps.IssueClaims.NoteIdleDrafts(ended, []int{draft}, time.Hour)
}

// The prompt promises that `gh pr create` is not refused for the draft. The
// worker's cover check keeps that promise from released_drafts, so a hand-out
// carries both or neither (bin/gh-wrapper.test.sh and
// bin/scanner-worker.test.sh hold the other half).
func TestAReleasedDraftGoesOutWithTheTask(t *testing.T) {
	const promise = "'gh pr create' is not refused for that draft"
	for _, released := range []bool{true, false} {
		t.Run(fmt.Sprintf("released=%v", released), func(t *testing.T) { // each has a claim store of its own
			facts := unfinishedDraftTestFacts(time.Now().Add(-2 * time.Hour))
			facts.Body = "alice's own draft"
			hub, _ := unfinishedDraftTestHub(t, facts)
			if released {
				releasedFromDraft(t, hub.server, 101, 202)
			}
			msg := hub.selectTask(unfinishedDraftTestRelay("myorg", "c-released"))
			if got := unfinishedDraftTestType(msg); got != "task_assign" {
				t.Fatalf("released=%v: got %s, want task_assign", released, got)
			}
			data, err := json.Marshal(msg)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(msg.Prompt, promise) != released || strings.Contains(string(data), `"released_drafts":[202]`) != released {
				t.Errorf("relay task, released=%v: promise in the prompt %v, released_drafts %v", released, strings.Contains(msg.Prompt, promise), msg.ReleasedDrafts)
			}

			s := roleWorkTestServer(t, map[string]any{"number": float64(1), "title": "ordinary bug", "author": "bob", "url": "https://x/1",
				"labels": []any{"stage/010-actionable"}})
			if released {
				releasedFromDraft(t, s, 1, 9)
			}
			rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice", map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1, "instance": "farm-1"})
			var claim struct {
				Status string `json:"status"`
				Drafts []int  `json:"released_drafts"`
				Note   string `json:"released_drafts_note"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &claim); err != nil || claim.Status != "claimed" {
				t.Fatalf("lane claim: %d %s (%v)", rec.Code, rec.Body.String(), err)
			}
			if slices.Equal(claim.Drafts, []int{9}) != released || strings.Contains(claim.Note, promise) != released {
				t.Errorf("lane claim, released=%v: drafts %v, note %q", released, claim.Drafts, claim.Note)
			}
		})
	}
}

// What moves a draft, as GitHub answers it: its newest commit or the claimant's
// own words, not the hive's comment that bumped it.
func TestReadDraftActivity(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	since, opened := now.Add(-time.Hour), now.Add(-5*time.Hour)
	at := func(ago time.Duration) string { return now.Add(-ago).Format(time.RFC3339) }
	for name, tc := range map[string]struct {
		draft            bool
		updated, commit  time.Duration
		commenter, words string
		status           int
		want             time.Time
	}{
		"nothing happened on it":       {draft: true, updated: 3 * time.Hour, want: opened},
		"a push":                       {draft: true, updated: time.Minute, commit: 20 * time.Minute, want: now.Add(-20 * time.Minute)},
		"their comment":                {draft: true, updated: time.Minute, commit: 4 * time.Hour, commenter: "alice", words: "still on it", want: now.Add(-10 * time.Minute)},
		"only the hive wrote on it":    {draft: true, updated: time.Minute, commit: 4 * time.Hour, commenter: "alice", words: "<!-- hive:status -->", want: now.Add(-4 * time.Hour)},
		"only somebody else commented": {draft: true, updated: time.Minute, commit: 4 * time.Hour, commenter: "bob", words: "any news?", want: now.Add(-4 * time.Hour)},
		"it is ready for review":       {updated: time.Minute, want: opened},
		"its commit could not be read": {draft: true, updated: time.Minute, status: http.StatusInternalServerError},
	} {
		t.Run(name, func(t *testing.T) {
			hub, s, _, _ := personClaimHub(t)
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/repos/myorg/repo1/pulls/9":
					fmt.Fprintf(w, `{"number":9,"state":"open","draft":%v,"created_at":%q,"updated_at":%q,"head":{"sha":"abc"}}`, tc.draft, opened.Format(time.RFC3339), at(tc.updated))
				case "/repos/myorg/repo1/commits/abc":
					if tc.status != 0 {
						w.WriteHeader(tc.status)
						return
					}
					fmt.Fprintf(w, `{"sha":"abc","commit":{"committer":{"date":%q}}}`, at(tc.commit))
				case "/repos/myorg/repo1/issues/9/timeline":
					fmt.Fprintf(w, `[{"event":"commented","created_at":%q,"user":{"login":%q},"actor":{"login":%q},"body":%q}]`, at(10*time.Minute), tc.commenter, tc.commenter, tc.words)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(api.Close)
			s.deps.GHClient = ghpkg.NewClientForTest(api.URL, "myorg", []string{"repo1"}, s.logger)
			got, err := hub.readDraftActivity(context.Background(), "myorg/repo1", 9, "alice", since)
			if (err != nil) != (tc.status != 0) {
				t.Fatalf("error = %v", err)
			}
			if err == nil && (got.Draft != tc.draft || !got.MovedAt.Equal(tc.want)) {
				t.Fatalf("read %+v, want draft %v moved at %v", got, tc.draft, tc.want)
			}
		})
	}
}
