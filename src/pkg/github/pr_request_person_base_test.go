package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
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

func readPRResult(t *testing.T, reqPath string) PRResponse {
	t.Helper()
	b, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
	if err != nil {
		t.Fatalf("result file missing: %v", err)
	}
	var res PRResponse
	if err := json.Unmarshal(b, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func TestPRRequestWatcher_PersonPRBase(t *testing.T) {
	const personPR = `[{"number":7,"state":"open","user":{"login":"alice","type":"User"},"labels":[]}]`
	cases := []struct {
		name       string
		base       string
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
		{name: "lookup failure is retried, not created", base: "alice/feature", status: http.StatusInternalServerError, wantLookup: true, wantQueued: true},
		{name: "full page is refused", base: "alice/feature", headPRs: fullPRPage(), wantLookup: true, wantGate: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			created, lookups := 0, 0
			srv := personBaseMock(t, tc.base, tc.headPRs, tc.status, &created, &lookups)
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
