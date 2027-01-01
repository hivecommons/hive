package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// hivecommons/hive#24385: a contributor's relay reported `blocked` because the
// contributor's OWN GitHub token was refused (an org's fine-grained token
// lifetime policy, an org that rejects PATs), and the relay turned it into an
// issue-level owner-action block: the issue was labelled `blocked` and pulled
// from the queue for every contributor. The reasons below are the two seen on
// projectbluefin/testsuite#1632 and projectbluefin/utah-packages#1512.
const (
	credentialLifetimeReason = "GH_TOKEN fine-grained token lifetime exceeds 366 days, preventing required GitHub actions."
	credentialOrgPATReason   = "code fix committed and pushed as repires:fix/source-pipeline-timeout (a2bf5b21); upstream PR to projectbluefin/utah-packages could not be created because org rejects PAT"
)

func TestBlockedVerdictContributorCredential_Classifier(t *testing.T) {
	contributor := []string{
		credentialLifetimeReason,
		credentialOrgPATReason,
		"could not open the pull request: my token was rejected by the organization",
		"the organization forbids fine-grained personal access tokens with no expiry",
	}
	for _, reason := range contributor {
		if v, ok := reclassifyToolingBlockedVerdict(completionVerdictBlocked, reason, ""); !ok || v != completionVerdictIdle {
			t.Errorf("a contributor-credential reason must demote blocked to idle, got (%q, %v) for %q", v, ok, reason)
		}
	}
	// Reasons that really are about the issue or its repository keep the
	// issue-level block: a missing org secret, a repository setting.
	issueScoped := []string{
		"the repository is missing the NPM_TOKEN org secret the release workflow needs",
		"waiting on the org to add the CODECOV_TOKEN secret",
		"a maintainer must enable 'Allow GitHub Actions to create pull requests' in the repository settings",
		"the e2e path to the fixture was rejected by the test harness",
	}
	for _, reason := range issueScoped {
		if v, ok := reclassifyToolingBlockedVerdict(completionVerdictBlocked, reason, ""); ok || v != completionVerdictBlocked {
			t.Errorf("an issue-scoped reason must keep blocked, got (%q, %v) for %q", v, ok, reason)
		}
	}
}

func TestContributorCredentialProblem_RecordClearExpire(t *testing.T) {
	hub := &ContributeWSHub{}
	now := time.Now()
	task := &WSTaskAssign{Kind: "issue", Repo: "projectbluefin/testsuite", Number: 1632}
	hub.recordContributorCredentialProblem("c-repires", task, credentialLifetimeReason, now)
	hub.recordContributorCredentialProblem("", task, credentialLifetimeReason, now)

	got := hub.CredentialProblems(now)
	if len(got) != 1 {
		t.Fatalf("one report for one contributor, got %v", got)
	}
	p := got["c-repires"]
	if p == nil || p.Repo != "projectbluefin/testsuite" || p.Number != 1632 || !strings.Contains(p.Reason, "lifetime exceeds 366 days") {
		t.Fatalf("report = %+v", p)
	}
	if got := hub.CredentialProblems(now.Add(contributorCredentialProblemTTL)); len(got) != 0 {
		t.Fatalf("a report must expire after %v, got %v", contributorCredentialProblemTTL, got)
	}

	hub.recordContributorCredentialProblem("c-repires", task, credentialLifetimeReason, now)
	hub.clearContributorCredentialProblem("c-repires")
	if got := hub.CredentialProblems(now); len(got) != 0 {
		t.Fatalf("a verified PR clears the report, got %v", got)
	}
}

// TestBlockedVerdictContributorCredential_WireShape drives the whole path: the
// relay sends blocked with the PAT-lifetime reason, the hub books it idle (no
// blocked row, so the short idle cooldown re-offers it as
// TestBlockedVerdictToolingFailure_WireShape shows), lifts the `blocked`
// label through the seam, and records the problem against the reporting
// contributor for their Operations row.
func TestBlockedVerdictContributorCredential_WireShape(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", strings.NewReader(`{"github_username":"repires"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	var reg map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &reg); err != nil {
		t.Fatalf("register response: %v", err)
	}

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	readMsg(t, conn) // challenge
	conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: reg["registration_token"], CLIBackend: "copilot"})
	readMsg(t, conn) // auth_ok

	s.statusMu.Lock()
	s.status = &StatusPayload{
		Repos: []FrontendRepo{{
			Name: "hive",
			Full: "hivecommons/hive",
			ActionableIssues: []any{
				noWorkIssue(1632, "smoke-b fails on dakota:testing", time.Now().Add(-24*time.Hour)),
			},
		}},
	}
	s.statusMu.Unlock()

	hub := s.contributeHub
	fx := newToolingReleaseFixture()
	hub.toolingBlockedReleaser = fx.release

	conn.WriteJSON(WSMessage{Type: "ready", Seq: 2})
	assign := readMsg(t, conn)
	if assign.Type != "task_assign" || assign.Number != 1632 {
		t.Fatalf("expected task_assign for #1632, got %+v", assign)
	}
	conn.WriteJSON(WSMessage{
		Type: "task_complete", TaskID: assign.TaskID, Result: "completed",
		CompletionSignal: completionSignalVerdict,
		Verdict:          "no_work_needed", VerdictBlocked: true,
		VerdictReason: credentialLifetimeReason,
	})
	// The booking is synchronous in the read loop; the reply to a later
	// `ready` is the happens-before edge.
	conn.WriteJSON(WSMessage{Type: "ready", Seq: 3})
	for {
		m := readMsg(t, conn)
		if m.Type == "notice" {
			continue
		}
		if m.Type != "task_unavailable" {
			t.Fatalf("the issue is inside its short cooldown right after completion, got %+v", m)
		}
		break
	}

	select {
	case <-fx.released:
	case <-time.After(5 * time.Second):
		t.Fatal("the hub must lift the blocked label the relay applied")
	}

	key := noPRKey("hivecommons/hive", 1632)
	hub.completedMu.Lock()
	_, blockedRow := hub.noWorkVerdicts[key]
	hub.completedMu.Unlock()
	if blockedRow {
		t.Fatal("a contributor-credential verdict must not leave a blocked ledger row on the issue")
	}

	problems := hub.CredentialProblems(time.Now())
	var found *ContributorCredentialProblemView
	for _, p := range problems {
		if p.Repo == "hivecommons/hive" && p.Number == 1632 {
			found = p
		}
	}
	if found == nil || !strings.Contains(found.Reason, "lifetime exceeds 366 days") {
		t.Fatalf("the failure must be recorded against the reporting contributor, got %v", problems)
	}
}
