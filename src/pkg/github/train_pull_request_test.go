package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// hivecommons/hive#26268: the train pull request's forge surface — branch
// create/delete/read, the server-side merge into the train branch, and the
// pull request open/read/merge/close/list cycle — against a fake GitHub.

func trainPRForgeSHA(n int) string { return fmt.Sprintf("%040d", n) }

func TestTrainPRBranchNameEscapesBaseSlashes(t *testing.T) {
	if got := TrainPRBranchName("main", 10); got != "hive-train-pr/main/10" {
		t.Fatalf("TrainPRBranchName(main, 10) = %q", got)
	}
	if got := TrainPRBranchName("release/v6", 10); got != "hive-train-pr/release+v6/10" {
		t.Fatalf("TrainPRBranchName(release/v6, 10) = %q, want the base's slash escaped", got)
	}
	if strings.Contains(TrainPRBranchName("a/b", 1), "//") {
		t.Fatal("branch name carries an empty path segment")
	}
}

func TestTrainPRForgeRoundTrip(t *testing.T) {
	var (
		branches = map[string]string{}
		openPRs  = map[int]bool{}
		merged   bool
		mergeSHA string
	)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /repos/acme/widget/git/refs", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Ref    string `json:"ref"`
			Object struct {
				SHA string `json:"sha"`
			} `json:"object"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if branches[strings.TrimPrefix(body.Ref, "refs/heads/")] != "" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		branches[strings.TrimPrefix(body.Ref, "refs/heads/")] = body.Object.SHA
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"ref": body.Ref, "object": map[string]string{"sha": body.Object.SHA}})
	})
	mux.HandleFunc("DELETE /repos/acme/widget/git/refs/heads/hive-train-pr/main/10", func(w http.ResponseWriter, r *http.Request) {
		delete(branches, "hive-train-pr/main/10")
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /repos/acme/widget/git/ref/heads/main", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": trainPRForgeSHA(1)}})
	})
	mux.HandleFunc("GET /repos/acme/widget/git/ref/heads/hive-train-pr/main/10", func(w http.ResponseWriter, r *http.Request) {
		sha, ok := branches["hive-train-pr/main/10"]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"ref": "refs/heads/hive-train-pr/main/10", "object": map[string]string{"sha": sha}})
	})
	mux.HandleFunc("POST /repos/acme/widget/merges", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Base, Head, CommitMessage string }
		json.NewDecoder(r.Body).Decode(&body)
		if body.Head == trainPRForgeSHA(9) {
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]string{"message": "conflict"})
			return
		}
		tip := trainPRForgeSHA(300 + len(body.Head))
		branches[body.Base] = tip
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"sha": tip, "merged": true, "message": "merged"})
	})
	mux.HandleFunc("POST /repos/acme/widget/pulls", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Title, Head, Base, Body string }
		json.NewDecoder(r.Body).Decode(&body)
		openPRs[77] = true
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"number": 77, "state": "open", "head": map[string]any{"ref": body.Head}, "base": map[string]any{"ref": body.Base}})
	})
	mux.HandleFunc("GET /repos/acme/widget/pulls/77", func(w http.ResponseWriter, r *http.Request) {
		state := "open"
		if merged {
			state = "closed"
		}
		json.NewEncoder(w).Encode(map[string]any{"number": 77, "state": state, "merged": merged, "merge_commit_sha": mergeSHA, "head": map[string]any{"ref": "hive-train-pr/main/10", "sha": branches["hive-train-pr/main/10"]}, "base": map[string]any{"ref": "main", "sha": trainPRForgeSHA(1)}})
	})
	mux.HandleFunc("PUT /repos/acme/widget/pulls/77/merge", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			SHA         string `json:"sha"`
			MergeMethod string `json:"merge_method"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if body.MergeMethod != "merge" {
			t.Errorf("merge method = %q, want a merge commit so the members are marked merged", body.MergeMethod)
		}
		if body.SHA != branches["hive-train-pr/main/10"] {
			w.WriteHeader(http.StatusMethodNotAllowed)
			json.NewEncoder(w).Encode(map[string]string{"message": "The base branch was modified"})
			return
		}
		merged = true
		mergeSHA = trainPRForgeSHA(900)
		json.NewEncoder(w).Encode(map[string]any{"sha": mergeSHA, "merged": true})
	})
	mux.HandleFunc("PATCH /repos/acme/widget/pulls/77", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ State string }
		json.NewDecoder(r.Body).Decode(&body)
		delete(openPRs, 77)
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]any{"number": 77, "state": body.State})
	})
	mux.HandleFunc("GET /repos/acme/widget/pulls", func(w http.ResponseWriter, r *http.Request) {
		var out []map[string]any
		if openPRs[77] {
			out = append(out, map[string]any{"number": 77, "state": "open", "head": map[string]any{"ref": "hive-train-pr/main/10"}, "base": map[string]any{"ref": "main"}})
		}
		json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("GET /repos/acme/widget", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"allow_merge_commit": true, "allow_squash_merge": false})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	c := newTestClient(t, server, "acme", []string{"widget"})
	ctx := context.Background()

	sha, err := c.ReadBranchSHA(ctx, "acme/widget", "main")
	if err != nil || sha != trainPRForgeSHA(1) {
		t.Fatalf("ReadBranchSHA = %q, %v", sha, err)
	}
	if err := c.CreateTrainBranch(ctx, "acme/widget", "hive-train-pr/main/10", trainPRForgeSHA(2)); err != nil {
		t.Fatalf("CreateTrainBranch: %v", err)
	}
	tip, err := c.MergeIntoTrainBranch(ctx, "acme/widget", "hive-train-pr/main/10", trainPRForgeSHA(5), "merge #5")
	if err != nil || tip == "" {
		t.Fatalf("MergeIntoTrainBranch = %q, %v", tip, err)
	}
	if _, err := c.MergeIntoTrainBranch(ctx, "acme/widget", "hive-train-pr/main/10", trainPRForgeSHA(9), "merge #9"); err != ErrTrainBranchConflict {
		t.Fatalf("conflicting merge err = %v, want ErrTrainBranchConflict", err)
	}
	allow, err := c.ReadAllowMergeCommit(ctx, "acme/widget")
	if err != nil || !allow {
		t.Fatalf("ReadAllowMergeCommit = %v, %v", allow, err)
	}
	number, err := c.OpenTrainPullRequest(ctx, "acme/widget", "hive-train-pr/main/10", "main", "title", "body")
	if err != nil || number != 77 {
		t.Fatalf("OpenTrainPullRequest = %d, %v", number, err)
	}
	prs, err := c.ListOpenTrainPullRequests(ctx, "acme/widget", "main")
	if err != nil || len(prs) != 1 || prs[0].GetNumber() != 77 {
		t.Fatalf("ListOpenTrainPullRequests = %v, %v", prs, err)
	}
	mergeCommit, err := c.MergeTrainPullRequest(ctx, "acme/widget", 77, tip)
	if err != nil || mergeCommit != trainPRForgeSHA(900) {
		t.Fatalf("MergeTrainPullRequest = %q, %v", mergeCommit, err)
	}
	pr, err := c.ReadTrainPullRequest(ctx, "acme/widget", 77)
	if err != nil || !pr.GetMerged() {
		t.Fatalf("ReadTrainPullRequest merged = %v, %v", pr.GetMerged(), err)
	}
	if err := c.CloseTrainPullRequest(ctx, "acme/widget", 77); err != nil {
		t.Fatalf("CloseTrainPullRequest: %v", err)
	}
	if err := c.DeleteTrainBranch(ctx, "acme/widget", "hive-train-pr/main/10"); err != nil {
		t.Fatalf("DeleteTrainBranch: %v", err)
	}
	// A branch already gone is success, not an error.
	if err := c.DeleteTrainBranch(ctx, "acme/widget", "hive-train-pr/main/10"); err != nil {
		t.Fatalf("DeleteTrainBranch of a gone branch: %v", err)
	}
}
