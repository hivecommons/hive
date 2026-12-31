package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/dashboard/collect"
)

// taskRelay registers a relay connection that declared no role, the way a
// task-driven session reaches the hub.
func taskRelay(s *Server, connID, login, contributorID string, lastPong, connectedAt time.Time) *ContributorConnection {
	conn := &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: login, ContributorID: contributorID, TrustTier: "trusted"},
		lastPong:    lastPong,
		connectedAt: connectedAt,
	}
	s.contributeHub.mu.Lock()
	s.contributeHub.connections[connID] = conn
	s.contributeHub.mu.Unlock()
	return conn
}

// A session that connects without a role holds tasks and does work, so it is
// listed: one row per live connection, shaped like a role row, with an empty
// role, the item it holds, since when, and when it was last heard from. A
// connection with a role is not in this list, and a role-less one is not in
// the role list.
func TestClankerTaskAgentsListRoleLessSessions(t *testing.T) {
	s := rosterTestServer(t)
	now := time.Now()
	assigned := now.Add(-3 * time.Minute)

	busy := taskRelay(s, "conn-busy", "alice", "c-alice", now.Add(-5*time.Second), now.Add(-time.Hour))
	busy.currentTask = &WSTaskAssign{TaskID: "t1", Kind: "issue", Repo: "acme/widgets", Number: 5, Title: "Fix the widget"}
	busy.taskAssignedAt = assigned
	busy.cliBackend = "claude"
	busy.relayVersion = "v6.1.0"

	taskRelay(s, "conn-idle", "alice", "c-alice", now, now.Add(-10*time.Minute))

	waiting := taskRelay(s, "conn-bob", "Bob", "c-bob", now, now.Add(-time.Minute))
	waiting.modelPendingSince = waiting.connectedAt

	// A role holder is a "Clanker as agent", not a task-driven session.
	rosterRelay(s, "conn-scanner", "scanner", now)

	rows := s.contributeHub.ClankerTaskAgents(now)
	if len(rows) != 3 {
		t.Fatalf("task-driven rows = %+v, want alice's two sessions and Bob's one", rows)
	}
	for _, row := range rows {
		if row.Role != "" {
			t.Fatalf("task-driven row %+v carries a role; the connection declared none", row)
		}
		if row.Transport != ClankerTransportRelay {
			t.Fatalf("task-driven row %+v, want the relay transport", row)
		}
	}
	// Ordered by login, then by connection time; the ordinal is per login.
	first, second, third := rows[0], rows[1], rows[2]
	if first.Login != "alice" || first.InstanceID != "c-alice-1" || second.Login != "alice" || second.InstanceID != "c-alice-2" {
		t.Fatalf("alice's sessions = %+v, %+v, want c-alice-1 (oldest) then c-alice-2", first, second)
	}
	if third.Login != "Bob" || third.InstanceID != "c-bob-1" {
		t.Fatalf("Bob's session = %+v, want c-bob-1 with the login as the profile spells it", third)
	}

	if first.State != clankerStateWorking || len(first.Items) != 1 {
		t.Fatalf("busy session = %+v, want working with its one item", first)
	}
	item := first.Items[0]
	if item.Repo != "acme/widgets" || item.Number != 5 || item.Title != "Fix the widget" || item.Since != clankerRosterTime(assigned) || item.Source != clankerItemSourceDispatch {
		t.Fatalf("held item = %+v, want acme/widgets#5 since its dispatch time, from the dispatch record", item)
	}
	if first.Since != clankerRosterTime(now.Add(-time.Hour)) || first.LastSeen != clankerRosterTime(now.Add(-5*time.Second)) {
		t.Fatalf("busy session times = since %q, last seen %q", first.Since, first.LastSeen)
	}
	if first.ContributorID != "c-alice" || first.CLIBackend != "claude" || first.RelayVersion != "v6.1.0" {
		t.Fatalf("busy session = %+v, want its contributor id and the client it reported", first)
	}
	if second.State != clankerStateIdle || len(second.Items) != 0 {
		t.Fatalf("idle session = %+v, want idle and no item", second)
	}
	if third.State != clankerStateConnecting {
		t.Fatalf("session with no accepted model yet = %+v, want connecting", third)
	}

	// The two lists never share a connection.
	for _, row := range s.contributeHub.ClankerAgents(now) {
		if row.Role == "" {
			t.Fatalf("role list carries a role-less row: %+v", row)
		}
	}
}

// One definition of "live" for both lists: signed in, with a current
// heartbeat. The pool's by_role figure counts every connection with no role,
// so it is the larger number when a socket has gone quiet or never signed in;
// with only live sessions connected the two agree.
func TestClankerTaskAgentCountsAgreeWithThePoolForLiveSessions(t *testing.T) {
	s := rosterTestServer(t)
	now := time.Now()

	taskRelay(s, "conn-a", "alice", "c-alice", now, now.Add(-time.Minute))
	taskRelay(s, "conn-b", "bob", "c-bob", now, now.Add(-time.Minute))
	rosterRelay(s, "conn-scanner", "scanner", now)

	rows := s.contributeHub.ClankerTaskAgents(now)
	if got := s.contributeHub.RoleBreakdown()[ClankerTaskDrivenRole]; got != len(rows) || got != 2 {
		t.Fatalf("pool counts %d task-driven connections, the list has %d: with only live sessions they must agree", got, len(rows))
	}

	// A socket whose heartbeat stopped, and one that never signed in: the
	// pool still counts both, the list shows neither.
	taskRelay(s, "conn-quiet", "carol", "c-carol", now.Add(-2*wsHeartbeatTimeout), now.Add(-time.Hour))
	taskRelay(s, "conn-anon", "", "", now, now)

	rows = s.contributeHub.ClankerTaskAgents(now)
	if len(rows) != 2 {
		t.Fatalf("task-driven rows = %+v, want only the two live signed-in sessions", rows)
	}
	if got := s.contributeHub.RoleBreakdown()[ClankerTaskDrivenRole]; got != 4 {
		t.Fatalf("pool counts %d task-driven connections, want all 4 role-less connections", got)
	}
}

// The roster endpoint, the status payload and the fast agent frame all carry
// the list, under the keys the dashboard reads, and the roster's counts are
// counted from its rows. The role rows' own count is unchanged by it.
func TestClankerTaskAgentsTravelWithTheRosterAndStatus(t *testing.T) {
	s := rosterTestServer(t)
	now := time.Now()

	taskRelay(s, "conn-a", "alice", "c-alice", now, now.Add(-2*time.Minute))
	taskRelay(s, "conn-b", "alice", "c-alice", now, now.Add(-time.Minute))
	rosterRelay(s, "conn-scanner", "scanner", now)

	resp := s.clankerRoster(now)
	rosterCountsAgree(t, resp)
	if resp.Count != 1 || len(resp.Agents) != 1 {
		t.Fatalf("role rows = %+v (count %d), want the one scanner: task-driven sessions are listed apart", resp.Agents, resp.Count)
	}
	if resp.TaskCount != 2 || len(resp.TaskAgents) != resp.TaskCount {
		t.Fatalf("task rows = %+v (task_count %d), want two rows and a count taken from them", resp.TaskAgents, resp.TaskCount)
	}
	data, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal roster: %v", err)
	}
	for _, key := range []string{`"task_count":2`, `"task_agents":[`} {
		if !strings.Contains(string(data), key) {
			t.Fatalf("roster answer is missing %s: %s", key, data)
		}
	}

	// An empty hub answers an empty list, never null: the dashboard reads a
	// missing list as "this hub does not send it".
	empty := rosterTestServer(t)
	data, err = json.Marshal(empty.clankerRoster(now))
	if err != nil {
		t.Fatalf("marshal empty roster: %v", err)
	}
	if !strings.Contains(string(data), `"task_agents":[]`) || !strings.Contains(string(data), `"task_count":0`) {
		t.Fatalf("empty roster = %s, want task_agents [] and task_count 0", data)
	}

	rows := s.clankerTaskRosterAgents(now)
	for name, payload := range map[string]any{
		"status":       StatusPayload{ClankerTaskAgents: rows},
		"agent-status": AgentStatusPayload{ClankerTaskAgents: rows},
	} {
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal %s payload: %v", name, err)
		}
		if !strings.Contains(string(data), `"clankerTaskAgents":[`) {
			t.Fatalf("%s payload does not carry clankerTaskAgents: %s", name, data)
		}
	}

	// The fast frame is not skipped as redundant while it lists a task-driven
	// session, and a change in the list is a change in the frame.
	with := &AgentStatusPayload{ClankerTaskAgents: rows}
	if agentStatusSkippedAfterFull(true, with, false) {
		t.Fatal("an agent-status frame listing task-driven sessions was skipped after a full frame")
	}
	if agentRunnersSignature(with) == agentRunnersSignature(&AgentStatusPayload{}) {
		t.Fatal("the runner signature ignores the task-driven list, so a session that left would not be sent")
	}
}

// The role rows and the task-driven rows are served side by side (status,
// the agent frame, the roster endpoint). They come from ONE pass over the
// connections under one acquisition of the hub lock, so a connection is in
// exactly one of the two lists; the pass answers exactly what the two
// separate readers answer.
func TestClankerRosterBothReadsRoleAndTaskRowsInOnePass(t *testing.T) {
	s := rosterTestServer(t)
	now := time.Now()

	taskRelay(s, "conn-a", "alice", "c-alice", now, now.Add(-2*time.Minute))
	taskRelay(s, "conn-b", "bob", "c-bob", now, now.Add(-time.Minute))
	// Not listed anywhere: a stopped heartbeat, and a socket nobody signed in on.
	taskRelay(s, "conn-quiet", "carol", "c-carol", now.Add(-2*wsHeartbeatTimeout), now.Add(-time.Hour))
	taskRelay(s, "conn-anon", "", "", now, now)
	rosterRelay(s, "conn-scanner", "scanner", now)

	agents, taskAgents := s.clankerRosterBoth(now)
	if want := s.clankerRosterAgents(now); !reflect.DeepEqual(agents, want) {
		t.Fatalf("role rows from the single pass = %+v, want what the role reader answers: %+v", agents, want)
	}
	if want := s.clankerTaskRosterAgents(now); !reflect.DeepEqual(taskAgents, want) {
		t.Fatalf("task rows from the single pass = %+v, want what the task reader answers: %+v", taskAgents, want)
	}
	if len(agents) != 1 || agents[0].Role != "scanner" {
		t.Fatalf("role rows = %+v, want the one scanner", agents)
	}
	if len(taskAgents) != 2 {
		t.Fatalf("task rows = %+v, want alice and bob", taskAgents)
	}
	for _, row := range taskAgents {
		if row.Role != "" {
			t.Fatalf("task row %+v carries a role", row)
		}
	}
	for _, row := range agents {
		if row.Role == "" {
			t.Fatalf("role row %+v has no role: a task-driven session leaked into the role list", row)
		}
	}

	// The same holds for the hub's own pair and for an empty hub.
	hubAgents, hubTasks := s.contributeHub.ClankerAgentsAndTasks(now)
	if !reflect.DeepEqual(hubAgents, s.contributeHub.ClankerAgents(now)) || !reflect.DeepEqual(hubTasks, s.contributeHub.ClankerTaskAgents(now)) {
		t.Fatalf("hub pair = %+v / %+v, want the two readers' answers", hubAgents, hubTasks)
	}
	empty := rosterTestServer(t)
	if a, tasks := empty.clankerRosterBoth(now); len(a) != 0 || len(tasks) != 0 {
		t.Fatalf("empty hub = %+v / %+v, want no rows", a, tasks)
	}
	var none *Server
	if a, tasks := none.clankerRosterBoth(now); a != nil || tasks != nil {
		t.Fatalf("nil server = %+v / %+v, want nil lists", a, tasks)
	}
}

// Reading the roster is what feeds the left menu's scaling history, role rows
// and task rows alike, and a connecting or idle worker is not a busy one.
func TestClankerRosterFeedsTheScaleHistory(t *testing.T) {
	s := rosterTestServer(t)
	scalePath := filepath.Join(t.TempDir(), "scale.json")
	s.flow.agentScale.Path = scalePath
	now := time.Now()
	taskRelay(s, "conn-a", "alice", "c-alice", now, now)
	rosterRelay(s, "conn-scanner", "scanner", now)
	s.clankerRosterBoth(now.Add(-collect.AgentScaleWarmUp))
	s.clankerRosterBoth(now)
	// That last read handed the rows to the scale history, which writes its
	// file in the background (Observe → go Save). Wait for the write to land
	// before the test returns: one that arrives while t.TempDir's RemoveAll
	// cleanup is walking the directory leaves it not empty and fails the
	// test (shuffle CI, #28917). Eventually rather than a hand-rolled poll
	// loop with a fixed sleep: every sleep call in a *_test.go counts
	// against the sleep ratchet (#5603), and waiting for a file to appear is
	// exactly what Eventually is for.
	testutil.Eventually(t, 10*time.Second, func() bool {
		_, err := os.Stat(scalePath)
		return err == nil
	}, "the scale history was not saved to %s", scalePath)

	_, pattern := s.mux.Handler(httptest.NewRequest(http.MethodGet, "/api/clankers/scale-history", nil))
	if pattern != "GET /api/clankers/scale-history" {
		t.Fatalf("the scale history is routed to %q", pattern)
	}
	h := s.flow.agentScale.Snapshot(now)
	if len(h.Agents) != 2 || h.Agents[0].Role != "" || h.Agents[1].Role != "scanner" {
		t.Fatalf("recorded agents = %+v, want alice's task session and the scanner", h.Agents)
	}
	for _, a := range h.Agents {
		if got := a.N[len(a.N)-1]; got != 1 {
			t.Errorf("%q: %d workers recorded, want 1", a.Role, got)
		}
	}
	rows := agentScaleRows([]FrontendClankerAgent{
		{State: clankerStateIdle}, {State: clankerStateConnecting}, {}, {State: clankerStateReviewing}, {State: clankerStateProducing},
	})
	for i, want := range []bool{false, false, false, true, true} {
		if rows[i].Busy != want {
			t.Errorf("row %d busy = %v, want %v", i, rows[i].Busy, want)
		}
	}
}
