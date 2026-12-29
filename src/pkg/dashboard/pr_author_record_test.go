package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// prAuthorTestServer has a GitHub client whose PR myorg/repo1#42 was opened by
// alice, and collects the audit records the client writes.
func prAuthorTestServer(t *testing.T) (*Server, *ContributeWSHub, *[]ghpkg.AuditRecord) {
	t.Helper()
	hub, s := covK2Hub(t)
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/myorg/repo1/pulls/42" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 42, "state": "open", "user": map[string]any{"login": "alice"},
			"base": map[string]any{"repo": map[string]any{"full_name": "myorg/repo1"}}})
	}))
	t.Cleanup(gh.Close)
	client := ghpkg.NewClientForTest(gh.URL, "myorg", []string{"repo1"}, covBLogger())
	var recs []ghpkg.AuditRecord
	client.SetAttributionAuditRecord(func(r ghpkg.AuditRecord) { recs = append(recs, r) })
	s.deps.GHClient = client
	return s, hub, &recs
}

func TestPRAuthorRecordEndpoint(t *testing.T) {
	const good = `{"backend":"claude","model":"claude-opus-5"}`
	tests := []struct {
		name, user, role, body string
		want                   int
		recorded               bool
	}{
		{name: "the PR's author", user: "alice", role: "read-write", body: good, want: http.StatusOK, recorded: true},
		{name: "somebody else", user: "mallory", role: "read-write", body: good, want: http.StatusForbidden},
		{name: "an owner", user: "olga", role: "owner", body: good, want: http.StatusOK, recorded: true},
		{name: "nobody", body: good, want: http.StatusUnauthorized},
		{name: "no model", user: "alice", role: "read-write", body: `{"backend":"claude"}`, want: http.StatusBadRequest},
		{name: "a model that imitates an audit field", user: "alice", role: "read-write", body: `{"backend":"claude","model":"x, number=7"}`, want: http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _, recs := prAuthorTestServer(t)
			req := httptest.NewRequest(http.MethodPost, "/api/evidence/pr-author/myorg/repo1/42", strings.NewReader(tt.body))
			req.SetPathValue("owner", "myorg")
			req.SetPathValue("repo", "repo1")
			req.SetPathValue("number", "42")
			if tt.user != "" {
				req.Header.Set("X-Hive-User", tt.user)
				req.Header.Set("X-Hive-Role", tt.role)
				req.Header.Set(ownerRoleVerifiedHeader, "true")
			}
			w := httptest.NewRecorder()
			s.handlePRAuthorRecord(w, req)
			if w.Code != tt.want {
				t.Fatalf("status = %d (%s), want %d", w.Code, w.Body.String(), tt.want)
			}
			if got := len(*recs) == 1; got != tt.recorded {
				t.Fatalf("records = %+v, want recorded=%v", *recs, tt.recorded)
			}
			if tt.recorded {
				r := (*recs)[0]
				if r.Action != ghpkg.AuditActionPRAuthorRecorded || r.Repo != "myorg/repo1" || r.Target != 42 ||
					!strings.Contains(r.Detail, "source=declared") || !strings.Contains(r.Detail, "model=claude-opus-5") {
					t.Fatalf("record = %+v", r)
				}
			}
		})
	}
}

// A relay's PR is recorded whether or not its description is edited, and a PR
// opened before the run started is recorded as not the run's work.
func TestRecordRelayPRAuthor(t *testing.T) {
	_, hub, recs := prAuthorTestServer(t)
	meta, user := relayRunMeta(&ContributorConnection{cliBackend: "copilot", model: "claude-sonnet-5.6",
		profile: &ContributorProfile{GitHubUsername: "alice"}})
	start := time.Date(2026, 12, 29, 13, 0, 0, 0, time.UTC)
	const url = "https://github.com/myorg/repo1/pull/42"
	if !hub.recordRelayPRAuthor(url, start.Add(time.Minute), start, meta, user) {
		t.Error("a PR opened during the run was refused")
	}
	if hub.recordRelayPRAuthor(url, start.Add(-time.Hour), start, meta, user) {
		t.Error("a PR opened an hour before the run was credited to it")
	}
	if len(*recs) != 2 || !strings.Contains((*recs)[0].Detail, "opened_by_run=true") || !strings.Contains((*recs)[1].Detail, "opened_by_run=false") {
		t.Fatalf("records = %+v", *recs)
	}
	if !strings.Contains((*recs)[0].Detail, "backend=copilot, model=claude-sonnet-5.6") {
		t.Errorf("record does not name the model: %q", (*recs)[0].Detail)
	}
}

func TestAuditFixPushedRecordsEveryPR(t *testing.T) {
	_, hub, recs := prAuthorTestServer(t)
	rec := TaskRunRecord{TaskID: "fix-1", Username: "alice", Backend: "codex", Model: "gpt-6.2-sol", FixPush: fixPushPushed,
		FixPRs: []string{"myorg/repo1#42", "myorg/repo1#43"}}
	hub.auditFixPushed(rec)
	if len(*recs) != 2 || (*recs)[1].Action != ghpkg.AuditActionPRFixPushed || (*recs)[1].Target != 43 || !strings.Contains((*recs)[1].Detail, "model=gpt-6.2-sol") {
		t.Fatalf("records = %+v", *recs)
	}
	rec.FixPush = fixPushRefused
	hub.auditFixPushed(rec)
	if len(*recs) != 2 {
		t.Fatalf("a refused push was recorded: %+v", (*recs)[2:])
	}
}
