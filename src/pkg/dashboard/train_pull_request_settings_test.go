package dashboard

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func putTrainPullRequest(t *testing.T, s *Server, patch map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return doPut(s, "/api/config/auto-merge", map[string]any{"train_pull_request": patch})
}

// governorTrainPullRequest reads the block the Settings dialog prefills from.
func governorTrainPullRequest(t *testing.T, s *Server) map[string]any {
	t.Helper()
	rec := doOwnerGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("governor GET: %d: %s", rec.Code, rec.Body.String())
	}
	am, _ := decodeJSON(t, rec)["auto_merge"].(map[string]any)
	block, ok := am["train_pull_request"].(map[string]any)
	if !ok {
		t.Fatalf("governor GET has no auto_merge.train_pull_request: %v", am)
	}
	return block
}

// TestTrainPullRequestSettingsRoundTrip checks the keys: the GET
// resolves the defaults, a PUT stores them in every config layer and names
// the changed keys in the audit log, and a PUT changes only what it sends.
func TestTrainPullRequestSettingsRoundTrip(t *testing.T) {
	s, deps := apiServer(t)
	overlay := capTestLayers(t, deps.Config)
	want := map[string]any{
		"enabled": false, "repos": []any{}, "bases": []any{},
		"batch_size": float64(5), "max_builds": float64(8), "proof_ttl": "1h30m0s", "check_every": "3m0s", "member_wait": "10m0s", "partner_wait": "10m0s", "only_when_faster": true, "single_merge_time": "1m0s", "min_saving": "2m0s",
	}
	if got := governorTrainPullRequest(t, s); !reflect.DeepEqual(got, want) {
		t.Fatalf("defaults:\n got %v\nwant %v", got, want)
	}

	rec := putTrainPullRequest(t, s, map[string]any{
		"enabled": true, "repos": []string{"repo1", "MyOrg/Repo1"},
		"bases":      []string{" myorg/repo1#Release/V6 ", "MYORG/repo1#Release/V6", "myorg/repo1#release/v6"},
		"batch_size": 2, "max_builds": 4, "proof_ttl": "45m", "check_every": "2m",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d: %s", rec.Code, rec.Body.String())
	}
	saved := config.TrainPullRequestAutoMergeConfig{
		Enabled: true, Repos: []string{"myorg/repo1"},
		Bases:     []string{"myorg/repo1#Release/V6", "myorg/repo1#release/v6"},
		BatchSize: 2, MaxBuilds: 4, ProofTTL: 45 * time.Minute, CheckEvery: 2 * time.Minute,
	}
	if got := deps.Config.AutoMerge.TrainPullRequest; !reflect.DeepEqual(got, saved) {
		t.Fatalf("live config:\n got %+v\nwant %+v", got, saved)
	}
	for _, path := range []string{overlay, deps.Config.SourcePath, config.RuntimeConfigFile} {
		if got := readOverlayConfig(t, path).AutoMerge.TrainPullRequest; !reflect.DeepEqual(got, saved) {
			t.Fatalf("saved in %s:\n got %+v\nwant %+v", path, got, saved)
		}
	}
	want = map[string]any{
		"enabled": true, "repos": []any{"myorg/repo1"}, "bases": []any{"myorg/repo1#Release/V6", "myorg/repo1#release/v6"},
		"batch_size": float64(2), "max_builds": float64(4), "proof_ttl": "45m0s", "check_every": "2m0s", "member_wait": "10m0s", "partner_wait": "10m0s", "only_when_faster": true, "single_merge_time": "1m0s", "min_saving": "2m0s",
	}
	if got := governorTrainPullRequest(t, s); !reflect.DeepEqual(got, want) {
		t.Fatalf("GET after PUT:\n got %v\nwant %v", got, want)
	}
	if e := lastCapAudit(t, s); e.Action != configAutoMergeAction ||
		!strings.Contains(e.Detail, "train_pull_request=enabled; repos; bases; batch_size; max_builds; proof_ttl; check_every") {
		t.Fatalf("audit = %+v", e)
	}

	// Only the batch size is sent: everything else stays.
	if rec := putTrainPullRequest(t, s, map[string]any{"batch_size": 3}); rec.Code != http.StatusOK {
		t.Fatalf("batch-only PUT: %d: %s", rec.Code, rec.Body.String())
	}
	saved.BatchSize = 3
	if got := deps.Config.AutoMerge.TrainPullRequest; !reflect.DeepEqual(got, saved) {
		t.Fatalf("batch-only PUT:\n got %+v\nwant %+v", got, saved)
	}
	if e := lastCapAudit(t, s); !strings.HasSuffix(e.Detail, "train_pull_request=batch_size") {
		t.Fatalf("audit = %+v", e)
	}
	// A save of another auto-merge setting does not touch or audit the block.
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{"max_merges": 7}); rec.Code != http.StatusOK {
		t.Fatalf("unrelated PUT: %d: %s", rec.Code, rec.Body.String())
	}
	if got := deps.Config.AutoMerge.TrainPullRequest; !reflect.DeepEqual(got, saved) {
		t.Fatalf("unrelated PUT changed the block: %+v", got)
	}
	if e := lastCapAudit(t, s); strings.Contains(e.Detail, "train_pull_request") {
		t.Fatalf("audit = %+v", e)
	}

	// Empty lists clear the scopes, empty durations and zeros the values.
	if rec := putTrainPullRequest(t, s, map[string]any{
		"enabled": false, "repos": []string{}, "bases": []string{}, "batch_size": 0, "max_builds": 0, "proof_ttl": "", "check_every": "0s",
	}); rec.Code != http.StatusOK {
		t.Fatalf("clearing PUT: %d: %s", rec.Code, rec.Body.String())
	}
	got := governorTrainPullRequest(t, s)
	if got["enabled"] != false || got["batch_size"] != float64(5) || got["proof_ttl"] != "1h30m0s" || got["check_every"] != "3m0s" ||
		len(got["repos"].([]any)) != 0 || len(got["bases"].([]any)) != 0 {
		t.Fatalf("after clearing: %v", got)
	}
	if off := readOverlayConfig(t, overlay).AutoMerge.TrainPullRequest; off.Enabled || len(off.Bases) != 0 {
		t.Fatalf("overlay after clearing: %+v", off)
	}
}

// TestTrainPullRequestSettingsValidation refuses each bad value with a 400
// that names the setting, and applies nothing from the refused request.
func TestTrainPullRequestSettingsValidation(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.Project.Repos = []string{"repo1", "repo2"}
	s.deps.Config.AutoMerge.TrainPullRequest = config.TrainPullRequestAutoMergeConfig{Repos: []string{"myorg/repo1"}, BatchSize: 4}
	s.deps.Config.AutoMerge.NativeMergeQueue = config.NativeMergeQueueAutoMergeConfig{
		Enabled: true, Repos: []string{"myorg/repo1"}, Bases: []string{"myorg/repo1#queued"},
	}
	before := s.deps.Config.AutoMerge
	for _, tc := range []struct {
		name, want string
		patch      map[string]any
	}{
		{"batch of one", "batch_size", map[string]any{"batch_size": 1}},
		{"batch too large", "batch_size", map[string]any{"batch_size": config.MaxTrainPullRequestBatchSize + 1}},
		{"negative builds", "max_builds", map[string]any{"max_builds": -1}},
		{"bad proof ttl", "proof_ttl", map[string]any{"proof_ttl": "soon"}},
		{"negative proof ttl", "proof_ttl", map[string]any{"proof_ttl": "-1m"}},
		{"bad check every", "check_every", map[string]any{"check_every": "3"}},
		{"unwatched repo", "not in project.repos", map[string]any{"repos": []string{"other/repo"}}},
		{"base without a branch", "owner/repo#base", map[string]any{"bases": []string{"myorg/repo1"}}},
		{"base without an owner", "owner/repo#base", map[string]any{"bases": []string{"repo1#main"}}},
		{"wildcard base", "owner/repo#base", map[string]any{"bases": []string{"myorg/repo1#*"}}},
		{"invalid branch", "invalid branch name", map[string]any{"bases": []string{"myorg/repo1#a/.b"}}},
		{"base in an unwatched repo", "not in project.repos", map[string]any{"bases": []string{"other/repo#main"}}},
		{"base outside repos", "does not list", map[string]any{"bases": []string{"myorg/repo2#main"}}},
		{"base on the native queue", "native merge queue", map[string]any{"bases": []string{"MyOrg/Repo1#queued"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.patch["enabled"] = true
			rec := doPut(s, "/api/config/auto-merge", map[string]any{"max_merges": 9, "train_pull_request": tc.patch})
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.want) || !strings.Contains(rec.Body.String(), "train_pull_request") {
				t.Fatalf("got %d: %s; want a 400 naming %q", rec.Code, rec.Body.String(), tc.want)
			}
			if !reflect.DeepEqual(before, s.deps.Config.AutoMerge) {
				t.Fatal("a refused PUT changed the config")
			}
		})
	}
	// The queue's base is free once the same request takes the queue off it,
	// and another base of that repository was never the queue's.
	if rec := putTrainPullRequest(t, s, map[string]any{"enabled": true, "bases": []string{"myorg/repo1#main"}}); rec.Code != http.StatusOK {
		t.Fatalf("base beside the queue: %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{
		"native_merge_queue": map[string]any{"enabled": false},
		"train_pull_request": map[string]any{"bases": []string{"myorg/repo1#queued"}},
	}); rec.Code != http.StatusOK {
		t.Fatalf("base handed over: %d: %s", rec.Code, rec.Body.String())
	}
}

// TestTrainPullRequestSettingsAlwaysTurnsOff: a scope that went stale after it
// was saved blocks turning the feature on, never turning it off.
func TestTrainPullRequestSettingsAlwaysTurnsOff(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.AutoMerge.TrainPullRequest = config.TrainPullRequestAutoMergeConfig{Enabled: true, Bases: []string{"myorg/repo1#main"}}
	// A queue with no base list serves every base of its repositories.
	s.deps.Config.AutoMerge.NativeMergeQueue = config.NativeMergeQueueAutoMergeConfig{Enabled: true}
	if rec := putTrainPullRequest(t, s, map[string]any{"enabled": false}); rec.Code != http.StatusOK || s.deps.Config.AutoMerge.TrainPullRequest.Enabled {
		t.Fatalf("turning off: %d: %s", rec.Code, rec.Body.String())
	}
	if rec := putTrainPullRequest(t, s, map[string]any{"enabled": true}); rec.Code != http.StatusBadRequest || s.deps.Config.AutoMerge.TrainPullRequest.Enabled {
		t.Fatalf("turning on over the queue: %d: %s", rec.Code, rec.Body.String())
	}
}

// TestTrainPullRequestSettingsOwnerOnlyAndRollback keeps the write owner-only
// and rolls back a change that cannot be saved.
func TestTrainPullRequestSettingsOwnerOnlyAndRollback(t *testing.T) {
	s := covApiServer(t)
	req := httptest.NewRequest(http.MethodPut, "/api/config/auto-merge", strings.NewReader(`{"train_pull_request":{"enabled":true}}`))
	req.Header.Set("X-Hive-Role", config.RoleReadWrite)
	rec := httptest.NewRecorder()
	s.handleAutoMergePut(rec, req)
	if rec.Code != http.StatusForbidden || s.deps.Config.AutoMerge.TrainPullRequest.Enabled {
		t.Fatalf("non-owner update: %d: %s", rec.Code, rec.Body.String())
	}
	// Fail the save guard before any file writes.
	s.deps.Config.SourcePath = "unwritten-train-pull-request.yaml"
	s.deps.Config.Project.Org = ""
	rec = putTrainPullRequest(t, s, map[string]any{"enabled": true})
	if rec.Code != http.StatusInternalServerError || s.deps.Config.AutoMerge.TrainPullRequest.Enabled {
		t.Fatalf("unsaved change kept: %d: %s", rec.Code, rec.Body.String())
	}
}
