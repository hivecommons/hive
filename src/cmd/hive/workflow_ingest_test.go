package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

func TestWorkflowRepoFilesWithoutClient(t *testing.T) {
	fetch := workflowRepoFiles(func() *github.Client { return nil })
	if _, _, _, err := fetch(context.Background(), "acme/widgets"); !errors.Is(err, errNoForgeClient) {
		t.Fatalf("err = %v", err)
	}
}

// workflowIngestArchive is the default-branch tarball the ingest double
// serves: one GitHub Actions workflow under GitHub's wrapping directory,
// plus a README the tree read must not keep.
func workflowIngestArchive(t *testing.T) []byte {
	t.Helper()
	ci := "name: ci\non: [push]\njobs:\n  build:\n    runs-on: ubuntu-latest\n"
	files := []struct{ name, body string }{
		{"acme-widgets-abc1234/.github/workflows/ci.yml", ci},
		{"acme-widgets-abc1234/README.md", "# widgets\n"},
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// newWorkflowIngestGitHub is a GitHub double for workflowRepoFiles: repo
// metadata (default branch), the default-branch tarball (302 to a codeload
// path, the GitHub shape), and the branch-ref read the fetch resolves the
// lineage commit through. refStatus is what that ref read answers, so a
// table can drive its success, missing-branch and failure paths; branch
// protection and rulesets 404, which the ingest reads as "no rules
// reported".
func newWorkflowIngestGitHub(t *testing.T, refStatus int) *httptest.Server {
	t.Helper()
	archive := workflowIngestArchive(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(p, "/repos/acme/widgets"):
			_, _ = io.WriteString(w, `{"name":"widgets","default_branch":"main"}`)
		case r.Method == http.MethodGet && strings.HasSuffix(p, "/repos/acme/widgets/tarball/main"):
			http.Redirect(w, r, "/codeload/acme/widgets/main", http.StatusFound)
		case r.Method == http.MethodGet && strings.HasSuffix(p, "/codeload/acme/widgets/main"):
			w.Header().Set("Content-Type", "application/x-gzip")
			_, _ = w.Write(archive)
		case r.Method == http.MethodGet && strings.Contains(p, "/git/ref/heads/"):
			switch refStatus {
			case http.StatusOK:
				_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"deadbeefdeadbeefdeadbeefdeadbeefdeadbeef","type":"commit"}}`)
			case http.StatusNotFound:
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			default:
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"message":"boom"}`)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestWorkflowRepoFilesRecordsBranchHeadCommit drives workflowRepoFiles
// through the GitHub double so the branch-head resolution at the end of
// the fetch is covered on every path (hivecommons/hive#28760): the commit
// the lineage block records is the sha the forge reports for the default
// branch, and a ref the forge cannot serve — missing or failing — leaves
// it empty without failing the ingest, which stays best-effort.
func TestWorkflowRepoFilesRecordsBranchHeadCommit(t *testing.T) {
	const headSHA = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	cases := []struct {
		name       string
		refStatus  int
		wantCommit string
	}{
		{"resolved", http.StatusOK, headSHA},
		{"missing branch", http.StatusNotFound, ""},
		{"unreadable ref", http.StatusInternalServerError, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newWorkflowIngestGitHub(t, tc.refStatus)
			c := github.NewClientForTest(srv.URL, "acme", []string{"widgets"}, nil)
			files, ref, commit, err := workflowRepoFiles(func() *github.Client { return c })(context.Background(), "acme/widgets")
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if ref != "main" {
				t.Fatalf("ref = %q, want the default branch", ref)
			}
			if commit != tc.wantCommit {
				t.Fatalf("commit = %q, want %q", commit, tc.wantCommit)
			}
			ci, ok := files[".github/workflows/ci.yml"]
			if !ok {
				t.Fatalf("kept files = %v, want the CI workflow", files)
			}
			if !strings.Contains(string(ci), "name: ci") {
				t.Fatalf("ci.yml = %q", ci)
			}
			if _, ok := files["README.md"]; ok {
				t.Error("README.md must not be kept")
			}
		})
	}
}
