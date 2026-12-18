package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
)

func statusTestProcs() map[string]*crux.Process {
	kick := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	older := kick.Add(-time.Hour)
	since := kick.Add(-5 * time.Minute)
	sup := &crux.Process{Name: "supervisor", UID: 2001}
	sup.Config.Enabled = true
	scanner := &crux.Process{
		Name: "scanner", UID: 2002, LastKick: &kick, RestartCount: 7,
		KickOutcome: crux.KickOutcome{Kind: "ended", KickAt: kick},
		WatchdogConditions: []crux.Condition{
			{Type: crux.ConditionReady, Status: crux.ConditionTrue, Reason: "ReadySignature"},
			{Type: crux.ConditionAuthenticated, Status: crux.ConditionFalse, Reason: "TokenExpired", Message: "refresh failed", LastTransitionTime: since},
		},
	}
	scanner.Config.Enabled = true
	// Paused: a False condition is not a fault.
	paused := &crux.Process{
		Name: "outreach", UID: 2003, Paused: true, PausedReason: "operator", LastKick: &kick,
		KickOutcome:        crux.KickOutcome{Kind: "ended", KickAt: older},
		WatchdogConditions: []crux.Condition{{Type: crux.ConditionReady, Status: crux.ConditionFalse, Reason: "PaneDead"}},
	}
	paused.Config.Enabled = true
	// Disabled: not a fault either.
	disabled := &crux.Process{
		Name: "architect", UID: 2004,
		WatchdogConditions: []crux.Condition{{Type: crux.ConditionProducing, Status: crux.ConditionFalse, Reason: "NoOutput"}},
	}
	return map[string]*crux.Process{"supervisor": sup, "scanner": scanner, "outreach": paused, "architect": disabled}
}

func TestAuthorizeAgentStatus(t *testing.T) {
	procs := statusTestProcs()
	role := &crux.Process{Name: "overseer", UID: 2010}
	role.Config.BeadRole = "supervisor"
	procs["overseer"] = role
	shared1 := &crux.Process{Name: "a", UID: 2020}
	shared2 := &crux.Process{Name: "b", UID: 2020}
	shared1.Config.BeadRole, shared2.Config.BeadRole = "supervisor", "supervisor"
	procs["a"], procs["b"] = shared1, shared2

	cases := []struct {
		name, agent string
		uid         int
		wantErr     string
	}{
		{"supervisor by name", "supervisor", 2001, ""},
		{"supervisor by bead role", "overseer", 2010, ""},
		{"no agent", " ", 2001, "no agent named"},
		{"no per-agent uid", "supervisor", 0, "needs per-agent UIDs"},
		{"unknown uid", "supervisor", 4242, "unknown uid"},
		{"another agent's uid", "supervisor", 2002, `owned by agent "scanner"`},
		{"not the supervisor role", "scanner", 2002, "does not have the supervisor role"},
		{"shared uid", "a", 2020, "is shared by agents a, b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := authorizeAgentStatus(tc.agent, tc.uid, procs)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("want allowed, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestBuildAgentStatus(t *testing.T) {
	resp := buildAgentStatus(statusTestProcs())
	if !resp.OK || resp.SchemaVersion != agentStatusSchemaVersion {
		t.Fatalf("ok=%v schema=%d", resp.OK, resp.SchemaVersion)
	}
	var names []string
	byName := map[string]agentStatusEntry{}
	for _, e := range resp.Agents {
		names = append(names, e.Name)
		byName[e.Name] = e
		if len(e.Conditions) != 3 || e.Conditions[0].Type != "Ready" || e.Conditions[1].Type != "Authenticated" || e.Conditions[2].Type != "Producing" {
			t.Fatalf("%s: conditions %+v, want Ready, Authenticated, Producing", e.Name, e.Conditions)
		}
	}
	if got := strings.Join(names, ","); got != "architect,outreach,scanner,supervisor" {
		t.Fatalf("agents %s, want sorted by name", got)
	}

	sc := byName["scanner"]
	if !sc.Enabled || sc.Paused || sc.RestartCount != 7 || sc.LastKick == nil || sc.LastKickOutcome != "ended" {
		t.Fatalf("scanner entry %+v", sc)
	}
	auth := sc.Conditions[1]
	if auth.Status != "False" || auth.Reason != "TokenExpired" || auth.Message != "refresh failed" || auth.Since == nil {
		t.Fatalf("scanner Authenticated %+v", auth)
	}
	if p := sc.Conditions[2]; p.Status != "Unknown" || p.Reason != "NotObserved" {
		t.Fatalf("an unprobed condition must read Unknown/NotObserved, got %+v", p)
	}
	if o := byName["outreach"]; o.LastKickOutcome != "pending" || !o.Paused || o.PausedReason != "operator" {
		t.Fatalf("outreach entry %+v; an outcome of an earlier kick must read pending", o)
	}
	if s := byName["supervisor"]; s.LastKick != nil || s.LastKickOutcome != "" {
		t.Fatalf("never-kicked supervisor %+v", s)
	}

	// Only the enabled, unpaused agent's False condition is a fault. A restart
	// count, a paused agent and a disabled agent are not.
	if len(resp.Faults) != 1 {
		t.Fatalf("faults %+v, want exactly scanner Authenticated", resp.Faults)
	}
	if f := resp.Faults[0]; f.Agent != "scanner" || f.Condition != "Authenticated" || f.Reason != "TokenExpired" {
		t.Fatalf("fault %+v", f)
	}
}

func TestBuildAgentStatusEmptyListsAreJSONArrays(t *testing.T) {
	b, err := json.Marshal(buildAgentStatus(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"agents":[]`) || !strings.Contains(string(b), `"faults":[]`) || !strings.Contains(string(b), `"schema_version":1`) {
		t.Fatalf("got %s", b)
	}
}

func TestHandleAgentStatusRequest(t *testing.T) {
	uid := os.Getuid()
	if uid <= 0 {
		t.Skip("needs a non-root uid to own the request file")
	}
	now := func() time.Time { return time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC) }
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	read := func(reqPath string) agentStatusResponse {
		b, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
		if err != nil {
			t.Fatalf("no result: %v", err)
		}
		var r agentStatusResponse
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}

	procs := statusTestProcs()
	procs["supervisor"].UID = uid
	statuses := func() map[string]*crux.Process { return procs }

	ok := write("supervisor-1.json", `{"agent":"supervisor"}`)
	denied := write("scanner-2.json", `{"agent":"scanner"}`)
	processAgentStatusRequestsOnce(nil, dir, statuses, now)

	r := read(ok)
	if !r.OK || len(r.Agents) != 4 || len(r.Faults) != 1 || r.At != "2026-11-01T12:00:00Z" {
		t.Fatalf("supervisor answer %+v", r)
	}
	if _, err := os.Stat(ok); !os.IsNotExist(err) {
		t.Fatalf("an answered request must be removed, stat err %v", err)
	}
	d := read(denied)
	if d.OK || len(d.Agents) != 0 || !strings.Contains(d.Error, "authorization denied") {
		t.Fatalf("a request naming another agent must be denied without data, got %+v", d)
	}
	if _, err := os.Stat(denied + ".denied"); err != nil {
		t.Fatalf("denied request not set aside: %v", err)
	}
}

// hive-status cannot delete the hive's result in the sticky queue, so the
// relay sweeps settled files once they are older than agentStatusResultTTL.
func TestSweepAgentStatusResults(t *testing.T) {
	dir := t.TempDir()
	// The sweep takes the later of mtime and ctime, and on Linux Chtimes
	// bumps the ctime to the real clock. Sweep from a "now" far enough ahead
	// that every planted mtime is after that ctime, so mtime decides.
	now := time.Now().Add(agentStatusResultTTL + 2*time.Minute)
	old := now.Add(-agentStatusResultTTL - time.Minute)
	files := map[string]time.Time{
		"a-1.result.json":   old, // swept
		"a-2.json.denied":   old, // swept
		"a-3.json.bad":      old, // swept
		"a-4.json.rejected": old, // swept
		"a-5.result.json":   now, // fresh: kept
		"a-6.json":          old, // pending request: kept
	}
	for name, mt := range files {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	sweepAgentStatusResults(nil, dir, now)
	for name := range files {
		_, err := os.Stat(filepath.Join(dir, name))
		kept := err == nil
		want := name == "a-5.result.json" || name == "a-6.json"
		if kept != want {
			t.Errorf("%s: kept=%v, want %v", name, kept, want)
		}
	}
}
