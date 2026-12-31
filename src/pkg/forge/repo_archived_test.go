package forge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// GetRepo reports an archived fork and the repository it forks on every forge,
// so a hive can tell a worker's push target is read-only before dispatch
// (hivecommons/hive#28935).
func TestGetRepoReportsArchivedForkOnEveryForge(t *testing.T) {
	ctx := context.Background()

	t.Run("github", func(t *testing.T) {
		stub := &stubGitHub{repo: &gh.Repository{
			FullName: gh.Ptr("alice/widget"),
			Archived: gh.Ptr(true),
			Parent:   &gh.Repository{FullName: gh.Ptr("acme/widget")},
		}}
		repo, err := newGitHubForgeWithReader(stub, "acme").GetRepo(ctx, "alice/widget")
		if err != nil {
			t.Fatalf("GetRepo: %v", err)
		}
		if !repo.Archived || repo.Parent != "acme/widget" {
			t.Fatalf("repo = %+v, want archived fork of acme/widget", repo)
		}
	})

	t.Run("gitea", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"full_name":"alice/hive","name":"hive","archived":true,"owner":{"login":"alice"},"parent":{"full_name":"hivecommons/hive"}}`))
		}))
		defer srv.Close()
		repo, err := newTestGitea(t, srv.URL, "hivecommons").GetRepo(ctx, "alice/hive")
		if err != nil {
			t.Fatalf("GetRepo: %v", err)
		}
		if !repo.Archived || repo.Parent != "hivecommons/hive" {
			t.Fatalf("repo = %+v, want archived fork of hivecommons/hive", repo)
		}
	})

	t.Run("gitlab", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":7,"path_with_namespace":"alice/hive","path":"hive","archived":true,"namespace":{"full_path":"alice","path":"alice"},"forked_from_project":{"path_with_namespace":"hivecommons/hive"}}`))
		}))
		defer srv.Close()
		repo, err := newTestGitLab(t, srv.URL, "hivecommons").GetRepo(ctx, "alice/hive")
		if err != nil {
			t.Fatalf("GetRepo: %v", err)
		}
		if !repo.Archived || repo.Parent != "hivecommons/hive" {
			t.Fatalf("repo = %+v, want archived fork of hivecommons/hive", repo)
		}
	})

	t.Run("not archived, not a fork", func(t *testing.T) {
		stub := &stubGitHub{repo: &gh.Repository{FullName: gh.Ptr("acme/widget")}}
		repo, err := newGitHubForgeWithReader(stub, "acme").GetRepo(ctx, "widget")
		if err != nil {
			t.Fatalf("GetRepo: %v", err)
		}
		if repo.Archived || repo.Parent != "" {
			t.Fatalf("repo = %+v, want neither archived nor a fork", repo)
		}
	})
}
