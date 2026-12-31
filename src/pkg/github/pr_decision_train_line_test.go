package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine/stageenginetest"
)

// A decision-endpoint approval asks for a place in the line for a merge train
// before it posts a command or a label (hivecommons/hive#28920).
func TestOperatorApprovalStandsInLineBeforeItIsReported(t *testing.T) {
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes.Add(1)
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
			return
		}
		if r.URL.Path == "/repos/org/repo/pulls/1" {
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "open", "title": "fix", "body": "body", "user": map[string]string{"login": "hive[bot]"}, "head": map[string]string{"sha": "head"}})
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetStageFactSink(&stageenginetest.Recorder{})
	asked, writesBefore := 0, int32(-1)
	c.SetTrainAdmission(func(_ context.Context, repo string, number int) bool {
		asked, writesBefore = asked+1, writes.Load()
		return repo == "org/repo" && number == 1
	})
	event, err := c.RecordOperatorPullRequestApprovalWith(context.Background(), "org/repo", 1, "owner", PullRequestApprovalOptions{
		HumanChangeRequests: review.NewHumanChangeRequests(""), ExpectedHead: "head",
	})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if asked != 1 || writesBefore != 0 || !event.LandsWithTrain {
		t.Fatalf("asked = %d, writes before = %d, lands with train = %v; want it in line before the first write", asked, writesBefore, event.LandsWithTrain)
	}
}
