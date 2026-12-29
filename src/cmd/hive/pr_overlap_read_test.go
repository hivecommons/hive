package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/proverlap"
)

// A drawn train member the lanes never read is read once in the background,
// with auto_merge.pr_overlap off too; until then, and after a refused read,
// it is named with the reason (hivecommons/hive#27841).
func TestSharedFilesReadsUnreadTrainMembers(t *testing.T) {
	store, err := proverlap.NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	store.Observe(proverlap.Head{Repo: "acme/api", Number: 1, SHA: "a", Files: []proverlap.FileChange{{Path: "x.go"}}})
	calls := make(chan int, 10)
	answer := make(chan struct{})
	reader := newTrainFilesReader(store, func(_ context.Context, repo string, n int, sha string) (proverlap.Head, error) {
		calls <- n
		<-answer
		if n == 3 {
			return proverlap.Head{}, &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusNotFound}}
		}
		return proverlap.Head{Repo: repo, Number: n, SHA: sha, Files: []proverlap.FileChange{{Path: "x.go"}}}, nil
	})
	off := false
	src := prOverlapDashSource{store: store, files: reader, cfg: func() config.PROverlapAutoMergeConfig { return config.PROverlapAutoMergeConfig{Enabled: &off} }}
	heads := map[int]string{1: "a", 2: "b", 3: "c"}
	for range 2 {
		files, unread, ok := src.SharedFiles("acme/api", heads)
		if !ok || len(files) != 0 || len(unread) != 2 || unread[0].PR != 2 || unread[0].Why != trainFilesReading {
			t.Fatalf("first answer = %v %v %v, want #2 and #3 being read", files, unread, ok)
		}
	}
	close(answer)
	deadline := time.Now().Add(5 * time.Second)
	for {
		files, unread, _ := src.SharedFiles("acme/api", heads)
		if len(files) == 1 && len(unread) == 1 && unread[0].PR == 3 && strings.Contains(unread[0].Why, "404") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("answer = %v %v, want x.go shared by #1 and #2 and #3 refused with 404", files, unread)
		}
		time.Sleep(time.Millisecond)
	}
	if len(calls) != 2 {
		t.Fatalf("%d reads, want one per unread head", len(calls))
	}
}
