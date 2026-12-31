package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/repoweight"
)

func repoWeights(t *testing.T, s *Server) repoweight.Answer {
	t.Helper()
	rec := roleWorkGet(t, s, "/api/producers/repo-weights", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var a repoweight.Answer
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	return a
}

// fullAndFreeRepos puts 60 workable items and 20 others in myorg/full and none in myorg/free, with 24
// merges in each over the last day, so full holds 60 hours of work.
func fullAndFreeRepos(t *testing.T, s *Server) {
	t.Helper()
	const items, merges = 60, 24
	now := time.Now().UTC()
	s.statusMu.Lock()
	s.status = &StatusPayload{Timestamp: now.Format(time.RFC3339), Repos: []FrontendRepo{
		{Name: "full", Full: "myorg/full", Issues: items + 20, ActionableIssues: make([]any, items)},
		{Name: "free", Full: "myorg/free"},
	}}
	s.statusMu.Unlock()
	for n := 1; n <= merges; n++ {
		for _, repo := range []string{"myorg/full", "myorg/free"} {
			s.mergedLedger().Record(MergedLedgerEntry{Repo: repo, Number: n, MergedAt: now.Add(-time.Duration(n) * time.Minute)}, now)
		}
	}
	s.flowHistory().RecordOpened([]flowOpenedIssue{{Repo: "myorg/full", Number: 1000, OpenedAt: now.Add(-time.Minute)}}, now)
}

func TestProducerAllowedIsUntouchedWhileWeightingIsOff(t *testing.T) {
	t.Setenv(envBuzzsawURL, "")
	s := drainRoleWorkServer(t)
	fullAndFreeRepos(t, s)
	if raw := producerAllowedRaw(t, s, "role=quality&repos=myorg/full,myorg/free", "alice"); strings.Contains(raw, "repo_weighting") {
		t.Fatalf("off must add nothing to the answer: %s", raw)
	}
	if a := repoWeights(t, s); a.State != repoweight.StateOff || len(a.Repos) != 2 {
		t.Fatalf("answer = %+v", a)
	}
}

func TestProducerTurnFollowsTheWeights(t *testing.T) {
	t.Setenv(envBuzzsawURL, "")
	s := drainRoleWorkServer(t)
	fullAndFreeRepos(t, s)
	none := 0
	s.deps.Config.Governor.ProducerRepoWeighting.Enabled = true
	s.deps.Config.Governor.ProducerRepoWeighting.HeldWeightPercent = &none

	a := repoWeights(t, s)
	if a.State != repoweight.StateOn || a.IssuesOpened != 1 || a.Repos[0].Repo != "myorg/free" {
		t.Fatalf("answer = %+v", a)
	}
	if full := a.Repos[1]; !full.HeldBack || full.IssuesOpened != 1 || full.OpenIssues != 80 || full.WorkableIssues != 60 || !strings.HasPrefix(full.Reason, "Held back: 60 items in flight") {
		t.Fatalf("full = %+v", full)
	}
	got := producerAllowed(t, s, "role=quality&peek=true&repos=myorg/full,myorg/free", "alice")
	if got.RepoWeighting == nil || strings.Join(got.RepoWeighting.Repos, " ") != "myorg/free" || got.RepoWeighting.FocusOrder[0] != "myorg/free" {
		t.Fatalf("turn = %+v", got.RepoWeighting)
	}
	// dedupe empties the backlog, so it goes everywhere as before.
	if got = producerAllowed(t, s, "role=dedupe&peek=true&repos=myorg/full,myorg/free", "alice"); got.RepoWeighting != nil {
		t.Fatalf("a role that resolves work is not weighted: %+v", got.RepoWeighting)
	}
	// An older worker names no repositories and keeps its own rotation.
	if got = producerAllowed(t, s, "role=quality&peek=true", "alice"); got.RepoWeighting != nil {
		t.Fatalf("no list, no turn: %+v", got.RepoWeighting)
	}
}

func TestProducerRepoWeightingPut(t *testing.T) {
	s, g, _ := flowPanelServer(t)
	const path = "/api/config/governor/producer-repo-weighting"
	put := func(raw string) int { return doPut(s, path, json.RawMessage(raw)).Code }
	c := &g.ProducerRepoWeighting
	if code := put(`{"enabled":true,"held_weight_percent":0,"full_list_roles":["guide"]}`); code != http.StatusOK || !c.Enabled || c.Settings().HeldWeight != 0 || !c.FullListRole("guide") {
		t.Fatalf("status %d, stored %+v", code, *c)
	}
	if code := put(`{"free_hours":2,"held_hours":6}`); code != http.StatusOK || !c.Enabled || c.FreeHours != 2 || c.HeldHours != 6 || c.Settings().HeldWeight != 0 {
		t.Fatalf("an absent key must be left alone: status %d, stored %+v", code, *c)
	}
	for _, bad := range []string{`{"held_hours":1}`, `{"held_weight_percent":101}`, `{"full_list_roles":["x"],"window_hours":-1}`, `[]`} {
		if code := put(bad); code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", bad, code)
		}
	}
	if c.HeldHours != 6 || *c.HeldWeightPercent != 0 || !c.FullListRole("guide") {
		t.Fatalf("a refused write changed the settings: %+v", *c)
	}
	if code := put(`{"enabled":false,"held_weight_percent":null,"full_list_roles":null}`); code != http.StatusOK || c.Enabled || c.Settings().HeldWeight != 0.05 || !c.FullListRole("sec-check") {
		t.Fatalf("null must put the default back: status %d, stored %+v", code, *c)
	}
	if rec := doPutNoRole(s, path, `{"enabled":true}`); rec.Code != http.StatusForbidden || c.Enabled {
		t.Fatalf("a caller who is not the owner got %d", rec.Code)
	}
}

func TestBuzzsawStagesAreReadFromItsPanel(t *testing.T) {
	doc := `{"schema_version":"1","repo":"O/R","since":"2026-12-29T15:00:00Z","until":"2026-12-30T15:00:00Z","computed_at":"2026-12-30T15:01:00Z",
	 "change_ci":{"n":57,"wall_minutes_p50":34},"review_time":{"wait_minutes":{"p50":10,"n":9},"in_review_minutes":{"p50":5,"n":7}}}`
	st := readBuzzsawStages(json.RawMessage(doc), time.Time{})
	if st.repo != "o/r" || st.checks == nil || st.checks.Minutes != 34 || st.checks.Samples != 57 || st.checks.Window != 24*time.Hour || st.checks.AsOf != "2026-12-30T15:01:00Z" {
		t.Fatalf("checks = %+v", st.checks)
	}
	if st.review == nil || st.review.Minutes != 15 || st.review.Samples != 7 {
		t.Fatalf("review = %+v", st.review)
	}
	for _, missing := range []string{"", "not json", `{"repo":"o/r"}`, `{"repo":"o/r","change_ci":{"n":0},"review_time":{"wait_minutes":{"n":1}}}`} {
		if st := readBuzzsawStages(json.RawMessage(missing), time.Time{}); st.checks != nil || st.review != nil {
			t.Errorf("%q gave durations: %+v", missing, st)
		}
	}
}
