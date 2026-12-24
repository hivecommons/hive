package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func putMergeTrainStack(t *testing.T, s *Server, patch map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return doPut(s, "/api/config/auto-merge", map[string]any{"merge_train": map[string]any{"stack": patch}})
}

func decodeMergeTrainStack(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body struct {
		Train struct {
			Stack map[string]any `json:"stack"`
		} `json:"merge_train"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v: %s", err, rec.Body.String())
	}
	return body.Train.Stack
}

// TestMergeTrainStackSettingsRoundTrip checks the eight keys of the merge
// train tested as a stack on the Settings surface: the GET resolves the
// defaults, a PUT replaces the repository list whole and keeps the untouched
// settings, and the response echoes what was saved.
func TestMergeTrainStackSettingsRoundTrip(t *testing.T) {
	s := covApiServer(t)
	rec := doPut(s, "/api/config/auto-merge", map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("auto-merge PUT: %d: %s", rec.Code, rec.Body.String())
	}
	stack := decodeMergeTrainStack(t, rec)
	if stack["depth"] != float64(config.DefaultMergeTrainStackDepth) ||
		stack["max_per_repo"] != float64(config.DefaultMergeTrainStackMaxPerRepo) ||
		stack["rerun_failed"] != false ||
		stack["proof_timeout"] != config.DefaultMergeTrainStackProofTimeout.String() ||
		stack["check_every"] != config.DefaultMergeTrainStackCheckEvery.String() ||
		len(stack["repos"].([]any)) != 0 {
		t.Fatalf("default stack response: %+v", stack)
	}

	rec = putMergeTrainStack(t, s, map[string]any{
		"repos": []any{map[string]any{
			"repo":            "HiveCommons/Hive",
			"required_checks": []string{" build ", "", "test"},
			"depth":           5,
		}},
		"depth":         4,
		"max_per_repo":  2,
		"rerun_failed":  true,
		"proof_timeout": "2h",
		"check_every":   "1m",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("stack PUT: %d: %s", rec.Code, rec.Body.String())
	}
	saved := s.deps.Config.AutoMerge.MergeTrain.Stack
	want := config.MergeTrainStackConfig{
		Repos:        []config.MergeTrainStackRepo{{Repo: "HiveCommons/Hive", RequiredChecks: []string{"build", "test"}, Depth: 5}},
		Depth:        4,
		MaxPerRepo:   2,
		RerunFailed:  true,
		ProofTimeout: "2h",
		CheckEvery:   "1m",
	}
	if !reflect.DeepEqual(saved, want) {
		t.Fatalf("saved stack:\n got %+v\nwant %+v", saved, want)
	}
	echo := decodeMergeTrainStack(t, rec)
	if echo["proof_timeout"] != "2h0m0s" || echo["check_every"] != "1m0s" || echo["depth"] != float64(4) {
		t.Fatalf("echoed stack: %+v", echo)
	}

	// A PUT that sends only the repositories replaces that list whole and
	// leaves every other setting untouched.
	rec = putMergeTrainStack(t, s, map[string]any{"repos": []any{map[string]any{
		"repo": "myorg/repo1", "required_checks": []string{"build"},
	}}})
	if rec.Code != http.StatusOK {
		t.Fatalf("repos-only PUT: %d: %s", rec.Code, rec.Body.String())
	}
	saved = s.deps.Config.AutoMerge.MergeTrain.Stack
	if !reflect.DeepEqual(saved.Repos, []config.MergeTrainStackRepo{{Repo: "myorg/repo1", RequiredChecks: []string{"build"}}}) ||
		saved.Depth != 4 || saved.MaxPerRepo != 2 || !saved.RerunFailed || saved.ProofTimeout != "2h" || saved.CheckEvery != "1m" {
		t.Fatalf("repos-only update lost settings: %+v", saved)
	}
	// The per-repository depth stays the stored value (0: hive-wide), so a
	// control prefilled from the response cannot turn an inherited default
	// into an explicit override.
	if repos := decodeMergeTrainStack(t, rec)["repos"].([]any); repos[0].(map[string]any)["depth"] != float64(0) {
		t.Fatalf("per-repo depth echoed: %+v", repos[0])
	}

	// An empty list clears the opt-in; the totals of bases already served
	// stay in their ledgers.
	rec = putMergeTrainStack(t, s, map[string]any{"repos": []any{}})
	if rec.Code != http.StatusOK || len(s.deps.Config.AutoMerge.MergeTrain.Stack.Repos) != 0 {
		t.Fatalf("clear PUT: %d %s", rec.Code, rec.Body.String())
	}
}

// TestMergeTrainStackSettingsValidation refuses what hive.yaml refuses: a
// repository with no check to prove a ref with, a malformed or duplicated
// repository name, a negative depth or cap, and a duration that does not
// parse or is not positive. A refused PUT must leave every setting untouched.
func TestMergeTrainStackSettingsValidation(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.AutoMerge.MergeTrain.Stack = config.MergeTrainStackConfig{
		Repos:        []config.MergeTrainStackRepo{{Repo: "myorg/repo1", RequiredChecks: []string{"build"}}},
		Depth:        4,
		ProofTimeout: "2h",
	}
	before := s.deps.Config.AutoMerge.MergeTrain.Stack
	for _, invalid := range []map[string]any{
		{"repos": []any{map[string]any{"repo": "myorg/repo1", "required_checks": []string{}}}},
		{"repos": []any{map[string]any{"repo": "myorg/repo1", "required_checks": []string{" "}}}},
		{"repos": []any{map[string]any{"repo": "not-a-repo", "required_checks": []string{"build"}}}},
		{"repos": []any{
			map[string]any{"repo": "myorg/repo1", "required_checks": []string{"build"}},
			map[string]any{"repo": "MYORG/Repo1", "required_checks": []string{"build"}},
		}},
		{"repos": []any{map[string]any{"repo": "myorg/repo1", "required_checks": []string{"build"}, "depth": -1}}},
		{"depth": -1},
		{"max_per_repo": -2},
		{"proof_timeout": "not-a-duration"},
		{"proof_timeout": "0s"},
		{"check_every": "-1m"},
	} {
		rec := putMergeTrainStack(t, s, invalid)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid patch %v: %d: %s", invalid, rec.Code, rec.Body.String())
		}
		if !reflect.DeepEqual(before, s.deps.Config.AutoMerge.MergeTrain.Stack) {
			t.Fatalf("invalid patch mutated config: %v", invalid)
		}
	}
	if rec := putMergeTrainStack(t, s, map[string]any{"depth": 0, "proof_timeout": "90m", "check_every": "3m"}); rec.Code != http.StatusOK {
		t.Fatalf("valid patch refused: %d: %s", rec.Code, rec.Body.String())
	}
}

// TestMergeTrainStackSettingsOwnerOnlyAndRollback keeps the write
// owner-only, and a change that cannot be persisted is rolled back rather
// than left running until the next restart drops it.
func TestMergeTrainStackSettingsOwnerOnlyAndRollback(t *testing.T) {
	s := covApiServer(t)
	req := httptest.NewRequest(http.MethodPut, "/api/config/auto-merge", strings.NewReader(`{"merge_train":{"stack":{"repos":[{"repo":"myorg/repo1","required_checks":["build"]}]}}}`))
	req.Header.Set("X-Hive-Role", config.RoleReadWrite)
	rec := httptest.NewRecorder()
	s.handleAutoMergePut(rec, req)
	if rec.Code != http.StatusForbidden || len(s.deps.Config.AutoMerge.MergeTrain.Stack.Repos) != 0 {
		t.Fatalf("non-owner update: %d: %s", rec.Code, rec.Body.String())
	}

	// Fail the save guard before any file writes.
	s.deps.Config.SourcePath = "unwritten-merge-train-stack.yaml"
	s.deps.Config.Project.Org = ""
	rec = putMergeTrainStack(t, s, map[string]any{"repos": []any{map[string]any{
		"repo": "myorg/repo1", "required_checks": []string{"build"},
	}}})
	if rec.Code != http.StatusInternalServerError || len(s.deps.Config.AutoMerge.MergeTrain.Stack.Repos) != 0 {
		t.Fatalf("unpersisted stack change accepted: %d: %s", rec.Code, rec.Body.String())
	}
}

// TestMergeTrainStackAuditNamesChangedRepos checks the audit detail a stack
// save records: the repositories whose opt-in changed, added or removed.
func TestMergeTrainStackAuditNamesChangedRepos(t *testing.T) {
	prev := config.MergeTrainStackConfig{Repos: []config.MergeTrainStackRepo{
		{Repo: "myorg/one", RequiredChecks: []string{"build"}},
		{Repo: "myorg/two", RequiredChecks: []string{"build"}},
	}}
	next := config.MergeTrainStackConfig{Repos: []config.MergeTrainStackRepo{
		{Repo: "myorg/one", RequiredChecks: []string{"build", "test"}},
		{Repo: "myorg/three", RequiredChecks: []string{"build"}},
	}}
	changed := changedMergeTrainStackRepos(prev, next)
	if !reflect.DeepEqual(changed, []string{"myorg/one", "myorg/three", "myorg/two"}) {
		t.Fatalf("changed repos: %+v", changed)
	}
	if got := changedMergeTrainStackRepos(prev, prev); got != nil {
		t.Fatalf("unchanged stack reported: %+v", got)
	}
}

// TestMergeTrainStackSettingsEffectiveDepthEchoedWithPerRepoOverride checks
// that the GET resolves a repository's own depth where it has one.
func TestMergeTrainStackSettingsEffectiveDepthEchoedWithPerRepoOverride(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.AutoMerge.MergeTrain.Stack = config.MergeTrainStackConfig{
		Depth: 4,
		Repos: []config.MergeTrainStackRepo{{Repo: "myorg/repo1", RequiredChecks: []string{"build"}, Depth: 6}},
	}
	rec := doOwnerGet(s, "/api/config/auto-merge")
	stack := decodeMergeTrainStack(t, rec)
	if stack["depth"] != float64(4) {
		t.Fatalf("hive-wide depth: %+v", stack)
	}
	repos := stack["repos"].([]any)
	if len(repos) != 1 || repos[0].(map[string]any)["depth"] != float64(6) {
		t.Fatalf("per-repo depth: %+v", repos)
	}
}
