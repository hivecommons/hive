package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/pkg/prstatus"
)

// The package's older push-relay tests deny pushes against fakes that do not
// serve the PR listing or the status comment; they run without the
// withdrawal, which the test below restores.
func init() {
	withdrawDeniedPushAwaitingCI = func(*Client, context.Context, string, string, string) {}
}

// deniedPushFake serves the reads and the edit a denied push's withdrawal
// makes: o/r is a fork of up/r, up/r#7 is open with head o:branch, and its
// hive status comment holds an awaiting-ci section and one other section.
type deniedPushFake struct {
	mu     sync.Mutex
	body   string
	listed []string // "repo head" of every open-PR list call
	edits  int
}

func (f *deniedPushFake) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	enc := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r":
		enc(map[string]any{"full_name": "o/r", "default_branch": "main", "fork": true,
			"parent": map[string]any{"full_name": "up/r"}, "source": map[string]any{"full_name": "up/r"}})
	case r.Method == http.MethodGet && (r.URL.Path == "/repos/o/r/pulls" || r.URL.Path == "/repos/up/r/pulls"):
		head := r.URL.Query().Get("head")
		f.listed = append(f.listed, strings.TrimPrefix(strings.TrimSuffix(r.URL.Path, "/pulls"), "/repos/")+" "+head)
		if r.URL.Path == "/repos/up/r/pulls" && head == "o:feat/nav-groups" && r.URL.Query().Get("state") == "open" {
			enc([]map[string]any{{"number": 7, "state": "open"}})
			return
		}
		enc([]any{})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/up/r/issues/7/comments":
		enc([]map[string]any{{"id": 501, "body": f.body, "user": map[string]any{"login": "hive-app[bot]", "type": "Bot"}}})
	case r.Method == http.MethodPatch && r.URL.Path == "/repos/up/r/issues/comments/501":
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.body = in["body"]
		f.edits++
		enc(map[string]any{"id": 501})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// hivecommons/hive#23654: the agent left `hive/awaiting-ci: ... sweep will
// merge when green` for a push the relay then DENIED (a person's PR branch,
// pushed from a fork). The denial withdraws that section from the PR in the
// fork's parent and leaves the status comment's other sections alone. A
// request refused before it is authorized withdraws nothing.
func TestDeniedPushWithdrawsAwaitingCISection(t *testing.T) {
	prev := withdrawDeniedPushAwaitingCI
	withdrawDeniedPushAwaitingCI = (*Client).withdrawAwaitingCIForDeniedPush
	t.Cleanup(func() { withdrawDeniedPushAwaitingCI = prev })
	prevHead := personPRHeadCheck
	personPRHeadCheck = func(*Client, context.Context, string, string, string, string) (string, bool, error) {
		return "feat/nav-groups is the head branch of #7, opened by bob, and the hive may not write to a person's PR branch", false, nil
	}
	t.Cleanup(func() { personPRHeadCheck = prevHead })

	awaitingKey := prstatus.KeyAgentNotePrefix + agentNoteAwaitingCI
	note := "hive/awaiting-ci: CI pending - sweep will merge when green. Moved the nav-groups CSS into js/nav-groups.js."
	f := &deniedPushFake{body: prstatus.Upsert(prstatus.Upsert("", "attention", "Waiting on CI."), awaitingKey, note)}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(srv.Close)
	c := pushTestClient(t, srv.URL)
	c.SetAppBotLogin("hive-app[bot]")
	withPushExec(t, "cafe1234", nil, "")
	dir := withPushDir(t)
	req := PushBranchRequest{Repo: "o/r", Branch: "feat/nav-groups", Dir: t.TempDir(), Agent: "scanner"}

	// Refused before authorization: no lookup, the section stays.
	c.pushBranchAuthz = func(string, int) error { return errors.New("not this lane") }
	reqPath, err := WritePushBranchRequest(dir, req)
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessPushBranchRequestsOnce(context.Background())
	if resp := readPushBranchResult(t, reqPath); resp.OK {
		t.Fatalf("unauthorized request: %+v, want a denial", resp)
	}
	if len(f.listed) != 0 || f.edits != 0 {
		t.Fatalf("unauthorized denial listed %v and made %d edits, want none", f.listed, f.edits)
	}

	// DENIED on the person's-PR rule: the awaiting-ci section is withdrawn.
	c.pushBranchAuthz = func(string, int) error { return nil }
	reqPath, err = WritePushBranchRequest(dir, req)
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessPushBranchRequestsOnce(context.Background())
	if resp := readPushBranchResult(t, reqPath); resp.OK || !strings.Contains(resp.Error, "authorization denied") {
		t.Fatalf("person's-PR request: %+v, want a policy denial", resp)
	}
	if f.edits != 1 {
		t.Fatalf("status comment edits = %d (listed %v), want 1", f.edits, f.listed)
	}
	if _, ok := prstatus.Get(f.body, awaitingKey); ok || strings.Contains(f.body, "sweep will merge") {
		t.Fatalf("awaiting-ci section survived the denied push:\n%s", f.body)
	}
	if got, ok := prstatus.Get(f.body, "attention"); !ok || got != "Waiting on CI." {
		t.Fatalf("other section = %q, %v; want it kept", got, ok)
	}
	want := []string{"o/r o:feat/nav-groups", "up/r o:feat/nav-groups"}
	if strings.Join(f.listed, ",") != strings.Join(want, ",") {
		t.Fatalf("PR lookups = %v, want %v", f.listed, want)
	}
}
