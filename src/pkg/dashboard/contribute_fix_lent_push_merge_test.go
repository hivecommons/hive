package dashboard

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	gh "github.com/google/go-github/v72/github"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// A lent push may not change workflow files, not even ones that a merge of the
// base brings in. So a conflicting PR whose base has changed workflow files
// cannot be finished with a lent key. Observed 2026-12-29 on
// hivecommons/hive#27940 and hivecommons/hive#27847 (hive v6,
// hivecommons/hive#28060): the worker merged the base for minutes and the
// push was refused.
func TestFixLentPushSkipsAMergeThatBringsWorkflowFiles(t *testing.T) {
	for _, tc := range []struct {
		name, state, changed string
		want                 fixTake
	}{
		{"conflict, base changed a workflow", "dirty", ".github/workflows/ci.yml", fixTakeNo},
		{"conflict, base changed other files", "dirty", "docs/a.md", fixTakeLent},
		{"no conflict, base changed a workflow", "blocked", ".github/workflows/ci.yml", fixTakeLent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/org/r/compare/abc...v6" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"files":[{"filename":%q}]}`, tc.changed)
			}))
			defer api.Close()
			lp := newLentPushHub(t, "always")
			lp.srv.deps.GHClient = ghpkg.NewClientForTest(api.URL, "org", []string{"r"}, slog.Default())
			lp.hub.fixPRReadHook = func(context.Context, string, int) (*gh.PullRequest, error) {
				return &gh.PullRequest{
					MergeableState: gh.Ptr(tc.state),
					Head:           &gh.PullRequestBranch{SHA: gh.Ptr("abc")},
					Base:           &gh.PullRequestBranch{Ref: gh.Ptr("v6")},
				}, nil
			}
			if got := lp.hub.fixTakeFor(context.Background(), lp.reader, "reader", "org/r", 7, "alice"); got != tc.want {
				t.Fatalf("take = %d, want %d (0 = not offered, 2 = lent a key)", got, tc.want)
			}
		})
	}
}
