package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/proxy"
)

// personPRServer answers the person's-PR lookup for o/r: GET /repos/o/r and
// the pulls list, whose body is prs ("" answers 502).
func personPRServer(t *testing.T, prs string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/repos/o/r/pulls":
			if prs == "" {
				http.Error(w, "bad gateway", http.StatusBadGateway)
				return
			}
			if r.URL.Query().Get("head") != "o:scanner/fix-1" || r.URL.Query().Get("state") != "all" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(prs))
		case r.URL.Path == "/repos/o/r":
			_, _ = w.Write([]byte(`{"full_name":"o/r","fork":false}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// installPersonPRCheck installs the proxy's rule with the App bot as the
// hive's login and #5 as a PR the relay opened.
func installPersonPRCheck(c *Client) {
	own := proxy.PRHeadOwnership{
		HiveLogins: func() ([]string, error) { return []string{"hive-app[bot]"}, nil },
		OwnPR:      func(_ string, n int) (bool, error) { return n == 5, nil },
	}
	c.SetPersonPRHeadCheck(func(get func(string) ([]byte, error), apiBase, repo, branch string) (string, error) {
		return proxy.PersonPRBranchRefusal(get, apiBase, "push", repo, branch, own)
	})
}

// A push onto a person's PR head is settled .denied with a reason naming
// the PR, and git never pushes (#20631).
func TestPushBranchRequestWatcher_RefusesPersonPRHead(t *testing.T) {
	srv := personPRServer(t, `[{"number":42,"user":{"login":"alice","type":"User"}}]`)
	c := pushTestClient(t, srv.URL)
	installPersonPRCheck(c)
	calls := withPushExec(t, "cafe1234", nil, "")
	dir := withPushDir(t)

	reqPath, err := WritePushBranchRequest(dir, PushBranchRequest{Repo: "o/r", Branch: "scanner/fix-1", Dir: t.TempDir(), Agent: "scanner", ForceWithLease: true})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessPushBranchRequestsOnce(context.Background())

	if len(*calls) != 0 {
		t.Fatalf("%d git calls for a person's PR branch, want 0", len(*calls))
	}
	if _, err := os.Stat(reqPath + ".denied"); err != nil {
		t.Errorf("refused push was not quarantined: %v", err)
	}
	if resp := readPushBranchResult(t, reqPath); resp.OK || !strings.Contains(resp.Error, "#42") || !strings.Contains(resp.Error, "alice") {
		t.Errorf("result does not name the person's PR: %+v", resp)
	}
}

// PRs the hive opened (App bot author, or the relay's audit trail) and an
// exempt PR leave the push alone.
func TestPushBranchRequestWatcher_AllowsHiveAndExemptPRHeads(t *testing.T) {
	cases := map[string]string{
		"app bot":            `[{"number":42,"user":{"login":"hive-app[bot]","type":"Bot"}}]`,
		"relay-opened":       `[{"number":5,"user":{"login":"owner","type":"User"}}]`,
		"merge-method/merge": `[{"number":42,"user":{"login":"alice","type":"User"},"labels":[{"name":"merge-method/merge"}]}]`,
		"no PR":              `[]`,
	}
	for name, prs := range cases {
		t.Run(name, func(t *testing.T) {
			srv := personPRServer(t, prs)
			c := pushTestClient(t, srv.URL)
			installPersonPRCheck(c)
			calls := withPushExec(t, "cafe1234", nil, "")
			dir := withPushDir(t)

			reqPath, err := WritePushBranchRequest(dir, PushBranchRequest{Repo: "o/r", Branch: "scanner/fix-1", Dir: t.TempDir(), Agent: "scanner"})
			if err != nil {
				t.Fatal(err)
			}
			c.ProcessPushBranchRequestsOnce(context.Background())

			if len(*calls) != 5 || (*calls)[4].args[1] != "push" {
				t.Fatalf("git calls = %+v, want the push", *calls)
			}
			if resp := readPushBranchResult(t, reqPath); !resp.OK {
				t.Errorf("result = %+v, want the push through", resp)
			}
		})
	}
}

// A failed PR lookup is retried, never treated as "no PR".
func TestPushBranchRequestWatcher_PersonPRLookupFailureRetries(t *testing.T) {
	srv := personPRServer(t, "")
	c := pushTestClient(t, srv.URL)
	installPersonPRCheck(c)
	calls := withPushExec(t, "cafe1234", nil, "")
	dir := withPushDir(t)

	reqPath, err := WritePushBranchRequest(dir, PushBranchRequest{Repo: "o/r", Branch: "scanner/fix-1", Dir: t.TempDir(), Agent: "scanner"})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessPushBranchRequestsOnce(context.Background())

	if len(*calls) != 0 {
		t.Fatalf("%d git calls without the PR lookup, want 0", len(*calls))
	}
	if _, err := os.Stat(reqPath); err != nil {
		t.Fatalf("request was settled, want a retry: %v", err)
	}
	if resp := readPushBranchResult(t, reqPath); resp.OK || resp.Attempts != 1 || !strings.Contains(resp.Error, "person's PR branch") {
		t.Errorf("result = %+v, want a retryable lookup failure", resp)
	}
}

// A full page of PRs on one head is refused: the answer may be incomplete.
func TestPushBranchRequestWatcher_PersonPRFullPageRefused(t *testing.T) {
	var b strings.Builder
	b.WriteString("[")
	for i := 1; i <= 30; i++ {
		if i > 1 {
			b.WriteString(",")
		}
		b.WriteString(`{"number":10,"user":{"login":"hive-app[bot]"}}`)
	}
	b.WriteString("]")
	srv := personPRServer(t, b.String())
	c := pushTestClient(t, srv.URL)
	installPersonPRCheck(c)
	calls := withPushExec(t, "cafe1234", nil, "")
	dir := withPushDir(t)

	reqPath, err := WritePushBranchRequest(dir, PushBranchRequest{Repo: "o/r", Branch: "scanner/fix-1", Dir: t.TempDir(), Agent: "scanner"})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessPushBranchRequestsOnce(context.Background())

	if len(*calls) != 0 {
		t.Fatalf("%d git calls on a full page, want 0", len(*calls))
	}
	if _, err := os.Stat(reqPath + ".denied"); err != nil {
		t.Errorf("full page was not refused: %v", err)
	}
}
