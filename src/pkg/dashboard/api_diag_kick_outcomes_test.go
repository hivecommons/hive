package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/hivecommons/hive/pkg/config"
)

// kickOutcomeDiagFixture wires canned per-kick records for the diagnostic
// wrapper, exactly as GET /api/kick-outcomes serves them.
type kickOutcomeDiagFixture struct {
	latest map[string]any
	kicks  map[string][]any
}

func (f *kickOutcomeDiagFixture) Intend(agent, kind, actor string) {}
func (f *kickOutcomeDiagFixture) Refused(agent, kind, actor, code, reason string, at time.Time) {
}
func (f *kickOutcomeDiagFixture) Latest() any { return f.latest }
func (f *kickOutcomeDiagFixture) Recent(agent string, n int) (any, any) {
	kicks := f.kicks[agent]
	if len(kicks) > n {
		kicks = kicks[:n]
	}
	if len(kicks) == 0 {
		return nil, []any{}
	}
	return kickOutcomeDiagSummary(kicks[0]), kicks
}

// kickOutcomeDiagSummary is the one-line shape Recent promises for its latest
// return: kind, summary and time only. Returning the stored kick verbatim
// leaks the detail fields (trigger, times, quote) into a read-only read.
func kickOutcomeDiagSummary(entry any) any {
	m, ok := entry.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]any, 4)
	for _, k := range []string{"id", "kind", "summary", "at"} {
		if v, ok := m[k]; ok {
			out[k] = v
		}
	}
	return out
}

func kickOutcomeDiagServer(t *testing.T) *Server {
	t.Helper()
	s, _ := apiServer(t)
	s.deps.KickOutcomes = &kickOutcomeDiagFixture{
		latest: map[string]any{
			"scanner":  map[string]any{"id": "s1", "agent": "scanner", "kind": "ended_no_visible_action", "summary": "ended, no visible action", "at": "2026-12-11T10:00:00Z"},
			"reviewer": map[string]any{"id": "r1", "agent": "reviewer", "kind": "stood_down", "summary": "stood down", "at": "2026-12-11T09:00:00Z"},
		},
		kicks: map[string][]any{
			"scanner": {
				map[string]any{"id": "s1", "agent": "scanner", "kind": "ended_no_visible_action", "summary": "ended, no visible action", "at": "2026-12-11T10:00:00Z", "trigger_kind": "governor", "trigger_actor": "governor", "started_at": "2026-12-11T09:59:00Z", "ended_at": "2026-12-11T10:00:00Z"},
				map[string]any{"id": "s0", "agent": "scanner", "kind": "opened_pr", "summary": "opened PR #12", "at": "2026-12-11T08:00:00Z", "trigger_kind": "governor", "started_at": "2026-12-11T07:55:00Z", "pr_url": "https://github.com/o/r/pull/12", "pr_number": 12},
			},
			"reviewer": {
				map[string]any{"id": "r1", "agent": "reviewer", "kind": "stood_down", "summary": "stood down", "at": "2026-12-11T09:00:00Z", "trigger_kind": "dashboard", "trigger_actor": "alice", "started_at": "2026-12-11T08:59:00Z", "ended_at": "2026-12-11T09:00:00Z", "quote": "no push rights"},
			},
		},
	}
	s.deps.Config.Agents["reviewer"] = config.AgentConfig{Backend: "claude", Enabled: true, Role: "reviewer"}
	s.deps.Config.Agents["reviewer-2"] = config.AgentConfig{Backend: "claude", Enabled: true, Role: "reviewer", ReplicaOf: "reviewer"}
	return s
}

func decodeDiagKickOutcomes(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decoding: %v", err)
	}
	if res["read"] != "kick_outcomes" || res["untrusted_content"] != diagUntrustedMarker {
		t.Fatalf("shape = %#v", res)
	}
	if res["truncated"] != false {
		t.Fatalf("unexpected truncation: %#v", res)
	}
	return res
}

func TestDiagKickOutcomesLatestCountsKinds(t *testing.T) {
	s := kickOutcomeDiagServer(t)
	res := decodeDiagKickOutcomes(t, diagGet(s, "/api/diag/kick-outcomes", "", false))
	agents, _ := res["agents"].(map[string]any)
	if len(agents) != 2 || res["total"] != float64(2) {
		t.Fatalf("agents = %#v", res)
	}
	counts, _ := res["counts"].(map[string]any)
	for _, kind := range adminmcp.KickOutcomeKinds {
		if _, ok := counts[kind]; !ok {
			t.Fatalf("counts missing %q: %#v", kind, counts)
		}
	}
	if counts["ended_no_visible_action"] != float64(1) || counts["stood_down"] != float64(1) || counts["opened_pr"] != float64(0) {
		t.Fatalf("counts = %#v", counts)
	}
	// The summaries are one-line views: no detail fields.
	scanner, _ := agents["scanner"].(map[string]any)
	if scanner["kind"] != "ended_no_visible_action" || scanner["trigger_kind"] != nil || scanner["quote"] != nil {
		t.Fatalf("scanner = %#v", scanner)
	}

	// The outcome filter narrows the selection and counts.
	res = decodeDiagKickOutcomes(t, diagGet(s, "/api/diag/kick-outcomes?outcome=ended_no_visible_action", "", false))
	agents, _ = res["agents"].(map[string]any)
	if len(agents) != 1 || agents["scanner"] == nil || res["outcome"] != "ended_no_visible_action" {
		t.Fatalf("filtered = %#v", res)
	}
	counts, _ = res["counts"].(map[string]any)
	if res["total"] != float64(1) || counts["ended_no_visible_action"] != float64(1) {
		t.Fatalf("filtered counts = %#v", counts)
	}

	// since bounds by the outcome time.
	res = decodeDiagKickOutcomes(t, diagGet(s, "/api/diag/kick-outcomes?since=2026-12-11T09:30:00Z", "", false))
	agents, _ = res["agents"].(map[string]any)
	if len(agents) != 1 || agents["scanner"] == nil {
		t.Fatalf("since = %#v", res)
	}
	if res["since"] != "2026-12-11T09:30:00Z" {
		t.Fatalf("since echoed = %#v", res["since"])
	}
}

func TestDiagKickOutcomesAgentDetailAndReadOnly(t *testing.T) {
	s := kickOutcomeDiagServer(t)

	res := decodeDiagKickOutcomes(t, diagGet(s, "/api/diag/kick-outcomes?agent=scanner", config.RoleReadWrite, false))
	if res["detail"] != true || res["agent"] != "scanner" {
		t.Fatalf("detail = %#v", res)
	}
	kicks, _ := res["kicks"].([]any)
	if len(kicks) != 2 {
		t.Fatalf("kicks = %#v", res)
	}
	first, _ := kicks[0].(map[string]any)
	if first["trigger_kind"] != "governor" || first["started_at"] == nil || first["ended_at"] == nil {
		t.Fatalf("detail fields = %#v", first)
	}
	second, _ := kicks[1].(map[string]any)
	if second["pr_url"] != "https://github.com/o/r/pull/12" || second["pr_number"] != float64(12) {
		t.Fatalf("pr = %#v", second)
	}
	counts, _ := res["counts"].(map[string]any)
	if counts["ended_no_visible_action"] != float64(1) || counts["opened_pr"] != float64(1) {
		t.Fatalf("counts = %#v", counts)
	}

	// A read-only caller gets only the latest one-line summary, as the
	// endpoint decides: no kicks list, no detail fields.
	res = decodeDiagKickOutcomes(t, diagGet(s, "/api/diag/kick-outcomes?agent=reviewer", config.RoleRead, false))
	if res["detail"] != false || res["kicks"] != nil {
		t.Fatalf("read-only = %#v", res)
	}
	latest, _ := res["latest"].(map[string]any)
	if latest["kind"] != "stood_down" || latest["quote"] != nil || latest["trigger_kind"] != nil {
		t.Fatalf("read-only latest = %#v", latest)
	}
}

func TestDiagKickOutcomesRoleSelectsConfiguredAgents(t *testing.T) {
	s := kickOutcomeDiagServer(t)

	res := decodeDiagKickOutcomes(t, diagGet(s, "/api/diag/kick-outcomes?role=reviewer&outcome=stood_down", config.RoleReadWrite, false))
	if res["role"] != "reviewer" {
		t.Fatalf("role = %#v", res)
	}
	agents, _ := res["agents"].([]any)
	// reviewer-2 has no kicks; with a filter it is omitted. reviewer is
	// selected once, not twice.
	if res["agent_count"] != float64(1) || len(agents) != 1 {
		t.Fatalf("agents = %#v", res)
	}
	item, _ := agents[0].(map[string]any)
	if item["agent"] != "reviewer" || item["role"] != "reviewer" {
		t.Fatalf("item = %#v", item)
	}
	kicks, _ := item["kicks"].([]any)
	if len(kicks) != 1 {
		t.Fatalf("kicks = %#v", item)
	}
	kick, _ := kicks[0].(map[string]any)
	if kick["quote"] != "no push rights" || kick["refusal_code"] != nil {
		t.Fatalf("quote = %#v", kick)
	}
	counts, _ := res["counts"].(map[string]any)
	if res["total"] != float64(1) || counts["stood_down"] != float64(1) {
		t.Fatalf("counts = %#v", counts)
	}

	// Without a filter every configured agent in the role is listed, even
	// with no kicks: a fleet-wide pattern is one call.
	res = decodeDiagKickOutcomes(t, diagGet(s, "/api/diag/kick-outcomes?role=reviewer", config.RoleRead, false))
	agents, _ = res["agents"].([]any)
	if res["agent_count"] != float64(2) || len(agents) != 2 {
		t.Fatalf("all role agents = %#v", res)
	}
	if res["detail"] != nil {
		t.Fatalf("a role read must not carry a top-level detail field: %#v", res)
	}
	var names []string
	for _, a := range agents {
		m, _ := a.(map[string]any)
		name, _ := m["agent"].(string)
		names = append(names, name)
		if m["detail"] != false {
			t.Fatalf("read-only role member detail = %#v", m)
		}
	}
	if strings.Join(names, ",") != "reviewer,reviewer-2" {
		t.Fatalf("role agents = %v", names)
	}
}

func TestDiagKickOutcomesRefusalsAndErrors(t *testing.T) {
	s := kickOutcomeDiagServer(t)
	for _, path := range []string{
		"/api/diag/kick-outcomes?agent=scanner&role=reviewer",
		"/api/diag/kick-outcomes?outcome=needs_attention",
		"/api/diag/kick-outcomes?since=yesterday",
	} {
		rec := diagGet(s, path, config.RoleReadWrite, false)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}

	// No store: the wrapped endpoint's 503 is passed through, without its
	// body.
	s.deps.KickOutcomes = nil
	rec := diagGet(s, "/api/diag/kick-outcomes", config.RoleReadWrite, false)
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "not available") {
		t.Fatalf("no store = %d %s", rec.Code, rec.Body.String())
	}
}

func TestDiagKickOutcomesThroughInHiveProvider(t *testing.T) {
	s := kickOutcomeDiagServer(t)
	reader := dashboardAdminMCPProvider{server: s, role: config.RoleRead}
	data, err := reader.Read(context.Background(), adminmcp.ToolKickOutcomesRead, map[string]any{"agent": "scanner"})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := data.(map[string]any)
	if m["read"] != "kick_outcomes" || m["detail"] != false {
		t.Fatalf("kick_outcomes_read as read = %#v", data)
	}

	// A malformed argument is refused before any route is read.
	if _, err := reader.Read(context.Background(), adminmcp.ToolKickOutcomesRead, map[string]any{"agent": "scanner", "role": "reviewer"}); err == nil {
		t.Fatal("agent and role accepted")
	}

	owner := dashboardAdminMCPProvider{server: s, role: config.RoleOwner, ownerVerified: true}
	data, err = owner.Read(context.Background(), adminmcp.ToolKickOutcomesRead, map[string]any{"role": "reviewer"})
	if err != nil {
		t.Fatal(err)
	}
	m, _ = data.(map[string]any)
	agents, _ := m["agents"].([]any)
	if len(agents) != 2 {
		t.Fatalf("owner role read = %#v", data)
	}
}

func TestDiagKickOutcomesRoleStaysUnderTheResultCap(t *testing.T) {
	s := kickOutcomeDiagServer(t)
	// This test owns the whole role: kickOutcomeDiagServer also configures a
	// reviewer with no kicks, which is not what a cap test wants to measure.
	s.deps.Config.Agents = map[string]config.AgentConfig{}
	// A role of many agents, each with a full ten-kick history: over the cap
	// unless the role read trims. Each kick repeats an agent-written quote so
	// the result is genuinely large.
	fixture := &kickOutcomeDiagFixture{latest: map[string]any{}, kicks: map[string][]any{}}
	quote := strings.Repeat("agent explanation ", 40)
	for i := 0; i < 20; i++ {
		name := fmt.Sprintf("reviewer-%02d", i)
		s.deps.Config.Agents[name] = config.AgentConfig{Backend: "claude", Enabled: true, Role: "reviewer"}
		for k := 0; k < 10; k++ {
			fixture.kicks[name] = append(fixture.kicks[name], map[string]any{
				"id": name + "-" + strconv.Itoa(k), "agent": name, "kind": "stood_down", "summary": "stood down",
				"at": "2026-12-11T09:00:00Z", "trigger_kind": "governor", "quote": quote,
			})
		}
	}
	s.deps.KickOutcomes = fixture

	rec := diagGet(s, "/api/diag/kick-outcomes?role=reviewer", config.RoleReadWrite, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > adminmcp.DiagResultByteCap {
		t.Fatalf("result is %d bytes, over the %d cap", len(raw), adminmcp.DiagResultByteCap)
	}
	if res["truncated"] != true {
		t.Fatalf("a capped role read must say it truncated: %#v", res["trimmed"])
	}
	counts, _ := res["counts"].(map[string]any)
	total := 0
	for _, v := range counts {
		total += int(v.(float64))
	}
	if total != int(res["total"].(float64)) {
		t.Fatalf("counts %v do not sum to total %v", counts, res["total"])
	}
	// Every agent keeps its newest kick: the trim drops history, not the
	// latest outcome an operator scans.
	agents, _ := res["agents"].([]any)
	for _, a := range agents {
		item, _ := a.(map[string]any)
		kicks, _ := item["kicks"].([]any)
		if len(kicks) == 0 {
			t.Fatalf("%v lost its latest kick", item["agent"])
		}
	}
}
