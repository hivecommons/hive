package forge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestGitLabIssueStageLabels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/api/v4/projects/acme%2Fapp/issues/7" {
			t.Errorf("wrong GitLab resource: %s", r.URL.EscapedPath())
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			fmt.Fprint(w, `{"iid":7,"state":"opened","labels":["keep"]}`)
		case http.MethodPut:
			var fields map[string]string
			if err := json.NewDecoder(r.Body).Decode(&fields); err != nil || len(fields) != 1 || fields["add_labels"] != "stage/010-actionable" {
				t.Errorf("expected an additive issue update, got %v (%v)", fields, err)
			}
			fmt.Fprint(w, `{}`)
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	}))
	defer srv.Close()
	f, err := newGitLabForge("", Options{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	out, err := stagelabels.Enforce(t.Context(), f.OpenIssueLabeler(func(Issue) error { return nil }), stagelabels.IssueItem, "acme", "app", 7, nil, stagelabels.Desired{Stage: stagelabels.Actionable})
	if err != nil || len(out.Added) != 1 {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
}

func TestForgeIssueStagesRefuseClosedIssueAndPR(t *testing.T) {
	for _, tt := range []struct {
		name string
		kind Kind
		item string
	}{
		{"closed GitLab issue", KindGitLab, `{"iid":7,"state":"closed"}`},
		{"closed Gitea issue", KindGitea, `{"number":7,"state":"closed"}`},
		{"Forgejo pull request", KindForgejo, `{"number":7,"state":"open","pull_request":{}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected write: %s %s", r.Method, r.URL.Path)
				}
				fmt.Fprint(w, tt.item)
			}))
			defer srv.Close()
			f, err := NewForge(tt.kind, "", Options{BaseURL: srv.URL})
			if err != nil {
				t.Fatal(err)
			}
			_, err = stagelabels.Enforce(t.Context(), f.(IssueStageLabels).OpenIssueLabeler(func(Issue) error { return nil }), stagelabels.IssueItem, "acme", "app", 7, nil, stagelabels.Desired{Stage: stagelabels.Actionable})
			if err == nil {
				t.Fatal("wanted refusal before writing")
			}
		})
	}
}
