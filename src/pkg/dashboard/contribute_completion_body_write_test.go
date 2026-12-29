package dashboard

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// A completion with a pull request rewrites its description twice: the
// attribution trailer and the `Fixes #N` line. Observed 2026-12-29 on
// hivecommons/hive#27908 (hive v6): both were written in the same second, the
// second from a copy read before the first, and `Fixes #27909` was gone.
func TestCompletionKeepsBothPullRequestDescriptionWrites(t *testing.T) {
	s, deps := runsTestServer(t)
	const (
		identity = "alice"
		taskID   = "ct-description-writes"
		repo     = "myorg/repo1"
		number   = 42
		gen      = uint64(3)
	)
	assigned := time.Now().Add(-10 * time.Minute)

	var mu sync.Mutex
	description := "the fix"
	writes, arrived := 0, 0
	read := func() string {
		mu.Lock()
		defer mu.Unlock()
		return description
	}
	// A write is held until the other one has been sent too, so two writers
	// that run at once have both read the original text. Writers that run one
	// after the other never meet here, and the first write lands on timeout.
	bothSent := make(chan struct{})
	holdWrite := func() {
		mu.Lock()
		arrived++
		if arrived == 2 {
			close(bothSent)
		}
		mu.Unlock()
		select {
		case <-bothSent:
		case <-time.After(2 * time.Second):
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/repos/myorg/repo1/pulls/77", func(w http.ResponseWriter, r *http.Request) {
		var current string
		if r.Method == http.MethodPatch {
			var patch struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&patch)
			holdWrite()
			mu.Lock()
			description, current = patch.Body, patch.Body
			writes++
			mu.Unlock()
		} else {
			current = read()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number":   77,
			"html_url": "https://github.com/" + repo + "/pull/77",
			"body":     current,
			"state":    "open",
			"user":     map[string]any{"login": identity},
			"base": map[string]any{
				"repo": map[string]any{
					"name":      "repo1",
					"full_name": repo,
					"owner":     map[string]any{"login": "myorg"},
				},
			},
		})
	})
	mux.HandleFunc("/graphql", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&request)
		data := map[string]any{}
		if strings.Contains(request.Query, "baseRefName") {
			data["repository"] = map[string]any{"pullRequest": map[string]any{
				"state":       "OPEN",
				"baseRefName": "main",
				"body":        read(),
				"author":      map[string]any{"login": identity},
			}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, logger)

	if err := s.contributeHub.recordLease(identity, taskID, repo, number, "contributor", gen, assigned); err != nil {
		t.Fatalf("record lease: %v", err)
	}
	conn := &ContributorConnection{
		cliBackend:     "copilot",
		model:          "claude-sonnet-5.6",
		profile:        &ContributorProfile{ContributorID: identity, GitHubUsername: identity},
		currentTask:    &WSTaskAssign{TaskID: taskID, Kind: "issue", Repo: repo, Number: number, Title: "v6 test fails"},
		currentTaskGen: gen,
		taskAssignedAt: assigned,
	}
	session := &wsSession{h: s.contributeHub, contributor: conn}
	session.handleTaskComplete(WSMessage{
		Type: "task_complete", TaskID: taskID, TaskGen: gen, Result: "completed",
		PRURL:            "https://github.com/" + repo + "/pull/77",
		CompletionSignal: completionSignalVerdict,
	})

	testutil.Eventually(t, 15*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return writes >= 2
	}, "the completion did not write the description twice")
	mu.Lock()
	got := description
	mu.Unlock()
	if !strings.Contains(got, "Fixes #42") || !strings.Contains(got, "-- hive:") {
		t.Fatal("one write of the description replaced the other")
	}
}
