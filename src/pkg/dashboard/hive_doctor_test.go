package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/hivedoctor"
)

// resetDoctorCIFailureStore gives each doctor test a clean CI signal store:
// the store is process-global, and residue from an unrelated test would add
// a ci-state signal to the snapshot under assertion.
func resetDoctorCIFailureStore(t *testing.T) {
	t.Helper()
	restore := ghpkg.ResetCIFailureSignalsForTest(nil)
	t.Cleanup(restore)
}

// doctorTestConfig arms the hive-doctor role the way an operator would: the
// agent exists and is enabled, the role is delegatable, and the project names
// a report repo.
func doctorTestConfig() *config.Config {
	return &config.Config{
		Project: config.ProjectConfig{Org: "acme", Repos: []string{"hive-health"}, PrimaryRepo: "acme/hive-health"},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				hivedoctor.RoleHiveDoctor: {Role: hivedoctor.RoleHiveDoctor, Enabled: true},
			},
		},
		Hub: config.HubConfig{ContributeDelegatableRoles: []string{hivedoctor.RoleHiveDoctor}},
	}
}

func TestHiveDoctorRoleClaimDefaultDeny(t *testing.T) {
	hub, _ := covK2Hub(t)
	cfg := hub.server.deps.Config
	cfg.Agents[hivedoctor.RoleHiveDoctor] = config.AgentConfig{Role: hivedoctor.RoleHiveDoctor, Enabled: true}
	// Default config: the role is not delegatable and nobody holds a grant.
	conn := &ContributorConnection{
		profile: &ContributorProfile{
			GitHubUsername: "alice",
			TrustTier:      "merger",
			// Even a grant on the profile does not help while the hive has
			// not listed the role as delegatable: default deny.
			AgentRoleGrants: []string{hivedoctor.RoleHiveDoctor},
		},
		role: hivedoctor.RoleHiveDoctor,
	}
	if ok, reason := hub.roleClaimAllowed(conn, hivedoctor.RoleHiveDoctor); ok {
		t.Fatal("hive-doctor claimable without the hive-wide delegatable allow-list")
	} else if !strings.Contains(reason, "delegation") {
		t.Fatalf("refusal reason = %q, want the delegation allow-list", reason)
	}
}

func TestHiveDoctorRoleClaimGating(t *testing.T) {
	hub, _ := covK2Hub(t)
	cfg := hub.server.deps.Config
	cfg.Agents[hivedoctor.RoleHiveDoctor] = config.AgentConfig{Role: hivedoctor.RoleHiveDoctor, Enabled: true}
	cfg.Hub.ContributeDelegatableRoles = []string{hivedoctor.RoleHiveDoctor}
	cases := []struct {
		name   string
		tier   string
		grants []string
		want   bool
	}{
		{"trusted with grant", "trusted", []string{hivedoctor.RoleHiveDoctor}, true},
		{"trusted without grant is denied", "trusted", nil, false},
		{"contributor tier with grant is denied", "contributor", []string{hivedoctor.RoleHiveDoctor}, false},
		{"merger with grant", "merger", []string{hivedoctor.RoleHiveDoctor}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn := &ContributorConnection{
				profile: &ContributorProfile{
					GitHubUsername:  "alice",
					TrustTier:       tc.tier,
					AgentRoleGrants: tc.grants,
				},
				role: hivedoctor.RoleHiveDoctor,
			}
			got, reason := hub.roleClaimAllowed(conn, hivedoctor.RoleHiveDoctor)
			if got != tc.want {
				t.Fatalf("roleClaimAllowed(tier=%s grants=%v) = %v (%s), want %v", tc.tier, tc.grants, got, reason, tc.want)
			}
		})
	}
}

func TestHiveDoctorNeverMatchesOrdinaryQueueWork(t *testing.T) {
	hub, _ := covK2Hub(t)
	// Even a lane literally named hive-doctor or a title naming the role must
	// not hand ordinary queue work to the doctor: its tasks are dispatched.
	if hub.issueMatchesAgentRole(hivedoctor.RoleHiveDoctor, "hive doctor please check hive doctor things", []string{"hive-doctor"}, hivedoctor.RoleHiveDoctor) {
		t.Fatal("issueMatchesAgentRole matched ordinary queue work for the hive doctor")
	}
}

func TestHiveDoctorReportRepoResolution(t *testing.T) {
	cfg := doctorTestConfig()
	if got, want := hiveDoctorReportRepo(cfg), "acme/hive-health"; got != want {
		t.Fatalf("report repo = %q, want %q", got, want)
	}
	cfg.Governor.FleetReport.Repo = "hivecommons/hive"
	if got := hiveDoctorReportRepo(cfg); got != "hivecommons/hive" {
		t.Fatalf("fleet_report.repo override ignored: %q", got)
	}
	cfg.Governor.FleetReport.Repo = ""
	cfg.Project.PrimaryRepo = ""
	if got := hiveDoctorReportRepo(cfg); got != "acme/hive-health" {
		t.Fatalf("first watched repo fallback = %q", got)
	}
	if got := hiveDoctorReportRepo(nil); got != "" {
		t.Fatalf("nil config = %q, want empty", got)
	}
}

func TestHiveDoctorRoleConfiguredDefaultFalse(t *testing.T) {
	if hiveDoctorRoleConfigured(nil) {
		t.Fatal("nil config armed the doctor")
	}
	cfg := doctorTestConfig()
	if !hiveDoctorRoleConfigured(cfg) {
		t.Fatal("armed config reported not configured")
	}
	// Not delegatable: not armed.
	cfg.Hub.ContributeDelegatableRoles = nil
	if hiveDoctorRoleConfigured(cfg) {
		t.Fatal("role armed without the delegatable allow-list")
	}
	// Disabled agent: not armed.
	cfg.Hub.ContributeDelegatableRoles = []string{hivedoctor.RoleHiveDoctor}
	cfg.Agents[hivedoctor.RoleHiveDoctor] = config.AgentConfig{Role: hivedoctor.RoleHiveDoctor, Enabled: false}
	if hiveDoctorRoleConfigured(cfg) {
		t.Fatal("role armed with a disabled agent")
	}
}

func TestDeepHealthFailing(t *testing.T) {
	ok, failing := deepHealthFailing(map[string]any{
		"status": "degraded",
		"fails":  2,
		"checks": []any{
			map[string]any{"name": "ready", "status": "pass"},
			map[string]any{"name": "github_auth", "status": "fail", "detail": "no auth"},
			map[string]any{"name": "agents", "status": "fail", "detail": "1 down"},
		},
	})
	if ok {
		t.Fatal("degraded deep health read as OK")
	}
	if len(failing) != 2 || failing[0] != "agents" || failing[1] != "github_auth" {
		t.Fatalf("failing checks = %v, want [agents github_auth] sorted", failing)
	}
	ok, failing = deepHealthFailing(map[string]any{"status": "ok", "fails": 0})
	if !ok || len(failing) != 0 {
		t.Fatalf("ok deep health read as failing: %v %v", ok, failing)
	}
	// Absent deep health (very early boot) is not a failure.
	if ok, _ := deepHealthFailing(nil); !ok {
		t.Fatal("absent deep health read as failing")
	}
}

func TestBuildHiveDoctorSnapshotFromStatus(t *testing.T) {
	resetDoctorCIFailureStore(t)
	hub, s := covK2Hub(t)
	s.deps.Config = doctorTestConfig()
	status := &StatusPayload{
		HiveID: "hive-42",
		Governor: FrontendGovernor{
			LaneQueueDepths: map[string]int{"scanner": hivedoctor.QueueBacklogLaneThreshold + 5},
		},
		DeepHealth: map[string]any{
			"status": "degraded",
			"fails":  1,
			"checks": []any{map[string]any{"name": "agents", "status": "fail"}},
		},
	}
	snap := s.buildHiveDoctorSnapshot(status, "v6.200.0", "deadbee")
	if snap.HiveID != "hive-42" || snap.Version != "v6.200.0" || snap.Commit != "deadbee" {
		t.Fatalf("identity wrong: %+v", snap)
	}
	if snap.HealthOK || len(snap.HealthFailing) != 1 || snap.HealthFailing[0] != "agents" {
		t.Fatalf("health wrong: ok=%v failing=%v", snap.HealthOK, snap.HealthFailing)
	}
	if snap.RelaysOnline != 0 || hub == nil {
		t.Fatalf("relay count wrong: %d", snap.RelaysOnline)
	}
	sig := hivedoctor.DeriveSignals(snap)
	if len(sig) != 2 {
		t.Fatalf("derived %d signals, want health and queue-depth: %+v", len(sig), sig)
	}
	keys := []string{sig[0].Key, sig[1].Key}
	if keys[0] != hivedoctor.ClassHealth || keys[1] != hivedoctor.ClassQueueDepth {
		t.Fatalf("signal keys = %v", keys)
	}
}

func TestHiveDoctorSnapshotReportsGitHubOutage(t *testing.T) {
	resetDoctorCIFailureStore(t)
	s := &Server{}
	status := &StatusPayload{GitHubReachability: &ghpkg.ReachabilityStatus{
		State:          ghpkg.ReachabilityStateUnreachable,
		Classification: "timeout",
		LastError:      "egress blocked",
	}}
	snap := s.buildHiveDoctorSnapshot(status, "", "")
	if !snap.GitHubUnreachable || snap.GitHubReachability != "timeout egress blocked" {
		t.Fatalf("GitHub reachability was not carried into the snapshot: %+v", snap)
	}
}

func TestAttachHiveDoctorsHealthyHiveWithNoDoctorsOmitsBlock(t *testing.T) {
	resetDoctorCIFailureStore(t)
	_, s := covK2Hub(t)
	s.deps.Config = doctorTestConfig()
	status := &StatusPayload{HiveID: "hive-42"}
	if block := s.AttachHiveDoctors(status, "v6.1.0", "abc"); block != nil || status.HiveDoctors != nil {
		t.Fatalf("healthy hive with no doctors attached a block: %+v", status.HiveDoctors)
	}
}

func TestAttachHiveDoctorsReportsSignalsAndSnapshot(t *testing.T) {
	resetDoctorCIFailureStore(t)
	_, s := covK2Hub(t)
	s.deps.Config = doctorTestConfig()
	status := &StatusPayload{
		HiveID: "hive-42",
		DeepHealth: map[string]any{
			"status": "degraded",
			"fails":  1,
			"checks": []any{map[string]any{"name": "agents", "status": "fail"}},
		},
	}
	block := s.AttachHiveDoctors(status, "v6.1.0", "abc")
	if block == nil || status.HiveDoctors != block {
		t.Fatal("failing hive attached no block")
	}
	if len(block.Signals) != 1 || block.Signals[0].Key != hivedoctor.ClassHealth {
		t.Fatalf("signals = %+v, want the health signal", block.Signals)
	}
	fields := map[string]string{}
	for _, row := range block.Snapshot {
		fields[row.Field] = row.Value
	}
	for _, want := range []string{"Hive", "Health", "Version", "Commit"} {
		if _, ok := fields[want]; !ok {
			t.Fatalf("snapshot table missing %q: %+v", want, block.Snapshot)
		}
	}
}

// connectDoctorRelay registers a trusted contributor holding the hive-doctor
// grant and connects their relay in the role.
func connectDoctorRelay(t *testing.T, s *Server, tsURL, username string) *websocket.Conn {
	t.Helper()
	token, id := registerWSUser(t, s, username)
	p := findContributor(id)
	if p == nil {
		t.Fatalf("contributor %s not found after register", id)
	}
	p.TrustTier = "trusted"
	p.AgentRoleGrants = []string{hivedoctor.RoleHiveDoctor}
	if err := saveContributorProfile(p); err != nil {
		t.Fatalf("save profile: %v", err)
	}
	conn, _, err := websocket.DefaultDialer.Dial(tsURL, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	readMsg(t, conn) // challenge
	if err := conn.WriteJSON(WSMessage{
		Type:              "auth_response",
		RegistrationToken: token,
		Role:              hivedoctor.RoleHiveDoctor,
		CLIBackend:        "claude",
		Model:             "claude-opus-5-5",
		Capabilities:      &ContributorCapabilities{RelayProtocolVersion: contributorProtocolVersion},
	}); err != nil {
		t.Fatalf("auth write: %v", err)
	}
	if msg := readMsg(t, conn); msg.Type != "auth_ok" {
		t.Fatalf("auth = %s: %s", msg.Type, msg.Reason)
	}
	return conn
}

func doctorFailingStatus() *StatusPayload {
	return &StatusPayload{
		HiveID: "hive-42",
		DeepHealth: map[string]any{
			"status": "degraded",
			"fails":  1,
			"checks": []any{map[string]any{"name": "agents", "status": "fail", "detail": "1 down: scanner"}},
		},
	}
}

func TestHiveDoctorSweepDispatchesDiagnosisTask(t *testing.T) {
	s, ts := setupWSTest(t)
	t.Cleanup(ts.Close)
	if s.deps == nil {
		s.deps = &Dependencies{}
	}
	s.deps.Config = doctorTestConfig()
	s.contributeHub.persistTaskLedgers = false
	resetDoctorCIFailureStore(t)
	conn := connectDoctorRelay(t, s, wsURL(ts), "docalice")

	s.contributeHub.HiveDoctorSweep(s, doctorFailingStatus(), "v6.300.0", "beefcafe")

	msg := readMsg(t, conn)
	if msg.Type != "task_assign" {
		t.Fatalf("expected task_assign, got %s: %s", msg.Type, msg.Reason)
	}
	if msg.Role != hivedoctor.RoleHiveDoctor {
		t.Fatalf("role = %q, want %q", msg.Role, hivedoctor.RoleHiveDoctor)
	}
	if msg.Repo != "acme/hive-health" {
		t.Fatalf("repo = %q, want the report repo", msg.Repo)
	}
	if msg.TaskKey != "hive-doctor/"+hivedoctor.ClassHealth {
		t.Fatalf("task key = %q, want the per-signal key", msg.TaskKey)
	}
	for _, want := range []string{
		"hive-42", "v6.300.0", "beefcafe",
		"hive-doctor-signal:" + hivedoctor.ClassHealth,
		"NEVER merge", "NEVER push to any branch",
	} {
		if !strings.Contains(msg.Prompt, want) {
			t.Fatalf("prompt missing %q", want)
		}
	}
	// The dispatch was recorded: the same signal stays quiet inside the gap.
	s.contributeHub.hiveDoctorMu.Lock()
	last := s.contributeHub.hiveDoctorLastSweep
	state := s.contributeHub.hiveDoctorState
	s.contributeHub.hiveDoctorMu.Unlock()
	if _, ok := state.SignalAt[hivedoctor.ClassHealth]; !ok {
		t.Fatal("sweep did not record the signal dispatch")
	}
	// Reset only the pacing floor, not the signal state: the per-signal gap
	// must still refuse a re-dispatch.
	s.contributeHub.hiveDoctorMu.Lock()
	s.contributeHub.hiveDoctorLastSweep = last.Add(-hivedoctor.SweepInterval)
	s.contributeHub.hiveDoctorMu.Unlock()
	s.contributeHub.HiveDoctorSweep(s, doctorFailingStatus(), "v6.300.0", "beefcafe")
	conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("the same signal was re-dispatched inside the gap")
	}
}

func TestHiveDoctorSweepNeedsConfiguredRole(t *testing.T) {
	hub, s := covK2Hub(t)
	s.deps.Config = doctorTestConfig()
	s.deps.Config.Hub.ContributeDelegatableRoles = nil

	hub.HiveDoctorSweep(s, doctorFailingStatus(), "v6.300.0", "beefcafe")

	hub.hiveDoctorMu.Lock()
	defer hub.hiveDoctorMu.Unlock()
	if !hub.hiveDoctorLastSweep.IsZero() {
		t.Fatal("a hive without the delegatable role started a doctor sweep")
	}
}

func TestHiveDoctorSweepDailyCapHolds(t *testing.T) {
	s, ts := setupWSTest(t)
	t.Cleanup(ts.Close)
	if s.deps == nil {
		s.deps = &Dependencies{}
	}
	s.deps.Config = doctorTestConfig()
	s.contributeHub.persistTaskLedgers = false
	resetDoctorCIFailureStore(t)
	connectDoctorRelay(t, s, wsURL(ts), "docalice")

	// Spend the whole daily budget, then sweep: no dispatch.
	now := time.Now()
	s.contributeHub.hiveDoctorMu.Lock()
	for i := 0; i < hivedoctor.MaxTasksPerDay; i++ {
		s.contributeHub.hiveDoctorState.Dispatches = append(s.contributeHub.hiveDoctorState.Dispatches, now.Add(-time.Duration(i)*time.Minute))
	}
	s.contributeHub.hiveDoctorMu.Unlock()
	s.contributeHub.HiveDoctorSweep(s, doctorFailingStatus(), "v6.300.0", "beefcafe")

	s.contributeHub.hiveDoctorMu.Lock()
	_, recorded := s.contributeHub.hiveDoctorState.SignalAt[hivedoctor.ClassHealth]
	s.contributeHub.hiveDoctorMu.Unlock()
	if recorded {
		t.Fatal("a dispatch was recorded past the daily cap")
	}
}

func TestHiveDoctorConnectedListsRunnerIdentity(t *testing.T) {
	hub, _ := covK2Hub(t)
	conn := &ContributorConnection{
		connID: "c1",
		role:   hivedoctor.RoleHiveDoctor,
		profile: &ContributorProfile{
			ContributorID:   "c-docalice",
			GitHubUsername:  "docalice",
			CLIBackend:      "claude",
			Model:           "claude-opus-5-5",
			TrustTier:       "trusted",
			AgentRoleGrants: []string{hivedoctor.RoleHiveDoctor},
		},
		connectedAt: time.Now(),
	}
	hub.mu.Lock()
	hub.connections["c1"] = conn
	hub.mu.Unlock()
	t.Cleanup(func() {
		hub.mu.Lock()
		delete(hub.connections, "c1")
		hub.mu.Unlock()
	})

	entries := hub.HiveDoctorConnected()
	if len(entries) != 1 {
		t.Fatalf("connected doctors = %d, want 1", len(entries))
	}
	if entries[0].Login != "docalice" || entries[0].ContributorID != "c-docalice" {
		t.Fatalf("entry identity wrong: %+v", entries[0])
	}
	if entries[0].CLIBackend != "claude" || entries[0].TrustTier != "trusted" {
		t.Fatalf("entry detail wrong: %+v", entries[0])
	}
}
