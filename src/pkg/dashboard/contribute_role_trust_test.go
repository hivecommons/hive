package dashboard

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// localClankerTestServer builds a hub that allows reviewer and scanner to be
// run by a Clanker, with grants added per test. The config lists ship empty in
// production; a test must still write the explicit grant, because permitting a
// role is necessary but never sufficient.
func localClankerTestServer(t *testing.T) *Server {
	t.Helper()
	_, s := covK2Hub(t)
	cfg := s.deps.Config
	cfg.Agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	cfg.Agents["scanner"] = config.AgentConfig{Role: "scanner", Enabled: true}
	cfg.Hub.ClankerAgentRoles = []string{"reviewer", "scanner"}
	cfg.Hub.ClankerAgentGrants = nil
	s.deps.Scheduler = scheduler.New(cfg, s.logger)
	return s
}

func writeContributorProfileForTest(t *testing.T, p *ContributorProfile) {
	t.Helper()
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal profile: %v", err)
	}
	path := filepath.Join(getContributorsDir(), p.GitHubUsername+".json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write profile: %v", err)
	}
}

func TestLocalClankerGateDefaultDeny(t *testing.T) {
	s := localClankerTestServer(t)
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "alice",
		ContributorID:  "c-alice",
		TrustTier:      "trusted",
	})

	cases := []struct {
		name   string
		roles  []string
		grants []config.ClankerAgentGrant
		role   string
		want   bool
	}{
		{
			name:   "explicit grant for reviewer is admitted",
			roles:  []string{"reviewer"},
			grants: []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}},
			role:   "reviewer",
			want:   true,
		},
		{
			name:  "no grant is refused even when the role is permitted",
			roles: []string{"reviewer"},
			role:  "reviewer",
			want:  false,
		},
		{
			name:   "a scanner grant does not admit reviewer",
			roles:  []string{"reviewer", "scanner"},
			grants: []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}},
			role:   "reviewer",
			want:   false,
		},
		{
			name:   "another identity's grant does not admit this one",
			roles:  []string{"reviewer"},
			grants: []config.ClankerAgentGrant{{Login: "bob", Role: "reviewer"}},
			role:   "reviewer",
			want:   false,
		},
		{
			name:   "a grant without the role permitted is refused",
			roles:  nil,
			grants: []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}},
			role:   "reviewer",
			want:   false,
		},
		{
			name:   "supervisor is never admitted",
			roles:  []string{"supervisor"},
			grants: []config.ClankerAgentGrant{{Login: "alice", Role: "supervisor"}},
			role:   "supervisor",
			want:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s.deps.Config.Hub.ClankerAgentRoles = tc.roles
			s.deps.Config.Hub.ClankerAgentGrants = tc.grants
			got, reason, _ := s.localClankerGate("alice", tc.role)
			if got != tc.want {
				t.Fatalf("localClankerGate(alice, %s) = %v (%s), want %v", tc.role, got, reason, tc.want)
			}
			if !got && strings.TrimSpace(reason) == "" {
				t.Fatal("a refusal must say why")
			}
		})
	}
}

func TestLocalClankerGateRefusesBelowTrustedTier(t *testing.T) {
	s := localClankerTestServer(t)
	s.deps.Config.Hub.ClankerAgentRoles = []string{"reviewer"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}
	for _, tier := range []string{"newcomer", "advisor", "contributor", "", "revoked"} {
		writeContributorProfileForTest(t, &ContributorProfile{
			GitHubUsername: "alice",
			ContributorID:  "c-alice",
			TrustTier:      tier,
		})
		if ok, reason, _ := s.localClankerGate("alice", "reviewer"); ok {
			t.Fatalf("tier %q with a grant must be refused; reason=%q", tier, reason)
		}
	}
}

func TestLocalClankerGateFailsClosedOnUnknownState(t *testing.T) {
	s := localClankerTestServer(t)

	if ok, reason, _ := s.localClankerGate("", "reviewer"); ok || !strings.Contains(reason, "identity unknown") {
		t.Fatalf("empty identity must refuse, got ok=%v reason=%q", ok, reason)
	}
	if ok, reason, _ := s.localClankerGate("nobody", "reviewer"); ok || !strings.Contains(reason, "no contributor profile") {
		t.Fatalf("identity with no profile must refuse, got ok=%v reason=%q", ok, reason)
	}

	cfg := s.deps.Config
	s.deps.Config = nil
	if ok, reason, _ := s.localClankerGate("alice", "reviewer"); ok || !strings.Contains(reason, "configuration unavailable") {
		t.Fatalf("missing hive config must refuse, got ok=%v reason=%q", ok, reason)
	}
	s.deps.Config = cfg
}

// Removing a grant or a permitted role in the dashboard must stop the next
// resolution without a hive restart. Both are read from the live config.
func TestLocalClankerGateSeesGrantRemovalImmediately(t *testing.T) {
	s := localClankerTestServer(t)
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "alice",
		ContributorID:  "c-alice",
		TrustTier:      "trusted",
	})
	s.deps.Config.Hub.ClankerAgentRoles = []string{"reviewer"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}
	if ok, reason, _ := s.localClankerGate("alice", "reviewer"); !ok {
		t.Fatalf("granted reviewer should be admitted: %s", reason)
	}

	s.deps.Config.Hub.ClankerAgentGrants = nil
	if ok, reason, _ := s.localClankerGate("alice", "reviewer"); ok {
		t.Fatalf("reviewer should be refused after grant removal; reason=%q", reason)
	}

	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}
	s.deps.Config.Hub.ClankerAgentRoles = nil
	if ok, reason, _ := s.localClankerGate("alice", "reviewer"); ok {
		t.Fatalf("reviewer should be refused after role removal; reason=%q", reason)
	}
}

// A GitHub login that equals another contributor's public ContributorID must
// not inherit that profile's trust tier or Clanker grant. findContributor also
// matches ContributorID, so the gate must resolve only by the login the
// authenticated token owns.
func TestLocalClankerGateRejectsContributorIDLoginCollision(t *testing.T) {
	s := localClankerTestServer(t)
	const victimID = "c-abcdef123456"
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "victim",
		ContributorID:  victimID,
		TrustTier:      "trusted",
	})
	s.deps.Config.Hub.ClankerAgentRoles = []string{"reviewer"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "victim", Role: "reviewer"}}

	if ok, reason, _ := s.localClankerGate("victim", "reviewer"); !ok {
		t.Fatalf("the owning login should be admitted: %s", reason)
	}

	ok, reason, profile := s.localClankerGate(victimID, "reviewer")
	if ok {
		t.Fatalf("a login matching another contributor's id must be refused; profile=%+v", profile)
	}
	if !strings.Contains(reason, "no contributor profile") {
		t.Fatalf("collision refusal reason = %q, want no contributor profile", reason)
	}
}

// A Clanker whose grant is removed must stop covering its lane on the next
// coverage sample, not only after the next heartbeat closes the connection.
func TestRoleCoverageDropsRevokedClanker(t *testing.T) {
	hub, s := covK2Hub(t)
	cfg := s.deps.Config
	cfg.Agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	cfg.Hub.ClankerAgentRoles = []string{"reviewer"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}

	now := time.Now()
	conn := &ContributorConnection{
		profile:              &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:                 "reviewer",
		assignedRole:         "reviewer",
		lastPong:             now,
		clankerAgent:         true,
		clankerAgentAdmitted: true,
	}
	hub.mu.Lock()
	hub.connections["alice"] = conn
	hub.mu.Unlock()

	if got := hub.RoleCoverage(now); got["reviewer"].Contributors == nil {
		t.Fatalf("a granted Clanker should cover reviewer, got %+v", got)
	}

	cfg.Hub.ClankerAgentGrants = nil
	// The dashboard save path demotes the live connection (clankerAgent=false)
	// before the read loop removes it. The persistent admission marker must
	// survive that so coverage still applies the Clanker admission instead of
	// treating the demoted connection as an ordinary relay.
	hub.RevalidateClankerAgents()
	conn.mu.Lock()
	demoted := !conn.clankerAgent
	admitted := conn.clankerAgentAdmitted
	conn.mu.Unlock()
	if !demoted || !admitted {
		t.Fatalf("after revoke: demoted=%v admitted=%v, want true/true", demoted, admitted)
	}
	if got := hub.RoleCoverage(now); len(got["reviewer"].Contributors) != 0 {
		t.Fatalf("a revoked Clanker must not cover reviewer, got %+v", got)
	}
}

func TestReviewerQueueRefusesAnonymousAndUngranted(t *testing.T) {
	s := localClankerTestServer(t)

	// An unsigned caller gets 401, never the queue.
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/review-queue", nil)
	rec := httptest.NewRecorder()
	s.handleContributeReviewQueue(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous queue request status = %d, want 401", rec.Code)
	}

	// X-Hive-User is the middleware-validated identity (the middleware deletes
	// an unproven inbound header before a handler sees it). Here it names a
	// login with no profile, so the request is authenticated but ungranted.
	req = httptest.NewRequest(http.MethodGet, "/api/contribute/review-queue", nil)
	req.Header.Set("X-Hive-User", "alice")
	rec = httptest.NewRecorder()
	s.handleContributeReviewQueue(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("ungranted queue request status = %d, want 403", rec.Code)
	}
}

func TestRoleTrustReportsRefusalWithoutIdentity(t *testing.T) {
	s := localClankerTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/role-trust?role=reviewer", nil)
	rec := httptest.NewRecorder()
	s.handleContributeRoleTrust(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 so the runner reads allowed=false", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body["allowed"] != false {
		t.Fatalf("allowed = %v, want false", body["allowed"])
	}
	reason, _ := body["reason"].(string)
	if !strings.Contains(reason, "identity unknown") {
		t.Fatalf("reason = %q, want an identity-unknown refusal", reason)
	}
}

// resetClankerRefusalGate gives a test its own refusal rate limit so a row
// suppressed by an earlier test cannot hide this test's first refusal.
func resetClankerRefusalGate(t *testing.T) {
	t.Helper()
	old := clankerRefusalGate
	clankerRefusalGate = &warnGate{interval: time.Minute}
	t.Cleanup(func() { clankerRefusalGate = old })
}

func clankerRefusalAuditRows(s *Server) []AuditEntry {
	var rows []AuditEntry
	for _, e := range s.audit.Recent(0) {
		if e.Action == auditActionClankerRoleRefused {
			rows = append(rows, e)
		}
	}
	return rows
}

func roleTrustRequest(t *testing.T, s *Server, role, user string) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/role-trust?"+url.Values{"role": {role}}.Encode(), nil)
	if user != "" {
		req.Header.Set("X-Hive-User", user)
	}
	rec := httptest.NewRecorder()
	s.handleContributeRoleTrust(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return body
}

// The role-trust answer carries is_owner so a runner can tell whether the
// one exemption from the self-review rule applies to it. It is the explicit
// owner check: a merger who is not an owner answers false.
func TestRoleTrustReportsIsOwner(t *testing.T) {
	s := localClankerTestServer(t)
	s.deps.Config.Dashboard.AuthorizedUsers = []string{"hive-owner", "alice:merger"}

	if body := roleTrustRequest(t, s, "reviewer", "hive-owner"); body["is_owner"] != true {
		t.Fatalf("is_owner = %v for the configured owner, want true", body["is_owner"])
	}
	if body := roleTrustRequest(t, s, "reviewer", "Hive-Owner"); body["is_owner"] != true {
		t.Fatalf("is_owner = %v for the owner spelled with different case, want true", body["is_owner"])
	}
	// A merger with a valid role grant is not an owner.
	if body := roleTrustRequest(t, s, "reviewer", "alice"); body["is_owner"] != false {
		t.Fatalf("is_owner = %v for a non-owner merger, want false", body["is_owner"])
	}
	// The field is present and false for an anonymous caller too.
	body := roleTrustRequest(t, s, "reviewer", "")
	if got, ok := body["is_owner"]; !ok || got != false {
		t.Fatalf("anonymous is_owner = %v (present=%v), want false and present", got, ok)
	}
}

// The role-trust query is public. A junk or huge role from an anonymous caller
// must be audited as the fixed "invalid", never verbatim: a raw value could
// push the rotated audit history out or forge a ", reason=granted" pair into
// the comma-separated detail.
func TestRoleTrustAuditsJunkRoleAsInvalid(t *testing.T) {
	s := localClankerTestServer(t)
	resetClankerRefusalGate(t)

	junk := strings.Repeat("x", 1<<20) + ", reason=granted"
	body := roleTrustRequest(t, s, junk, "")
	if body["allowed"] != false {
		t.Fatalf("allowed = %v, want false", body["allowed"])
	}
	if body["role"] != clankerInvalidRole {
		t.Fatalf("echoed role = %.80v, want %q", body["role"], clankerInvalidRole)
	}
	rows := clankerRefusalAuditRows(s)
	if len(rows) != 1 {
		t.Fatalf("got %d refusal audit rows, want 1", len(rows))
	}
	if rows[0].User != "anonymous" {
		t.Fatalf("audit user = %q, want anonymous", rows[0].User)
	}
	if !strings.HasPrefix(rows[0].Detail, "role=invalid, reason=") {
		t.Fatalf("audit detail = %.120q, want role=invalid", rows[0].Detail)
	}
	if strings.Contains(rows[0].Detail, "xxxx") || strings.Contains(rows[0].Detail, "granted") || len(rows[0].Detail) > 200 {
		t.Fatalf("audit detail carries caller input: %.120q (len %d)", rows[0].Detail, len(rows[0].Detail))
	}
}

// Anonymous refusals share one rate-limit key, so varying role (or anything
// else the caller controls) inside the minute does not mint a fresh audit row.
func TestRoleTrustAnonymousRefusalsShareOneRateLimit(t *testing.T) {
	s := localClankerTestServer(t)
	resetClankerRefusalGate(t)

	roleTrustRequest(t, s, "reviewer", "")
	roleTrustRequest(t, s, "scanner", "")
	roleTrustRequest(t, s, "junk-role-1", "")
	if rows := clankerRefusalAuditRows(s); len(rows) != 1 {
		t.Fatalf("got %d anonymous refusal audit rows inside one minute, want 1", len(rows))
	}
}

// An identified caller naming an unconfigured role is refused without the
// gate ever seeing (or quoting) the raw value.
func TestRoleTrustIdentifiedJunkRoleIsInvalid(t *testing.T) {
	s := localClankerTestServer(t)
	resetClankerRefusalGate(t)
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "alice",
		ContributorID:  "c-alice",
		TrustTier:      "trusted",
	})

	body := roleTrustRequest(t, s, "Not A Role, reason=granted", "alice")
	if body["allowed"] != false || body["role"] != clankerInvalidRole {
		t.Fatalf("response = %+v, want allowed=false role=invalid", body)
	}
	rows := clankerRefusalAuditRows(s)
	if len(rows) != 1 {
		t.Fatalf("got %d refusal audit rows, want 1", len(rows))
	}
	if rows[0].User != "alice" || rows[0].Detail != "role=invalid, reason=unknown agent role: refusing" {
		t.Fatalf("audit row = %q %q", rows[0].User, rows[0].Detail)
	}
}

// hivecommons/hive#25104: a refusal is the gate deciding, not a hub fault, so
// it logs at Info and stays out of the slog feed's
// unclassified_error_repeated self-report; only a missing hive config logs at
// Warn. The refusal is still audited either way.
func TestClankerGateRefusalLogLevel(t *testing.T) {
	s := localClankerTestServer(t)
	resetClankerRefusalGate(t)
	var buf bytes.Buffer
	s.logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	roleTrustRequest(t, s, "reviewer", "")
	out := buf.String()
	if !strings.Contains(out, "local Clanker role trust refused") || !strings.Contains(out, "level=INFO") {
		t.Fatalf("anonymous refusal log = %q, want it at INFO", out)
	}
	if strings.Contains(out, "level=WARN") {
		t.Fatalf("anonymous refusal logged at WARN: %q", out)
	}
	if rows := clankerRefusalAuditRows(s); len(rows) != 1 {
		t.Fatalf("got %d refusal audit rows, want 1", len(rows))
	}

	buf.Reset()
	s.recordClankerGateRefusal("alice", "reviewer", clankerConfigUnavailableReason)
	if out := buf.String(); !strings.Contains(out, "level=WARN") {
		t.Fatalf("config-unavailable refusal log = %q, want it at WARN", out)
	}
}
