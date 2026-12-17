package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

func TestReviewerQueueRefusedWithoutVerifiedIdentity(t *testing.T) {
	s := localClankerTestServer(t)

	// An unsigned caller gets 401, never the queue.
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/review-queue", nil)
	rec := httptest.NewRecorder()
	s.handleContributeReviewQueue(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous queue request status = %d, want 401", rec.Code)
	}

	// An X-Hive-User header alone is not a server-verified identity and must not
	// open the gate.
	req = httptest.NewRequest(http.MethodGet, "/api/contribute/review-queue", nil)
	req.Header.Set("X-Hive-User", "alice")
	rec = httptest.NewRecorder()
	s.handleContributeReviewQueue(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("header-only queue request status = %d, want 401", rec.Code)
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

// A session's Username is a proven GitHub login only when the GitHub device
// flow minted it. An SSO or other-forge sign-in name that happens to equal a
// granted GitHub login must not inherit that grant, and neither may a session
// whose hub-proven link has lapsed.
func TestVerifiedIdentityTrustsOnlyGitHubSessionUsername(t *testing.T) {
	s := localClankerTestServer(t)
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "alice",
		ContributorID:  "c-alice",
		TrustTier:      "trusted",
	})
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}

	withSession := func(id string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/api/contribute/role-trust?role=reviewer", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: id})
		return req
	}

	sso := s.createUserSession("alice", config.RoleRead)
	if got := s.resolveVerifiedContributorIdentity(withSession(sso)); got != "" {
		t.Fatalf("SSO session named like a granted login resolved to %q, want refusal", got)
	}

	lapsed := s.createUserSessionWithGitHubLogin("alice", config.RoleRead, "alice", time.Now())
	s.sessionMu.Lock()
	s.userSessions[lapsed].GitHubLinkSetAt = time.Now().Add(-sessionGitHubLinkTTL - time.Minute)
	s.sessionMu.Unlock()
	if got := s.resolveVerifiedContributorIdentity(withSession(lapsed)); got != "" {
		t.Fatalf("lapsed link fell back to session Username %q, want refusal", got)
	}

	rec := httptest.NewRecorder()
	s.handleContributeRoleTrust(rec, withSession(sso))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body["allowed"] != false {
		t.Fatalf("SSO session preflight allowed = %v, want false", body["allowed"])
	}

	device := s.createGitHubUserSession("alice", config.RoleRead)
	if got := s.resolveVerifiedContributorIdentity(withSession(device)); got != "alice" {
		t.Fatalf("device-flow session resolved to %q, want alice", got)
	}
}
