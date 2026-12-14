package automerge

import (
	"context"
	"net/http"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

func TestRefusedMergeAlreadyInMergeQueue(t *testing.T) {
	resp := func(status int, msg string) error {
		return &gh.ErrorResponse{Response: &http.Response{StatusCode: status}, Message: msg}
	}
	c := &Engine{}
	a := mergeAttempt{owner: "o", repo: "r", base: "main", number: 1}
	if got := c.refusedMerge(context.Background(), a, resp(http.StatusMethodNotAllowed, "Pull Request is in the merge queue.")); got != autoMergeReasonMergeTrainQueued {
		t.Fatalf("refusedMerge = %q, want %q", got, autoMergeReasonMergeTrainQueued)
	}
	if got := c.refusedMerge(context.Background(), a, resp(http.StatusConflict, "Pull Request is in the merge queue.")); got != "" {
		t.Fatalf("non-405 refusedMerge = %q, want empty", got)
	}
}
