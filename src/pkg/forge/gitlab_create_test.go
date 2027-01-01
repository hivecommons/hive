package forge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func TestGitLabCreateIssue(t *testing.T) {
	var path, method string
	var got map[string]string
	status, answer := http.StatusCreated, `{"iid":7,"web_url":"https://gitlab.test/group/sub/app/-/issues/7"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, method, got = r.RequestURI, r.Method, nil
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	var f Forge = newTestGitLab(t, srv.URL, "group")
	c, ok := f.(IssueCreator)
	if !ok {
		t.Fatal("the GitLab adapter does not implement IssueCreator")
	}

	ref, err := c.CreateIssue(context.Background(), "group/sub/app", "Title", "Body", []string{"proposal"})
	if err != nil || ref.Number != 7 || ref.URL != "https://gitlab.test/group/sub/app/-/issues/7" {
		t.Fatalf("ref = %+v %v", ref, err)
	}
	if method != http.MethodPost || !strings.HasSuffix(path, "/projects/group%2Fsub%2Fapp/issues") {
		t.Errorf("request = %s %s", method, path)
	}
	if got["title"] != "Title" || got["description"] != "Body" || got["labels"] != "proposal,"+config.OriginLabel(config.OriginSourceForge) {
		t.Errorf("payload = %v", got)
	}

	path = ""
	if _, err := c.CreateIssue(context.Background(), "app", " ", "Body", nil); err == nil || path != "" {
		t.Errorf("an issue without a title: err %v, request %q", err, path)
	}
	answer = `not json`
	if _, err := c.CreateIssue(context.Background(), "app", "T", "", nil); err == nil {
		t.Error("an answer that cannot be read was accepted")
	}
	status = http.StatusForbidden
	if _, err := c.CreateIssue(context.Background(), "app", "T", "", nil); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("a refusal = %v", err)
	}
}

func TestRepoVisibility(t *testing.T) {
	for payload, want := range map[string]string{
		`{"private":true}`:                 VisibilityPrivate,
		`{"private":true,"internal":true}`: VisibilityInternal,
		`{"private":false}`:                VisibilityPublic,
		`{}`:                               "",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(payload)) }))
		f, err := NewForge(KindGitea, "t", Options{BaseURL: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		if r, err := f.GetRepo(context.Background(), "o/r"); err != nil || r.Visibility != want {
			t.Errorf("gitea %s = %+v %v, want %q", payload, r, err, want)
		}
		srv.Close()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"visibility":"internal"}`)) }))
	defer srv.Close()
	if r, err := newTestGitLab(t, srv.URL, "o").GetRepo(context.Background(), "r"); err != nil || r.Visibility != VisibilityInternal {
		t.Errorf("gitlab = %+v %v", r, err)
	}
}
