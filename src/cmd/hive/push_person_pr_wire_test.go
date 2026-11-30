package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
)

// The forge push relay refuses a person's PR head branch (#20631): the
// request is settled .denied with a reason naming the PR, and git never
// pushes.
func TestForgeRelayPushRefusesPersonPRHead(t *testing.T) {
	cases := map[string]forge.ChangeRequest{
		"person's PR":           {Number: 7, Author: "alice", SourceBranch: "fix-1"},
		"source branch unknown": {Number: 7, Author: "alice"},
	}
	for name, cr := range cases {
		t.Run(name, func(t *testing.T) {
			h := newPushHarness(t)
			h.openPRs = []forge.ChangeRequest{{Number: 3, Author: "bob", SourceBranch: "other"}, cr}
			path := writeRelayRequest(t, h.relay.pushDir, "a.json", h.goodPush())
			h.relay.scanOnce(context.Background())

			if len(h.calls) != 0 {
				t.Fatalf("ran git for a person's PR branch: %+v", h.calls)
			}
			assertExists(t, path+".denied", true)
			var resp github.PushBranchResponse
			readRelayResult(t, path, &resp)
			if resp.OK || !strings.Contains(resp.Error, "#7") || !strings.Contains(resp.Error, "alice") {
				t.Errorf("resp = %+v, want a refusal naming #7 and its author", resp)
			}
		})
	}
}

// A PR the hive opened, one carrying merge-method/merge, and a PR on
// another branch leave the push alone.
func TestForgeRelayPushAllowsHiveAndExemptPRHeads(t *testing.T) {
	cases := map[string]forge.ChangeRequest{
		"hive-opened":        {Number: 7, Author: "hive-bot", SourceBranch: "fix-1"},
		"merge-method/merge": {Number: 7, Author: "alice", SourceBranch: "fix-1", Labels: []string{"Merge-Method/Merge"}},
		"other branch":       {Number: 7, Author: "alice", SourceBranch: "fix-2"},
	}
	for name, cr := range cases {
		t.Run(name, func(t *testing.T) {
			h := newPushHarness(t)
			h.cfg.Project.AIAuthor = "hive-bot"
			h.openPRs = []forge.ChangeRequest{cr}
			path := writeRelayRequest(t, h.relay.pushDir, "a.json", h.goodPush())
			h.relay.scanOnce(context.Background())

			if len(h.pushCalls()) != 1 {
				t.Fatalf("git calls = %+v, want one push", h.calls)
			}
			var resp github.PushBranchResponse
			readRelayResult(t, path, &resp)
			if !resp.OK {
				t.Errorf("resp = %+v, want the push through", resp)
			}
		})
	}
}

// A failed PR listing is retried, never treated as "no PR".
func TestForgeRelayPushPRLookupFailureRetries(t *testing.T) {
	h := newPushHarness(t)
	h.openPRsErr = errors.New("forgejo API returned status 502")
	path := writeRelayRequest(t, h.relay.pushDir, "a.json", h.goodPush())
	h.relay.scanOnce(context.Background())

	if len(h.calls) != 0 {
		t.Fatalf("ran git without the PR lookup: %+v", h.calls)
	}
	assertExists(t, path, true)
	var resp github.PushBranchResponse
	readRelayResult(t, path, &resp)
	if resp.OK || resp.Attempts != 1 || !strings.Contains(resp.Error, "person's PR branch") {
		t.Errorf("resp = %+v, want a retryable lookup failure", resp)
	}
}

// The GitHub push watcher's check is the proxy's rule with the hive's App
// bot login: a person's PR head is refused, the bot's PR head is not, and
// a failed lookup is an error.
func TestGitHubPersonPRHeadCheck(t *testing.T) {
	b := &boot{cfg: forgejoOnlyConfig("https://fj.example")}
	b.cfg.Project.Org = "o"
	check := b.githubPersonPRHeadCheck(github.NewClientForTest("http://127.0.0.1:1", "o", []string{"r"}, discardLogger()))
	get := func(prs string) func(string) ([]byte, error) {
		return func(u string) ([]byte, error) {
			if strings.Contains(u, "/pulls?") {
				return []byte(prs), nil
			}
			return []byte(`{"full_name":"o/r"}`), nil
		}
	}
	reason, err := check(get(`[{"number":9,"user":{"login":"alice","type":"User"}}]`), "https://api.github.com", "o/r", "fix-1")
	if err != nil || !strings.Contains(reason, "#9") {
		t.Errorf("person's PR: reason %q, err %v; want a refusal naming #9", reason, err)
	}
	reason, err = check(get(`[{"number":9,"user":{"login":"alice","type":"User"},"labels":[{"name":"merge-method/merge"}]}]`), "https://api.github.com", "o/r", "fix-1")
	if err != nil || reason != "" {
		t.Errorf("exempt PR: reason %q, err %v; want the push through", reason, err)
	}
	_, err = check(func(string) ([]byte, error) { return nil, errors.New("502") }, "https://api.github.com", "o/r", "fix-1")
	if err == nil {
		t.Error("a failed lookup was not an error")
	}
}
