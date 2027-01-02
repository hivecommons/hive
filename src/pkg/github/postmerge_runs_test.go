package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/tekton"
)

func postMergeTestModel() *workflowmodel.Model {
	pipe := func(path string, role workflowmodel.Role) workflowmodel.Pipeline {
		return workflowmodel.Pipeline{ID: workflowmodel.PipelineID(workflowmodel.SystemGitHubActions, path), Name: path, System: workflowmodel.SystemGitHubActions, Path: path, Role: role}
	}
	return workflowmodel.Bind(workflowmodel.Scope{Forge: "github", Repository: "o/r"},
		[]workflowmodel.Pipeline{pipe(".github/workflows/main.yml", workflowmodel.RolePushVerify), pipe(".github/workflows/release.yml", workflowmodel.RoleRelease)},
		nil, workflowmodel.Coverage{})
}

func TestObservePostMergeRunsFeedsPipelineStatus(t *testing.T) {
	commit := func(sha string, parents ...string) map[string]any {
		ps := []map[string]string{}
		for _, p := range parents {
			ps = append(ps, map[string]string{"sha": p})
		}
		return map[string]any{"sha": sha, "parents": ps}
	}
	runs := map[string][]map[string]any{
		"main.yml": {
			{"id": 11, "path": ".github/workflows/main.yml", "event": "push", "head_branch": "main", "head_sha": "c3", "status": "completed", "conclusion": "success", "created_at": "2026-11-01T00:03:00Z"},
		},
		"release.yml": {
			{"id": 22, "path": ".github/workflows/release.yml", "event": "release", "head_branch": "v1.1.0", "head_sha": "c2", "status": "completed", "conclusion": "failure", "created_at": "2026-11-01T00:04:00Z"},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/repos/o/r/commits":
			if r.URL.Query().Get("sha") != "main" {
				t.Errorf("history listed %q, want main", r.URL.Query().Get("sha"))
			}
			// c3 merges side commit s1 as its second parent; s1 is not
			// first-parent history.
			_ = json.NewEncoder(w).Encode([]map[string]any{commit("c3", "c2", "s1"), commit("s1", "c1"), commit("c2", "c1"), commit("c1", "c0"), commit("c0")})
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/actions/workflows/"):
			file := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/o/r/actions/workflows/"), "/runs")
			list := runs[file]
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(list), "workflow_runs": list})
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := gh.NewClient(nil)
	client.BaseURL, _ = url.Parse(srv.URL + "/")

	got, err := ObservePostMergeRuns(context.Background(), client, PostMergeRequest{
		Owner: "o", Repo: "r", DefaultBranch: "main", Model: postMergeTestModel(), EnabledAt: "c0",
		PRs: []workflowmodel.MergedPR{{Number: 1, MergeCommit: "c1"}, {Number: 3, MergeCommit: "c3"}, {Number: 9, MergeCommit: "s1"}},
	})
	if err != nil {
		t.Fatalf("ObservePostMergeRuns: %v", err)
	}
	if pm := got[1]; pm == nil || pm.Status != "red" || pm.Column != workflowmodel.StateRelease {
		t.Fatalf("PR 1 (failed batched release): %+v", pm)
	}
	if pm := got[3]; pm == nil || pm.Status != "unknown" || pm.Column != workflowmodel.StateRelease || pm.Reason == "" {
		t.Fatalf("PR 3 (not yet released): %+v", pm)
	}
	if pm := got[9]; pm == nil || pm.Status != "unknown" || !strings.Contains(pm.Reason, "not on the observed default-branch history") {
		t.Fatalf("PR 9 (off first-parent history): %+v", pm)
	}
}

func TestObservePostMergeRunsRequiresRepo(t *testing.T) {
	if _, err := ObservePostMergeRuns(context.Background(), gh.NewClient(nil), PostMergeRequest{}); err == nil {
		t.Fatal("want an error without owner, repo and default branch")
	}
}

// fakeTektonLister stands in for the cluster read.
type fakeTektonLister struct {
	items []map[string]any
	err   error
}

func (f *fakeTektonLister) ListPipelineRuns(ctx context.Context, cfg workflowmodel.TektonObserve) ([]map[string]any, error) {
	return f.items, f.err
}

// Full commit SHAs for the Tekton cases: the observer trusts only full
// object names (tekton.RunRevision rejects anything else), and range
// attribution matches them exactly against the observed history.
var (
	tekC0 = strings.Repeat("0", 38) + "c0"
	tekC1 = strings.Repeat("0", 38) + "c1"
	tekC2 = strings.Repeat("0", 38) + "c2"
	tekC3 = strings.Repeat("0", 38) + "c3"
)

// prRun is one PipelineRun document as the lister decodes it: the PaC
// annotation carries the revision, the Succeeded condition the outcome.
// The conditions sequence is []any of mappings — the shape JSON decoding
// produces and the observer's readers assert — and sha is a full commit
// SHA, the only form the observer trusts.
func prRun(name, sha, succeeded string) map[string]any {
	return map[string]any{
		"kind":       "PipelineRun",
		"apiVersion": "tekton.dev/v1",
		"metadata": map[string]any{
			"name":        name,
			"annotations": map[string]any{"pipelinesascode.tekton.dev/sha": sha},
		},
		"status": map[string]any{
			"startTime": "2026-11-01T00:05:00Z",
			"conditions": []any{
				map[string]any{"type": "Succeeded", "status": succeeded, "reason": "Succeeded"},
			},
		},
	}
}

// postMergeTektonModel binds one PaC-shared Tekton pipeline (push and tag
// runs, so it binds both main-ci and release) with a tektonRuns block;
// column names the one state the runs report into when set.
func postMergeTektonModel(column string) *workflowmodel.Model {
	release := workflowmodel.Pipeline{
		ID:   workflowmodel.PipelineID(workflowmodel.SystemTekton, "tekton/release.yaml"),
		Name: "release", System: workflowmodel.SystemTekton, Path: "tekton/release.yaml",
		Role: workflowmodel.RoleRelease,
		Triggers: []workflowmodel.Trigger{
			{Event: "push", Branches: []string{"main"}},
			{Event: "push", Tags: []string{"v*"}},
		},
		TektonRuns: &workflowmodel.TektonObserve{
			Context: "prod", Namespace: "ci", LabelSelector: "tekton.dev/pipeline=release", Column: column,
		},
	}
	return workflowmodel.Bind(workflowmodel.Scope{Forge: "github", Repository: "o/r"},
		[]workflowmodel.Pipeline{release}, nil, workflowmodel.Coverage{})
}

// The Tekton observer's first caller (hivecommons/hive#28725): a model
// whose only post-merge pipeline is a Tekton one resolves its columns
// from the observed PipelineRuns, through the same chain walk as the
// GitHub Actions half.
func TestObservePostMergeRunsAttributesTektonColumns(t *testing.T) {
	for _, tc := range []struct {
		name       string
		column     string
		runs       []map[string]any
		wantStatus string
		wantColumn string
		wantReason string
	}{
		// The runs cover both bound states, so a failure fails the first.
		{"green", "", []map[string]any{prRun("rel-1", tekC3, "True")}, "green", "", ""},
		{"red", "", []map[string]any{prRun("rel-1", tekC2, "False")}, "red", workflowmodel.StateMainCI, ""},
		{"unknown", "", nil, "unknown", workflowmodel.StateMainCI, ""},
		// A tektonRuns column naming the release state keeps the runs out
		// of main-ci: that column stays unknown with its reason.
		{"column override", workflowmodel.StateRelease, []map[string]any{prRun("rel-1", tekC3, "True")}, "unknown", workflowmodel.StateMainCI, ""},
		// A PipelineRun still in flight over the merge commit reads
		// running, not unknown — the verdict the GitHub Actions half
		// gives a covering pending run (#28725).
		{"running", "", []map[string]any{prRun("rel-2", tekC3, "Unknown")}, "running", workflowmodel.StateMainCI, "run rel-2 is running"},
		// A run in flight whose revision precedes the merge commit
		// covers nothing: the column stays unknown with its reason.
		{"pending before the merge", "", []map[string]any{prRun("rel-0", tekC0, "Unknown")}, "unknown", workflowmodel.StateMainCI, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := tektonLister
			tektonLister = func(cfg workflowmodel.TektonObserve) tekton.Lister {
				return &fakeTektonLister{items: tc.runs}
			}
			t.Cleanup(func() { tektonLister = old })

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path != "/repos/o/r/commits" {
					t.Errorf("unexpected request %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"sha": tekC3, "parents": []map[string]string{{"sha": tekC2}}},
					{"sha": tekC2, "parents": []map[string]string{{"sha": tekC1}}},
					{"sha": tekC1, "parents": []map[string]string{{"sha": tekC0}}},
					{"sha": tekC0},
				})
			}))
			defer srv.Close()
			client := gh.NewClient(nil)
			client.BaseURL, _ = url.Parse(srv.URL + "/")

			got, err := ObservePostMergeRuns(context.Background(), client, PostMergeRequest{
				Owner: "o", Repo: "r", DefaultBranch: "main",
				Model: postMergeTektonModel(tc.column), EnabledAt: tekC0,
				PRs: []workflowmodel.MergedPR{{Number: 1, MergeCommit: tekC1}},
			})
			if err != nil {
				t.Fatalf("ObservePostMergeRuns: %v", err)
			}
			pm := got[1]
			if pm == nil || pm.Status != tc.wantStatus || pm.Column != tc.wantColumn {
				t.Fatalf("PR 1: got %+v, want status %s column %s", pm, tc.wantStatus, tc.wantColumn)
			}
			if tc.wantReason != "" && !strings.Contains(pm.Reason, tc.wantReason) {
				t.Fatalf("PR 1: reason %q, want it to contain %q", pm.Reason, tc.wantReason)
			}
		})
	}
}

// A Tekton read that fails fails the observation: pipeline.status stays
// unknown rather than being derived from half the declared evidence.
func TestObservePostMergeRunsTektonReadFailureIsAnError(t *testing.T) {
	old := tektonLister
	tektonLister = func(cfg workflowmodel.TektonObserve) tekton.Lister {
		return &fakeTektonLister{err: errors.New("cluster unreachable")}
	}
	t.Cleanup(func() { tektonLister = old })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{{"sha": "c0"}})
	}))
	defer srv.Close()
	client := gh.NewClient(nil)
	client.BaseURL, _ = url.Parse(srv.URL + "/")

	if _, err := ObservePostMergeRuns(context.Background(), client, PostMergeRequest{
		Owner: "o", Repo: "r", DefaultBranch: "main",
		Model: postMergeTektonModel(""), EnabledAt: "c0",
		PRs: []workflowmodel.MergedPR{{Number: 1, MergeCommit: "c1"}},
	}); err == nil || !strings.Contains(err.Error(), "cluster unreachable") {
		t.Fatalf("got %v, want the Tekton read failure", err)
	}
}
