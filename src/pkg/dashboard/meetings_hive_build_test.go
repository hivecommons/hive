package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// "Betty, what's the latest build on main?" (hivecommons/hive#21585): the
// brief states the build on the primary repo's default branch.
func TestHiveStatusBriefDefaultBranchBuild(t *testing.T) {
	run := func(id int, name, status, conclusion string) string {
		return fmt.Sprintf(`{"id":%d,"name":%q,"status":%q,"conclusion":%q,"head_sha":"abcdef1234567"}`, id, name, status, conclusion)
	}
	ok := run(1, "lint", "completed", "success")
	for _, c := range []struct {
		name, runs, want string
	}{
		{"failing", ok + "," + run(2, "test", "completed", "failure"),
			"Latest build on v9, the default branch of myorg/repo1 (commit abcdef1): failing; 1 checks passed, 1 failed, 0 still running. Failing checks: test."},
		{"running", ok + "," + run(2, "test", "in_progress", ""), ": still running; 1 checks passed, 0 failed, 1 still running."},
		{"passing", ok, ": passing; 1 checks passed, 0 failed, 0 still running."},
		{"none", "", "the default branch of myorg/repo1: unknown, no checks or statuses on it."},
		{"unreadable", "error", "The default-branch build of myorg/repo1 could not be read; do not state a build result."},
	} {
		t.Run(c.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/repos/myorg/repo1"):
					fmt.Fprint(w, `{"default_branch":"v9"}`)
				case strings.HasSuffix(r.URL.Path, "/commits/v9/status"):
					fmt.Fprint(w, `{"statuses":[]}`)
				case strings.HasSuffix(r.URL.Path, "/commits/v9/check-runs") && c.runs != "error":
					fmt.Fprintf(w, `{"check_runs":[%s]}`, c.runs)
				default:
					http.NotFound(w, r)
				}
			}))
			defer ts.Close()
			s := &Server{deps: &Dependencies{GHClient: ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, covBLogger())}}
			s.status = chatEvalStatus(time.Now())
			got, err := s.HiveStatusBrief(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got, c.want) {
				t.Errorf("brief lacks %q:\n%s", c.want, got)
			}
			if len(got) > hiveStatusMaxChars {
				t.Errorf("brief is %d bytes", len(got))
			}
		})
	}
}
