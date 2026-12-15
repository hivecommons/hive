package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Owner-only backlog close endpoints (hivecommons/hive#23935): the preview
// lists the eligible PRs, the confirm queues exactly what was previewed, and a
// stale fingerprint is refused with 409.

func clankerBacklogTestServer(t *testing.T) *Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"number": 1, "title": "change", "state": "open", "body": "",
				"user":         map[string]any{"login": "stranger", "type": "User", "id": 7},
				"labels":       []map[string]string{{"name": "clanker-requested"}},
				"pull_request": map[string]string{"html_url": "https://example.test/o/r/pull/1"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 1, "title": "change", "state": "open", "body": "",
				"user":               map[string]any{"login": "stranger", "type": "User", "id": 7},
				"author_association": "NONE",
				"labels":             []map[string]string{{"name": "clanker-requested"}},
			})
		case r.Method == http.MethodGet && (strings.HasSuffix(r.URL.Path, "/comments") || strings.HasSuffix(r.URL.Path, "/events")):
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	srv := newFullServer(t)
	srv.deps.Config.Project.Org = "o"
	srv.deps.Config.Project.Repos = []string{"r"}
	srv.deps.Config.Project.PrimaryRepo = "r"
	on := true
	srv.deps.Config.Project.IssueFilter.ReporterTrust.ClankerRequested = &on
	srv.deps.GHClient = ghpkg.NewClientForTest(ts.URL, "o", []string{"r"}, slog.Default())
	srv.deps.GHClient.SetIssueFilter(srv.deps.Config.Project.IssueFilter)
	return srv
}

func ownerPOST(t *testing.T, path, body string) *http.Request {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-Role", "owner")
	req.Header.Set("X-Hive-User", "operator")
	req.Header.Set(ownerRoleVerifiedHeader, "true")
	return req
}

func TestHandleClankerBacklogPreviewAndConfirm(t *testing.T) {
	srv := clankerBacklogTestServer(t)
	w := httptest.NewRecorder()
	srv.handleClankerBacklogPreview(w, ownerPOST(t, "/api/clanker-requested/backlog/preview", `{"repo":"o/r"}`))
	if w.Code != http.StatusOK {
		t.Fatalf("preview code = %d, body = %s", w.Code, w.Body.String())
	}
	var preview struct {
		PRs         []map[string]any `json:"prs"`
		Fingerprint string           `json:"fingerprint"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &preview)
	if len(preview.PRs) != 1 || preview.Fingerprint == "" {
		t.Fatalf("preview = %+v, want one PR and a fingerprint", preview)
	}

	w = httptest.NewRecorder()
	srv.handleClankerBacklogConfirm(w, ownerPOST(t, "/api/clanker-requested/backlog/confirm",
		`{"repo":"o/r","fingerprint":"`+preview.Fingerprint+`"}`))
	if w.Code != http.StatusOK {
		t.Fatalf("confirm code = %d, body = %s", w.Code, w.Body.String())
	}
}

func TestHandleClankerBacklogConfirmRefusesStaleList(t *testing.T) {
	srv := clankerBacklogTestServer(t)
	w := httptest.NewRecorder()
	srv.handleClankerBacklogConfirm(w, ownerPOST(t, "/api/clanker-requested/backlog/confirm", `{"repo":"o/r","fingerprint":"stale"}`))
	if w.Code != http.StatusConflict {
		t.Fatalf("code = %d, want 409 for a changed list", w.Code)
	}
}

func TestHandleClankerBacklogPreviewRefusesNonOwner(t *testing.T) {
	srv := clankerBacklogTestServer(t)
	req := httptest.NewRequest("POST", "/api/clanker-requested/backlog/preview", strings.NewReader(`{"repo":"o/r"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.handleClankerBacklogPreview(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("code = %d, want 403 for a non-owner", w.Code)
	}
}
