package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#23606: Fleet work lists the hive's own agents while each
// holds an issue or PR, as public-safe rows beside the contributor rows.

const fleetHivePrivate = "PRIVATE-PANE-PROMPT-ghs_secrettoken"

func fleetHiveStatus(now time.Time) *StatusPayload {
	at := now.Add(-5 * time.Minute).UTC().Format(time.RFC3339)
	busy := now.Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	private := func(a FrontendAgent) FrontendAgent {
		a.LiveSummary, a.DetailSummary, a.LastError = fleetHivePrivate, fleetHivePrivate, fleetHivePrivate
		a.StructuredStatus, a.StatusEvidence, a.LoginURL = fleetHivePrivate, fleetHivePrivate, fleetHivePrivate
		a.LastKick = fleetHivePrivate
		return a
	}
	return &StatusPayload{
		Repos: []FrontendRepo{{Name: "hive", Full: "hivecommons/hive"}},
		Agents: []FrontendAgent{
			// Fixing an adopted PR (074), found from its current round.
			private(FrontendAgent{Name: "scanner", DisplayName: "Scanner", Role: "scanner", Busy: "working",
				CLI: "claude", Model: "opus", BusySince: busy,
				LastAction: &FrontendAgentLastAction{Repo: "hive", Number: 23570, Action: "agent_comment_created", At: at, Current: true}}),
			// Reviewing a PR the planner dispatched to it.
			private(FrontendAgent{Name: "reviewer-1", Role: "reviewer", Busy: "working", CLI: "codex", Model: "gpt"}),
			// Idle: holds nothing.
			private(FrontendAgent{Name: "idle-agent", Role: "scanner", Busy: "idle",
				LastAction: &FrontendAgentLastAction{Repo: "hive", Number: 1, Action: "agent_pr_created", At: at, Current: true}}),
			// Sweeping: a working strategist that touched an issue this round.
			private(FrontendAgent{Name: "strategist", Role: "strategist", Busy: "working",
				LastAction: &FrontendAgentLastAction{Repo: "hive", Number: 2, Action: "agent_comment_created", At: at, Current: true}}),
			// Working, but its last item is from an earlier round.
			private(FrontendAgent{Name: "worker", Role: "worker", Busy: "working",
				LastAction: &FrontendAgentLastAction{Repo: "hive", Number: 3, Action: "agent_pr_created", At: at, Current: false}}),
			// Paused mid-round.
			private(FrontendAgent{Name: "paused", Role: "scanner", Busy: "working", Paused: true,
				LastAction: &FrontendAgentLastAction{Repo: "hive", Number: 4, Action: "agent_issue_claimed", At: at, Current: true}}),
		},
	}
}

func fleetHiveDispatch(now time.Time) review.DispatchState {
	return review.DispatchState{
		Pending: []review.PendingReview{
			{Repo: "hivecommons/hive", Number: 23600, Agent: "reviewer-1", ReviewModel: "gpt-5", Dispatched: now.Add(-2 * time.Minute)},
			// Dispatched to an agent that is not running: no row.
			{Repo: "hivecommons/hive", Number: 23601, Agent: "idle-agent", Dispatched: now},
		},
	}
}

func fleetHiveStages(repo string, number int) stagelabels.Stage {
	if strings.EqualFold(repo, "hivecommons/hive") && number == 23570 {
		return stagelabels.AdoptedByHive
	}
	return stagelabels.None
}

func TestFleetHiveWorkIncludesOnlyItemHoldingAgents(t *testing.T) {
	now := time.Now()
	rows := fleetHiveWork(fleetHiveStatus(now), fleetHiveDispatch(now), fleetHiveStages)
	if len(rows) != 2 {
		t.Fatalf("want 2 hive rows (fixer + reviewer), got %d: %+v", len(rows), rows)
	}
	fix, rev := rows[0], rows[1]
	if fix.Who != FleetWhoHive || fix.AgentName != "Scanner" || fix.AgentRole != "scanner" ||
		fix.Repo != "hivecommons/hive" || fix.Number != 23570 || fix.Activity != FleetActivityFixing ||
		fix.WorkKind != FleetWorkKindRework || fix.CLIBackend != "claude" || fix.Model != "opus" ||
		fix.Status != "in-progress" || fix.URL != "https://github.com/hivecommons/hive/issues/23570" {
		t.Errorf("fixer row: %+v", fix)
	}
	if fix.StartedAt != now.Add(-10*time.Minute).UTC().Format(time.RFC3339) {
		t.Errorf("fixer started_at = %q, want busySince", fix.StartedAt)
	}
	if rev.Who != FleetWhoHive || rev.AgentName != "reviewer-1" || rev.Number != 23600 ||
		rev.Activity != FleetActivityReviewing || rev.Model != "gpt-5" || rev.StartedAt == "" || rev.WorkKind != "" {
		t.Errorf("reviewer row: %+v", rev)
	}
	for _, r := range rows {
		switch r.Number {
		case 1, 2, 3, 4, 23601:
			t.Errorf("idle, sweeping, stale or paused agent got a row: %+v", r)
		}
		if r.PromptPreview != "" || len(r.Labels) > 0 || r.GitHubUsername != "" || r.ContributorID != "" {
			t.Errorf("hive row carries contributor-only fields: %+v", r)
		}
	}
}

// hivecommons/hive#25451: a fix the planner dispatched hours ago stayed on
// Fleet work as "fixing PR" while the agent worked on something else.
func TestFleetHiveWorkHidesStaleFixDispatch(t *testing.T) {
	now := time.Now()
	ds := review.DispatchState{Fixes: []review.PendingFix{
		{Repo: "hivecommons/hive", Number: 25382, Agent: "scanner", HeadSHA: "fresh", Dispatched: now.Add(-30 * time.Minute)},
		{Repo: "hivecommons/hive", Number: 25338, Agent: "scanner", HeadSHA: "old", Dispatched: now.Add(-11 * time.Hour)},
		{Repo: "hivecommons/hive", Number: 25339, Agent: "scanner", HeadSHA: "old2", Dispatched: now.Add(-4 * time.Hour)},
		{Repo: "hivecommons/hive", Number: 25340, Agent: "scanner", HeadSHA: "nodate"},
		{Repo: "hivecommons/hive", Number: 25341, Agent: "scanner", HeadSHA: "future", Dispatched: now.Add(time.Hour)},
	}}
	rows := fleetHiveWork(fleetHiveStatus(now), ds, fleetHiveStages)
	var fresh *FleetWorkItem
	for i := range rows {
		switch rows[i].Number {
		case 25382:
			fresh = &rows[i]
		case 25338, 25339, 25340, 25341:
			t.Errorf("stale, undated or future fix dispatch got a row: %+v", rows[i])
		}
	}
	if fresh == nil {
		t.Fatalf("fresh fix dispatch #25382 has no row: %+v", rows)
	}
	if fresh.Activity != FleetActivityRework || fresh.WorkKind != FleetWorkKindRework ||
		fresh.StartedAt != now.Add(-30*time.Minute).UTC().Format(time.RFC3339) {
		t.Errorf("fresh fix row: %+v", *fresh)
	}
}

// A fix whose commit was already pushed stayed on Fleet work as "fixing PR"
// for up to two hours, so one busy scanner showed five PRs at once.
func TestFleetHiveWorkHidesPushedFixDispatch(t *testing.T) {
	now := time.Now()
	orig := fleetHiveDispatchState
	fleetHiveDispatchState = func() (review.DispatchState, error) {
		return review.DispatchState{Fixes: []review.PendingFix{
			{Repo: "hivecommons/hive", Number: 25458, Agent: "scanner", HeadSHA: "before", Dispatched: now.Add(-70 * time.Minute)},
			{Repo: "hivecommons/hive", Number: 25461, Agent: "scanner", HeadSHA: "before", Dispatched: now.Add(-65 * time.Minute)},
			{Repo: "hivecommons/hive", Number: 25464, Agent: "scanner", HeadSHA: "same", Dispatched: now.Add(-61 * time.Minute)},
			{Repo: "hivecommons/hive", Number: 25465, Agent: "scanner", HeadSHA: "unseen", Dispatched: now.Add(-41 * time.Minute)},
			{Repo: "hivecommons/hive", Number: 25382, Agent: "scanner", HeadSHA: "before", Dispatched: now.Add(-50 * time.Minute)},
			{Repo: "hivecommons/hive", Number: 25382, Agent: "scanner", HeadSHA: "after", Dispatched: now.Add(-13 * time.Minute)},
		}}, nil
	}
	t.Cleanup(func() { fleetHiveDispatchState = orig })

	s := covApiServer(t)
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		PRs: ghpkg.PRResult{Items: []ghpkg.PullRequest{
			{Repo: "hive", Number: 25458, HeadSHA: "after"},
			{Repo: "hivecommons/hive", Number: 25464, HeadSHA: "SAME"},
			{Repo: "hivecommons/hive", Number: 25382, HeadSHA: "after"},
		}},
		Hold: ghpkg.HoldResult{Items: []ghpkg.HoldItem{
			{Repo: "hivecommons/hive", Number: 25461, Type: "pr", HeadSHA: "after"},
		}},
	}}
	s.statusMu.Lock()
	s.status = fleetHiveStatus(now)
	s.statusMu.Unlock()

	got := map[int]string{}
	for _, row := range s.hiveFleetWork(nil) {
		if row.Activity == FleetActivityRework {
			got[row.Number] = row.StartedAt
		}
	}
	want := map[int]string{
		25464: now.Add(-61 * time.Minute).UTC().Format(time.RFC3339), // head unchanged: still being fixed
		25465: now.Add(-41 * time.Minute).UTC().Format(time.RFC3339), // head not in the snapshot: keep the row
		25382: now.Add(-13 * time.Minute).UTC().Format(time.RFC3339), // fixed, then sent out again on the new head
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fix rows = %v, want %v (pushed fixes #25458 and #25461 must have no row)", got, want)
	}
}

func TestFleetHiveActivity(t *testing.T) {
	cases := []struct {
		role, action string
		stage        stagelabels.Stage
		want         string
	}{
		{"scanner", "agent_comment_created", stagelabels.None, FleetActivityFixing},
		{"scanner", "agent_pr_created", stagelabels.Fixing, FleetActivityRework},
		{"ci-maintainer", "agent_comment_created", stagelabels.None, FleetActivityCIRepair},
		{"worker", "agent_pr_reviewed", stagelabels.None, FleetActivityReviewing},
		{"reviewer", "agent_comment_created", stagelabels.None, FleetActivityReviewing},
	}
	for _, c := range cases {
		if got := fleetHiveActivity(c.role, c.action, c.stage); got != c.want {
			t.Errorf("fleetHiveActivity(%q,%q,%v) = %q, want %q", c.role, c.action, c.stage, got, c.want)
		}
	}
}

func TestFleetHiveWorkOnPublicFleetHasNoPrivateFields(t *testing.T) {
	setupContributeEnv(t)
	now := time.Now()
	orig := fleetHiveDispatchState
	fleetHiveDispatchState = func() (review.DispatchState, error) { return fleetHiveDispatch(now), nil }
	t.Cleanup(func() { fleetHiveDispatchState = orig })

	s := NewServer(0, nil)
	s.contributeHub = NewContributeWSHub(nil, s)
	s.statusMu.Lock()
	s.status = fleetHiveStatus(now)
	s.statusMu.Unlock()

	rec := httptest.NewRecorder()
	s.handleContributeFleet(rec, httptest.NewRequest(http.MethodGet, "/api/contribute/fleet", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, fleetHivePrivate) {
		t.Fatalf("anonymous fleet leaked a private agent field: %s", body)
	}
	var resp struct {
		Work []map[string]any `json:"work"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	hive := 0
	allowed := map[string]bool{"task_id": true, "repo": true, "number": true, "cli_backend": true, "status": true,
		"url": true, "who": true, "agent_name": true, "agent_role": true, "activity": true, "started_at": true,
		"model": true, "work_kind": true}
	for _, w := range resp.Work {
		if w["who"] != FleetWhoHive {
			continue
		}
		hive++
		for k := range w {
			if !allowed[k] {
				t.Errorf("hive row carries non-public field %q: %v", k, w)
			}
		}
	}
	if hive != 2 {
		t.Fatalf("want 2 hive rows on the public fleet, got %d: %s", hive, body)
	}
}

// TestFleetHivePrivateRepoRowsNeedDashboardRole: a hive row names its repo,
// number and URL, so on a hub with auth configured an anonymous caller only
// sees rows for the hive's public repositories. A private repo reached
// through a planner dispatch (ds.Pending) or an agent's current LastAction
// stays hidden from it, and a dashboard role holder still sees every row.
func TestFleetHivePrivateRepoRowsNeedDashboardRole(t *testing.T) {
	setupContributeEnv(t)
	t.Setenv("HIVE_PUBLIC_REPOS", "hivecommons/hive")
	now := time.Now()
	ds := fleetHiveDispatch(now)
	ds.Pending = append(ds.Pending, review.PendingReview{
		Repo: "hivecommons/secret-pending", Number: 77, Agent: "reviewer-1", ReviewModel: "gpt-5", Dispatched: now})
	orig := fleetHiveDispatchState
	fleetHiveDispatchState = func() (review.DispatchState, error) { return ds, nil }
	t.Cleanup(func() { fleetHiveDispatchState = orig })

	status := fleetHiveStatus(now)
	status.Agents = append(status.Agents, FrontendAgent{Name: "private-fixer", Role: "scanner", Busy: "working",
		LastAction: &FrontendAgentLastAction{Repo: "hivecommons/secret-action", Number: 88,
			Action: "agent_pr_created", At: now.UTC().Format(time.RFC3339), Current: true}})

	s := NewServer(0, nil)
	s.authToken = "configured"
	s.contributeHub = NewContributeWSHub(nil, s)
	s.statusMu.Lock()
	s.status = status
	s.statusMu.Unlock()

	serve := func(role string) (string, map[string]bool) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/contribute/fleet", nil)
		if role != "" {
			req.Header.Set("X-Hive-Role", role)
		}
		rec := httptest.NewRecorder()
		s.handleContributeFleet(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("role %q: status %d", role, rec.Code)
		}
		var resp struct {
			Work []FleetWorkItem `json:"work"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		repos := map[string]bool{}
		for _, w := range resp.Work {
			if w.Who == FleetWhoHive {
				repos[w.Repo] = true
			}
		}
		return rec.Body.String(), repos
	}

	anonBody, anon := serve("")
	if !anon["hivecommons/hive"] {
		t.Errorf("anonymous caller lost the public repo's hive rows: %v", anon)
	}
	for _, private := range []string{"secret-pending", "secret-action"} {
		if strings.Contains(anonBody, private) {
			t.Errorf("anonymous fleet leaked private repo %q: %s", private, anonBody)
		}
	}

	for _, role := range []string{config.RoleRead, config.RoleOwner} {
		_, seen := serve(role)
		for _, repo := range []string{"hivecommons/hive", "hivecommons/secret-pending", "hivecommons/secret-action"} {
			if !seen[repo] {
				t.Errorf("role %q: want a hive row for %s, got %v", role, repo, seen)
			}
		}
	}
}

// TestFleetWorkHiveScopeAndFilters runs the real card helpers: the Hive scope
// keeps only hive rows, Everyone keeps both, Mine never matches a hive row,
// and Reworking PRs / Review requests include the matching hive work.
func TestFleetWorkHiveScopeAndFilters(t *testing.T) {
	body := opsPageBody(t)
	for _, want := range []string{
		`class="ops-scope active" data-scope="all"`,
		`>Everyone <span class="ops-chip-count"></span></button>`,
		`class="ops-scope" data-scope="hive"`,
		`class="ops-scope" data-scope="contributor"`,
		`class="ops-scope" data-scope="mine"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("operations page missing %q", want)
		}
	}
	// Only the Fleet work card's chips include hive rows; the Rework queue card
	// (#23612) keeps its own "All contributors" chip, so scope the check to
	// the Fleet work card.
	fleetCard := body
	if i := strings.Index(fleetCard, `data-ops-card="work"`); i >= 0 {
		fleetCard = fleetCard[i:]
		if j := strings.Index(fleetCard, `id="work-list"`); j >= 0 {
			fleetCard = fleetCard[:j]
		}
	} else {
		t.Error(`operations page missing the Fleet work card (data-ops-card="work")`)
	}
	if strings.Contains(fleetCard, `>All contributors</button>`) {
		t.Error(`Fleet work scope chip still reads "All contributors" though it now includes hive rows`)
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	script := `
const assert = require('node:assert/strict');
var currentFilter = 'all', currentScope = 'all', ccMeUsername = 'alice';
function esc(s) { return String(s == null ? '' : s); }
function rel() { return '5m ago'; }
function ccIssueLinkHTML(item, label) { return '<a href="' + item.url + '">' + label + '</a>'; }
` + jsFunc(t, body, "workMatchesFilter") + "\n" +
		jsFunc(t, body, "workInFilter") + "\n" +
		jsFunc(t, body, "workIsRework") + "\n" +
		jsFunc(t, body, "workMatchesScope") + "\n" +
		jsFunc(t, body, "workInScope") + "\n" +
		jsFunc(t, body, "statusPill") + "\n" +
		jsFunc(t, body, "workHiveRowHTML") + `
const rows = [
  {task_id: 't1', status: 'in-progress', who: 'contributor', github_username: 'alice', repo: 'o/r', number: 1},
  {task_id: 'h1', status: 'in-progress', who: 'hive', agent_name: 'Scanner', agent_role: 'scanner', activity: 'fixing', work_kind: 'rework', repo: 'o/r', number: 2, url: 'u2', cli_backend: 'claude', model: 'opus', started_at: '2026-12-13T10:00:00Z'},
  {task_id: 'h2', status: 'in-progress', who: 'hive', agent_name: 'reviewer-1', activity: 'reviewing', repo: 'o/r', number: 3, url: 'u3'},
  {task_id: 'h3', status: 'in-progress', who: 'hive', agent_name: 'ci', activity: 'ci_repair', repo: 'o/r', number: 4, url: 'u4'}
];
function ids() { return rows.filter(workMatchesFilter).filter(workMatchesScope).map(r => r.task_id).join(','); }
assert.equal(ids(), 't1,h1,h2,h3', 'Everyone shows contributors and hive');
currentScope = 'hive';
assert.equal(ids(), 'h1,h2,h3', 'Hive shows only hive rows');
currentScope = 'contributor';
assert.equal(ids(), 't1', 'Contributor shows only contributor rows');
assert.equal(workMatchesScope({task_id: 'old', status: 'in-progress'}), true, 'Contributor keeps a row from an older hub without who');
currentFilter = 'review';
assert.equal(ids(), '', 'Contributor + Review requests hides hive reviewer work');
currentFilter = 'all';
currentScope = 'mine';
assert.equal(ids(), 't1', 'Mine is unchanged and never matches a hive row');
currentScope = 'all';
currentFilter = 'active';
assert.equal(ids(), 't1,h1,h2,h3', 'Active includes hive work');
currentFilter = 'rework';
assert.equal(ids(), 'h1,h3', 'Reworking PRs includes hive fixing on a repair stage and CI repair');
currentFilter = 'review';
assert.equal(ids(), 'h2', 'Review requests includes hive reviewer work');
const same = workHiveRowHTML({agent_name: 'scanner', agent_role: 'scanner', activity: 'rework', status: 'in-progress', repo: 'o/r', number: 5, url: 'u5'});
assert.doesNotMatch(same, /scanner \(scanner\)/, 'role equal to name is not repeated');
assert.equal(same.split('fixing PR').length - 1, 1, 'activity printed once, not in title and meta');
const pair = workHiveRowHTML({agent_name: 'reviewer-1', agent_role: 'reviewer', activity: 'reviewing', status: 'in-progress', repo: 'o/r', number: 6, url: 'u6'});
assert.match(pair, /reviewer-1 \(reviewer\)/, 'distinct role is shown in brackets');
const html = workHiveRowHTML(rows[1]);
assert.match(html, /<a href="u2">o\/r#2<\/a>/, 'item link');
assert.match(html, /Scanner fixing/, 'agent and activity');
assert.match(html, />Hive<\/span>/, 'who column says Hive');
assert.match(html, /claude \/ opus/, 'backend and model');
assert.match(html, /started 5m ago/, 'start time');
assert.doesNotMatch(html, /prompt/i, 'no prompt preview on a hive row');
`
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("fleet work hive scope: %v\n%s", err, out)
	}
}
