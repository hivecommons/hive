package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A merged pull request can say that its issue has to finish before another
// one can start, while that other issue is already blocked on this one. The
// sweep read the sentence as "waits for" and blocked this issue on the other,
// so both waited for each other and nothing could end it.
func TestSweepPartialRemainderSkipsBlockerThatWaitsOnTheIssue(t *testing.T) {
	org, repo := "hivecommons", "hive"
	fixtures := []taskListSweepFixture{
		{Number: 872, Body: "Follow-up." + hiveTrailer, Labels: []string{PartiallyAddressedLabel}, AuthorLogin: "hive-app[bot]"},
		{Number: 873, Body: "Finding." + hiveTrailer, Labels: []string{PartiallyAddressedLabel}, AuthorLogin: "hive-app[bot]"},
		{Number: 874, Body: "Finding." + hiveTrailer, Labels: []string{PartiallyAddressedLabel}, AuthorLogin: "hive-app[bot]"},
	}
	merged := []taskListMergedPR{
		{Number: 972, Title: "partial", Body: "Refs #872 (partial): after merge, one test run still has to complete before #224 can list the image."},
		{Number: 973, Title: "partial", Body: "Refs #873 (partial): the rest remains until #226 lands"},
		{Number: 974, Title: "partial", Body: "Refs #874 (partial): the rest remains until #228 lands"},
	}
	inner, obs := taskListSweepServer(t, org, repo, fixtures, merged)
	defer inner.Close()
	// #224 waits on #872. #226 is blocked too, but on another issue. #228
	// once waited on #874 and is no longer blocked.
	obs.comments[224] = []sweepMockComment{{ID: 1_000_224, Body: blockedOnIssueMarker("hivecommons/hive", 872)}}
	obs.comments[226] = []sweepMockComment{{ID: 1_000_226, Body: blockedOnIssueMarker("hivecommons/hive", 999)}}
	obs.comments[228] = []sweepMockComment{{ID: 1_000_228, Body: blockedOnIssueMarker("hivecommons/hive", 874)}}
	obs.remote[228] = sweepRemoteItem{State: "open"}
	blockedIssues := map[string]int{
		"/repos/hivecommons/hive/issues/224": 224,
		"/repos/hivecommons/hive/issues/226": 226,
	}
	// The shared mock serves a remote issue without labels; serve the two
	// blocked ones here, with their label.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n, ok := blockedIssues[r.URL.Path]; ok && r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": n, "state": "open", "labels": []map[string]any{{"name": BlockedLabel}},
			})
			return
		}
		inner.Config.Handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	c := newTestClient(t, server, org, []string{repo})

	if _, err := c.SweepCompletedTaskListIssues(context.Background(), TaskListSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if containsLabel(obs.labelsAdded[872], BlockedLabel) {
		t.Errorf("issue 872 was blocked on issue 224, which already waits on issue 872")
	}
	for _, body := range obs.commentsPosted[872] {
		if strings.Contains(body, partialRemainderBlockedMarker) {
			t.Errorf("issue 872 got a blocked-on comment for an issue that waits on it")
		}
	}
	for _, n := range []int{873, 874} {
		if !containsLabel(obs.labelsAdded[n], BlockedLabel) {
			t.Errorf("issue %d was not blocked, but its blocker does not wait on it", n)
		}
	}
}
