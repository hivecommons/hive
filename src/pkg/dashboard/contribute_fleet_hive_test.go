package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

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

// TestFleetWorkHiveScopeAndFilters runs the real card helpers: the Hive scope
// keeps only hive rows, Everyone keeps both, Mine never matches a hive row,
// and Reworking PRs / Review requests include the matching hive work.
func TestFleetWorkHiveScopeAndFilters(t *testing.T) {
	body := opsPageBody(t)
	for _, want := range []string{
		`class="ops-scope active" data-scope="all"`,
		`>Everyone</button>`,
		`class="ops-scope" data-scope="hive"`,
		`class="ops-scope" data-scope="mine"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("operations page missing %q", want)
		}
	}
	if strings.Contains(body, `>All contributors</button>`) {
		t.Error(`scope chip still reads "All contributors" though it now includes hive rows`)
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
		jsFunc(t, body, "workIsRework") + "\n" +
		jsFunc(t, body, "workMatchesScope") + "\n" +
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
currentScope = 'mine';
assert.equal(ids(), 't1', 'Mine is unchanged and never matches a hive row');
currentScope = 'all';
currentFilter = 'active';
assert.equal(ids(), 't1,h1,h2,h3', 'Active includes hive work');
currentFilter = 'rework';
assert.equal(ids(), 'h1,h3', 'Reworking PRs includes hive fixing on a repair stage and CI repair');
currentFilter = 'review';
assert.equal(ids(), 'h2', 'Review requests includes hive reviewer work');
const html = workHiveRowHTML(rows[1]);
assert.match(html, /<a href="u2">o\/r#2<\/a>/, 'item link');
assert.match(html, /Scanner \(scanner\) fixing/, 'agent and activity');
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
