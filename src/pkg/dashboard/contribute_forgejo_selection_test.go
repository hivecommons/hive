package dashboard

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
)

func forgejoSelectionConfig(t *testing.T, s *Server) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0600); err != nil {
		t.Fatal(err)
	}
	s.deps.Config.Project.Forge = config.ForgeForgejo
	s.deps.Config.Forgejo.URL = "https://code.example.com"
	s.deps.Config.Forgejo.Login = "hive-bot"
	s.deps.Config.Forgejo.Integration = &config.ForgejoIntegrationConfig{
		Issuer: "https://hive.example.com", KeyFile: path,
		ContributorLogin:     "relay-bot",
		ContributorAudiences: map[string]string{"myorg/review": "review-audience"},
	}
	// The identity and scope check talks to Forgejo; its own tests are in
	// pkg/forge. Here it answers as a correctly configured integration.
	s.deps.ForgejoContributorCheck = func(_ context.Context, in ForgejoContributorCredentialCheck) error {
		if in.HiveLogin != "hive-bot" || in.ContributorLogin != "relay-bot" || in.Repo == "" {
			return fmt.Errorf("unexpected credential check repo %q", in.Repo)
		}
		return nil
	}
	if s.deps.IssueClaims == nil {
		ledger, err := claims.New("", claims.DefaultPolicy(), claims.Hooks{})
		if err != nil {
			t.Fatal(err)
		}
		ledger.SetAdmissionCheck(func(claims.Request) (string, error) { return "", nil })
		s.deps.IssueClaims = ledger
	}
}

func TestForgejoContributorCatalogQueueAndSelection(t *testing.T) {
	hub, s := covK2Hub(t)
	twoRepoStatus(s)
	hub.assignGate = (&fakeAssignGate{}).read
	forgejoSelectionConfig(t, s)

	repos := s.contributeEligibleRepositories()
	if len(repos) != 1 || repos[0].ID != "forgejo/code.example.com/myorg/review" {
		t.Fatalf("catalog = %+v", repos)
	}
	// A Forgejo repository with its audience is offered, never also refused.
	// The one without an audience is refused for the missing credential.
	refused := s.contributeRefusedRepositories()
	if len(refused) != 1 || refused[0].FullName != "myorg/testsuite" || refused[0].Reason != filterMissingForgejoCredential {
		t.Fatalf("refused = %+v, want only myorg/testsuite as missing_forgejo_credential", refused)
	}
	if queue := hub.ReadyQueue(readyQueueDefaultLimit); len(queue) != 1 || queue[0].Repo != "myorg/review" {
		t.Fatalf("queue = %+v", queue)
	}
	legacy := lockScopeConn(hub, "legacy", "legacy")
	if msg := hub.selectTask(legacy); msg == nil || msg.Type != "task_unavailable" || msg.Filtered[filterForgejoCapabilityRequired] != 1 {
		t.Fatalf("legacy relay was not refused for missing capability: %+v", msg)
	}
	newcomer := lockScopeConn(hub, "newcomer-forgejo", "newcomer-forgejo")
	newcomer.profile.TrustTier = "newcomer"
	newcomer.capabilities = &ContributorCapabilities{RelayCapabilities: []string{"forgejo_contributor_v1"}}
	if msg := hub.selectTask(newcomer); msg == nil || msg.Type != "task_unavailable" || msg.Filtered[filterForgejoTierIneligible] != 1 {
		t.Fatalf("newcomer was not refused for its tier: %+v", msg)
	}
	wrongScope := lockScopeConn(hub, "wrong", "wrong")
	wrongScope.capabilities = &ContributorCapabilities{RelayCapabilities: []string{"forgejo_contributor_v1"}}
	ackScope(wrongScope, 1, repoScopeModeSelected, scopeIDReview)
	if msg := hub.selectTask(wrongScope); msg == nil || msg.Type == "task_assign" {
		t.Fatalf("GitHub scope selected Forgejo work: %+v", msg)
	}
	conn := lockScopeConn(hub, "alice-forgejo", "alice-forgejo")
	conn.capabilities = &ContributorCapabilities{RelayCapabilities: []string{"forgejo_contributor_v1"}}
	ackScope(conn, 1, repoScopeModeSelected, repos[0].ID)
	msg := hub.selectTask(conn)
	if msg == nil || msg.Type != "task_assign" || msg.Repo != "myorg/review" || msg.Forge != "forgejo" || msg.Host != "code.example.com" || msg.ForgeURL != "https://code.example.com" || msg.ForgeLogin != "relay-bot" {
		t.Fatalf("Forgejo assignment = %+v", msg)
	}
	if conn.currentTask == nil || conn.currentTask.Forge != "forgejo" || conn.currentTask.Host != msg.Host || conn.currentTask.ForgeURL != msg.ForgeURL {
		t.Fatalf("stored assignment = %+v", conn.currentTask)
	}
	if len(msg.ContribLabels) != 0 {
		t.Fatalf("Forgejo assignment carries GitHub contributor labels: %v", msg.ContribLabels)
	}
	claim, ok := s.deps.IssueClaims.LookupKey("myorg/review#638")
	if !ok || claim.HolderID != identityOf(conn) || claim.Verified {
		t.Fatalf("Forgejo claim = %+v, present=%v", claim, ok)
	}
	parts := strings.Split(conn.pendingToken, ".")
	if len(parts) != 3 {
		t.Fatalf("pending credential is not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims struct {
		Subject  string `json:"sub"`
		Audience any    `json:"aud"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Subject != "hive:relay-contributor" || !strings.Contains(string(payload), "review-audience") {
		t.Fatalf("unexpected JWT claims: %s", payload)
	}
}

func TestForgejoExternalExecutionFailsClosed(t *testing.T) {
	hub, s := covK2Hub(t)
	twoRepoStatus(s)
	forgejoSelectionConfig(t, s)
	s.status.Repos[0].ActionableIssues[0].(map[string]any)["ext_exec"] = "omp"
	conn := lockScopeConn(hub, "forgejo-external", "forgejo-external")
	conn.capabilities = &ContributorCapabilities{RelayCapabilities: []string{"forgejo_contributor_v1"}}
	msg := hub.selectTask(conn)
	if msg == nil || msg.Type != "task_unavailable" || msg.Filtered[filterForgejoExternalUnsupported] != 1 || msg.Filtered[filterMissingForgejoCredential] != 1 {
		t.Fatalf("external Forgejo work must not dispatch without a credential handoff: %+v", msg)
	}
	if conn.currentTask != nil || conn.pendingToken != "" {
		t.Fatal("refused external work retained a claim or credential")
	}
}

func TestForgejoRequiresAdmittedClaim(t *testing.T) {
	for _, mode := range []string{"missing", "unwired", "refused", "error", "held"} {
		t.Run(mode, func(t *testing.T) {
			hub, s := covK2Hub(t)
			twoRepoStatus(s)
			hub.assignGate = (&fakeAssignGate{}).read
			forgejoSelectionConfig(t, s)
			ledger := s.deps.IssueClaims
			switch mode {
			case "missing":
				s.deps.IssueClaims = nil
			case "unwired":
				ledger.SetAdmissionCheck(nil)
			case "refused":
				ledger.SetAdmissionCheck(func(claims.Request) (string, error) { return "human claim", nil })
			case "error":
				ledger.SetAdmissionCheck(func(claims.Request) (string, error) { return "", fmt.Errorf("unavailable") })
			case "held":
				_, err := ledger.Claim(claims.Request{Repo: "myorg/review", Issue: 638, Holder: "human", Kind: claims.KindHuman})
				if err != nil {
					t.Fatal(err)
				}
			}
			conn := lockScopeConn(hub, "forgejo-claim-"+mode, "forgejo-claim-"+mode)
			conn.capabilities = &ContributorCapabilities{RelayCapabilities: []string{"forgejo_contributor_v1"}}
			msg := hub.selectTask(conn)
			wantFilter := filterAdmission
			if mode == "held" {
				wantFilter = filterInFlight
			}
			if msg == nil || msg.Type != "task_unavailable" || msg.Filtered[wantFilter] != 1 {
				t.Fatalf("claim safety refusal = %+v", msg)
			}
			if conn.currentTask != nil || conn.pendingToken != "" {
				t.Fatal("refused claim retained assignment or credential")
			}
		})
	}
}

func TestForgejoContributorCredentialsFailClosed(t *testing.T) {
	hub, s := covK2Hub(t)
	twoRepoStatus(s)
	hub.assignGate = (&fakeAssignGate{}).read

	forgejoSelectionConfig(t, s)
	for _, tc := range []struct {
		name   string
		mutate func()
	}{
		{"missing audience", func() { delete(s.deps.Config.Forgejo.Integration.ContributorAudiences, "myorg/review") }},
		{"insecure url", func() { s.deps.Config.Forgejo.URL = "http://code.example.com" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forgejoSelectionConfig(t, s)
			tc.mutate()
			if repos := s.contributeEligibleRepositories(); len(repos) != 0 {
				t.Fatalf("catalog = %+v", repos)
			}
			if queue := hub.ReadyQueue(readyQueueDefaultLimit); len(queue) != 0 {
				t.Fatalf("queue = %+v", queue)
			}
			snap := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
			if item, ok := findWithheld(snap.withheld, "myorg/review#638"); !ok || item.Reason != filterMissingForgejoCredential {
				t.Fatalf("credential refusal not explained: %+v", snap.withheld)
			}
			conn := lockScopeConn(hub, tc.name, tc.name)
			conn.capabilities = &ContributorCapabilities{RelayCapabilities: []string{"forgejo_contributor_v1"}}
			if msg := hub.selectTask(conn); msg == nil || msg.Type != "task_unavailable" || msg.Filtered[filterMissingForgejoCredential] != 2 {
				t.Fatalf("credential refusal not reported: %+v", msg)
			}
		})
	}
	forgejoSelectionConfig(t, s)
	s.deps.Config.Forgejo.Integration.KeyFile = filepath.Join(t.TempDir(), "missing")
	conn := lockScopeConn(hub, "bad-key", "bad-key")
	conn.capabilities = &ContributorCapabilities{RelayCapabilities: []string{"forgejo_contributor_v1"}}
	if msg := hub.selectTask(conn); msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableTokenMintFailed {
		t.Fatalf("failed mint = %+v", msg)
	}
	if conn.currentTask != nil || conn.pendingToken != "" {
		t.Fatal("failed mint retained a claim or credential")
	}
	if _, ok := s.deps.IssueClaims.LookupKey("myorg/review#638"); ok {
		t.Fatal("failed mint retained a ledger claim")
	}
}

func TestContributorForgeEligibilityRejectsUnsupportedAndWrongTarget(t *testing.T) {
	_, s := covK2Hub(t)
	twoRepoStatus(s)
	forgejoSelectionConfig(t, s)
	for _, tc := range []struct {
		name   string
		mutate func()
	}{
		{"gitea", func() { s.deps.Config.Project.Forge = config.ForgeGitea }},
		{"gitlab", func() { s.deps.Config.Project.Forge = config.ForgeGitLab }},
		{"other host", func() {
			s.deps.Config.Project.RepoPolicies = []config.RepoPolicy{{Repo: "review", ForgeURL: "https://other.example.com"}}
		}},
		{"duplicate audience", func() {
			s.deps.Config.Forgejo.Integration.ContributorAudiences["myorg/testsuite"] = "review-audience"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forgejoSelectionConfig(t, s)
			s.deps.Config.Project.RepoPolicies = nil
			tc.mutate()
			if repos := s.contributeEligibleRepositories(); len(repos) != 0 {
				t.Fatalf("unsafe catalog = %+v", repos)
			}
		})
	}
}

func TestForgejoResumeRequiresLiveClaimAdmission(t *testing.T) {
	for _, mode := range []string{"admitted", "missing", "unwired", "refused", "error", "no-capability"} {
		t.Run(mode, func(t *testing.T) {
			hub, s := covK2Hub(t)
			twoRepoStatus(s)
			forgejoSelectionConfig(t, s)
			ledger := s.deps.IssueClaims
			switch mode {
			case "missing":
				s.deps.IssueClaims = nil
			case "unwired":
				ledger.SetAdmissionCheck(nil)
			case "refused":
				ledger.SetAdmissionCheck(func(claims.Request) (string, error) { return "human claim", nil })
			case "error":
				ledger.SetAdmissionCheck(func(claims.Request) (string, error) { return "", fmt.Errorf("unavailable") })
			}
			conn := lockScopeConn(hub, "resume-"+mode, "resume-"+mode)
			if mode != "no-capability" {
				conn.capabilities = &ContributorCapabilities{RelayCapabilities: []string{"forgejo_contributor_v1"}}
			}
			server, client := wsPipe(t)
			conn.ws = server
			const taskID = "ct-resume-forgejo"
			if err := hub.recordLeaseForKeyStage(identityOf(conn), taskID, "myorg/review", 638,
				"myorg/review#638", "contributor", "", 7, time.Now(), config.ForgeForgejo); err != nil {
				t.Fatal(err)
			}
			(&wsSession{h: hub, conn: server, contributor: conn}).handleTaskProgress(WSMessage{
				Type: "task_progress", TaskID: taskID, TaskGen: 7, Repo: "myorg/review", Number: 638,
			})
			wire := readWire(t, client)
			if mode == "admitted" {
				if wire["type"] != "token_refresh" || conn.currentTask == nil ||
					conn.currentTask.Forge != config.ForgeForgejo || conn.currentTask.Host != "code.example.com" ||
					conn.currentTask.ForgeURL != "https://code.example.com" {
					t.Fatalf("admitted resume: wire=%v task=%+v", wire, conn.currentTask)
				}
			} else {
				if wire["type"] != "task_revoke" || conn.currentTask != nil ||
					hub.lookupLease(identityOf(conn), taskID, "myorg/review", 638, 7, time.Now()) != nil {
					t.Fatalf("unsafe resume: wire=%v task=%+v", wire, conn.currentTask)
				}
			}
		})
	}
}

func TestForgejoResumeReleasesClaimWhenAdoptionAborts(t *testing.T) {
	for _, mode := range []string{"task changed", "same issue adopted", "lease revoked", "persistence error after revoke"} {
		t.Run(mode, func(t *testing.T) {
			hub, s := covK2Hub(t)
			forgejoSelectionConfig(t, s)
			ledger := s.deps.IssueClaims
			if mode == "persistence error after revoke" {
				blocker := filepath.Join(t.TempDir(), "not-a-dir")
				if err := os.WriteFile(blocker, []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
				var err error
				ledger, err = claims.New(filepath.Join(blocker, "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
				if err == nil {
					t.Fatal("expected ledger persistence error")
				}
				s.deps.IssueClaims = ledger
			}
			conn := lockScopeConn(hub, "resume-race", "resume-race")
			conn.capabilities = &ContributorCapabilities{RelayCapabilities: []string{"forgejo_contributor_v1"}}
			server, client := wsPipe(t)
			conn.ws = server
			identity := identityOf(conn)
			const taskID = "ct-resume-race"
			if err := hub.recordLeaseForKeyStage(identity, taskID, "myorg/review", 638,
				"", "contributor", "", 7, time.Now(), config.ForgeForgejo); err != nil {
				t.Fatal(err)
			}
			other := claims.Request{Repo: "myorg/review", Issue: 639, Holder: conn.profile.GitHubUsername, HolderID: identity, Kind: claims.KindContributor}
			if result, err := ledger.Claim(other); !result.Outcome.Changed() || (err != nil) != (mode == "persistence error after revoke") {
				t.Fatalf("other claim = %+v, %v", result, err)
			}
			ledger.SetAdmissionCheck(func(claims.Request) (string, error) {
				if mode == "task changed" || mode == "same issue adopted" {
					number := 639
					if mode == "same issue adopted" {
						number = 638
					}
					conn.mu.Lock()
					conn.currentTask = &WSTaskAssign{TaskID: "other", Repo: "myorg/review", Number: number}
					conn.mu.Unlock()
				} else {
					hub.revokeLease(identity, taskID)
				}
				return "", nil
			})
			(&wsSession{h: hub, conn: server, contributor: conn}).handleTaskProgress(WSMessage{
				Type: "task_progress", TaskID: taskID, TaskGen: 7, Repo: "myorg/review", Number: 638,
			})
			if mode == "lease revoked" || mode == "persistence error after revoke" {
				if wire := readWire(t, client); wire["type"] != "task_revoke" {
					t.Fatalf("revoked lease response = %v", wire)
				}
			} else if conn.currentTask == nil || conn.currentTask.TaskID != "other" {
				t.Fatalf("competing task lost: %+v", conn.currentTask)
			}
			if claim, ok := ledger.LookupKey("myorg/review#638"); ok != (mode == "same issue adopted") {
				t.Fatalf("aborted resume claim = %+v (live %v), mode %q", claim, ok, mode)
			}
			if claim, ok := ledger.LookupKey("myorg/review#639"); !ok || claim.HolderID != identity {
				t.Fatalf("unrelated claim lost: %+v (live %v)", claim, ok)
			}
		})
	}
}

// TestForgejoCredentialRefusalPutsTheRepoOnCooldown: a Forgejo credential
// that fails its identity or scope check is an operator fix on that
// repository's integration, so the repository goes on the unmintable
// cooldown. The next ready does not repeat the check against Forgejo, and the
// claim from the refused selection is handed back.
func TestForgejoCredentialRefusalPutsTheRepoOnCooldown(t *testing.T) {
	hub, s := covK2Hub(t)
	twoRepoStatus(s)
	hub.assignGate = (&fakeAssignGate{}).read
	forgejoSelectionConfig(t, s)
	checks := 0
	s.deps.ForgejoContributorCheck = func(context.Context, ForgejoContributorCredentialCheck) error {
		checks++
		return fmt.Errorf("credential can write myorg/other")
	}
	conn := lockScopeConn(hub, "alice-forgejo", "alice-forgejo")
	conn.capabilities = &ContributorCapabilities{RelayCapabilities: []string{"forgejo_contributor_v1"}}
	if msg := hub.selectTask(conn); msg == nil || msg.Type == "task_assign" {
		t.Fatalf("refused credential still assigned: %+v", msg)
	}
	if checks != 1 {
		t.Fatalf("credential checks = %d, want 1", checks)
	}
	if !hub.repoUnmintable("myorg/review", time.Now()) {
		t.Fatal("refused repository is not on the unmintable cooldown")
	}
	if conn.currentTask != nil || conn.pendingToken != "" {
		t.Fatal("refused credential left a task or credential on the connection")
	}
	if _, ok := s.deps.IssueClaims.LookupKey("myorg/review#638"); ok {
		t.Fatal("refused credential retained a ledger claim")
	}
	if msg := hub.selectTask(conn); msg == nil || msg.Type == "task_assign" {
		t.Fatalf("second ready assigned the cooled-down repository: %+v", msg)
	}
	if checks != 1 {
		t.Fatalf("credential checks after a second ready = %d, want 1 (cooldown)", checks)
	}
}
