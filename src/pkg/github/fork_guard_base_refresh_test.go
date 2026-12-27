package github

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/writeback"
)

// runForkGuardRefresh runs RefreshForkGuardPR for acme/widgets#7 at head1
// against a server that reports the given last queue removals and
// workflow_dispatch runs, and returns how many branch updates it made.
func runForkGuardRefresh(t *testing.T, removals, runs string, behindBy int, labels ...string) (int, StaleRedRefreshOutcome) {
	t.Helper()
	fake := &staleRedRefreshFake{behindBy: behindBy}
	rest := fake.handler(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/graphql"):
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"nodes":[`+removals+`]}}}}}`)
		case r.URL.Path == "/repos/acme/widgets/actions/runs":
			if q := r.URL.Query(); q.Get("head_sha") != "head1" || q.Get("event") != "workflow_dispatch" {
				t.Errorf("workflow run query = %q, want head_sha=head1 and event=workflow_dispatch", r.URL.RawQuery)
			}
			_, _ = io.WriteString(w, `{"total_count":1,"workflow_runs":[`+runs+`]}`)
		default:
			rest.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widgets"})
	c.SetSentinelAlertLabel("sentinel-alert")
	c.SetWritebackGate(writeback.New(writeback.Config{PerRepo: map[string]writeback.RepoOverride{"acme/widgets": {Mode: writeback.RepoModeFull}}}, writeback.Deps{}, ""))
	pr := PullRequest{Repo: "acme/widgets", Number: 7, Author: "contributor", HeadSHA: "head1", BaseRef: "main",
		CIStatus: "failure", FailingChecks: []string{"Canary"}, FromFork: true, MaintainerCanModify: true, Labels: labels}
	out, err := c.RefreshForkGuardPR(context.Background(), pr, StaleRedBaseState{SHA: "base1"})
	if err != nil {
		t.Fatalf("RefreshForkGuardPR: %v", err)
	}
	return len(fake.updates), out
}

const (
	forkGuardQueueRejected = `{"reason":"failed_checks","actor":{"login":"github-merge-queue"}}`
	forkGuardRunPassed     = `{"id":1,"status":"completed","conclusion":"success"}`
	forkGuardRunFailed     = `{"id":2,"status":"completed","conclusion":"failure"}`
	forkGuardRunActive     = `{"id":3,"status":"in_progress"}`
)

// The merge queue rejected an earlier head and no maintainer's run stands on
// this one: the base is merged in before a maintainer is asked to run the
// check, not after.
func TestRefreshForkGuardPRUpdatesUnprovenHead(t *testing.T) {
	for name, runs := range map[string]string{"no run": "", "only a failed run": forkGuardRunFailed} {
		if n, out := runForkGuardRefresh(t, forkGuardQueueRejected, runs, 2); n != 1 || !out.Updated {
			t.Errorf("%s: branch updates = %d (outcome updated=%v), want 1", name, n, out.Updated)
		}
	}
}

// A maintainer's run that passed or is still going keeps its head, and so
// does every PR the merge queue never rejected.
func TestRefreshForkGuardPRLeavesHeadAlone(t *testing.T) {
	for _, tc := range []struct {
		name, removals, runs string
		behindBy             int
		labels               []string
	}{
		{"a maintainer's run passed", forkGuardQueueRejected, forkGuardRunFailed + "," + forkGuardRunPassed, 2, nil},
		{"a maintainer's run is going", forkGuardQueueRejected, forkGuardRunActive, 2, nil},
		{"never rejected by the queue", "", "", 2, nil},
		{"taken out of the queue by a person", `{"reason":"manual","actor":{"login":"octocat"}}`, "", 2, nil},
		{"waiting on a sentinel review", forkGuardQueueRejected, "", 2, []string{"sentinel-alert"}},
		{"already on the current base", forkGuardQueueRejected, "", 0, nil},
	} {
		if n, out := runForkGuardRefresh(t, tc.removals, tc.runs, tc.behindBy, tc.labels...); n != 0 || out.Updated {
			t.Errorf("%s: branch updates = %d, want 0", tc.name, n)
		}
	}
}
