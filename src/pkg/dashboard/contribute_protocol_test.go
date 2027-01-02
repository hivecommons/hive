package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// contribute_protocol_test.go covers the ADDITIVE, backward-compatible
// contributor-protocol extensions from kubestellar/hive#2547 (capability
// DECLARE half) and #2567 (protocol version + server capability set + surface
// identifier). Nothing here exercises routing/gating — those are deliberately
// out of scope (the deferred Gate half of #2547).

// registerWSUser registers a contributor and returns its registration token +
// contributor id, mirroring the flow in contribute_ws_test.go.
func registerWSUser(t *testing.T, s *Server, username string) (token, contributorID string) {
	t.Helper()
	body := `{"github_username":"` + username + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	var reg map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &reg); err != nil {
		t.Fatalf("register unmarshal: %v", err)
	}
	return reg["registration_token"], reg["contributor_id"]
}

// TestWS_AuthOKCarriesVersionAndCapabilities asserts #2567: the server's auth_ok
// advertises the protocol version and its capability set so a client can learn
// what the deployed hub supports without probing.
func TestWS_AuthOKCarriesVersionAndCapabilities(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	token, _ := registerWSUser(t, s, "ver-user")

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	readMsg(t, conn) // challenge
	conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: token, CLIBackend: "claude"})
	authOK := readMsg(t, conn)

	if authOK.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s: %s", authOK.Type, authOK.Reason)
	}
	if authOK.ProtocolVersion != contributorProtocolVersion {
		t.Fatalf("auth_ok protocol_version: want %q, got %q", contributorProtocolVersion, authOK.ProtocolVersion)
	}
	if len(authOK.ServerCapabilities) == 0 {
		t.Fatal("auth_ok must advertise server_capabilities")
	}
	if authOK.ContributeNeedsDecisionLabel == nil || *authOK.ContributeNeedsDecisionLabel != config.DefaultNeedsDecisionLabel {
		t.Fatalf("auth_ok decision label = %v, want %s", authOK.ContributeNeedsDecisionLabel, config.DefaultNeedsDecisionLabel)
	}
	// The advertised set must include the well-known capability tokens.
	want := map[string]bool{
		capTokenRefresh: false, capTaskUnavailableReasons: false,
		capPromptPreview: false, capCapabilityDeclare: false, capNeedsDecisionVerdict: false,
	}
	for _, c := range authOK.ServerCapabilities {
		if _, ok := want[c]; ok {
			want[c] = true
		}
	}
	for c, seen := range want {
		if !seen {
			t.Errorf("auth_ok server_capabilities missing %q", c)
		}
	}
}

// TestWS_ClientDeclaredCapabilitiesStoredAndSurfaced asserts the #2547 declare
// half: a client that DECLARES capabilities has them stored and surfaced
// read-only on the fleet snapshot (FleetClanker), consistent with how
// cli_backend/model/role are surfaced. No routing/gating is asserted.
func TestWS_ClientDeclaredCapabilitiesStoredAndSurfaced(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	token, cid := registerWSUser(t, s, "caps-user")

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	readMsg(t, conn) // challenge
	conn.WriteJSON(WSMessage{
		Type:              "auth_response",
		RegistrationToken: token,
		CLIBackend:        "claude",
		Capabilities: &ContributorCapabilities{
			ContainerRuntime:     "podman",
			OS:                   "linux",
			Arch:                 "arm64",
			AgentCLIVersion:      "1.2.3",
			RelayProtocolVersion: "1.1",
			CredentialType:       "app",
		},
	})
	if authOK := readMsg(t, conn); authOK.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s: %s", authOK.Type, authOK.Reason)
	}

	// Give the hub a moment to register the connection, then read the fleet snapshot.
	deadline := time.Now().Add(2 * time.Second)
	var fc *FleetClanker
	for time.Now().Before(deadline) {
		snap := s.contributeHub.FleetSnapshot()
		for i := range snap.Clankers {
			if snap.Clankers[i].ContributorID == cid {
				fc = &snap.Clankers[i]
				break
			}
		}
		if fc != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if fc == nil {
		t.Fatal("clanker not found in fleet snapshot")
	}
	if fc.Capabilities == nil {
		t.Fatal("declared capabilities were not surfaced on FleetClanker")
	}
	if fc.Capabilities.ContainerRuntime != "podman" ||
		fc.Capabilities.OS != "linux" ||
		fc.Capabilities.Arch != "arm64" ||
		fc.Capabilities.AgentCLIVersion != "1.2.3" ||
		fc.Capabilities.RelayProtocolVersion != "1.1" ||
		fc.Capabilities.CredentialType != "app" {
		t.Fatalf("surfaced capabilities mismatch: %+v", fc.Capabilities)
	}
}

// TestWS_OmittedCapabilitiesUnaffected asserts backward compatibility: a client
// that declares NO capabilities (an existing/unversioned relay) authenticates
// exactly as before and is surfaced with nil capabilities — nothing changes.
func TestWS_OmittedCapabilitiesUnaffected(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	token, cid := registerWSUser(t, s, "legacy-user")

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	readMsg(t, conn) // challenge
	// No Capabilities / ProtocolVersion — exactly today's wire.
	conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: token, CLIBackend: "claude"})
	authOK := readMsg(t, conn)
	if authOK.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s: %s", authOK.Type, authOK.Reason)
	}

	deadline := time.Now().Add(2 * time.Second)
	var fc *FleetClanker
	for time.Now().Before(deadline) {
		snap := s.contributeHub.FleetSnapshot()
		for i := range snap.Clankers {
			if snap.Clankers[i].ContributorID == cid {
				fc = &snap.Clankers[i]
				break
			}
		}
		if fc != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if fc == nil {
		t.Fatal("clanker not found in fleet snapshot")
	}
	if fc.Capabilities != nil {
		t.Fatalf("a client that declared nothing must surface nil capabilities, got %+v", fc.Capabilities)
	}
}

// TestWS_DeclaredCapabilitiesInFleetAPIPayload asserts the #2547 declare half is
// visible where an operator actually reads it: the /api/contribute/fleet HTTP JSON
// payload (what the Operations tab hydrates from), not just the in-process
// FleetSnapshot(). A connected client that declared capabilities has them present
// under clankers[].capabilities in the served JSON.
func TestWS_DeclaredCapabilitiesInFleetAPIPayload(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	token, cid := registerWSUser(t, s, "fleetapi-user")

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	readMsg(t, conn) // challenge
	conn.WriteJSON(WSMessage{
		Type:              "auth_response",
		RegistrationToken: token,
		CLIBackend:        "claude",
		Capabilities: &ContributorCapabilities{
			ContainerRuntime: "podman",
			OS:               "linux",
			CredentialType:   "pat",
		},
	})
	if authOK := readMsg(t, conn); authOK.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s: %s", authOK.Type, authOK.Reason)
	}

	// Poll the real HTTP endpoint until the connection is registered, then assert
	// the served JSON carries the declared capabilities under this clanker.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		req := httptest.NewRequest(http.MethodGet, "/api/contribute/fleet", nil)
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("fleet endpoint: got %d: %s", w.Code, w.Body.String())
		}
		var resp struct {
			Clankers []FleetClanker `json:"clankers"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("invalid fleet JSON: %v", err)
		}
		for i := range resp.Clankers {
			if resp.Clankers[i].ContributorID != cid {
				continue
			}
			caps := resp.Clankers[i].Capabilities
			if caps == nil {
				t.Fatal("declared capabilities missing from /api/contribute/fleet payload")
			}
			if caps.ContainerRuntime != "podman" || caps.OS != "linux" || caps.CredentialType != "pat" {
				t.Fatalf("fleet payload capabilities mismatch: %+v", caps)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("clanker not found in /api/contribute/fleet payload")
}

// TestWS_ProtocolVersionOnlyClientFoldsIn asserts a version-only client (sends a
// top-level protocol_version but no capabilities object) still has its protocol
// version stored + surfaced, so an intentionally-degrading newer client is
// recorded. Additive.
func TestWS_ProtocolVersionOnlyClientFoldsIn(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	token, cid := registerWSUser(t, s, "veronly-user")

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	readMsg(t, conn) // challenge
	conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: token, CLIBackend: "claude", ProtocolVersion: "9.9"})
	if authOK := readMsg(t, conn); authOK.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s: %s", authOK.Type, authOK.Reason)
	}

	deadline := time.Now().Add(2 * time.Second)
	var fc *FleetClanker
	for time.Now().Before(deadline) {
		snap := s.contributeHub.FleetSnapshot()
		for i := range snap.Clankers {
			if snap.Clankers[i].ContributorID == cid {
				fc = &snap.Clankers[i]
				break
			}
		}
		if fc != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if fc == nil || fc.Capabilities == nil {
		t.Fatal("version-only client should surface capabilities carrying the protocol version")
	}
	if fc.Capabilities.RelayProtocolVersion != "9.9" {
		t.Fatalf("relay_protocol_version: want 9.9, got %q", fc.Capabilities.RelayProtocolVersion)
	}
}

// TestWS_DeclaredCapabilitiesDoNotAlterTrust is the load-bearing guarantee of the
// #2547 declare half: a self-declared capability map is ADDITIVE and is NEVER a
// trust signal. A client can claim anything (a privileged-looking credential_type,
// any runtime), and the hub must grant EXACTLY the trust tier and permissions it
// would grant a client that declared nothing — the auth_ok tier/permissions derive
// solely from the persisted profile (TrustTier), never from a client-supplied
// capability field. This asserts the declaration does not elevate (or change at
// all) the permission decision.
func TestWS_DeclaredCapabilitiesDoNotAlterTrust(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	// authOnce connects a freshly-registered newcomer, optionally declaring rich
	// capabilities, and returns the trust tier + permissions the hub granted.
	authOnce := func(username string, caps *ContributorCapabilities) (tier string, perms []string) {
		t.Helper()
		token, _ := registerWSUser(t, s, username)
		conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.Close()
		readMsg(t, conn) // challenge
		conn.WriteJSON(WSMessage{
			Type:              "auth_response",
			RegistrationToken: token,
			CLIBackend:        "claude",
			Capabilities:      caps,
		})
		authOK := readMsg(t, conn)
		if authOK.Type != "auth_ok" {
			t.Fatalf("expected auth_ok, got %s: %s", authOK.Type, authOK.Reason)
		}
		return authOK.TrustTier, authOK.Permissions
	}

	// Baseline: a client that declares nothing (an unversioned relay).
	baseTier, basePerms := authOnce("notrust-plain", nil)

	// A client that declares a rich, deliberately privileged-LOOKING posture —
	// "app" credential type, a container runtime, etc. None of this may buy trust.
	richTier, richPerms := authOnce("notrust-rich", &ContributorCapabilities{
		ContainerRuntime:     "docker",
		OS:                   "linux",
		Arch:                 "amd64",
		AgentCLIVersion:      "9.9.9",
		RelayProtocolVersion: "1.1",
		CredentialType:       "app",
	})

	if richTier != baseTier {
		t.Fatalf("declared capabilities altered trust tier: declared=%q, undeclared=%q", richTier, baseTier)
	}
	if strings.Join(richPerms, ",") != strings.Join(basePerms, ",") {
		t.Fatalf("declared capabilities altered permissions: declared=%v, undeclared=%v", richPerms, basePerms)
	}
	// Both must be the unprivileged newcomer default — declaring did not elevate.
	if baseTier != "newcomer" {
		t.Fatalf("expected a freshly-registered contributor to be newcomer, got %q", baseTier)
	}
}

// TestWS_UnknownMessageTypeIgnored asserts forward compatibility: an unknown
// message type is silently ignored (dropped by the read-loop's default), so a
// newer peer can introduce new message types without breaking an older peer.
func TestWS_UnknownMessageTypeIgnored(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	token, _ := registerWSUser(t, s, "future-user")

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	readMsg(t, conn) // challenge
	conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: token, CLIBackend: "claude"})
	if authOK := readMsg(t, conn); authOK.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s", authOK.Type)
	}

	// Send a message type this server has never heard of. It must be ignored, not
	// close the connection: a subsequent legitimate "ready" must still be served.
	conn.WriteJSON(map[string]any{"type": "some_future_message_v99", "foo": "bar"})
	conn.WriteJSON(WSMessage{Type: "ready", Seq: 99})

	// The connection is still alive if the hub still counts us active.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if s.contributeHub.ActiveCount() == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("connection dropped after an unknown message type — must be ignored (forward-compatible)")
}

// TestContributeStatus_CarriesSurfaceAndVersion asserts #2567 on the status
// response: it now carries a surface discriminator plus the api/protocol version
// (and a served SHA), while keeping every pre-existing field unchanged
// (backward-compatible). Default (not hub-proxied) reports "hub".
func TestContributeStatus_CarriesSurfaceAndVersion(t *testing.T) {
	setupContributeEnv(t)
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()

	req := httptest.NewRequest(http.MethodGet, "/api/contribute/status", nil)
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	// Pre-existing fields unchanged (backward-compatible).
	if resp["hub"] != "online" {
		t.Errorf("expected hub=online, got %v", resp["hub"])
	}
	// New additive discriminators.
	if resp["surface"] != surfaceHub {
		t.Errorf("expected surface=%q, got %v", surfaceHub, resp["surface"])
	}
	if resp["api_version"] != contributorProtocolVersion {
		t.Errorf("expected api_version=%q, got %v", contributorProtocolVersion, resp["api_version"])
	}
	if _, ok := resp["served_sha"]; !ok {
		t.Error("expected served_sha field to be present")
	}
	if got := w.Header().Get("X-Hive-Contribute-Protocol"); got != contributorProtocolVersion {
		t.Errorf("expected X-Hive-Contribute-Protocol=%q, got %q", contributorProtocolVersion, got)
	}
}

// ── #2547 ROUTE: declarations may avoid explicit task mismatches only ─────
//
// ROUTE is now deliberately narrow: a client declaration may only withhold a
// task whose labels state explicit requirements contradicted by the client.
// Unlabeled work and undeclared clients preserve the previous assignment path.

// richDeclaration returns a fully-populated, privileged-LOOKING capability
// declaration. Nothing in it may buy — or cost — an assignment.
func richDeclaration() *ContributorCapabilities {
	return &ContributorCapabilities{
		ContainerRuntime:     "docker",
		OS:                   "linux",
		Arch:                 "amd64",
		AgentCLIVersion:      "9.9.9",
		RelayProtocolVersion: "1.1",
		CredentialType:       "app",
	}
}

// TestSelectTask_DeclaredCapabilitiesDoNotAffectUnrequiredWork asserts that
// plain work is unchanged by a capability declaration.
func TestSelectTask_DeclaredCapabilitiesDoNotAffectUnrequiredWork(t *testing.T) {
	hub, s := covK2Hub(t)
	s.statusMu.Lock()
	s.status = &StatusPayload{
		Repos: []FrontendRepo{{
			Name: "repo1",
			Full: "myorg/repo1",
			ActionableIssues: []any{
				map[string]any{
					"number": float64(10),
					"title":  "Issue A (head of scan order)",
					"url":    "https://github.com/myorg/repo1/issues/10",
					"author": "someone",
				},
				map[string]any{
					"number": float64(20),
					"title":  "Issue B",
					"url":    "https://github.com/myorg/repo1/issues/20",
					"author": "someone",
				},
			},
		}},
	}
	s.statusMu.Unlock()

	mkConn := func(user string, caps *ContributorCapabilities) *ContributorConnection {
		return &ContributorConnection{
			profile:      &ContributorProfile{GitHubUsername: user, ContributorID: "c-" + user, TrustTier: "contributor"},
			lastPong:     time.Now(),
			capabilities: caps,
		}
	}

	declared := hub.selectTask(mkConn("cap-rich", richDeclaration()))
	// The first pick's lease now holds its item against every OTHER contributor
	// for as long as it is re-adoptable (#7773), so the second contributor would
	// correctly be steered to the next item. This test asks whether DECLARING
	// changes the pick, not whether two contributors can share one item, so the
	// first assignment is released — as task_complete/task_failed would — before
	// the second contributor asks.
	if declared != nil {
		hub.revokeLease("c-cap-rich", declared.TaskID)
	}
	undeclared := hub.selectTask(mkConn("cap-none", nil))
	for name, msg := range map[string]*WSMessage{"declared": declared, "undeclared": undeclared} {
		if msg == nil || msg.Type != "task_assign" {
			t.Fatalf("%s: expected a task_assign, got %+v", name, msg)
		}
	}
	if declared.Repo != undeclared.Repo || declared.Number != undeclared.Number {
		t.Fatalf("declaring capabilities changed the selection: declared=%s#%d, undeclared=%s#%d",
			declared.Repo, declared.Number, undeclared.Repo, undeclared.Number)
	}

	// Same contributor, before vs after declaring: the pick must not move. The
	// held task is released the way the task_failed/complete handlers do —
	// clear currentTask AND revoke the lease (#29086: a live lease now holds
	// its item against the holder's own next ask too, so clearing currentTask
	// alone would leave the pick withheld as in_flight) — WITHOUT recording a
	// failure or completion, so the queue state seen by the second pass is
	// identical to the first.
	conn := mkConn("cap-flip", nil)
	before := hub.selectTask(conn)
	if before != nil {
		hub.revokeLease("c-cap-flip", before.TaskID)
	}
	conn.mu.Lock()
	conn.currentTask = nil
	conn.mu.Unlock()
	conn.capabilities = richDeclaration()
	after := hub.selectTask(conn)
	if before == nil || after == nil || before.Type != "task_assign" || after.Type != "task_assign" {
		t.Fatalf("expected task_assign both times, got before=%+v, after=%+v", before, after)
	}
	if before.Repo != after.Repo || before.Number != after.Number {
		t.Fatalf("declaring capabilities mid-session changed the selection: before=%s#%d, after=%s#%d",
			before.Repo, before.Number, after.Repo, after.Number)
	}
}

// TestSelectTask_IsolationClassNeverGates guards #12200: the isolation class is
// display-only, so two contributors that differ ONLY in it get the same pick,
// for work with requirements and without.
func TestSelectTask_IsolationClassNeverGates(t *testing.T) {
	hub, s := covK2Hub(t)
	s.statusMu.Lock()
	s.status = &StatusPayload{
		Repos: []FrontendRepo{{
			Name: "repo1",
			Full: "myorg/repo1",
			ActionableIssues: []any{
				map[string]any{
					"number": float64(10),
					"title":  "Needs Docker",
					"url":    "https://github.com/myorg/repo1/issues/10",
					"labels": []string{"needs-docker", "os/linux"},
					"author": "someone",
				},
				map[string]any{
					"number": float64(20),
					"title":  "Plain work",
					"url":    "https://github.com/myorg/repo1/issues/20",
					"author": "someone",
				},
			},
		}},
	}
	s.statusMu.Unlock()

	for _, base := range []ContributorCapabilities{
		*richDeclaration(),
		{ContainerRuntime: "podman", OS: "linux", Arch: "amd64"},
	} {
		krunCaps := base
		krunCaps.IsolationClass = "microvm-krun"
		plainCaps := base
		mkConn := func(user string, caps ContributorCapabilities) *ContributorConnection {
			return &ContributorConnection{
				profile:      &ContributorProfile{GitHubUsername: user, ContributorID: "c-" + user, TrustTier: "contributor"},
				lastPong:     time.Now(),
				cliBackend:   "copilot",
				capabilities: &caps,
			}
		}
		krun := hub.selectTask(mkConn("iso-krun-"+base.ContainerRuntime, krunCaps))
		if krun != nil && krun.Type == "task_assign" {
			hub.revokeLease("c-iso-krun-"+base.ContainerRuntime, krun.TaskID)
		}
		plain := hub.selectTask(mkConn("iso-plain-"+base.ContainerRuntime, plainCaps))
		if plain != nil && plain.Type == "task_assign" {
			hub.revokeLease("c-iso-plain-"+base.ContainerRuntime, plain.TaskID)
		}
		if krun == nil || plain == nil {
			t.Fatalf("%s: expected a selection result both times, got krun=%+v plain=%+v", base.ContainerRuntime, krun, plain)
		}
		if krun.Type != plain.Type || krun.Reason != plain.Reason || krun.Repo != plain.Repo || krun.Number != plain.Number {
			t.Fatalf("%s: isolation class changed the selection: krun=%s %s#%d (%s), plain=%s %s#%d (%s)",
				base.ContainerRuntime, krun.Type, krun.Repo, krun.Number, krun.Reason,
				plain.Type, plain.Repo, plain.Number, plain.Reason)
		}
	}
}

// TestWS_IsolationClassDoesNotAlterAdmission guards #12200 on the admission
// side: declaring an isolation class buys no trust tier or permission.
func TestWS_IsolationClassDoesNotAlterAdmission(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	authOnce := func(username string, caps *ContributorCapabilities) (string, string, []string) {
		t.Helper()
		token, _ := registerWSUser(t, s, username)
		conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.Close()
		readMsg(t, conn) // challenge
		conn.WriteJSON(WSMessage{
			Type:              "auth_response",
			RegistrationToken: token,
			CLIBackend:        "claude",
			Capabilities:      caps,
		})
		authOK := readMsg(t, conn)
		return authOK.Type, authOK.TrustTier, authOK.Permissions
	}

	base := ContributorCapabilities{ContainerRuntime: "none", OS: "linux", Arch: "amd64"}
	krun := base
	krun.IsolationClass = "microvm-krun"
	plainType, plainTier, plainPerms := authOnce("iso-admit-plain", &base)
	krunType, krunTier, krunPerms := authOnce("iso-admit-krun", &krun)
	if plainType != "auth_ok" || krunType != "auth_ok" {
		t.Fatalf("expected auth_ok both times, got plain=%s krun=%s", plainType, krunType)
	}
	if krunTier != plainTier {
		t.Fatalf("isolation class altered trust tier: krun=%q, plain=%q", krunTier, plainTier)
	}
	if strings.Join(krunPerms, ",") != strings.Join(plainPerms, ",") {
		t.Fatalf("isolation class altered permissions: krun=%v, plain=%v", krunPerms, plainPerms)
	}
}

// selectionFuncBody returns the source of the named ContributeWSHub method,
// from its func line to the first column-0 closing brace — the same extraction
// the F14 owner-gate invariant tests use on api_contribute.go.
func selectionFuncBody(t *testing.T, src, name string) string {
	t.Helper()
	i := strings.Index(src, "func (h *ContributeWSHub) "+name+"(")
	if i < 0 {
		t.Fatalf("%s not found in the selection sources — it was renamed or removed; update this test deliberately, do not delete the case", name)
	}
	j := strings.Index(src[i:], "\n}\n")
	if j < 0 {
		t.Fatalf("could not find the end of %s", name)
	}
	return src[i : i+j]
}

func TestSelectTask_SkipsExplicitCapabilityMismatch(t *testing.T) {
	hub, s := covK2Hub(t)
	s.statusMu.Lock()
	s.status = &StatusPayload{
		Repos: []FrontendRepo{{
			Name: "repo1",
			Full: "myorg/repo1",
			ActionableIssues: []any{
				map[string]any{
					"number": float64(10),
					"title":  "Needs containers",
					"url":    "https://github.com/myorg/repo1/issues/10",
					"labels": []string{"needs-container"},
					"author": "someone",
				},
				map[string]any{
					"number": float64(20),
					"title":  "Plain work",
					"url":    "https://github.com/myorg/repo1/issues/20",
					"author": "someone",
				},
			},
		}},
	}
	s.statusMu.Unlock()

	conn := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "cap-none", ContributorID: "c-cap-none", TrustTier: "contributor"},
		lastPong:     time.Now(),
		cliBackend:   "copilot",
		capabilities: &ContributorCapabilities{ContainerRuntime: "none", OS: "linux", Arch: "amd64"},
	}
	msg := hub.selectTask(conn)
	if msg == nil || msg.Type != "task_assign" {
		t.Fatalf("expected fallback task_assign, got %+v", msg)
	}
	if msg.Number != 20 {
		t.Fatalf("assigned issue #%d, want #20 after skipping needs-container mismatch", msg.Number)
	}
}

func TestSelectTask_AllCapabilityMismatchesReturnsReason(t *testing.T) {
	hub, s := covK2Hub(t)
	s.statusMu.Lock()
	s.status = &StatusPayload{
		Repos: []FrontendRepo{{
			Name: "repo1",
			Full: "myorg/repo1",
			ActionableIssues: []any{map[string]any{
				"number": float64(10),
				"title":  "Needs Docker",
				"url":    "https://github.com/myorg/repo1/issues/10",
				"labels": []string{"needs-docker"},
				"author": "someone",
			}},
		}},
	}
	s.statusMu.Unlock()

	conn := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "podman", ContributorID: "c-podman", TrustTier: "contributor"},
		lastPong:     time.Now(),
		cliBackend:   "copilot",
		capabilities: &ContributorCapabilities{ContainerRuntime: "podman"},
	}
	msg := hub.selectTask(conn)
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableCapabilityMismatch {
		t.Fatalf("expected task_unavailable/%s, got %+v", taskUnavailableCapabilityMismatch, msg)
	}
}

func TestSelectTask_CloseOnlyIssueNeedsVerifiedPermission(t *testing.T) {
	hub, s := covK2Hub(t)
	permissionReads := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		permissionReads++
		if r.URL.Path != "/repos/myorg/repo1/collaborators/alice/permission" {
			t.Errorf("permission request path = %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"permission":"read"}`))
	}))
	defer api.Close()
	s.deps.GHClient = ghpkg.NewClientForTest(api.URL, "myorg", []string{"repo1"}, slog.Default())
	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: []FrontendRepo{{
		Name: "repo1",
		Full: "myorg/repo1",
		ActionableIssues: []any{map[string]any{
			"number": float64(10),
			"title":  "Verified duplicate checklist",
			"url":    "https://github.com/myorg/repo1/issues/10",
			"labels": []string{ghpkg.AlreadyDoneLabel},
			"author": "hive",
		}},
	}}}
	s.statusMu.Unlock()
	conn := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "contributor"},
		lastPong: time.Now(),
	}

	msg := hub.selectTask(conn)
	if msg == nil || msg.Type != "task_unavailable" || msg.Filtered[filterClosePermission] != 1 {
		t.Fatalf("close-only issue was not capability-gated: %+v", msg)
	}
	if permissionReads != 1 {
		t.Fatalf("permission reads = %d, want one", permissionReads)
	}
}

func TestSelectTask_UnreadStandingDirectionNeedsVerifiedPermission(t *testing.T) {
	hub, s := covK2Hub(t)
	permissionReads := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		permissionReads++
		if r.URL.Path != "/repos/myorg/repo1/collaborators/alice/permission" {
			t.Errorf("permission request path = %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"permission":"read"}`))
	}))
	defer api.Close()
	s.deps.GHClient = ghpkg.NewClientForTest(api.URL, "myorg", []string{"repo1"}, slog.Default())
	s.stageStore = stagelabels.NewStore("", nil)
	s.stageStore.NoteDirection(stagelabels.Key("myorg/repo1", 10), time.Now().Add(-time.Minute), false)
	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: []FrontendRepo{{
		Name: "repo1",
		Full: "myorg/repo1",
		ActionableIssues: []any{map[string]any{
			"number": float64(10),
			"title":  "Directed work without enumerated text",
			"url":    "https://github.com/myorg/repo1/issues/10",
			"labels": []string{"bug"},
			"author": "hive",
		}},
	}}}
	s.statusMu.Unlock()
	conn := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "contributor"},
		lastPong: time.Now(),
	}

	msg := hub.selectTask(conn)
	if msg == nil || msg.Type != "task_unavailable" || msg.Filtered[filterClosePermission] != 1 {
		t.Fatalf("unread standing direction was not capability-gated: %+v", msg)
	}
	if permissionReads != 1 {
		t.Fatalf("permission reads = %d, want one", permissionReads)
	}
}

func TestSelectTask_RunStageRequiresCapability(t *testing.T) {
	hub, s := covK2Hub(t)
	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: []FrontendRepo{{
		Name: "repo1",
		Full: "myorg/repo1",
		ActionableIssues: []any{map[string]any{
			"source_type": "run",
			"external_id": "run-8297:spec",
			"number":      float64(0),
			"title":       "spec: staged run",
			"url":         "https://example.invalid/runs/run-8297",
			"labels":      []string{"hive-run", "stage/spec"},
			"author":      "hive",
			"stage":       StageSpec,
		}},
	}}}
	s.statusMu.Unlock()

	conn := &ContributorConnection{
		profile:    &ContributorProfile{GitHubUsername: "old", ContributorID: "c-old-run", TrustTier: "contributor"},
		lastPong:   time.Now(),
		cliBackend: "copilot",
	}
	msg := hub.selectTask(conn)
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableCapabilityMismatch {
		t.Fatalf("expected task_unavailable/%s, got %+v", taskUnavailableCapabilityMismatch, msg)
	}
}

func TestSelectTask_RunStageAssignsStageAndLease(t *testing.T) {
	hub, s := covK2Hub(t)
	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: []FrontendRepo{{
		Name: "repo1",
		Full: "myorg/repo1",
		ActionableIssues: []any{map[string]any{
			"source_type": "run",
			"external_id": "run-8297:spec",
			"number":      float64(0),
			"title":       "spec: staged run",
			"url":         "https://example.invalid/runs/run-8297",
			"labels":      []string{"hive-run", "stage/spec"},
			"author":      "hive",
			"stage":       StageSpec,
		}},
	}}}
	s.statusMu.Unlock()

	conn := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "new", ContributorID: "c-new-run", TrustTier: "contributor"},
		lastPong:     time.Now(),
		cliBackend:   "copilot",
		capabilities: &ContributorCapabilities{RelayCapabilities: []string{capRunStage}},
	}
	msg := hub.selectTask(conn)
	if msg == nil || msg.Type != "task_assign" {
		t.Fatalf("expected run-stage task_assign, got %+v", msg)
	}
	if msg.Stage != StageSpec || msg.TaskGen == 0 {
		t.Fatalf("task_assign stage/gen = %q/%d, want spec and nonzero", msg.Stage, msg.TaskGen)
	}
	lease := hub.lookupLease(identityOf(conn), msg.TaskID, msg.Repo, msg.Number, msg.TaskGen, time.Now())
	if lease == nil {
		t.Fatal("run-stage assignment did not record a re-adoptable lease")
	}
	if lease.stage != StageSpec {
		t.Fatalf("lease stage = %q, want %q", lease.stage, StageSpec)
	}
}

func TestSelectTask_UndeclaredCapabilitiesStillReceiveRequiredWork(t *testing.T) {
	hub, s := covK2Hub(t)
	s.statusMu.Lock()
	s.status = &StatusPayload{
		Repos: []FrontendRepo{{
			Name: "repo1",
			Full: "myorg/repo1",
			ActionableIssues: []any{map[string]any{
				"number": float64(10),
				"title":  "Needs Docker",
				"url":    "https://github.com/myorg/repo1/issues/10",
				"labels": []string{"needs-docker"},
				"author": "someone",
			}},
		}},
	}
	s.statusMu.Unlock()

	conn := &ContributorConnection{
		profile:    &ContributorProfile{GitHubUsername: "old", ContributorID: "c-old", TrustTier: "contributor"},
		lastPong:   time.Now(),
		cliBackend: "copilot",
	}
	msg := hub.selectTask(conn)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 10 {
		t.Fatalf("undeclared client must keep receiving work, got %+v", msg)
	}
}

// selectionSources returns the concatenated source of every file that now holds
// a selection entry point. selectTask moved to contribute_select.go in the
// #7491 god-file split while RequeueContributorTask stayed in contribute_ws.go,
// so the source-level no-routing scans must read both files or they would stop
// finding their subject (selectionFuncBody fatals in that case, deliberately).
func selectionSources(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	for _, name := range []string{"contribute_ws.go", "contribute_select.go"} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		b.Write(raw)
		b.WriteString("\n")
	}
	return b.String()
}

// TestSelectionPathsUseDeclaredCapabilitiesOnlyThroughRouteHelper is the
// source-level guard: selection may consult declarations only through the
// explicit #2547 fit helper, not through ad-hoc field reads.
func TestSelectionPathsUseDeclaredCapabilitiesOnlyThroughRouteHelper(t *testing.T) {
	raw, err := os.ReadFile("contribute_ws.go")
	if err != nil {
		t.Fatalf("read contribute_ws.go: %v", err)
	}
	src := string(raw)

	// Positive control (a): the declared-capability plumbing genuinely lives in
	// this file, so a read inside the selection bodies below would be visible to
	// the scan. If storage moved, re-point the test rather than deleting it.
	if !strings.Contains(src, "capabilities *ContributorCapabilities") {
		t.Fatal("contribute_ws.go no longer stores declared capabilities — the DECLARE-half storage moved; update this test deliberately")
	}

	for _, name := range []string{"selectTask", "selectTaskPass", "RequeueContributorTask"} {
		body := selectionFuncBody(t, selectionSources(t), name)
		// Positive control (b): the extraction really captured the selection body.
		if name == "selectTaskPass" && !strings.Contains(body, "candidates") {
			t.Fatal("extracted selectTask body has no candidate collection — extraction is wrong; fix the test")
		}
		lower := strings.ToLower(body)
		if strings.Contains(lower, "capabilit") && !strings.Contains(body, "capabilityRoutingInputs") {
			t.Errorf("%s references client capabilities outside the route helper", name)
		}
	}
}

// TestOpsPage_DeclaredCapabilitiesLabeledSelfReported asserts the fleet view
// keeps the self-reported framing visible at the point of use (#2547 risk
// section: a capability map that reads like a verified inventory is worse than
// honest ignorance). The rendered Operations page must carry the renderer, the
// explicit "declares:" prefix, and the advisory-only labeling — and the
// renderer must actually be wired into the clanker row render.
func TestOpsPage_DeclaredCapabilitiesLabeledSelfReported(t *testing.T) {
	body := renderContributePage(t)
	for _, want := range []string{
		"function capabilityLine",        // the renderer exists
		"declares:",                      // explicit self-report prefix on the row
		"clanker-declares",               // stable hook class for the line
		"Self-declared by the client",    // labeling at the point of use
		"never routes, gates, or trusts", // the no-routing / not-a-trust-signal statement
		"caps.isolation_class",           // the krun isolation class is shown (#12200)
	} {
		if !strings.Contains(body, want) {
			t.Errorf("ops page missing %q — declared capabilities must stay labeled self-reported (#2547)", want)
		}
	}
	if !strings.Contains(body, "capabilityLine(c.capabilities)") {
		t.Error("renderClankers no longer renders capabilityLine(c.capabilities) — the declared posture is stored but not displayed")
	}
}

// TestRelayVersionCompare tests the semantic version comparison for relay
// versions (e.g. "v6.242.0").
func TestRelayVersionCompare(t *testing.T) {
	tests := []struct {
		name     string
		a, b     string
		expected int
	}{
		{"equal versions", "v6.242.0", "v6.242.0", 0},
		{"a newer minor", "v6.243.0", "v6.242.0", 1},
		{"a older minor", "v6.241.0", "v6.242.0", -1},
		{"a newer patch", "v6.242.1", "v6.242.0", 1},
		{"a older patch", "v6.242.0", "v6.242.1", -1},
		{"a newer major", "v7.0.0", "v6.242.0", 1},
		{"a older major", "v5.0.0", "v6.242.0", -1},
		{"without v prefix", "6.242.0", "v6.242.0", 0},
		{"both without v prefix", "6.242.0", "6.241.0", 1},
		{"empty a", "", "v6.242.0", 0},
		{"empty b", "v6.242.0", "", 0},
		{"both empty", "", "", 0},
		{"malformed a", "v6", "v6.242.0", 0},
		{"malformed b", "v6.242.0", "v6", 0},
		{"extra parts a newer", "v6.242.0.1", "v6.242.0", 1},
		{"extra parts a older", "v6.242.0", "v6.242.0.1", -1},
		{"trailing zeros equal", "v6.242.0", "v6.242", 0},
		// Pre-release suffixes make the dotted part non-numeric, so the pair
		// compares equal — see the RelayVersionCompare doc comment. Relays only
		// report clean release tags (git describe --tags --abbrev=0), so this is
		// defensive; pinned here because the #24713 review asked for a decision.
		{"pre-release a equals release", "v6.242.0-rc1", "v6.242.0", 0},
		{"pre-release b equals release", "v6.242.0", "v6.242.0-rc1", 0},
		{"pre-release vs older release", "v6.242.0-rc1", "v6.241.0", 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := RelayVersionCompare(tc.a, tc.b)
			if got != tc.expected {
				t.Errorf("RelayVersionCompare(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.expected)
			}
		})
	}
}

// TestRelayVersionBelowFloor tests the floor check for relay versions.
func TestRelayVersionBelowFloor(t *testing.T) {
	tests := []struct {
		name          string
		relayVersion  string
		floorVersion  string
		expectedBelow bool
	}{
		{"below floor", "v6.240.0", "v6.242.0", true},
		{"at floor", "v6.242.0", "v6.242.0", false},
		{"above floor", "v6.243.0", "v6.242.0", false},
		{"no floor", "v6.240.0", "", false},
		{"no relay version", "", "v6.242.0", false},
		{"both empty", "", "", false},
		{"malformed relay", "v6", "v6.242.0", false},
		{"malformed floor", "v6.240.0", "v6", false},
		// A pre-release of the floor's own release is never below it (equal);
		// one from an older release still is — the suffix only poisons its own
		// dotted part, and the minor comparison settles it first.
		{"pre-release of floor", "v6.242.0-rc1", "v6.242.0", false},
		{"pre-release below floor", "v6.241.0-rc1", "v6.242.0", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := RelayVersionBelowFloor(tc.relayVersion, tc.floorVersion)
			if got != tc.expectedBelow {
				t.Errorf("RelayVersionBelowFloor(%q, %q) = %v, want %v", tc.relayVersion, tc.floorVersion, got, tc.expectedBelow)
			}
		})
	}
}

// TestWS_RelayVersionFloorWarning asserts that when a hub has a minimum
// relay version floor configured (contribute_min_relay_version), a relay
// that reports an older version receives a plain-language warning in auth_ok
// naming the floor and the relay's version. The connection is still admitted
// (not hard-rejected).
func TestWS_RelayVersionFloorWarning(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	// Initialize config for the test.
	s.deps = &Dependencies{Config: &config.Config{}}

	// Set a version floor on the hub.
	s.deps.Config.Hub.ContributeMinRelayVersion = "v6.475.0"

	token, _ := registerWSUser(t, s, "floor-user")

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	readMsg(t, conn) // challenge
	// Send auth_response with an old relay version.
	conn.WriteJSON(WSMessage{
		Type:              "auth_response",
		RegistrationToken: token,
		CLIBackend:        "claude",
		Capabilities: &ContributorCapabilities{
			RelayVersion: "v6.474.0", // Below floor
		},
	})
	authOK := readMsg(t, conn)
	if authOK.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s: %s", authOK.Type, authOK.Reason)
	}
	// The floor warning should be present in auth_ok.
	if authOK.RelayVersionFloorWarning == "" {
		t.Fatal("expected RelayVersionFloorWarning in auth_ok for relay below floor")
	}
	if !strings.Contains(authOK.RelayVersionFloorWarning, "v6.474.0") ||
		!strings.Contains(authOK.RelayVersionFloorWarning, "v6.475.0") {
		t.Errorf("floor warning missing version info: %q", authOK.RelayVersionFloorWarning)
	}

	for _, ready := range []WSMessage{
		{Type: "ready"},
		{Type: "ready", FixOnly: true},
		{Type: "ready", RelayVersion: "unknown"},
		{Type: "ready", RelayVersion: "v6.475.0"},
	} {
		if err := conn.WriteJSON(ready); err != nil {
			t.Fatal(err)
		}
		if got := readMsg(t, conn); got.Type != "task_unavailable" || got.Reason != "relay_update_required" ||
			!strings.Contains(got.Message, "v6.475.0") {
			t.Fatalf("ready from outdated relay = %+v, want update guidance", got)
		}
	}
}

// TestWS_RelayVersionBuiltInFloorWarning asserts that when no floor is configured,
// the built-in repair floor warns and holds work for old relay versions.
func TestWS_RelayVersionBuiltInFloorWarning(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	// Initialize config for the test.
	s.deps = &Dependencies{Config: &config.Config{}}

	// No version floor configured.
	token, _ := registerWSUser(t, s, "no-floor-user")

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	readMsg(t, conn) // challenge
	conn.WriteJSON(WSMessage{
		Type:              "auth_response",
		RegistrationToken: token,
		CLIBackend:        "claude",
		Capabilities: &ContributorCapabilities{
			RelayVersion: "v1.0.0", // Below the built-in floor
		},
	})
	authOK := readMsg(t, conn)
	if authOK.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s: %s", authOK.Type, authOK.Reason)
	}
	if !strings.Contains(authOK.RelayVersionFloorWarning, relayAICreditRepairFloor) {
		t.Errorf("missing built-in floor in warning: %q", authOK.RelayVersionFloorWarning)
	}
	if err := conn.WriteJSON(WSMessage{Type: "ready"}); err != nil {
		t.Fatal(err)
	}
	if got := readMsg(t, conn); got.Type != "task_unavailable" || got.Reason != "relay_update_required" {
		t.Fatalf("default floor did not hold work: %+v", got)
	}
}

// TestWS_RelayVersionNoFloorWarning covers a relay with no version to compare
// under the default policy, and the explicit warn-only operator setting.
func TestWS_RelayVersionNoFloorWarning(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	s.deps = &Dependencies{Config: &config.Config{}}
	if notice, hold := s.contributeHub.relayVersionPolicy(""); notice != "" || hold {
		t.Fatalf("unversioned relay under default policy: notice=%q hold=%v", notice, hold)
	}
	s.deps.Config.Hub.ContributeMinRelayVersion = "warn-only"
	conn := &ContributorConnection{capabilities: &ContributorCapabilities{RelayVersion: "v1.0.0"}}
	if notice, _ := s.contributeHub.relayVersionPolicy("v1.0.0"); !strings.Contains(notice, relayAICreditRepairFloor) {
		t.Fatalf("warn-only floor notice = %q", notice)
	}
	if got := s.contributeHub.relayWriteVersionGate(conn); got != nil {
		t.Fatalf("warn-only floor held work: %+v", got)
	}
}

// TestWS_RelayVersionAtFloorNoWarning asserts that a relay at the floor
// version does not receive a warning.
func TestWS_RelayVersionAtFloorNoWarning(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	// Initialize config for the test.
	s.deps = &Dependencies{Config: &config.Config{}}

	s.deps.Config.Hub.ContributeMinRelayVersion = "v6.475.0"

	token, _ := registerWSUser(t, s, "at-floor-user")

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	readMsg(t, conn) // challenge
	conn.WriteJSON(WSMessage{
		Type:              "auth_response",
		RegistrationToken: token,
		CLIBackend:        "claude",
		Capabilities: &ContributorCapabilities{
			RelayVersion: "v6.475.0", // Exactly at floor
		},
	})
	authOK := readMsg(t, conn)
	if authOK.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s: %s", authOK.Type, authOK.Reason)
	}
	if authOK.RelayVersionFloorWarning != "" {
		t.Errorf("unexpected floor warning for relay at floor: %q", authOK.RelayVersionFloorWarning)
	}
}

// TestContributorsListIncludesRelayInstances asserts that the /api/contributors
// endpoint returns relay_instances with version and last-seen info for each
// connected relay instance.
func TestContributorsListIncludesRelayInstances(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	// Initialize config for the test.
	s.deps = &Dependencies{Config: &config.Config{}}

	token, cid := registerWSUser(t, s, "instances-user")

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	readMsg(t, conn) // challenge
	conn.WriteJSON(WSMessage{
		Type:              "auth_response",
		RegistrationToken: token,
		CLIBackend:        "claude",
		Capabilities: &ContributorCapabilities{
			RelayVersion: "v6.242.0",
		},
	})
	authOK := readMsg(t, conn)
	if authOK.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s: %s", authOK.Type, authOK.Reason)
	}

	// The connection is registered in h.connections before auth_ok is sent,
	// so reading it here means RelayInstances() already sees this relay — no
	// wait is needed.

	// Call the contributors list API.
	req := httptest.NewRequest(http.MethodGet, "/api/contributors", nil)
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("contributors list returned %d: %s", w.Code, w.Body.String())
	}

	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}

	relayInstances, ok := resp["relay_instances"].(map[string]any)
	if !ok {
		t.Fatal("relay_instances not found in response")
	}

	instances, ok := relayInstances[cid].([]any)
	if !ok || len(instances) == 0 {
		t.Fatalf("no relay instances for contributor %s", cid)
	}

	instance := instances[0].(map[string]any)
	if instance["relay_version"] != "v6.242.0" {
		t.Errorf("expected relay_version v6.242.0, got %v", instance["relay_version"])
	}
	if instance["relay_version_last_seen"] == "" {
		t.Error("relay_version_last_seen should be set")
	}
}

// TestFleetSnapshotIncludesRelayVersion asserts that the fleet snapshot
// (FleetClanker) includes the relay version and last-seen time.
func TestFleetSnapshotIncludesRelayVersion(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	// Initialize config for the test.
	s.deps = &Dependencies{Config: &config.Config{}}

	token, cid := registerWSUser(t, s, "fleet-version-user")

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	readMsg(t, conn) // challenge
	conn.WriteJSON(WSMessage{
		Type:              "auth_response",
		RegistrationToken: token,
		CLIBackend:        "claude",
		Capabilities: &ContributorCapabilities{
			RelayVersion: "v6.242.0",
		},
	})
	authOK := readMsg(t, conn)
	if authOK.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s: %s", authOK.Type, authOK.Reason)
	}

	// The connection is registered in h.connections before auth_ok is sent,
	// so reading it here means FleetSnapshot() already sees this relay — no
	// wait is needed.

	// Get the fleet snapshot.
	snap := s.contributeHub.FleetSnapshot()
	if len(snap.Clankers) == 0 {
		t.Fatal("no clankers in fleet snapshot")
	}

	var fc *FleetClanker
	for i := range snap.Clankers {
		if snap.Clankers[i].ContributorID == cid {
			fc = &snap.Clankers[i]
			break
		}
	}
	if fc == nil {
		t.Fatal("clanker not found in fleet snapshot")
	}
	if fc.RelayVersion != "v6.242.0" {
		t.Errorf("expected RelayVersion v6.242.0, got %q", fc.RelayVersion)
	}
	if fc.RelayVersionLastSeen == "" {
		t.Error("RelayVersionLastSeen should be set")
	}
}

// relayVersionLastSeen reads the raw last-seen time for a contributor's live
// connection, bypassing FleetSnapshot's RFC3339 string: that format truncates
// to whole seconds, so a ready processed in the same second as the auth that
// set the initial value is indistinguishable from no update at the string
// level. The time.Time underneath has nanosecond precision, which makes the
// comparison deterministic without sleeping past a second boundary.
func relayVersionLastSeen(t *testing.T, s *Server, cid string) time.Time {
	t.Helper()
	h := s.contributeHub
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, c := range h.connections {
		c.mu.Lock()
		id := ""
		if c.profile != nil {
			id = c.profile.ContributorID
		}
		seen := c.relayVersionLastSeen
		c.mu.Unlock()
		if id == cid {
			return seen
		}
	}
	return time.Time{}
}

// TestRelayReadyUpdatesLastSeen asserts that each ready message updates the
// relay version last-seen timestamp.
func TestRelayReadyUpdatesLastSeen(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	// Initialize config for the test.
	s.deps = &Dependencies{Config: &config.Config{}}

	token, cid := registerWSUser(t, s, "ready-update-user")

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	readMsg(t, conn) // challenge
	conn.WriteJSON(WSMessage{
		Type:              "auth_response",
		RegistrationToken: token,
		CLIBackend:        "claude",
		Capabilities: &ContributorCapabilities{
			RelayVersion: "v6.242.0",
		},
	})
	authOK := readMsg(t, conn)
	if authOK.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s: %s", authOK.Type, authOK.Reason)
	}

	// The connection is registered before auth_ok is sent, so the initial
	// last-seen (set at auth) is already readable.
	initial := relayVersionLastSeen(t, s, cid)
	if initial.IsZero() {
		t.Fatal("initial last-seen not set")
	}

	// Send a ready message (with relay_version) - this should update last-seen.
	conn.WriteJSON(WSMessage{Type: "ready", RelayVersion: "v6.242.0"})

	// Read the ready's reply (task_unavailable here — the hub has no work) to
	// confirm the ready was processed. handleReady records the new last-seen
	// before replying, so no wait is needed after this read.
	readMsg(t, conn)

	updated := relayVersionLastSeen(t, s, cid)
	if !updated.After(initial) {
		t.Errorf("RelayVersionLastSeen should have been updated after ready: initial=%v updated=%v", initial, updated)
	}
}
