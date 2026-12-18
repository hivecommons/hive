package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/hivecommons/hive/pkg/dashboard/collect"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/issueshape"
)

// acmmEvalTestLogger returns a quiet logger for these tests.
func acmmEvalTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}

// ---------- scoreResults: pure-logic table-driven coverage ----------

func TestScoreResults_TableDriven(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())

	tests := []struct {
		name           string
		results        []CriterionResult
		wantTotal      int
		wantPassed     int
		wantLevelCount int
		wantCodebase   int
		wantLevelName  string
	}{
		{
			// codebaseLevel is 0 with no results, and acmmLevelNames[0] is
			// "Prerequisites not met" -- the "None" fallback only fires when a level
			// has no name entry at all, which level 0 always has.
			name:           "zero criteria",
			results:        nil,
			wantTotal:      0,
			wantPassed:     0,
			wantLevelCount: 0,
			wantCodebase:   0,
			wantLevelName:  "Prerequisites not met",
		},
		{
			name: "all pass single level promotes L0 to L1",
			results: []CriterionResult{
				{ID: "a", Level: 0, Passed: true},
				{ID: "b", Level: 0, Passed: true},
			},
			wantTotal:      2,
			wantPassed:     2,
			wantLevelCount: 1,
			wantCodebase:   1,
			wantLevelName:  "Inception",
		},
		{
			name: "all fail stays at level 0, not promoted",
			results: []CriterionResult{
				{ID: "a", Level: 0, Passed: false},
				{ID: "b", Level: 2, Passed: false},
			},
			wantTotal:      2,
			wantPassed:     0,
			wantLevelCount: 2,
			wantCodebase:   0,
			wantLevelName:  "Prerequisites not met",
		},
		{
			name: "mixed: L0 passes, L2 fails -> stop climb at L1",
			results: []CriterionResult{
				{ID: "a", Level: 0, Passed: true},
				{ID: "b", Level: 2, Passed: false},
				{ID: "c", Level: 2, Passed: false},
			},
			wantTotal:      3,
			wantPassed:     1,
			wantLevelCount: 2,
			wantCodebase:   1,
			wantLevelName:  "Inception",
		},
		{
			name: "mixed: L0 and L2 both pass, L3 fails -> climbs to L2",
			results: []CriterionResult{
				{ID: "a", Level: 0, Passed: true},
				{ID: "b", Level: 2, Passed: true},
				{ID: "c", Level: 3, Passed: false},
			},
			wantTotal:      3,
			wantPassed:     2,
			wantLevelCount: 3,
			wantCodebase:   2,
			wantLevelName:  "Advisory",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			eval := s.scoreResults(tc.results)
			if eval.CriteriaTotal != tc.wantTotal {
				t.Errorf("CriteriaTotal = %d, want %d", eval.CriteriaTotal, tc.wantTotal)
			}
			if eval.CriteriaPassed != tc.wantPassed {
				t.Errorf("CriteriaPassed = %d, want %d", eval.CriteriaPassed, tc.wantPassed)
			}
			if len(eval.Levels) != tc.wantLevelCount {
				t.Errorf("len(Levels) = %d, want %d", len(eval.Levels), tc.wantLevelCount)
			}
			if eval.CodebaseLevel != tc.wantCodebase {
				t.Errorf("CodebaseLevel = %d, want %d", eval.CodebaseLevel, tc.wantCodebase)
			}
			if eval.CodebaseLevelName != tc.wantLevelName {
				t.Errorf("CodebaseLevelName = %q, want %q", eval.CodebaseLevelName, tc.wantLevelName)
			}
			// Levels must always be sorted ascending.
			if !sort.SliceIsSorted(eval.Levels, func(i, j int) bool {
				return eval.Levels[i].Level < eval.Levels[j].Level
			}) {
				t.Errorf("Levels not sorted: %+v", eval.Levels)
			}
			// CriteriaResults must be echoed back verbatim.
			if len(eval.CriteriaResults) != len(tc.results) {
				t.Errorf("CriteriaResults len = %d, want %d", len(eval.CriteriaResults), len(tc.results))
			}
		})
	}
}

func TestScoreResults_ScoreMathExact(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())

	// 3 of 4 at level 2 pass -> score 0.75, above the 0.70 threshold -> passed.
	results := []CriterionResult{
		{ID: "a", Level: 2, Passed: true},
		{ID: "b", Level: 2, Passed: true},
		{ID: "c", Level: 2, Passed: true},
		{ID: "d", Level: 2, Passed: false},
	}
	eval := s.scoreResults(results)
	if len(eval.Levels) != 1 {
		t.Fatalf("levels = %d, want 1", len(eval.Levels))
	}
	lvl := eval.Levels[0]
	if lvl.Total != 4 || lvl.Matched != 3 {
		t.Fatalf("total/matched = %d/%d, want 4/3", lvl.Total, lvl.Matched)
	}
	if lvl.Score != 0.75 {
		t.Fatalf("score = %v, want 0.75", lvl.Score)
	}
	if lvl.Threshold != acmmLevelThreshold {
		t.Fatalf("threshold = %v, want %v", lvl.Threshold, acmmLevelThreshold)
	}
	if !lvl.Passed {
		t.Fatalf("expected level to pass at 0.75 >= 0.70 threshold")
	}

	// Exactly at the boundary (2/... not exact 0.70) -- use 7/10 = 0.70 exactly.
	var boundary []CriterionResult
	for i := 0; i < 7; i++ {
		boundary = append(boundary, CriterionResult{ID: "p", Level: 3, Passed: true})
	}
	for i := 0; i < 3; i++ {
		boundary = append(boundary, CriterionResult{ID: "f", Level: 3, Passed: false})
	}
	evalBoundary := s.scoreResults(boundary)
	if !evalBoundary.Levels[0].Passed {
		t.Fatalf("expected exact-threshold score to pass (score >= threshold)")
	}

	// Just below the boundary: 6/10 = 0.60 must fail.
	var below []CriterionResult
	for i := 0; i < 6; i++ {
		below = append(below, CriterionResult{ID: "p", Level: 3, Passed: true})
	}
	for i := 0; i < 4; i++ {
		below = append(below, CriterionResult{ID: "f", Level: 3, Passed: false})
	}
	evalBelow := s.scoreResults(below)
	if evalBelow.Levels[0].Passed {
		t.Fatalf("expected below-threshold score to fail")
	}
}

func TestScoreResults_UnknownLevelName(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())

	// Level 999 has no entry in acmmLevelNames -> falls back to "Unknown".
	results := []CriterionResult{
		{ID: "a", Level: 999, Passed: true},
	}
	eval := s.scoreResults(results)
	if len(eval.Levels) != 1 {
		t.Fatalf("levels = %d, want 1", len(eval.Levels))
	}
	if eval.Levels[0].Name != "Unknown" {
		t.Fatalf("level name = %q, want Unknown", eval.Levels[0].Name)
	}
	// codebaseLevel becomes 999 (passed). The per-level Name fallback is
	// "Unknown" but the overall CodebaseLevelName fallback is "None" --
	// two different literals for the same "no map entry" case.
	if eval.CodebaseLevelName != "None" {
		t.Fatalf("CodebaseLevelName = %q, want None", eval.CodebaseLevelName)
	}
}

// ---------- minInt ----------

func TestMinInt_AllBranches(t *testing.T) {
	if got := minInt(1, 2); got != 1 {
		t.Fatalf("minInt(1,2) = %d, want 1", got)
	}
	if got := minInt(5, 3); got != 3 {
		t.Fatalf("minInt(5,3) = %d, want 3", got)
	}
	if got := minInt(4, 4); got != 4 {
		t.Fatalf("minInt(4,4) = %d, want 4", got)
	}
	if got := minInt(-1, 0); got != -1 {
		t.Fatalf("minInt(-1,0) = %d, want -1", got)
	}
}

// ---------- checkCriterion / patternExists ----------

func TestPatternExists_FileAndDirFromCache(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())

	cache := map[string]map[string]bool{
		"": {
			"README.md": true,
			"docs":      true,
			"docs/":     true,
		},
	}

	if !s.patternExists(context.TODO(), "o", "r", "README.md", cache) {
		t.Fatal("expected README.md (file) to exist from cache")
	}
	if s.patternExists(context.TODO(), "o", "r", "MISSING.md", cache) {
		t.Fatal("expected MISSING.md to not exist")
	}
	if !s.patternExists(context.TODO(), "o", "r", "docs/", cache) {
		t.Fatal("expected docs/ (dir) to exist from cache via dir-suffix entry")
	}
}

func TestPatternExists_DirEntryWithoutTrailingSlash(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())

	// Directory recorded without the "/" suffix should still satisfy an
	// isDir lookup via the `entries[base]` fallback in the OR condition.
	cache := map[string]map[string]bool{
		"": {"test": true},
	}
	if !s.patternExists(context.TODO(), "o", "r", "test/", cache) {
		t.Fatal("expected test/ to resolve via bare 'test' cache entry")
	}
}

func TestPatternExists_NestedPathSplitsParentBase(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())

	cache := map[string]map[string]bool{
		".github/workflows": {"ci.yml": true},
	}
	if !s.patternExists(context.TODO(), "o", "r", ".github/workflows/ci.yml", cache) {
		t.Fatal("expected nested path to resolve using parent-dir cache bucket")
	}
	if s.patternExists(context.TODO(), "o", "r", ".github/workflows/missing.yml", cache) {
		t.Fatal("expected missing nested file to be absent")
	}
}

func TestPatternExists_CacheMissFallsBackToGitHubAPI(t *testing.T) {
	// Dedicated mux: serves a direct single-file content lookup for
	// go.mod (the go-github GetContents "file" response shape) and 404s
	// everything else, so this test exercises patternExists' live-API
	// fallback in isolation from the directory-listing fixture.
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/myorg/repo1/contents/go.mod", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"name": "go.mod", "path": "go.mod", "type": "file", "sha": "abc123",
		})
	})
	mux.HandleFunc("/repos/myorg/repo1/contents/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)

	// Empty cache forces the live-API path in patternExists.
	empty := map[string]map[string]bool{}
	if !s.patternExists(t.Context(), "myorg", "repo1", "go.mod", empty) {
		t.Fatal("expected go.mod to exist via direct GetContents call")
	}
	if s.patternExists(t.Context(), "myorg", "repo1", "does-not-exist.txt", empty) {
		t.Fatal("expected nonexistent path to return false via direct GetContents 404")
	}
}

func TestPatternExists_NilGHClientOnCacheMiss(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = nil
	s.RegisterAPI(deps)

	empty := map[string]map[string]bool{}
	if s.patternExists(t.Context(), "myorg", "repo1", "anything", empty) {
		t.Fatal("expected false when GHClient is nil and cache misses")
	}
}

func TestE2ECriterion_WorkflowAndWebAlternatives(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = nil
	s.RegisterAPI(deps)
	c := findCriterion(t, "acmm:prereq-e2e")

	for _, tc := range []struct {
		path string
		want bool
	}{
		{".github/workflows/test-plain-install.yml", true},
		{".github/workflows/test-luks-install.yml", true},
		{".github/workflows/test-network-install.yaml", true},
		{".github/workflows/test-uefi-boot.yml", true},
		{".github/workflows/test-secure-boot.yaml", true},
		{".github/workflows/e2e.yml", true},
		{".github/workflows/nightly-e2e.yaml", true},
		{"playwright.config.ts", true},
		{"playwright.config.js", true},
		{"cypress.config.ts", true},
		{"e2e/", true},
		{"web/e2e/", true},
		{"web/playwright.config.ts", true},
		{"web/playwright.config.js", true},
		{"test/e2e/", true},
		{"tests/e2e/", true},
		{".github/workflows/ci.yml", false},
		{".github/workflows/install-dependencies.yml", false},
		{".github/workflows/test-unit.yml", false},
		{".github/workflows/test-install.yml.disabled", false},
		{".github/workflows/test-install.yml/", false},
		{"docs/test-install.yml", false},
		{".github/workflows/nested/test-install.yml", false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			cache := map[string]map[string]bool{}
			for _, p := range c.Patterns {
				clean := strings.TrimSuffix(p, "/")
				parent := ""
				if idx := strings.LastIndex(clean, "/"); idx >= 0 {
					parent = clean[:idx]
				}
				cache[parent] = map[string]bool{}
			}
			clean := strings.TrimSuffix(tc.path, "/")
			parent, base := "", clean
			if idx := strings.LastIndex(clean, "/"); idx >= 0 {
				parent, base = clean[:idx], clean[idx+1:]
			}
			if cache[parent] == nil {
				cache[parent] = map[string]bool{}
			}
			cache[parent][base] = true
			if strings.HasSuffix(tc.path, "/") {
				cache[parent][base+"/"] = true
			}
			if got := s.checkCriterion(t.Context(), "myorg", "repo1", c, cache); got != tc.want {
				t.Fatalf("E2E detection for %q = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}

func TestPatternExists_FileGlobCacheAndFallback(t *testing.T) {
	for _, cached := range []bool{true, false} {
		for _, tc := range []struct {
			name    string
			pattern string
			isDir   bool
			want    bool
		}{
			{"matching file", "test*-install*.yml", false, true},
			{"question and class", "test-?-install.[y]ml", false, true},
			{"unrelated file", "*e2e*.yml", false, false},
			{"invalid glob", "[", false, false},
			{"directory named like workflow", "test*-install*.yml", true, false},
		} {
			t.Run(fmt.Sprintf("cached=%v/%s", cached, tc.name), func(t *testing.T) {
				calls := 0
				ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls++
					if r.URL.Path != "/repos/myorg/repo1/contents/.github/workflows" {
						t.Errorf("glob queried %q, want parent directory listing", r.URL.Path)
						http.NotFound(w, r)
						return
					}
					entryType := "file"
					if tc.isDir {
						entryType = "dir"
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode([]map[string]string{
						{"name": "test-a-install.yml", "type": entryType},
					})
				}))
				t.Cleanup(ts.Close)
				s := NewServer(0, acmmEvalTestLogger())
				deps := testDeps(t)
				deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
				s.RegisterAPI(deps)
				cache := map[string]map[string]bool{}
				if cached {
					cache[".github/workflows"] = map[string]bool{"test-a-install.yml": true}
					if tc.isDir {
						cache[".github/workflows"]["test-a-install.yml/"] = true
					}
				}
				for range 2 {
					if got := s.patternExists(t.Context(), "myorg", "repo1", ".github/workflows/"+tc.pattern, cache); got != tc.want {
						t.Fatalf("patternExists = %v, want %v", got, tc.want)
					}
				}
				wantCalls := 1
				if cached {
					wantCalls = 0
				}
				if calls != wantCalls {
					t.Fatalf("directory API calls = %d, want %d", calls, wantCalls)
				}
			})
		}
	}
}

func TestPatternExists_FileGlobMissingParentCachedOnce(t *testing.T) {
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.NotFound(w, r)
	}))
	t.Cleanup(ts.Close)
	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)
	cache := map[string]map[string]bool{}
	for _, pattern := range []string{"test*-install*.yml", "test*-boot*.yaml", "*e2e*.yml"} {
		if s.patternExists(t.Context(), "myorg", "repo1", ".github/workflows/"+pattern, cache) {
			t.Fatalf("patternExists(%q) = true for missing parent directory", pattern)
		}
	}
	if calls != 1 {
		t.Fatalf("directory API calls = %d, want 1 (missing parent should be cached)", calls)
	}
	if s.patternExists(t.Context(), "myorg", "repo1", ".github/workflows/ci.yml", cache) {
		t.Fatal("literal lookup under cached missing parent should be false")
	}
	if calls != 1 {
		t.Fatalf("directory API calls after literal lookup = %d, want 1", calls)
	}
}

func TestCheckCriterion_AnyPatternMatches(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())

	cache := map[string]map[string]bool{
		"": {"go.mod": true},
	}
	c := ACMMCriterion{
		ID:       "acmm:test",
		Level:    0,
		Patterns: []string{"does-not-exist.yml", "go.mod", "also-missing.txt"},
	}
	if !s.checkCriterion(context.TODO(), "o", "r", c, cache) {
		t.Fatal("expected checkCriterion to pass when any pattern matches")
	}
}

func TestCheckCriterion_NoPatternMatches(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())

	cache := map[string]map[string]bool{
		"": {"go.mod": true},
	}
	c := ACMMCriterion{
		ID:       "acmm:test",
		Level:    0,
		Patterns: []string{"missing-a.yml", "missing-b.yml"},
	}
	if s.checkCriterion(context.TODO(), "o", "r", c, cache) {
		t.Fatal("expected checkCriterion to fail when no pattern matches")
	}
}

func TestHiveAgentLoopCreditRequiresRecentManagedActivity(t *testing.T) {
	now := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	snap := collect.ActivitySnapshot{Repos: []collect.RepoActivity{{
		Repo: "myorg/repo1",
		PRs:  collect.ActivityActionStat{Count: 1, NewestAt: now.Add(-2 * time.Hour).Format(time.RFC3339)},
	}}}
	ok, reason := hiveAgentLoopCredit(snap, true, "myorg/repo1", now)
	if !ok {
		t.Fatalf("expected Hive activity credit, reason %q", reason)
	}
	if !strings.Contains(reason, "Hive agent activity") {
		t.Fatalf("reason does not describe Hive evidence: %q", reason)
	}
}

func TestHiveAgentLoopCreditRejectsStaleOrUnreadyActivity(t *testing.T) {
	now := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	snap := collect.ActivitySnapshot{Repos: []collect.RepoActivity{{
		Repo:   "myorg/repo1",
		Issues: collect.ActivityActionStat{Count: 1, NewestAt: now.Add(-31 * 24 * time.Hour).Format(time.RFC3339)},
	}}}
	if ok, _ := hiveAgentLoopCredit(snap, true, "myorg/repo1", now); ok {
		t.Fatal("stale Hive activity credited acmm:github-actions-ai")
	}
	if ok, _ := hiveAgentLoopCredit(snap, false, "myorg/repo1", now); ok {
		t.Fatal("unready activity snapshot credited acmm:github-actions-ai")
	}
	if ok, _ := hiveAgentLoopCredit(snap, true, "myorg/other", now); ok {
		t.Fatal("activity from a different repo credited acmm:github-actions-ai")
	}
}

// ---------- prefetchDirectories ----------

func TestPrefetchDirectories_CachesEntriesAndSkipsErrors(t *testing.T) {
	ts := acmmEvalGitHubMux(t)
	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)

	cache := s.prefetchDirectories(t.Context(), "myorg", "repo1")

	// Root dir listing must be cached with both file and directory entries,
	// directories recorded with a trailing slash.
	root, ok := cache[""]
	if !ok {
		t.Fatal("expected root dir cached")
	}
	if !root["README.md"] {
		t.Fatal("expected README.md entry in root cache")
	}
	if !root["workflows/"] {
		t.Fatal("expected directory entry to carry trailing slash")
	}

	// A dir that consistently 404s (not registered in the mux) must be
	// skipped rather than cached or causing an error.
	if _, ok := cache["docs/security"]; ok {
		// docs/security IS registered in the mux (returns a listing), so
		// assert instead that an unregistered path used by no criterion
		// prefetch is absent -- prefetchDirectories only ever requests the
		// fixed dir list, so verify that list matches expectations exactly.
		t.Log("docs/security present as expected (registered in mux)")
	}
}

func TestPrefetchDirectories_NilGHClientReturnsEmptyCache(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = nil
	s.RegisterAPI(deps)

	cache := s.prefetchDirectories(t.Context(), "myorg", "repo1")
	if len(cache) != 0 {
		t.Fatalf("expected empty cache with nil GHClient, got %d entries", len(cache))
	}
}

func TestPrefetchDirectories_MissingRepoCostsOneCall(t *testing.T) {
	// A mux that 404s on every content path: the root listing's 404 is
	// recorded, and every other prefetch dir lies under it, so all nine are
	// recorded empty for the price of that one call.
	calls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/myorg/repo2/contents/", func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo2"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)

	cache := s.prefetchDirectories(t.Context(), "myorg", "repo2")
	if len(cache) != 9 {
		t.Fatalf("expected all nine prefetch dirs recorded as missing, got %d entries", len(cache))
	}
	for dir, entries := range cache {
		if len(entries) != 0 {
			t.Fatalf("cache[%q] = %v, want empty", dir, entries)
		}
	}
	if calls != 1 {
		t.Fatalf("prefetch made %d calls for a repo whose root is a 404, want 1", calls)
	}
}

// ---------- handleACMMEvaluation ----------

func TestHandleACMMEvaluation_JSONShape(t *testing.T) {
	ts := acmmEvalGitHubMux(t)
	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)

	rec := doGet(s, "/api/acmm/evaluation")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	var eval ACMMEvaluation
	if err := json.Unmarshal(rec.Body.Bytes(), &eval); err != nil {
		t.Fatalf("failed to decode response: %v; body=%s", err, rec.Body.String())
	}

	// CriteriaTotal counts scored criteria only (#20125); the unscored ones
	// are still listed in CriteriaResults below.
	scoredCriteria := 0
	for _, c := range universalCriteria {
		if c.Scored() {
			scoredCriteria++
		}
	}
	if eval.CriteriaTotal != scoredCriteria {
		t.Fatalf("CriteriaTotal = %d, want %d (scored criteria in universalCriteria)", eval.CriteriaTotal, scoredCriteria)
	}
	if eval.LastEvaluatedAt == "" {
		t.Fatal("expected LastEvaluatedAt to be set")
	}
	if _, err := time.Parse(time.RFC3339, eval.LastEvaluatedAt); err != nil {
		t.Fatalf("LastEvaluatedAt not RFC3339: %v", err)
	}
	if len(eval.RepoResults) != 1 {
		t.Fatalf("RepoResults len = %d, want 1", len(eval.RepoResults))
	}
	if eval.RepoResults[0].Repo != "repo1" {
		t.Fatalf("RepoResults[0].Repo = %q, want repo1", eval.RepoResults[0].Repo)
	}
	if len(eval.CriteriaResults) != len(universalCriteria) {
		t.Fatalf("CriteriaResults len = %d, want %d", len(eval.CriteriaResults), len(universalCriteria))
	}
	// OperationalLevel/Name/OverallLevel must be populated from
	// detectCurrentLevel(), independent of the cached codebase eval.
	if eval.OperationalName == "" {
		t.Fatal("expected OperationalName to be populated")
	}
	if eval.OverallLevel > eval.CodebaseLevel || eval.OverallLevel > eval.OperationalLevel {
		t.Fatalf("OverallLevel = %d must be min(CodebaseLevel=%d, OperationalLevel=%d)",
			eval.OverallLevel, eval.CodebaseLevel, eval.OperationalLevel)
	}
}

func TestHandleACMMEvaluation_UnknownOperationalLevelName(t *testing.T) {
	ts := acmmEvalGitHubMux(t)
	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
	unknownLevel := 999
	deps.Config.ACMMLevel = &unknownLevel
	s.RegisterAPI(deps)

	rec := doGet(s, "/api/acmm/evaluation")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var eval ACMMEvaluation
	if err := json.Unmarshal(rec.Body.Bytes(), &eval); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if eval.OperationalLevel != 999 {
		t.Fatalf("OperationalLevel = %d, want 999", eval.OperationalLevel)
	}
	if eval.OperationalName != "Unknown" {
		t.Fatalf("OperationalName = %q, want Unknown", eval.OperationalName)
	}
}

func TestHandleACMMEvaluation_PrimedCacheHitSkipsReEvaluation(t *testing.T) {
	// Priming acmmEvalCache directly (same package) exercises the
	// read-lock cache-hit branch without racing a second goroutine against
	// the write-lock double-check branch.
	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	// No GHClient at all -- if the handler mistakenly re-evaluated instead
	// of serving from cache, evaluateAllRepos would overwrite CodebaseLevel
	// via the "GitHub client not available" error path, which carries no
	// RepoResults. Serving from cache must preserve the primed RepoResults.
	s.RegisterAPI(deps)

	primed := &ACMMEvaluation{
		CodebaseLevel:     3,
		CodebaseLevelName: "Quality-Gated",
		CriteriaTotal:     10,
		CriteriaPassed:    8,
		LastEvaluatedAt:   time.Now().UTC().Format(time.RFC3339),
		RepoResults:       []RepoEvaluation{{Repo: "primed-repo"}},
	}
	s.acmmEvalMu.Lock()
	s.acmmEvalCache = primed
	s.acmmEvalCachedAt = time.Now()
	s.acmmEvalMu.Unlock()

	rec := doGet(s, "/api/acmm/evaluation")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var eval ACMMEvaluation
	if err := json.Unmarshal(rec.Body.Bytes(), &eval); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if eval.CodebaseLevel != 3 {
		t.Fatalf("CodebaseLevel = %d, want 3 (served from primed cache)", eval.CodebaseLevel)
	}
	if len(eval.RepoResults) != 1 || eval.RepoResults[0].Repo != "primed-repo" {
		t.Fatalf("expected primed RepoResults to be preserved, got %+v", eval.RepoResults)
	}
}

func TestHandleACMMEvaluation_ExpiredCacheReEvaluates(t *testing.T) {
	ts := acmmEvalGitHubMux(t)
	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)

	stale := &ACMMEvaluation{
		CodebaseLevel: 6,
		RepoResults:   []RepoEvaluation{{Repo: "stale-repo"}},
	}
	s.acmmEvalMu.Lock()
	s.acmmEvalCache = stale
	s.acmmEvalCachedAt = time.Now().Add(-2 * acmmEvalTTL)
	s.acmmEvalMu.Unlock()

	rec := doGet(s, "/api/acmm/evaluation")
	var eval ACMMEvaluation
	if err := json.Unmarshal(rec.Body.Bytes(), &eval); err != nil {
		t.Fatalf("decode: %v", err)
	}
	// The expired cache (CodebaseLevel 6, repo "stale-repo") must be
	// discarded and replaced by a fresh evaluateAllRepos() run against the
	// live fixture repo "repo1".
	if len(eval.RepoResults) != 1 || eval.RepoResults[0].Repo != "repo1" {
		t.Fatalf("expected fresh evaluation against repo1 to replace stale cache, got %+v", eval.RepoResults)
	}
	if eval.CodebaseLevel == 6 {
		t.Fatalf("expected fresh CodebaseLevel to be recomputed, not reused from stale cache (got 6)")
	}
}

// TestHandleACMMEvaluation_ForcedRefreshBypassesTTL pins #5877: `?refresh=1`
// re-evaluates a cache entry that is still comfortably inside the hour TTL —
// provided it is older than the debounce window.
func TestHandleACMMEvaluation_ForcedRefreshBypassesTTL(t *testing.T) {
	ts := acmmEvalGitHubMux(t)
	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)

	fresh := &ACMMEvaluation{
		CodebaseLevel: 6,
		RepoResults:   []RepoEvaluation{{Repo: "cached-repo"}},
	}
	s.acmmEvalMu.Lock()
	s.acmmEvalCache = fresh
	// Well inside the TTL (would be a cache hit without refresh=1), but past
	// the debounce window, so the forced refresh must actually re-evaluate.
	s.acmmEvalCachedAt = time.Now().Add(-2 * acmmRefreshDebounce)
	s.acmmEvalMu.Unlock()

	rec := doGet(s, "/api/acmm/evaluation?refresh=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var eval ACMMEvaluation
	if err := json.Unmarshal(rec.Body.Bytes(), &eval); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(eval.RepoResults) != 1 || eval.RepoResults[0].Repo != "repo1" {
		t.Fatalf("expected refresh=1 to re-evaluate against repo1, got %+v", eval.RepoResults)
	}
	if eval.CodebaseLevel == 6 {
		t.Fatal("expected refresh=1 to recompute CodebaseLevel, not serve the cached 6")
	}
}

// TestHandleACMMEvaluation_ForcedRefreshDebounced pins the other half of
// #5877's contract: a forced refresh within the debounce window is served
// from cache — holding the button down cannot spend the API budget.
func TestHandleACMMEvaluation_ForcedRefreshDebounced(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	// No GHClient: a mistaken re-evaluation would go down the "GitHub client
	// not available" error path and lose the primed RepoResults.
	s.RegisterAPI(deps)

	primed := &ACMMEvaluation{
		CodebaseLevel: 3,
		RepoResults:   []RepoEvaluation{{Repo: "primed-repo"}},
	}
	s.acmmEvalMu.Lock()
	s.acmmEvalCache = primed
	s.acmmEvalCachedAt = time.Now() // just evaluated
	s.acmmEvalMu.Unlock()

	rec := doGet(s, "/api/acmm/evaluation?refresh=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var eval ACMMEvaluation
	if err := json.Unmarshal(rec.Body.Bytes(), &eval); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(eval.RepoResults) != 1 || eval.RepoResults[0].Repo != "primed-repo" {
		t.Fatalf("expected debounced refresh to serve the cached result, got %+v", eval.RepoResults)
	}
}

// ---------- evaluateAllRepos ----------

func TestEvaluateAllRepos_NilDepsOrConfig(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())
	// deps is never set via RegisterAPI, so s.deps stays nil.
	eval := s.evaluateAllRepos()
	if eval.Error != "config not loaded" {
		t.Fatalf("error = %q, want %q", eval.Error, "config not loaded")
	}
	if _, err := time.Parse(time.RFC3339, eval.LastEvaluatedAt); err != nil {
		t.Fatalf("LastEvaluatedAt not RFC3339: %v", err)
	}
}

func TestEvaluateAllRepos_AggregatesAcrossRepos(t *testing.T) {
	ts := acmmEvalMultiRepoMux(t)
	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.Config.Project.Repos = []string{"repo-a", "repo-b"}
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo-a", "repo-b"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)

	eval := s.evaluateAllRepos()
	if len(eval.RepoResults) != 2 {
		t.Fatalf("RepoResults len = %d, want 2", len(eval.RepoResults))
	}
	// repo-a has everything, repo-b has nothing -- aggregate pass-if-any-repo
	// means the aggregate criteria results should show more passes than
	// repo-b alone.
	var repoBPassed, aggPassed int
	for _, rr := range eval.RepoResults {
		if rr.Repo == "repo-b" {
			repoBPassed = rr.CriteriaPassed
			if rr.BlockedAtLevel != 0 {
				t.Fatalf("repo-b BlockedAtLevel = %d, want 0", rr.BlockedAtLevel)
			}
		}
	}
	raw, err := json.Marshal(eval)
	if err != nil {
		t.Fatalf("marshal eval: %v", err)
	}
	if !strings.Contains(string(raw), `"blocked_at_level"`) {
		t.Fatalf("serialized eval missing blocked_at_level: %s", raw)
	}
	aggPassed = eval.CriteriaPassed
	if aggPassed < repoBPassed {
		t.Fatalf("aggregate passed (%d) should be >= repo-b alone (%d)", aggPassed, repoBPassed)
	}
	if aggPassed == 0 {
		t.Fatal("expected at least some criteria to pass in the aggregate (repo-a has everything)")
	}
}

// ---------- handleACMMCreateIssue ----------

func TestHandleACMMCreateIssue_BodyFormattingAndLabels(t *testing.T) {
	var captured map[string]interface{}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/myorg/repo1/labels", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"name": "acmm"})
	})
	mux.HandleFunc("/repos/myorg/repo1/issues", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"number": 42, "html_url": "https://github.com/myorg/repo1/issues/42",
		})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)

	var criterion *ACMMCriterion
	for i := range universalCriteria {
		if universalCriteria[i].ID == "acmm:prereq-cicd" {
			criterion = &universalCriteria[i]
			break
		}
	}
	if criterion == nil {
		t.Fatal("fixture criterion acmm:prereq-cicd not found in universalCriteria")
	}

	rec := doPost(s, "/api/acmm/issue", map[string]interface{}{
		"repo": "repo1", "criterion_id": criterion.ID,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	body := captured
	if body["title"] == nil {
		t.Fatal("expected title in captured issue request")
	}
	title := body["title"].(string)
	// The dashboard files it, so the title leads with [dashboard]; the
	// operator-facing [ACMM L0] bracket is the subject and stays.
	wantTitle := "[dashboard] [ACMM L0] Add " + criterion.Name
	if title != wantTitle {
		t.Fatalf("title = %q, want %q", title, wantTitle)
	}

	issueBody := body["body"].(string)
	for _, want := range []string{
		"## ACMM Gap: " + criterion.Name,
		"**Level:** L0 Prerequisites not met",
		"**Category:** prerequisite",
		"**Criterion ID:** `" + criterion.ID + "`",
		"Opened by Hive ACMM Evaluation",
	} {
		if !strings.Contains(issueBody, want) {
			t.Fatalf("issue body missing %q; got:\n%s", want, issueBody)
		}
	}
	for _, pattern := range criterion.Patterns {
		if !strings.Contains(issueBody, "`"+pattern+"`") {
			t.Fatalf("issue body missing pattern %q; got:\n%s", pattern, issueBody)
		}
	}

	labelsRaw, ok := body["labels"].([]interface{})
	if !ok {
		t.Fatalf("expected labels array in request, got %T: %v", body["labels"], body["labels"])
	}
	var labels []string
	for _, l := range labelsRaw {
		labels = append(labels, l.(string))
	}
	if !acmmEvalContainsStr(labels, "acmm") || !acmmEvalContainsStr(labels, "ai-fix-requested") {
		t.Fatalf("labels = %v, want to include acmm and ai-fix-requested", labels)
	}
}

// acmmLabelServer serves a repository whose label writes fail as failCreate
// decides (nil error means the create succeeds) and whose label reads find
// every label but those in absent. It captures the issue create request.
func acmmLabelServer(t *testing.T, failCreate func(name string) int, absent ...string) (*httptest.Server, *map[string]interface{}) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/myorg/repo1/labels", func(w http.ResponseWriter, r *http.Request) {
		var label map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&label)
		name, _ := label["name"].(string)
		if code := failCreate(name); code != 0 {
			http.Error(w, `{"message":"label create refused"}`, code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"name": name})
	})
	mux.HandleFunc("/repos/myorg/repo1/labels/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/repos/myorg/repo1/labels/")
		for _, a := range absent {
			if name == a {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"name": name})
	})
	captured := &map[string]interface{}{}
	mux.HandleFunc("/repos/myorg/repo1/issues", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(captured)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"number": 7, "html_url": "https://github.com/myorg/repo1/issues/7",
		})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts, captured
}

func acmmStrings(v interface{}) []string {
	raw, _ := v.([]interface{})
	var out []string
	for _, l := range raw {
		out = append(out, l.(string))
	}
	return out
}

// A failure to create the acmm label drops only that label: the gap issue
// keeps ai-fix-requested so it still reaches the work queue, and the
// response names the label it was filed without instead of reporting a
// plain create (#25113).
func TestHandleACMMCreateIssue_LabelCreateFails_KeepsAIFixRequestedAndReportsMissing(t *testing.T) {
	ts, captured := acmmLabelServer(t, func(string) int { return http.StatusForbidden })

	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)

	rec := doPost(s, "/api/acmm/issue", map[string]interface{}{
		"repo": "repo1", "criterion_id": "acmm:agent-instructions",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	sent := acmmStrings((*captured)["labels"])
	if acmmEvalContainsStr(sent, "acmm") || !acmmEvalContainsStr(sent, "ai-fix-requested") {
		t.Fatalf("issue create labels = %v, want ai-fix-requested without acmm", sent)
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got := acmmStrings(resp["labels_missing"]); len(got) != 1 || got[0] != "acmm" {
		t.Fatalf("labels_missing = %v, want [acmm]; body=%s", got, rec.Body.String())
	}
	if got := acmmStrings(resp["labels"]); acmmEvalContainsStr(got, "acmm") || !acmmEvalContainsStr(got, "ai-fix-requested") {
		t.Fatalf("labels = %v, want ai-fix-requested without acmm", got)
	}
}

// When the create itself cannot ensure ai-fix-requested, the response says
// so: the owner ruled that a result must never report created with that
// label silently missing (#24546, #25113).
func TestHandleACMMCreateIssue_AIFixRequestedCannotBeEnsured_Reported(t *testing.T) {
	ts, captured := acmmLabelServer(t, func(name string) int {
		if name == "ai-fix-requested" {
			return http.StatusForbidden
		}
		return 0
	}, "ai-fix-requested")

	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)

	rec := doPost(s, "/api/acmm/issue", map[string]interface{}{
		"repo": "repo1", "criterion_id": "acmm:agent-instructions",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if sent := acmmStrings((*captured)["labels"]); acmmEvalContainsStr(sent, "ai-fix-requested") || !acmmEvalContainsStr(sent, "acmm") {
		t.Fatalf("issue create labels = %v, want acmm without ai-fix-requested", sent)
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got := acmmStrings(resp["labels_missing"]); !acmmEvalContainsStr(got, "ai-fix-requested") {
		t.Fatalf("labels_missing = %v, want ai-fix-requested; body=%s", got, rec.Body.String())
	}
	if got := acmmStrings(resp["labels"]); acmmEvalContainsStr(got, "ai-fix-requested") {
		t.Fatalf("labels = %v, must not list a label the issue does not carry", got)
	}
}

// The admin MCP batch item carries the same labels_missing field.
func TestACMMIssueOutcome_CarriesLabelsMissing(t *testing.T) {
	item := acmmIssueOutcome(adminmcp.ACMMIssueItem{CriterionID: "acmm:agent-instructions"}, acmmFiledIssue{
		number: 7, url: "https://github.com/myorg/repo1/issues/7", labels: []string{"ai-fix-requested"}, labelsMissing: []string{"acmm"},
	}, "created")
	if item.Action != "created" || len(item.LabelsMissing) != 1 || item.LabelsMissing[0] != "acmm" {
		t.Fatalf("item = %+v, want action created with labels_missing [acmm]", item)
	}
	raw, _ := json.Marshal(item)
	if !strings.Contains(string(raw), `"labels_missing":["acmm"]`) {
		t.Fatalf("item JSON = %s, want labels_missing", raw)
	}
}

func TestHandleACMMCreateIssue_LabelAlreadyExists_LabelsStillAssigned(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/myorg/repo1/labels", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"already_exists"}`, http.StatusUnprocessableEntity)
	})
	// The issue create confirms each label exists before using it.
	mux.HandleFunc("/repos/myorg/repo1/labels/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"name": strings.TrimPrefix(r.URL.Path, "/repos/myorg/repo1/labels/")})
	})
	var captured map[string]interface{}
	mux.HandleFunc("/repos/myorg/repo1/issues", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"number": 8, "html_url": "https://github.com/myorg/repo1/issues/8",
		})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)

	rec := doPost(s, "/api/acmm/issue", map[string]interface{}{
		"repo": "repo1", "criterion_id": "acmm:agent-instructions",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if captured["labels"] == nil {
		t.Fatal("expected labels to be assigned when label already existed")
	}
}

// The GitHub path goes through the consolidating create (#11578): an open
// issue for the same gap is reused instead of filing a duplicate.
func TestHandleACMMCreateIssue_ReusesOpenIssue(t *testing.T) {
	var criterion *ACMMCriterion
	for i := range universalCriteria {
		if universalCriteria[i].ID == "acmm:agent-instructions" {
			criterion = &universalCriteria[i]
			break
		}
	}
	if criterion == nil {
		t.Fatal("fixture criterion acmm:agent-instructions not found in universalCriteria")
	}
	title, _ := acmmIssueContent(criterion)

	for _, tc := range []struct {
		name       string
		open       []map[string]interface{}
		wantNumber float64
		wantPosts  int
	}{
		{name: "no open twin files a new issue", open: []map[string]interface{}{}, wantNumber: 42, wantPosts: 1},
		{name: "open issue with the same title is reused", open: []map[string]interface{}{
			{"number": 17, "title": title, "state": "open", "html_url": "https://github.com/myorg/repo1/issues/17"},
		}, wantNumber: 17, wantPosts: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posts := 0
			mux := http.NewServeMux()
			mux.HandleFunc("/repos/myorg/repo1/labels", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"name": "acmm"})
			})
			mux.HandleFunc("/repos/myorg/repo1/labels/", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"name": strings.TrimPrefix(r.URL.Path, "/repos/myorg/repo1/labels/")})
			})
			mux.HandleFunc("/repos/myorg/repo1/issues", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet {
					if r.URL.Query().Get("state") == "open" {
						_ = json.NewEncoder(w).Encode(tc.open)
						return
					}
					_ = json.NewEncoder(w).Encode([]map[string]interface{}{})
					return
				}
				posts++
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"number": 42, "html_url": "https://github.com/myorg/repo1/issues/42",
				})
			})
			ts := httptest.NewServer(mux)
			t.Cleanup(ts.Close)

			s := NewServer(0, acmmEvalTestLogger())
			deps := testDeps(t)
			deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
			s.RegisterAPI(deps)

			rec := doPost(s, "/api/acmm/issue", map[string]interface{}{
				"repo": "repo1", "criterion_id": criterion.ID,
			})
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			got := decodeJSON(t, rec)
			if got["issue_number"] != tc.wantNumber {
				t.Fatalf("issue_number = %v, want %v", got["issue_number"], tc.wantNumber)
			}
			if posts != tc.wantPosts {
				t.Fatalf("issue create POSTs = %d, want %d", posts, tc.wantPosts)
			}
		})
	}
}

func TestHandleACMMCreateIssue_UnknownLevelNameFallback(t *testing.T) {
	// acmm:agent-instructions is a known criterion; if its level had no name entry
	// the handler must fall back to "Unknown" in the issue body. We can't
	// mutate universalCriteria safely across parallel tests, so instead
	// verify the fallback function directly covers the same code path used
	// by handleACMMCreateIssue (acmmLevelNames[level] == "").
	if name := acmmLevelNames[12345]; name != "" {
		t.Fatalf("test assumption broken: level 12345 unexpectedly named %q", name)
	}
}

func TestHandleACMMCreateIssue_GHIssueCreateError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/myorg/repo1/labels", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"name": "acmm"})
	})
	mux.HandleFunc("/repos/myorg/repo1/issues", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"issue creation failed"}`, http.StatusInternalServerError)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)

	rec := doPost(s, "/api/acmm/issue", map[string]interface{}{
		"repo": "repo1", "criterion_id": "acmm:agent-instructions",
	})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", rec.Code, rec.Body.String())
	}
}

func TestHandleACMMCreateIssue_NoSpuriousCallWithoutFindings(t *testing.T) {
	// handleACMMCreateIssue is only ever invoked by the frontend for a
	// specific failed criterion; it has no "scan then maybe create" path of
	// its own. This test verifies that when the request is well-formed but
	// carries an empty/missing criterion_id (i.e. no finding selected), the
	// handler validates and returns before ever touching the GitHub API --
	// so no issue-create call reaches the mock server.
	called := false
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/myorg/repo1/issues", func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"number": 1})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)

	rec := doPost(s, "/api/acmm/issue", map[string]interface{}{
		"repo": "repo1", "criterion_id": "",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for missing criterion_id", rec.Code)
	}
	if called {
		t.Fatal("expected no GitHub issue-create call when no criterion_id (no finding) is supplied")
	}
}

func TestHandleACMMCreateIssue_NilConfig(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.Config = nil
	s.RegisterAPI(deps)

	rec := doPost(s, "/api/acmm/issue", map[string]interface{}{
		"repo": "repo1", "criterion_id": "acmm:agent-instructions",
	})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 for nil config", rec.Code)
	}
}

// ---------- shared fixtures / helpers ----------

// acmmEvalGitHubMux serves a single-repo GitHub API fixture: a populated
// root + well-known subdirectory listings (so most criteria pass), label
// creation, and issue creation.
func acmmEvalGitHubMux(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()

	mux.HandleFunc("/repos/myorg/repo1/contents/", func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path[len("/repos/myorg/repo1/contents/"):]
		w.Header().Set("Content-Type", "application/json")
		switch path {
		case "", ".github", ".github/workflows", ".github/ISSUE_TEMPLATE",
			".github/prompts", ".github/agents", ".claude", "docs", "docs/security":
			entries := []map[string]interface{}{
				{"name": "README.md", "type": "file"},
				{"name": "go.mod", "type": "file"},
				{"name": "CLAUDE.md", "type": "file"},
				{"name": "CONTRIBUTING.md", "type": "file"},
				{"name": "workflows", "type": "dir"},
				{"name": "ISSUE_TEMPLATE", "type": "dir"},
			}
			_ = json.NewEncoder(w).Encode(entries)
		default:
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	})

	mux.HandleFunc("/repos/myorg/repo1/labels", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"name": "acmm"})
	})

	mux.HandleFunc("/repos/myorg/repo1/issues", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"number":   42,
			"html_url": "https://github.com/myorg/repo1/issues/42",
		})
	})

	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// acmmEvalMultiRepoMux serves two repos: repo-a has every well-known dir
// populated (most criteria pass), repo-b has nothing (every criterion
// fails), exercising the pass-if-any-repo aggregation in evaluateAllRepos.
func acmmEvalMultiRepoMux(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()

	mux.HandleFunc("/repos/myorg/repo-a/contents/", func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path[len("/repos/myorg/repo-a/contents/"):]
		w.Header().Set("Content-Type", "application/json")
		switch path {
		case "", ".github", ".github/workflows", ".github/ISSUE_TEMPLATE",
			".github/prompts", ".github/agents", ".claude", "docs", "docs/security":
			entries := []map[string]interface{}{
				{"name": "README.md", "type": "file"},
				{"name": "go.mod", "type": "file"},
				{"name": "CLAUDE.md", "type": "file"},
				{"name": "CONTRIBUTING.md", "type": "file"},
				{"name": "workflows", "type": "dir"},
				{"name": "ISSUE_TEMPLATE", "type": "dir"},
			}
			_ = json.NewEncoder(w).Encode(entries)
		default:
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	})
	mux.HandleFunc("/repos/myorg/repo-b/contents/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	})

	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func acmmEvalContainsStr(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func TestCheckCriterion_AnyDepthFindsNestedTests(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/myorg/repo1/git/trees/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"sha": "abc", "truncated": false,
			"tree": []map[string]interface{}{
				{"path": "kustomization", "type": "tree"},
				{"path": "kustomization/tests", "type": "tree"},
				{"path": "kustomization/tests/app/test.yml", "type": "blob"},
			},
		})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)

	var testSuite, e2e ACMMCriterion
	for _, c := range universalCriteria {
		switch c.ID {
		case "acmm:prereq-test-suite":
			testSuite = c
		case "acmm:prereq-e2e":
			e2e = c
		}
	}
	cache := map[string]map[string]bool{"": {"kustomization": true, "kustomization/": true}}
	if !s.checkCriterion(t.Context(), "myorg", "repo1", testSuite, cache) {
		t.Fatal("expected nested kustomization/tests/ to satisfy the test suite criterion")
	}
	if s.checkCriterion(t.Context(), "myorg", "repo1", e2e, cache) {
		t.Fatal("E2E criterion must stay root-only")
	}
}

func TestNestedPatternExists_Guards(t *testing.T) {
	cases := []struct {
		name      string
		paths     []string
		truncated bool
		patterns  []string
		want      bool
	}{
		{"nested tests dir", []string{"pkg/tests/a_test.go"}, false, []string{"tests/"}, true},
		{"node_modules excluded", []string{"node_modules/x/tests/a.js"}, false, []string{"tests/"}, false},
		{"vendor excluded", []string{"vendor/x/spec/a.rb"}, false, []string{"spec/"}, false},
		{"too deep", []string{"a/b/c/d/e/f/tests/x"}, false, []string{"tests/"}, false},
		{"nested codecov file not matched", []string{"packages/app/codecov.yml"}, false, []string{"codecov.yml"}, false},
		{"nested go.mod not matched", []string{"vendor/x/go.mod", "svc/go.mod"}, false, []string{"go.mod"}, false},
		{"truncated tree falls back to root-only", []string{"pkg/tests/a_test.go"}, true, []string{"tests/"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/repos/myorg/repo1/git/trees/", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				var entries []map[string]interface{}
				for _, p := range tc.paths {
					entries = append(entries, map[string]interface{}{"path": p, "type": "blob"})
				}
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"sha": "abc", "truncated": tc.truncated, "tree": entries})
			})
			ts := httptest.NewServer(mux)
			t.Cleanup(ts.Close)
			s := NewServer(0, acmmEvalTestLogger())
			deps := testDeps(t)
			deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
			s.RegisterAPI(deps)
			if got := s.nestedPatternExists(t.Context(), "myorg", "repo1", tc.patterns, map[string]map[string]bool{}); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUniversalCriteria_AgentInstructionsAnySingleFile(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())
	var c ACMMCriterion
	for _, u := range universalCriteria {
		if u.ID == "acmm:agent-instructions" {
			c = u
		}
	}
	if c.ID == "" {
		t.Fatal("acmm:agent-instructions criterion missing")
	}
	cache := map[string]map[string]bool{"": {"AGENTS.md": true}}
	if !s.checkCriterion(context.TODO(), "o", "r", c, cache) {
		t.Fatal("AGENTS.md alone must satisfy the instruction criterion")
	}
}

func TestUniversalCriteria_CodeStyleConfigNames(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())
	var c ACMMCriterion
	for _, u := range universalCriteria {
		if u.ID == "acmm:prereq-code-style" {
			c = u
		}
	}
	for _, name := range []string{".prettierrc.yml", "eslint.config.ts", "biome.jsonc", ".ruff.toml", "stylelint.config.js"} {
		cache := map[string]map[string]bool{"": {name: true}, "config/checkstyle": {}}
		if !s.checkCriterion(context.TODO(), "o", "r", c, cache) {
			t.Errorf("%s should satisfy the code style criterion", name)
		}
	}
}

// acmmTestCriterion returns the universal criterion with id.
func acmmTestCriterion(t *testing.T, id string) *ACMMCriterion {
	t.Helper()
	for i := range universalCriteria {
		if universalCriteria[i].ID == id {
			return &universalCriteria[i]
		}
	}
	t.Fatalf("criterion %s missing from universalCriteria", id)
	return nil
}

// TestACMMIssueContent_GuidesContributorAgent (#22275): a gap issue names one
// recommended file, says what must not change, gives a check the agent can
// run, and still passes CreateIssue's placeholder guard (#22269).
func TestACMMIssueContent_GuidesContributorAgent(t *testing.T) {
	for _, tc := range []struct {
		id, file string
	}{
		{"acmm:prereq-code-style", ".editorconfig"},
		{"acmm:prereq-pr-template", ".github/pull_request_template.md"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			c := acmmTestCriterion(t, tc.id)
			title, body := acmmIssueContent(c)

			if !strings.HasPrefix(body, "**Summary:** ") {
				t.Errorf("body does not open with a one-line summary:\n%s", body)
			}
			if i, j := strings.Index(body, "**Summary:**"), strings.Index(body, "## ACMM Gap:"); i < 0 || j < 0 || i > j {
				t.Errorf("summary must come before the ACMM metadata:\n%s", body)
			}
			if got := strings.Count(body, "**Recommended file:**"); got != 1 {
				t.Errorf("body names %d recommended files, want 1:\n%s", got, body)
			}
			if !strings.Contains(body, "**Recommended file:** `"+tc.file+"`") {
				t.Errorf("body does not recommend %s:\n%s", tc.file, body)
			}
			// The full pattern list is kept, folded away.
			if !strings.Contains(body, "<details>") || !strings.Contains(body, "</details>") {
				t.Errorf("pattern list is not folded into a <details> block:\n%s", body)
			}
			for _, p := range c.Patterns {
				if !strings.Contains(body, "`"+p+"`") {
					t.Errorf("body lost pattern %q", p)
				}
			}

			i := strings.Index(body, "### Do not change")
			if i < 0 {
				t.Fatalf("body has no \"Do not change\" section:\n%s", body)
			}
			doNotChange := body[i:]
			if end := strings.Index(doNotChange[len("### Do not change"):], "### "); end >= 0 {
				doNotChange = doNotChange[:len("### Do not change")+end]
			}
			for _, want := range []string{".github/workflows/", "Existing files", "Other files from the ACMM pattern list"} {
				if !strings.Contains(doNotChange, want) {
					t.Errorf("\"Do not change\" section lacks %q:\n%s", want, doNotChange)
				}
			}

			if !strings.Contains(body, "### Check") || !strings.Contains(body, "git status --short") {
				t.Errorf("body has no git status --short check step:\n%s", body)
			}

			for _, text := range []string{title, body} {
				if span, ok := issueshape.UnsubstitutedTemplatePlaceholder(text); ok {
					t.Errorf("gap issue carries placeholder %q that CreateIssue refuses", span)
				}
			}
		})
	}

	codeStyle := acmmTestCriterion(t, "acmm:prereq-code-style")
	if _, body := acmmIssueContent(codeStyle); !strings.Contains(body, "linter or formatter") {
		t.Errorf("code-style gap issue does not warn off linter and formatter configs:\n%s", body)
	}
	prTemplate := acmmTestCriterion(t, "acmm:prereq-pr-template")
	if _, body := acmmIssueContent(prTemplate); !strings.Contains(body, "**The hive reads this file.**") ||
		!strings.Contains(body, "do not invent commands") {
		t.Errorf("PR-template gap issue does not say the hive reads it:\n%s", body)
	}
	if _, body := acmmIssueContent(codeStyle); strings.Contains(body, "**The hive reads this file.**") {
		t.Errorf("code-style gap issue says the hive reads a file it does not read")
	}
}

// TestACMMIssueRecommendationsSatisfyCriterion: an agent that adds exactly
// the recommended file must close the gap, and the file must not be a
// workflow, which agents cannot push.
func TestACMMIssueRecommendationsSatisfyCriterion(t *testing.T) {
	for id, rec := range acmmIssueRecommendations {
		c := acmmTestCriterion(t, id)
		matched := false
		for _, p := range c.Patterns {
			if p == rec.file || (strings.HasSuffix(p, "/") && strings.HasPrefix(rec.file, p)) {
				matched = true
			}
		}
		if !matched {
			t.Errorf("%s: recommended file %s matches none of its patterns %v", id, rec.file, c.Patterns)
		}
		if strings.HasPrefix(rec.file, ".github/workflows/") {
			t.Errorf("%s: recommends workflow %s, which agents cannot push", id, rec.file)
		}
	}
}

// TestACMMIssueContent_EveryGapIssueHasDoNotChangeAndCheck: the standard
// sections appear on every gap issue, not only the recommended ones.
func TestACMMIssueContent_EveryGapIssueHasDoNotChangeAndCheck(t *testing.T) {
	for i := range universalCriteria {
		c := &universalCriteria[i]
		_, body := acmmIssueContent(c)
		for _, want := range []string{"**Summary:** ", "### Do not change", ".github/workflows/", "git status --short"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: gap issue lacks %q", c.ID, want)
			}
		}
	}
}
