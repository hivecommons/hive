package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// The GitHub fakes of this package's older relay tests predate the
// person's-PR check (#20631, #20635) and do not serve the PR listing or the
// repository metadata it reads, so the package's tests run with checks that
// see no person's PR; the tests below restore the real lookups.
func init() {
	personPRHeadCheck = func(*Client, context.Context, string, string, string, string) (string, bool, error) {
		return "", false, nil
	}
	stackedOnPersonPRCheck = func(*Client, context.Context, string, string, *gh.PullRequest, bool) (string, error) { return "", nil }
}

func realPersonPRChecks(t *testing.T) {
	t.Helper()
	prevHead, prevStacked := personPRHeadCheck, stackedOnPersonPRCheck
	personPRHeadCheck, stackedOnPersonPRCheck = (*Client).personPRHeadLookup, (*Client).stackedOnPersonPRLookup
	t.Cleanup(func() { personPRHeadCheck, stackedOnPersonPRCheck = prevHead, prevStacked })
}

const testHiveApp = "hive-app[bot]"

// headPRJSON is one entry of GET /repos/o/r/pulls for the fake.
func headPRJSON(number int, login, typ string, labels ...string) map[string]any {
	ls := make([]map[string]string, 0, len(labels))
	for _, l := range labels {
		ls = append(ls, map[string]string{"name": l})
	}
	return map[string]any{"number": number, "user": map[string]any{"login": login, "type": typ}, "labels": ls}
}

// personPRFake serves the reads the person's-PR check makes: the PR list by
// head (heads maps "owner:branch" to its PRs), the repository's default
// branch, and PR #42 with base base. listStatus, when set, fails the list.
type personPRFake struct {
	mu         sync.Mutex
	heads      map[string][]map[string]any
	listStatus int
	base       string
	listed     []string // the head= query of every list call
	repoStatus int      // fails GET /repos/o/r when set
	fork       bool     // o/r is a fork of up/r
	upstream   []map[string]any
	// upstreamListed is the head= query of every up/r list call.
	upstreamListed []string
	merges         int
	green          *ciFixture
}

func (f *personPRFake) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	enc := func(v any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls":
		q := r.URL.Query()
		f.listed = append(f.listed, q.Get("head"))
		if q.Get("state") != "all" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if f.listStatus != 0 {
			w.WriteHeader(f.listStatus)
			_, _ = io.WriteString(w, `{"message":"boom"}`)
			return
		}
		prs := f.heads[q.Get("head")]
		if prs == nil {
			prs = []map[string]any{}
		}
		enc(prs)
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r":
		if f.repoStatus != 0 {
			w.WriteHeader(f.repoStatus)
			return
		}
		if f.fork {
			enc(map[string]any{"full_name": "o/r", "default_branch": "main", "fork": true, "parent": map[string]any{"full_name": "up/r"}, "source": map[string]any{"full_name": "up/r"}})
			return
		}
		enc(map[string]any{"full_name": "o/r", "default_branch": "main"})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/old/r":
		// A renamed repository answers under its current name.
		enc(map[string]any{"full_name": "o/r", "default_branch": "main"})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/up/r/pulls":
		f.upstreamListed = append(f.upstreamListed, r.URL.Query().Get("head"))
		prs := f.upstream
		if prs == nil {
			prs = []map[string]any{}
		}
		enc(prs)
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/42":
		enc(map[string]any{
			"number": 42, "state": "open",
			"user": map[string]any{"login": "alice", "type": "User"},
			"head": map[string]any{"sha": "abc", "ref": "scanner/stacked", "repo": map[string]any{"full_name": "o/r"}},
			"base": map[string]any{"ref": f.base, "repo": map[string]any{"full_name": "o/r"}},
		})
	case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/merge"):
		f.merges++
		enc(map[string]any{"sha": "deadbeef", "merged": true})
	default:
		if f.green != nil && f.green.serveCI(w, r) {
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}
}

func newPersonPRFake(t *testing.T) (*personPRFake, *Client) {
	t.Helper()
	f := &personPRFake{heads: map[string][]map[string]any{}, base: "main", green: greenFixture()}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(srv.Close)
	c := testMergeClient(t, srv.URL)
	c.SetHiveIdentity(HiveIdentity{AppLogin: testHiveApp})
	return f, c
}

func TestPersonPRHeadRefusal(t *testing.T) {
	realPersonPRChecks(t)
	cases := map[string]struct {
		prs        []map[string]any
		listStatus int
		sameAuthor string
		wantRefuse string // substring of the refusal; "" allows
		wantErr    bool
	}{
		"no PR":                 {},
		"person's PR":           {prs: []map[string]any{headPRJSON(7, "bob", "User")}, wantRefuse: "head branch of #7, opened by bob"},
		"closed person's PR":    {prs: []map[string]any{headPRJSON(7, "bob", "User")}, wantRefuse: "#7"},
		"hive App PR":           {prs: []map[string]any{headPRJSON(8, testHiveApp, "Bot")}},
		"exempt person's PR":    {prs: []map[string]any{headPRJSON(9, "bob", "User", "merge-method/merge")}},
		"other Bot is a person": {prs: []map[string]any{headPRJSON(10, "Copilot", "Bot")}, wantRefuse: "#10"},
		"person behind hive PR": {prs: []map[string]any{headPRJSON(8, testHiveApp, "Bot"), headPRJSON(11, "bob", "User")}, wantRefuse: "#11"},
		"same author stacking":  {prs: []map[string]any{headPRJSON(7, "bob", "User")}, sameAuthor: "Bob"},
		"other author stacking": {prs: []map[string]any{headPRJSON(7, "bob", "User")}, sameAuthor: "carol", wantRefuse: "#7"},
		"lookup fails":          {listStatus: http.StatusBadGateway, wantErr: true},
		"entry without author":  {prs: []map[string]any{{"number": 7}}, wantErr: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f, c := newPersonPRFake(t)
			f.heads["o:topic"] = tc.prs
			f.listStatus = tc.listStatus
			reason, err := c.PersonPRHeadRefusal(context.Background(), "o", "r", "refs/heads/topic", tc.sameAuthor)
			if tc.wantErr {
				if err == nil || reason != "" {
					t.Fatalf("reason=%q err=%v, want a lookup error and no verdict", reason, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantRefuse == "" && reason != "" {
				t.Fatalf("refused %q, want allowed", reason)
			}
			if tc.wantRefuse != "" && !strings.Contains(reason, tc.wantRefuse) {
				t.Fatalf("reason = %q, want it to contain %q", reason, tc.wantRefuse)
			}
			if len(f.listed) != 1 || f.listed[0] != "o:topic" {
				t.Fatalf("list calls = %v, want one for head o:topic", f.listed)
			}
		})
	}
}

// A full page could hide a person's PR, so it refuses.
func TestPersonPRHeadRefusalFullPageRefuses(t *testing.T) {
	realPersonPRChecks(t)
	f, c := newPersonPRFake(t)
	for i := 0; i < personPRHeadLookupPage; i++ {
		f.heads["o:topic"] = append(f.heads["o:topic"], headPRJSON(100+i, testHiveApp, "Bot"))
	}
	reason, err := c.PersonPRHeadRefusal(context.Background(), "o", "r", "topic", "")
	if err != nil || !strings.Contains(reason, "more than one page") {
		t.Fatalf("reason=%q err=%v, want a full-page refusal", reason, err)
	}
}

// PersonPRHeadVerdict reports the merge-commit exemption from the same
// listing as the refusal, and only when nothing refuses (#20751).
func TestPersonPRHeadVerdict(t *testing.T) {
	realPersonPRChecks(t)
	exemptPR := headPRJSON(9, "bob", "User", "merge-method/merge")
	cases := map[string]struct {
		prs        []map[string]any
		upstream   []map[string]any
		fork       bool
		wantExempt bool
		wantRefuse string
	}{
		"no PR":                      {},
		"hive PR":                    {prs: []map[string]any{headPRJSON(8, testHiveApp, "Bot")}},
		"exempt person's PR":         {prs: []map[string]any{exemptPR}, wantExempt: true},
		"exempt beside hive PR":      {prs: []map[string]any{headPRJSON(8, testHiveApp, "Bot"), exemptPR}, wantExempt: true},
		"exempt beside person's PR":  {prs: []map[string]any{exemptPR, headPRJSON(7, "bob", "User")}, wantRefuse: "#7"},
		"exempt in the fork parent":  {fork: true, upstream: []map[string]any{exemptPR}, wantExempt: true},
		"person's PR in fork parent": {fork: true, prs: []map[string]any{exemptPR}, upstream: []map[string]any{headPRJSON(11, "bob", "User")}, wantRefuse: "#11"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f, c := newPersonPRFake(t)
			f.heads["o:topic"], f.upstream, f.fork = tc.prs, tc.upstream, tc.fork
			reason, exempt, err := c.PersonPRHeadVerdict(context.Background(), "o", "r", " refs/heads/topic ", "")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if exempt != tc.wantExempt || (tc.wantRefuse == "") != (reason == "") || !strings.Contains(reason, tc.wantRefuse) {
				t.Fatalf("reason=%q exempt=%v, want refusal %q exempt=%v", reason, exempt, tc.wantRefuse, tc.wantExempt)
			}
			if len(f.listed) != 1 || f.listed[0] != "o:topic" {
				t.Fatalf("list calls = %v, want one for head o:topic", f.listed)
			}
		})
	}
	t.Run("full page is a refusal, never exempt", func(t *testing.T) {
		f, c := newPersonPRFake(t)
		for i := 0; i < personPRHeadLookupPage; i++ {
			f.heads["o:topic"] = append(f.heads["o:topic"], headPRJSON(100+i, "bob", "User", "merge-method/merge"))
		}
		reason, exempt, err := c.PersonPRHeadVerdict(context.Background(), "o", "r", "topic", "")
		if err != nil || exempt || !strings.Contains(reason, "more than one page") {
			t.Fatalf("reason=%q exempt=%v err=%v, want a full-page refusal", reason, exempt, err)
		}
	})
	t.Run("lookup failure is an error, never exempt", func(t *testing.T) {
		f, c := newPersonPRFake(t)
		f.heads["o:topic"], f.listStatus = []map[string]any{exemptPR}, http.StatusBadGateway
		if reason, exempt, err := c.PersonPRHeadVerdict(context.Background(), "o", "r", "topic", ""); err == nil || exempt || reason != "" {
			t.Fatalf("reason=%q exempt=%v err=%v, want an error", reason, exempt, err)
		}
	})
	t.Run("empty branch is an error before any lookup", func(t *testing.T) {
		f, c := newPersonPRFake(t)
		if _, _, err := c.PersonPRHeadVerdict(context.Background(), "o", "r", " refs/heads/ ", ""); err == nil || !strings.Contains(err.Error(), "no branch") {
			t.Fatalf("err = %v, want a no-branch error", err)
		}
		if len(f.listed) != 0 {
			t.Fatalf("listed %v for an empty branch", f.listed)
		}
	})
	t.Run("nil client is an error", func(t *testing.T) {
		var c *Client
		if _, _, err := c.PersonPRHeadVerdict(context.Background(), "o", "r", "topic", ""); !errors.Is(err, ErrNoGitHubClient) {
			t.Fatalf("err = %v, want ErrNoGitHubClient", err)
		}
	})
}

func TestStackedOnPersonPRRefusal(t *testing.T) {
	realPersonPRChecks(t)
	pr := func(base, author string) *gh.PullRequest {
		return &gh.PullRequest{
			Number: gh.Ptr(42),
			User:   &gh.User{Login: gh.Ptr(author)},
			Base:   &gh.PullRequestBranch{Ref: gh.Ptr(base), Repo: &gh.Repository{FullName: gh.Ptr("o/r")}},
		}
	}
	t.Run("default branch needs no lookup", func(t *testing.T) {
		f, c := newPersonPRFake(t)
		if reason, err := c.StackedOnPersonPRRefusal(context.Background(), "o", "r", pr("main", "alice"), false); reason != "" || err != nil {
			t.Fatalf("reason=%q err=%v, want allowed", reason, err)
		}
		if len(f.listed) != 0 {
			t.Fatalf("listed %v for a default-branch base", f.listed)
		}
	})
	t.Run("person's head base refuses", func(t *testing.T) {
		f, c := newPersonPRFake(t)
		f.heads["o:feature"] = []map[string]any{headPRJSON(7, "bob", "User")}
		reason, err := c.StackedOnPersonPRRefusal(context.Background(), "o", "r", pr("feature", testHiveApp), true)
		if err != nil || !strings.Contains(reason, "#42 is based on feature") || !strings.Contains(reason, "#7, opened by bob") {
			t.Fatalf("reason=%q err=%v, want the stacked refusal naming #7", reason, err)
		}
	})
	t.Run("same author allowed only when asked", func(t *testing.T) {
		f, c := newPersonPRFake(t)
		f.heads["o:feature"] = []map[string]any{headPRJSON(7, "bob", "User")}
		if reason, err := c.StackedOnPersonPRRefusal(context.Background(), "o", "r", pr("feature", "bob"), true); reason != "" || err != nil {
			t.Fatalf("reason=%q err=%v, want bob's own stack allowed", reason, err)
		}
		if reason, _ := c.StackedOnPersonPRRefusal(context.Background(), "o", "r", pr("feature", "bob"), false); reason == "" {
			t.Fatal("a lane-requested merge onto bob's branch was allowed")
		}
	})
	t.Run("hive head base allowed", func(t *testing.T) {
		f, c := newPersonPRFake(t)
		f.heads["o:feature"] = []map[string]any{headPRJSON(8, testHiveApp, "Bot")}
		if reason, err := c.StackedOnPersonPRRefusal(context.Background(), "o", "r", pr("feature", testHiveApp), false); reason != "" || err != nil {
			t.Fatalf("reason=%q err=%v, want allowed", reason, err)
		}
	})
	t.Run("train base refuses without a lookup", func(t *testing.T) {
		f, c := newPersonPRFake(t)
		train := TrainPRBranchName("main", 10)
		reason, err := c.StackedOnPersonPRRefusal(context.Background(), "o", "r", pr(train, testHiveApp), false)
		if err != nil || !strings.Contains(reason, "#42 is based on "+train) || !strings.Contains(reason, "merge train's own branch") {
			t.Fatalf("reason=%q err=%v, want the train refusal naming the base", reason, err)
		}
		if len(f.listed) != 0 {
			t.Fatalf("listed %v for a train base", f.listed)
		}
	})
	t.Run("lookup failure is an error", func(t *testing.T) {
		f, c := newPersonPRFake(t)
		f.listStatus = http.StatusInternalServerError
		if reason, err := c.StackedOnPersonPRRefusal(context.Background(), "o", "r", pr("feature", testHiveApp), false); err == nil || reason != "" {
			t.Fatalf("reason=%q err=%v, want an error", reason, err)
		}
	})
}

// The push relay refuses a person's PR head before any git command runs, and
// pushes a hive or exempt head (#20631).
func TestPushBranchRequestWatcherPersonPRHead(t *testing.T) {
	cases := map[string]struct {
		prs        []map[string]any
		listStatus int
		pushed     bool
		denied     bool
		// exempt serves the exempt identity walk (#20751): the remote
		// head, a complete history and one lane-authored added commit.
		exempt bool
	}{
		"person's PR head is denied": {prs: []map[string]any{headPRJSON(7, "bob", "User")}, denied: true},
		"hive PR head is pushed":     {prs: []map[string]any{headPRJSON(8, testHiveApp, "Bot")}, pushed: true},
		"exempt PR head is pushed":   {prs: []map[string]any{headPRJSON(9, "bob", "User", "merge-method/merge")}, pushed: true, exempt: true},
		"lookup failure retries":     {listStatus: http.StatusBadGateway},
	}
	for name, tc := range cases {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s force_with_lease=%v", name, force), func(t *testing.T) {
				realPersonPRChecks(t)
				f := &personPRFake{heads: map[string][]map[string]any{"o:scanner/fix-1": tc.prs}, listStatus: tc.listStatus}
				srv := httptest.NewServer(http.HandlerFunc(f.handler))
				t.Cleanup(srv.Close)
				c := pushTestClient(t, srv.URL)
				c.SetHiveIdentity(HiveIdentity{AppLogin: testHiveApp})
				t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "hive.kubestellar.io")
				head, remoteHead := strings.Repeat("c", 40), strings.Repeat("a", 40)
				calls := withPushExec(t, head, nil, "")
				if tc.exempt {
					recorded := pushBranchExec
					pushBranchExec = func(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
						out, err := recorded(ctx, dir, env, name, args...)
						switch {
						case len(args) < 2:
						case args[0] == "ls-remote":
							return remoteHead + "\trefs/heads/scanner/fix-1\n", nil
						case args[0] == "rev-parse" && args[1] == "--is-shallow-repository":
							return "false\n", nil
						case args[0] == "log" && args[1] == "-z":
							return head + "\x00scanner\x00scanner@hive.kubestellar.io\x00scanner\x00scanner@hive.kubestellar.io\x00", nil
						}
						return out, err
					}
				}
				dir := withPushDir(t)
				reqPath, err := WritePushBranchRequest(dir, PushBranchRequest{Repo: "o/r", Branch: "scanner/fix-1", Dir: t.TempDir(), Agent: "scanner", ForceWithLease: force})
				if err != nil {
					t.Fatal(err)
				}
				c.ProcessPushBranchRequestsOnce(context.Background())

				resp := readPushBranchResult(t, reqPath)
				// The refusal and the exempt flag come from one listing.
				if len(f.listed) != 1 {
					t.Fatalf("PR list calls = %v, want exactly one per push", f.listed)
				}
				switch {
				case tc.pushed:
					if !resp.OK || len(*calls) == 0 || (*calls)[len(*calls)-1].args[1] != "push" {
						t.Fatalf("resp=%+v calls=%d, want the branch pushed", resp, len(*calls))
					}
					if lease := "--force-with-lease=refs/heads/scanner/fix-1:" + remoteHead; tc.exempt && !slices.Contains((*calls)[len(*calls)-1].args, lease) {
						t.Fatalf("push args = %v, want the exempt push bound by %s", (*calls)[len(*calls)-1].args, lease)
					}
				case tc.denied:
					if len(*calls) != 0 {
						t.Fatalf("%d git calls for a person's PR head, want 0", len(*calls))
					}
					if _, err := os.Stat(reqPath + ".denied"); err != nil {
						t.Fatalf("request not settled .denied: %v", err)
					}
					if resp.OK || !strings.Contains(resp.Error, "#7, opened by bob") {
						t.Fatalf("resp = %+v, want a refusal naming #7", resp)
					}
				default:
					if len(*calls) != 0 {
						t.Fatalf("%d git calls after a failed PR lookup, want 0", len(*calls))
					}
					if _, err := os.Stat(reqPath); err != nil {
						t.Fatalf("a failed lookup must leave the request for a retry: %v", err)
					}
					if resp.OK || resp.Attempts != 1 || !strings.Contains(resp.Error, "PR lookup") {
						t.Fatalf("resp = %+v, want a counted, retryable failure", resp)
					}
				}
			})
		}
	}
}

// The merge relay refuses a PR stacked on a person's PR head, merges one
// stacked on a hive PR head, and retries a failed lookup (#20635).
func TestMergeRequestWatcherStackedOnPersonPR(t *testing.T) {
	cases := map[string]struct {
		base       string
		prs        []map[string]any
		listStatus int
		merged     bool
		denied     bool
	}{
		"stacked on a person's PR is denied": {base: "feature", prs: []map[string]any{headPRJSON(7, "bob", "User")}, denied: true},
		"stacked on a hive PR merges":        {base: "feature", prs: []map[string]any{headPRJSON(8, testHiveApp, "Bot")}, merged: true},
		"default branch merges":              {base: "main", merged: true},
		"base lookup failure retries":        {base: "feature", listStatus: http.StatusBadGateway},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			realPersonPRChecks(t)
			f, c := newPersonPRFake(t)
			f.base, f.listStatus = tc.base, tc.listStatus
			f.heads["o:feature"] = tc.prs
			recs := captureAudit(c)
			dir := t.TempDir()
			mergeRequestDirForTest = dir
			t.Cleanup(func() { mergeRequestDirForTest = "" })
			reqPath, err := WriteMergeRequest(dir, MergeRequest{Repo: "o/r", Number: 42, Agent: "scanner", ExpectSHA: "abc", UpdateBranch: true})
			if err != nil {
				t.Fatal(err)
			}
			c.ProcessMergeRequestsOnce(context.Background())

			f.mu.Lock()
			merges := f.merges
			f.mu.Unlock()
			resp := readMergeResult(t, reqPath)
			switch {
			case tc.merged:
				if merges != 1 || !resp.OK {
					t.Fatalf("merges=%d resp=%+v, want merged", merges, resp)
				}
			case tc.denied:
				if merges != 0 {
					t.Fatalf("merged a PR stacked on a person's PR head")
				}
				if _, err := os.Stat(reqPath + ".denied"); err != nil {
					t.Fatalf("request not settled .denied: %v", err)
				}
				if resp.OK || !strings.Contains(resp.Error, "#7, opened by bob") {
					t.Fatalf("resp = %+v, want a refusal naming #7", resp)
				}
				if rec, ok := findAudit(*recs, AuditActionMergeRequestRefused); !ok || !strings.Contains(rec.Detail, "#7") {
					t.Fatalf("refusal not audited: %+v", *recs)
				}
			default:
				if merges != 0 {
					t.Fatalf("merged after a failed base lookup")
				}
				if _, err := os.Stat(reqPath); err != nil {
					t.Fatalf("a failed lookup must leave the request for a retry: %v", err)
				}
			}
		})
	}
}

// The control-plane lookup canonicalizes the repository and, for a fork,
// asks its parent too, the same lookup the egress proxy makes (#20629).
func TestPersonPRHeadRefusalCanonicalAndFork(t *testing.T) {
	realPersonPRChecks(t)
	t.Run("renamed repository", func(t *testing.T) {
		f, c := newPersonPRFake(t)
		f.heads["o:topic"] = []map[string]any{headPRJSON(7, "bob", "User")}
		reason, err := c.PersonPRHeadRefusal(context.Background(), "old", "r", "topic", "")
		if err != nil || !strings.Contains(reason, "#7") {
			t.Fatalf("reason=%q err=%v, want the PR found under the current name", reason, err)
		}
	})
	t.Run("fork PR into the parent", func(t *testing.T) {
		f, c := newPersonPRFake(t)
		f.fork = true
		f.upstream = []map[string]any{headPRJSON(11, "bob", "User")}
		reason, err := c.PersonPRHeadRefusal(context.Background(), "o", "r", "topic", "")
		if err != nil || !strings.Contains(reason, "#11") {
			t.Fatalf("reason=%q err=%v, want the parent's PR found", reason, err)
		}
		if len(f.upstreamListed) != 1 || f.upstreamListed[0] != "o:topic" {
			t.Fatalf("parent list calls = %v, want one for head o:topic", f.upstreamListed)
		}
	})
	t.Run("fork with no PR anywhere", func(t *testing.T) {
		f, c := newPersonPRFake(t)
		f.fork = true
		if reason, err := c.PersonPRHeadRefusal(context.Background(), "o", "r", "topic", ""); reason != "" || err != nil {
			t.Fatalf("reason=%q err=%v, want allowed", reason, err)
		}
	})
	t.Run("repository lookup fails", func(t *testing.T) {
		f, c := newPersonPRFake(t)
		f.repoStatus = http.StatusBadGateway
		if reason, err := c.PersonPRHeadRefusal(context.Background(), "o", "r", "topic", ""); err == nil || reason != "" {
			t.Fatalf("reason=%q err=%v, want an error", reason, err)
		}
	})
}
