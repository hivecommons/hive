package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
)

// The adjudication lane must see a merge at once, so the read never answers
// from the detail cache (hivecommons/hive#26540).
func TestPullRequestOpenHeadReadsTheForgeEveryTime(t *testing.T) {
	const repo, number = "example-org/open-head-repo", 26540
	state, merged, status := "open", false, http.StatusOK
	c := prGateTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": number, "state": state, "merged": merged, "head": map[string]any{"sha": prGateTestHead},
		})
	})
	open, head, err := c.PullRequestOpenHead(context.Background(), repo, number)
	if err != nil || !open || head != prGateTestHead {
		t.Fatalf("open pull request = %v %q %v", open, head, err)
	}
	state, merged = "closed", true
	if open, _, err = c.PullRequestOpenHead(context.Background(), repo, number); err != nil || open {
		t.Fatalf("after the merge open = %v err = %v, want closed", open, err)
	}
	status = http.StatusNotFound
	if _, _, err = c.PullRequestOpenHead(context.Background(), repo, number); err == nil {
		t.Fatal("an unreadable pull request reported no error")
	}
	if _, _, err = (*Client)(nil).PullRequestOpenHead(context.Background(), repo, number); !errors.Is(err, ErrNoGitHubClient) {
		t.Fatalf("nil client = %v, want ErrNoGitHubClient", err)
	}
}
