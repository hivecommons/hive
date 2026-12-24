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
		if _, ok := branches["hive-train-pr/main/10"]; !ok {
			// What GitHub answers for a ref that is not there.
			w.WriteHeader(http.StatusUnprocessableEntity)
			json.NewEncoder(w).Encode(map[string]string{"message": "Reference does not exist"})
			return
		}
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

// trainPRRefServer is a fake GitHub that keeps branches the way GitHub
// does: creating a ref that exists is 422, and so is deleting one that
// does not ("Reference does not exist"). deleteStatus, when set, is
// answered to every delete instead.
func trainPRRefServer(t *testing.T, branches map[string]string, deleteStatus int, deleteMessage string) *httptest.Server {
	t.Helper()
	const refsPath = "/repos/acme/widget/git/refs"
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+refsPath, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		branch := strings.TrimPrefix(body.Ref, "refs/heads/")
		if _, ok := branches[branch]; ok {
			w.WriteHeader(http.StatusUnprocessableEntity)
			json.NewEncoder(w).Encode(map[string]string{"message": "Reference already exists"})
			return
		}
		branches[branch] = body.SHA
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"ref": body.Ref, "object": map[string]string{"sha": body.SHA}})
	})
	mux.HandleFunc("DELETE "+refsPath+"/heads/", func(w http.ResponseWriter, r *http.Request) {
		if deleteStatus != 0 {
			w.WriteHeader(deleteStatus)
			json.NewEncoder(w).Encode(map[string]string{"message": deleteMessage})
			return
		}
		branch := strings.TrimPrefix(r.URL.Path, refsPath+"/heads/")
		if _, ok := branches[branch]; !ok {
			w.WriteHeader(http.StatusUnprocessableEntity)
			json.NewEncoder(w).Encode(map[string]string{"message": "Reference does not exist"})
			return
		}
		delete(branches, branch)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// A build deletes a possible left-over train branch before it creates the
// branch. On a first build there is none, and GitHub answers the delete
// with 422 "Reference does not exist": that is "already gone", and the
// create that follows must go ahead.
func TestTrainPRFirstBuildWithNoLeftOverBranch(t *testing.T) {
	const branch = "hive-train-pr/v6/26643"
	branches := map[string]string{}
	c := newTestClient(t, trainPRRefServer(t, branches, 0, ""), "acme", []string{"widget"})
	ctx := context.Background()

	if err := c.DeleteTrainBranch(ctx, "acme/widget", branch); err != nil {
		t.Fatalf("DeleteTrainBranch of a branch that never existed = %v, want nil: there is nothing to delete", err)
	}
	if err := c.CreateTrainBranch(ctx, "acme/widget", branch, trainPRForgeSHA(2)); err != nil {
		t.Fatalf("CreateTrainBranch after the delete: %v", err)
	}
	if branches[branch] != trainPRForgeSHA(2) {
		t.Fatalf("branch tip = %q, want the base tip the build started from", branches[branch])
	}
}

// A branch left over from a lost session is deleted, and the build's
// create then points the branch at the new base tip.
func TestTrainPRLeftOverBranchIsDeletedBeforeTheBuild(t *testing.T) {
	const branch = "hive-train-pr/v6/26643"
	branches := map[string]string{branch: trainPRForgeSHA(1)}
	c := newTestClient(t, trainPRRefServer(t, branches, 0, ""), "acme", []string{"widget"})
	ctx := context.Background()

	// Without the delete the create is refused: this is what the delete is for.
	if err := c.CreateTrainBranch(ctx, "acme/widget", branch, trainPRForgeSHA(2)); err == nil {
		t.Fatal("CreateTrainBranch over a left-over branch succeeded; the fake must refuse it as GitHub does")
	}
	if err := c.DeleteTrainBranch(ctx, "acme/widget", branch); err != nil {
		t.Fatalf("DeleteTrainBranch of a left-over branch: %v", err)
	}
	if _, ok := branches[branch]; ok {
		t.Fatal("the left-over branch is still there after the delete")
	}
	if err := c.CreateTrainBranch(ctx, "acme/widget", branch, trainPRForgeSHA(2)); err != nil {
		t.Fatalf("CreateTrainBranch after the delete: %v", err)
	}
	if branches[branch] != trainPRForgeSHA(2) {
		t.Fatalf("branch tip = %q, want the new base tip, not the left-over one", branches[branch])
	}
}

// Only "the ref is not there" counts as already gone. A delete GitHub
// refuses or cannot serve is still an error, so the build stops.
func TestTrainPRDeleteBranchAnswers(t *testing.T) {
	const branch = "hive-train-pr/v6/26643"
	for _, tc := range []struct {
		name    string
		status  int
		message string
		wantErr bool
	}{
		{"missing ref answered 422", http.StatusUnprocessableEntity, "Reference does not exist", false},
		{"missing ref answered 404", http.StatusNotFound, "Not Found", false},
		{"forbidden", http.StatusForbidden, "Resource not accessible by integration", true},
		{"server error", http.StatusInternalServerError, "Server Error", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branches := map[string]string{branch: trainPRForgeSHA(1)}
			c := newTestClient(t, trainPRRefServer(t, branches, tc.status, tc.message), "acme", []string{"widget"})
			err := c.DeleteTrainBranch(context.Background(), "acme/widget", branch)
			if tc.wantErr && err == nil {
				t.Fatalf("DeleteTrainBranch answered %d returned nil, want the failure reported", tc.status)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("DeleteTrainBranch answered %d = %v, want nil: the branch is already gone", tc.status, err)
			}
		})
	}
}
