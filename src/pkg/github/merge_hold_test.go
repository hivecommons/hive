package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

const testPauseLabel = "hive-pause/hosted-placeholder-1"

// every label that holds a merge (hivecommons/hive#28402).
var holdingLabels = []string{"hold", "do-not-merge", "do-not-merge/hold", "Do-Not-Merge/needs-docs", testPauseLabel}

// holdClient is a client of a hive that pauses with testPauseLabel, on a forge
// where o/r#42 is green and carries labels.
func holdClient(t *testing.T, merges *int, labels ...string) *Client {
	t.Helper()
	inner := newLandGateMergeServer(t, merges)
	t.Cleanup(inner.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/o/r/pulls/42" {
			inner.Config.Handler.ServeHTTP(w, r)
			return
		}
		var on []map[string]string
		for _, l := range labels {
			on = append(on, map[string]string{"name": l})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 42, "state": "open", "title": "Merge the widget", "labels": on,
			"user": map[string]any{"login": "alice"},
			"head": map[string]any{"sha": "abc123", "ref": "fix/widget"},
			"base": map[string]any{"ref": "main"},
		})
	}))
	t.Cleanup(srv.Close)
	c := testMergeClient(t, srv.URL)
	c.SetCreditIssueAuthors(func(string) bool { return false })
	c.SetHoldLabels([]string{testPauseLabel, "sentinel-alert"})
	return c
}

// The last read before the merge call, for the relay, the dashboard and the
// forge adapter, which all merge through MergePRVia.
func TestMergePRViaRefusesEveryHold(t *testing.T) {
	for _, path := range []string{PRAuditPathRelay, PRAuditPathDashboard, PRAuditPathForge} {
		for _, label := range holdingLabels {
			merges := 0
			_, err := holdClient(t, &merges, "size/S", label).MergePRVia(context.Background(), "o/r", 42, "squash", "", path)
			var held *MergeHoldError
			if merges != 0 || !errors.As(err, &held) || held.Label != label {
				t.Errorf("%s, %s: merges = %d, err = %v; want the hold named and no merge", path, label, merges, err)
			}
		}
		merges := 0
		if _, err := holdClient(t, &merges, "size/S", "sentinel-alert", "hive-pause/another-hive").MergePRVia(context.Background(), "o/r", 42, "squash", "", path); err != nil || merges != 1 {
			t.Errorf("%s: err = %v, merges = %d, want one without a hold", path, err, merges)
		}
	}
	// A person who merges from the dashboard has given the look a gate label
	// waits for; an agent's request has not.
	merges := 0
	if _, err := holdClient(t, &merges, "ready-for-review").MergePRVia(context.Background(), "o/r", 42, "squash", "", PRAuditPathRelay); err == nil || merges != 0 {
		t.Errorf("relay merged past ready-for-review (err = %v)", err)
	}
	if _, err := holdClient(t, &merges, "ready-for-review").MergePRVia(context.Background(), "o/r", 42, "squash", "", PRAuditPathDashboard); err != nil || merges != 1 {
		t.Errorf("a person's merge past ready-for-review: err = %v, merges = %d", err, merges)
	}
}

// hivecommons.github.io#652: merged on an agent's request five minutes after
// Prow put do-not-merge/hold on it.
func TestMergeRequestWatcherRefusesAHeldPullRequest(t *testing.T) {
	for _, label := range holdingLabels {
		t.Run(label, func(t *testing.T) {
			merges := 0
			c := holdClient(t, &merges, "size/S", label)
			dir := t.TempDir()
			mergeRequestDirForTest = dir
			t.Cleanup(func() { mergeRequestDirForTest = "" })
			req, err := WriteMergeRequest(dir, MergeRequest{Repo: "o/r", Number: 42, Agent: "scanner", ExpectSHA: "abc123"})
			if err != nil {
				t.Fatal(err)
			}
			c.ProcessMergeRequestsOnce(context.Background())
			if merges != 0 {
				t.Fatal("the held pull request was merged")
			}
			if resp := readMergeResult(t, req); resp.OK || !strings.Contains(resp.Error, label) || !strings.Contains(resp.Error, "on hold") {
				t.Fatalf("result = %+v, want the hold named", resp)
			}
			if _, err := os.Stat(req + ".denied"); err != nil {
				t.Fatalf("no retry lifts a hold, so the request must end: %v", err)
			}
		})
	}
}
