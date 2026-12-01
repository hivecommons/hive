package github

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// personBaseMock serves the ordinary pr-request mock, except that a PR list
// for head "o:<stackBase>" answers with headPRs (a JSON array), or with
// status when it is non-zero. lookups counts those head lookups.
func personBaseMock(t *testing.T, stackBase, headPRs string, status int, created, lookups *int) *httptest.Server {
	t.Helper()
	inner := newPRMockServer(t, "", created)
	t.Cleanup(inner.Close)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls") && r.URL.Query().Get("head") == "o:"+stackBase {
			*lookups++
			if r.URL.Query().Get("state") != "all" {
				t.Errorf("person's-PR base lookup state = %q, want all", r.URL.Query().Get("state"))
			}
			if status != 0 {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"message":"boom"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, headPRs)
			return
		}
		inner.Config.Handler.ServeHTTP(w, r)
	}))
}

func runPersonBaseRequest(t *testing.T, c *Client, base string) (reqPath string) {
	t.Helper()
	dir := t.TempDir()
	old := prRequestDirForTest
	prRequestDirForTest = dir
	t.Cleanup(func() { prRequestDirForTest = old })
	reqPath, err := WritePRRequest(dir, PRRequest{Repo: "o/r", Head: "scanner/fix-1", Base: base, Title: "[scanner] fix: thing", Body: "Fixes #1", Agent: "scanner"})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessPRRequestsOnce(context.Background())
	return reqPath
}

func TestPRRequestWatcher_PersonPRBase(t *testing.T) {
	const personPR = `[{"number":7,"state":"open","user":{"login":"alice","type":"User"},"labels":[]}]`
	cases := []struct {
		name       string
		base       string
		lookupBase string // branch the mock serves; defaults to base
		headPRs    string
		status     int
		wantCreate int
		wantLookup bool
		wantGate   bool
		wantQueued bool
	}{
		{name: "person's PR head is refused", base: "alice/feature", headPRs: personPR, wantLookup: true, wantGate: true},
		{name: "closed person's PR head is refused", base: "alice/feature", headPRs: `[{"number":7,"state":"closed","user":{"login":"alice","type":"User"}}]`, wantLookup: true, wantGate: true},
		{name: "hive PR head opens", base: "scanner/fix-0", headPRs: `[{"number":8,"state":"open","user":{"login":"hive-app[bot]","type":"Bot"}}]`, wantCreate: 1, wantLookup: true},
		{name: "exempt person's PR head opens", base: "alice/feature", headPRs: `[{"number":7,"state":"open","user":{"login":"alice","type":"User"},"labels":[{"name":"merge-method/merge"}]}]`, wantCreate: 1, wantLookup: true},
		{name: "branch with no PR opens", base: "release-1.2", headPRs: `[]`, wantCreate: 1, wantLookup: true},
		{name: "empty base opens without a lookup", base: "", headPRs: personPR, wantCreate: 1},
		{name: "default branch opens without a lookup", base: "main", headPRs: personPR, wantCreate: 1},
		{name: "fully qualified person's PR head is refused", base: "refs/heads/alice/feature", lookupBase: "alice/feature", headPRs: personPR, wantLookup: true, wantGate: true},
		{name: "fully qualified default branch opens without a lookup", base: "refs/heads/main", lookupBase: "main", headPRs: personPR, wantCreate: 1},
		{name: "lookup failure is retried, not created", base: "alice/feature", status: http.StatusInternalServerError, wantLookup: true, wantQueued: true},
		{name: "full page is refused", base: "alice/feature", headPRs: fullPRPage(), wantLookup: true, wantGate: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			created, lookups := 0, 0
			lookupBase := tc.base
			if tc.lookupBase != "" {
				lookupBase = tc.lookupBase
			}
			srv := personBaseMock(t, lookupBase, tc.headPRs, tc.status, &created, &lookups)
			defer srv.Close()
			c := testClient(t, srv.URL)
			c.appBotLogin = "hive-app[bot]"

			reqPath := runPersonBaseRequest(t, c, tc.base)

			if created != tc.wantCreate {
				t.Fatalf("PRs created = %d, want %d", created, tc.wantCreate)
			}
			if (lookups > 0) != tc.wantLookup {
				t.Fatalf("head lookups = %d, want lookup %v", lookups, tc.wantLookup)
			}
			res := readPRResult(t, reqPath)
			gated := strings.Contains(res.Error, "PR "+GatePersonPRBase+" rejected")
			if gated != tc.wantGate {
				t.Fatalf("gate refusal = %v, want %v (result %+v)", gated, tc.wantGate, res)
			}
			if tc.wantGate {
				if _, err := os.Stat(reqPath + ".rejected"); err != nil {
					t.Errorf("refused request not quarantined: %v", err)
				}
			}
			if tc.wantQueued {
				if res.OK {
					t.Fatalf("failed lookup reported OK: %+v", res)
				}
				if _, err := os.Stat(reqPath); err != nil {
					t.Errorf("request should stay queued for retry: %v", err)
				}
			}
			if tc.wantCreate == 1 && !res.OK {
				t.Fatalf("expected the PR to open, got %+v", res)
			}
		})
	}
}

func fullPRPage() string {
	var parts []string
	for i := 1; i <= personPRBaseLookupPage; i++ {
		parts = append(parts, fmt.Sprintf(`{"number":%d,"state":"closed","user":{"login":"hive-app[bot]","type":"Bot"}}`, i))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// TestPRRequestWatcher_PersonPRBaseOwnership pins who counts as the hive for
// the gate (#20634 review): the App bot login, configured hive bot logins and
// the relay's own record of PRs it opened. The token's resolved GET /user
// login and the configured ai_author are the owner's person account on a PAT
// hive, so a PR they authored by hand must still be refused, and another
// organisation's bot counts as a person (fail closed).
func TestPRRequestWatcher_PersonPRBaseOwnership(t *testing.T) {
	const base = "owner-person/feature"
	prBy := func(login, typ string) string {
		return fmt.Sprintf(`[{"number":7,"state":"open","user":{"login":%q,"type":%q},"labels":[]}]`, login, typ)
	}
	cases := []struct {
		name        string
		headPRs     string
		selfLogin   string
		aiAuthor    string
		extraBots   []string
		relayOpened map[string]bool
		wantCreate  int
		wantGate    bool
	}{
		{name: "author is the client's resolved self login: refused", headPRs: prBy("owner-person", "User"), selfLogin: "owner-person", wantGate: true},
		{name: "self login match is case-insensitive and still refused", headPRs: prBy("Owner-Person", "User"), selfLogin: "owner-person", wantGate: true},
		{name: "author is the configured ai_author: refused", headPRs: prBy("owner-person", "User"), aiAuthor: "owner-person", wantGate: true},
		{name: "dependabot is a person here: refused", headPRs: prBy("dependabot[bot]", "Bot"), wantGate: true},
		{name: "renovate is a person here: refused", headPRs: prBy("renovate[bot]", "Bot"), wantGate: true},
		{name: "configured hive bot login opens", headPRs: prBy("other-hive[bot]", "Bot"), extraBots: []string{"other-hive[bot]"}, wantCreate: 1},
		{name: "relay-opened PR under the owner's login opens", headPRs: prBy("owner-person", "User"), selfLogin: "owner-person", relayOpened: map[string]bool{"o/r#7": true}, wantCreate: 1},
		{name: "relay record for another PR does not count", headPRs: prBy("owner-person", "User"), selfLogin: "owner-person", relayOpened: map[string]bool{"o/r#8": true}, wantGate: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			created, lookups := 0, 0
			srv := personBaseMock(t, base, tc.headPRs, 0, &created, &lookups)
			defer srv.Close()
			c := testClient(t, srv.URL)
			c.appBotLogin = "hive-app[bot]"
			c.SetAdditionalBotLogins(tc.extraBots)
			if tc.selfLogin != "" {
				c.selfLoginMu.Lock()
				c.selfLogin = tc.selfLogin
				c.selfLoginMu.Unlock()
			}
			if tc.aiAuthor != "" {
				c.SetHiveIdentity(HiveIdentity{AIAuthor: tc.aiAuthor, AppLogin: "hive-app[bot]"})
			}
			if tc.selfLogin != "" || tc.aiAuthor != "" {
				// The trap the gate must avoid: the broad helper calls this
				// author the hive's.
				if !c.isHiveAccount(&gh.User{Login: gh.Ptr("owner-person")}) {
					t.Fatal("test setup: isHiveAccount should match the owner's login here")
				}
			}
			var asked []string
			if tc.relayOpened != nil {
				c.SetRelayOpenedPRLookup(func(repo string, number int) bool {
					key := fmt.Sprintf("%s#%d", repo, number)
					asked = append(asked, key)
					return tc.relayOpened[key]
				})
			}

			reqPath := runPersonBaseRequest(t, c, base)

			if created != tc.wantCreate {
				t.Fatalf("PRs created = %d, want %d", created, tc.wantCreate)
			}
			if lookups == 0 {
				t.Fatal("base was not looked up")
			}
			res := readPRResult(t, reqPath)
			gated := strings.Contains(res.Error, "PR "+GatePersonPRBase+" rejected")
			if gated != tc.wantGate {
				t.Fatalf("gate refusal = %v, want %v (result %+v)", gated, tc.wantGate, res)
			}
			if tc.relayOpened != nil && (len(asked) == 0 || asked[0] != "o/r#7") {
				t.Fatalf("relay record asked %v, want o/r#7", asked)
			}
		})
	}
}

func TestSetRelayOpenedPRLookup_NilClearsAndNilClientSafe(t *testing.T) {
	var nilClient *Client
	nilClient.SetRelayOpenedPRLookup(func(string, int) bool { return true })
	if nilClient.personPRBaseOwnedByHive("o/r", 1, "x") {
		t.Fatal("nil client must own nothing")
	}
	c := testClient(t, "http://127.0.0.1:0")
	c.SetRelayOpenedPRLookup(func(string, int) bool { return true })
	if !c.personPRBaseOwnedByHive("o/r", 1, "owner-person") {
		t.Fatal("relay record should count the PR as the hive's")
	}
	if c.personPRBaseOwnedByHive("o/r", 1, " ") {
		t.Fatal("an empty author is never the hive's")
	}
	c.SetRelayOpenedPRLookup(nil)
	if c.personPRBaseOwnedByHive("o/r", 1, "owner-person") {
		t.Fatal("cleared lookup must no longer count the PR as the hive's")
	}
}

// TestPRRequestWatcher_PersonPRBaseCanonicalAndFork pins that the gate
// searches the repositories the egress proxy does (branchHeadPRs, #20656;
// #20746): a renamed repository under its current name, and a fork's
// parent, where a person's PR from {fork-owner}:{base} lives. The request's
// own repository listing answers no PR in every case, so a gate that only
// looks there opens the PR.
func TestPRRequestWatcher_PersonPRBaseCanonicalAndFork(t *testing.T) {
	const base = "alice/feature"
	const personPR = `[{"number":7,"state":"open","user":{"login":"alice","type":"User"},"labels":[]}]`
	const hivePR = `[{"number":7,"state":"open","user":{"login":"owner-person","type":"User"},"labels":[]}]`
	cases := []struct {
		name        string
		repoInfo    string // GET /repos/o/r
		listPath    string // where the PR lives
		listHead    string // the head= it must be asked under
		listPRs     string
		relayOpened map[string]bool
		wantCreate  int
		wantGate    bool
		wantReason  string
	}{
		{
			name:     "renamed repository: person's PR under the current name is refused",
			repoInfo: `{"name":"r","full_name":"new/r","default_branch":"main"}`,
			listPath: "/repos/new/r/pulls", listHead: "new:" + base, listPRs: personPR,
			wantGate: true, wantReason: "#7 in new/r",
		},
		{
			name:     "renamed repository: relay-opened PR recorded under the old name opens",
			repoInfo: `{"name":"r","full_name":"new/r","default_branch":"main"}`,
			listPath: "/repos/new/r/pulls", listHead: "new:" + base, listPRs: hivePR,
			relayOpened: map[string]bool{"o/r#7": true}, wantCreate: 1,
		},
		{
			name:     "fork: person's PR in the parent is refused",
			repoInfo: `{"name":"r","full_name":"o/r","default_branch":"main","fork":true,"parent":{"full_name":"up/r"},"source":{"full_name":"up/r"}}`,
			listPath: "/repos/up/r/pulls", listHead: "o:" + base, listPRs: personPR,
			wantGate: true, wantReason: "#7 in up/r",
		},
		{
			name:     "fork: person's PR in the source is refused",
			repoInfo: `{"name":"r","full_name":"o/r","default_branch":"main","fork":true,"parent":{"full_name":"mid/r"},"source":{"full_name":"up/r"}}`,
			listPath: "/repos/up/r/pulls", listHead: "o:" + base, listPRs: personPR,
			wantGate: true, wantReason: "#7 in up/r",
		},
		{
			name:     "fork: relay record for the fork does not cover the parent's PR",
			repoInfo: `{"name":"r","full_name":"o/r","default_branch":"main","fork":true,"parent":{"full_name":"up/r"}}`,
			listPath: "/repos/up/r/pulls", listHead: "o:" + base, listPRs: hivePR,
			relayOpened: map[string]bool{"o/r#7": true}, wantGate: true,
		},
		{
			name:     "fork: no PR anywhere opens",
			repoInfo: `{"name":"r","full_name":"o/r","default_branch":"main","fork":true,"parent":{"full_name":"up/r"}}`,
			listPath: "/repos/up/r/pulls", listHead: "o:" + base, listPRs: `[]`,
			wantCreate: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			created, listed := 0, 0
			inner := newPRMockServer(t, "", &created)
			defer inner.Close()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r":
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, tc.repoInfo)
				case r.Method == http.MethodGet && r.URL.Path == tc.listPath:
					if got := r.URL.Query().Get("head"); got != tc.listHead {
						t.Errorf("%s head = %q, want %q", tc.listPath, got, tc.listHead)
					}
					if r.URL.Query().Get("state") != "all" {
						t.Errorf("%s state = %q, want all", tc.listPath, r.URL.Query().Get("state"))
					}
					listed++
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, tc.listPRs)
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls"):
					// Every other listing, the request's own repository
					// included, has no PR with this head.
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `[]`)
				default:
					inner.Config.Handler.ServeHTTP(w, r)
				}
			}))
			defer srv.Close()
			c := testClient(t, srv.URL)
			c.appBotLogin = "hive-app[bot]"
			if tc.relayOpened != nil {
				c.SetRelayOpenedPRLookup(func(repo string, number int) bool {
					return tc.relayOpened[fmt.Sprintf("%s#%d", repo, number)]
				})
			}

			reqPath := runPersonBaseRequest(t, c, base)

			if listed == 0 {
				t.Fatalf("%s was not searched", tc.listPath)
			}
			if created != tc.wantCreate {
				t.Fatalf("PRs created = %d, want %d", created, tc.wantCreate)
			}
			res := readPRResult(t, reqPath)
			gated := strings.Contains(res.Error, "PR "+GatePersonPRBase+" rejected")
			if gated != tc.wantGate {
				t.Fatalf("gate refusal = %v, want %v (result %+v)", gated, tc.wantGate, res)
			}
			if tc.wantReason != "" && !strings.Contains(res.Error, tc.wantReason) {
				t.Fatalf("refusal %q does not name %q", res.Error, tc.wantReason)
			}
			if tc.wantCreate == 1 && !res.OK {
				t.Fatalf("expected the PR to open, got %+v", res)
			}
		})
	}
}

// A repository answer without a full_name cannot be canonicalized: the gate
// fails closed and the request stays queued for a retry.
func TestPRRequestWatcher_PersonPRBaseRepoLookupFailsClosed(t *testing.T) {
	created := 0
	inner := newPRMockServer(t, "", &created)
	defer inner.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/o/r" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"r","default_branch":"main"}`)
			return
		}
		inner.Config.Handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)

	reqPath := runPersonBaseRequest(t, c, "alice/feature")

	if created != 0 {
		t.Fatalf("PRs created = %d, want 0", created)
	}
	if res := readPRResult(t, reqPath); res.OK {
		t.Fatalf("an unresolved repository reported OK: %+v", res)
	}
	if _, err := os.Stat(reqPath); err != nil {
		t.Errorf("request should stay queued for retry: %v", err)
	}
}
