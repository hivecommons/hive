package dashboard

import (
	"crypto/sha256"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

func TestExternalAgentEnrollment(t *testing.T) {
	s, deps, _ := dfServer(t, "complete", "Sponsor")
	call := func(method, path, body, bearer string, spoof bool, want int) map[string]any {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		if spoof {
			r.Header.Set("X-Hive-Role", "owner")
			r.Header.Set(ownerRoleVerifiedHeader, "true")
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	const join = "/api/contribute/mcp/join"
	const poll = join + "/poll"
	const who = "/api/contribute/mcp/whoami"
	const admin = "/api/contributors/mcp/join/"
	call("POST", join, `{"agent":"muse"}`, "", false, 404)
	deps.Config.Contribute.ExternalAgentJoin = true
	call("GET", who, "", "", false, 401)
	start := call("POST", join, `{"agent":"muse","sponsor":"fake"}`, "", false, 200)
	id, secret := start["id"].(string), start["secret"].(string)
	if start["device_code"] != nil {
		t.Fatal("GitHub device code leaked")
	}
	body, _ := json.Marshal(map[string]string{"id": id, "secret": secret})
	call("POST", poll, `{"id":"`+id+`","secret":"fake"}`, "", false, 401)
	call("POST", poll, string(body), "", false, 429)
	s.externalAgentJoin.mu.Lock()
	s.externalAgentJoin.requests[id].nextPoll = time.Now().Add(-time.Second)
	s.externalAgentJoin.mu.Unlock()
	pending := call("POST", poll, string(body), "", false, 200)
	if pending["status"] != "pending" || pending["identity"] != "sponsor/muse" {
		t.Fatalf("unexpected pending response: %v", pending)
	}
	if pending["token"] != nil {
		t.Fatal("unapproved request received a token")
	}
	call("GET", who, "", secret, false, 401)
	// The full middleware strips spoofed owner headers.
	call("POST", admin+id+"/approve", "", "", true, 401)
	call("POST", admin+id+"/approve", "", "authsecret", false, 200)
	var joinAudited, approvalAudited bool
	for _, entry := range s.audit.Recent(20) {
		joinAudited = joinAudited || entry.Action == "external_agent_join"
		approvalAudited = approvalAudited || entry.Action == "external_agent_approve"
	}
	if !joinAudited || !approvalAudited {
		t.Fatal("missing enrollment audit records")
	}
	issued := call("POST", poll, string(body), "", false, 200)
	token := issued["token"].(string)
	call("POST", poll, string(body), "", false, 401)
	identity := call("GET", who, "", token, false, 200)
	if identity["identity"] != "sponsor/muse" || identity["tier"] != "newcomer" || identity["max_claims"] != float64(1) {
		t.Fatalf("unexpected identity: %v", identity)
	}
	if _, ok := s.authenticateExternalAgent(token, "contributor:submit"); !ok {
		t.Fatal("submit scope missing")
	}
	if _, ok := s.authenticateExternalAgent(token, "merge"); ok {
		t.Fatal("merge scope granted")
	}
	call("POST", admin+id+"/revoke", "", "authsecret", false, 200)
	call("GET", who, "", token, false, 401)
	if _, ok := s.authenticateExternalAgent(token, "contributor:submit"); ok {
		t.Fatal("revoked token retained submit scope")
	}
}

func TestExternalAgentTokenExpiry(t *testing.T) {
	j := newExternalAgentJoin()
	now := time.Now()
	j.requests["id"] = &externalJoinRequest{Identity: "sponsor/muse", Status: "issued", ExpiresAt: now.Add(time.Minute), tokenHash: sha256.Sum256([]byte("credential"))}
	if _, ok := j.authenticate("credential", "contributor:claim", now); !ok {
		t.Fatal("valid credential rejected")
	}
	if _, ok := j.authenticate("credential", "contributor:claim", now.Add(time.Minute)); ok {
		t.Fatal("expired credential accepted")
	}
}

// Junk polls from one source must not starve another source's polling.
func TestExternalAgentPollLimiterPerSource(t *testing.T) {
	j := newExternalAgentJoin()
	for i := 0; i < 100; i++ {
		j.pollSrc.allow("198.51.100.7")
	}
	if j.pollSrc.allow("198.51.100.7") {
		t.Fatal("noisy source not limited")
	}
	if !j.pollSrc.allow("198.51.100.8") {
		t.Fatal("quiet source starved by noisy source")
	}
}

// Reviewed (pending) requests must not hold a source's start slots.
func TestExternalAgentSourceLimitIgnoresPending(t *testing.T) {
	j := newExternalAgentJoin()
	for i := 0; i < externalJoinSourceLimit+2; i++ {
		j.requests[string(rune('a'+i))] = &externalJoinRequest{Source: "198.51.100.7", Status: "pending", ExpiresAt: time.Now().Add(time.Hour)}
	}
	if held := j.heldStarts("198.51.100.7"); held != 0 {
		t.Fatalf("pending requests counted: %d", held)
	}
	j.requests["s"] = &externalJoinRequest{Source: "198.51.100.7", Status: "starting"}
	j.requests["a"] = &externalJoinRequest{Source: "198.51.100.7", Status: "authorizing"}
	j.requests["o"] = &externalJoinRequest{Source: "198.51.100.8", Status: "authorizing"}
	if held := j.heldStarts("198.51.100.7"); held != 2 {
		t.Fatalf("held starts: got %d want 2", held)
	}
}

// A transport failure reaching GitHub keeps the enrollment so the agent can retry.
func TestExternalAgentPollTransientGitHubOutageKeepsEnrollment(t *testing.T) {
	s, deps, _ := dfServer(t, "complete", "Sponsor")
	deps.Config.Contribute.ExternalAgentJoin = true
	do := func(path, body string) (int, map[string]any) {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	code, start := do("/api/contribute/mcp/join", `{"agent":"muse"}`)
	if code != 200 {
		t.Fatalf("start: %d", code)
	}
	id := start["id"].(string)
	body, _ := json.Marshal(map[string]string{"id": id, "secret": start["secret"].(string)})
	j := s.externalAgentJoin
	j.mu.Lock()
	j.requests[id].nextPoll = time.Now().Add(-time.Second)
	j.mu.Unlock()
	deps.Config.GitHub.OAuthBaseURLOverride = "http://127.0.0.1:1" // connection refused
	deps.Config.GitHub.OAuthAPIURLOverride = "http://127.0.0.1:1"
	if code, _ := do("/api/contribute/mcp/join/poll", string(body)); code != 502 {
		t.Fatalf("outage poll: got %d want 502", code)
	}
	j.mu.Lock()
	req := j.requests[id]
	j.mu.Unlock()
	if req == nil || req.Status != "authorizing" || req.polling {
		t.Fatalf("enrollment not kept intact after outage: %+v", req)
	}
}

// One source address must not be able to fill the pending-enrollment pool.
func TestExternalAgentJoinPerSourceLimit(t *testing.T) {
	s, deps, _ := dfServer(t, "complete", "Sponsor")
	deps.Config.Contribute.ExternalAgentJoin = true
	start := func(addr string) int {
		s.externalAgentJoin.starts = rate.NewLimiter(rate.Inf, 1)
		r := httptest.NewRequest("POST", "/api/contribute/mcp/join", strings.NewReader(`{"agent":"muse"}`))
		r.RemoteAddr = addr
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Code
	}
	for i := 0; i < externalJoinSourceLimit; i++ {
		if got := start("198.51.100.7:4000" + string(rune('0'+i))); got != 200 {
			t.Fatalf("start %d: got %d want 200", i, got)
		}
	}
	if got := start("198.51.100.7:50000"); got != 429 {
		t.Fatalf("over-limit start from same source: got %d want 429", got)
	}
	if got := start("198.51.100.8:50000"); got != 200 {
		t.Fatalf("other source blocked by first source: got %d want 200", got)
	}
}
