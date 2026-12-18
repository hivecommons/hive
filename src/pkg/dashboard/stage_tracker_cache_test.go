package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
)

// TestStageTrackerListsSidelinedItems pins the completeness fix of
// hivecommons/hive#12682: the issues the enumeration parks in a work-detail
// bucket (claimed, covered by a PR, advisory, filtered) and the PRs it
// sidelines (drafts, exempt labels) are rows too, with the bucket named,
// the labels carried, and a stage derived from the bucket when neither a
// stage label nor a store record exists. Nothing is listed twice. Standing
// meta issues (hive_advisory, dependency_dashboard) are listed too: the
// tracker is the canonical open-items set the Overview tile counts
// (hivecommons/hive#13434), so its total equals the tile's by construction.
// The SPA does not draw them as rows (stage_tracker_standing_meta_test.go).
func TestStageTrackerListsSidelinedItems(t *testing.T) {
	now := time.Date(2026, 10, 17, 9, 0, 0, 0, time.UTC)
	s, store := stageTrackerFixture(t, now)
	created := now.Add(-3 * 24 * time.Hour)

	s.statusMu.Lock()
	repo := &s.status.Repos[0]
	repo.NonActionableIssues = []any{
		github.RepoWorkIssue{Repo: "acme/console", Number: 9, Title: "Covered, unlabelled", Author: "mina", Labels: []string{"kind/bug"}, Bucket: "claimed_by_pr", Reason: "Open external PR #103 covers this issue", CreatedAt: created,
			LinkedPRs: []github.IssueLinkedPR{{Number: 103, State: "open"}}},
		&github.RepoWorkIssue{Repo: "acme/console", Number: 10, Title: "Advisory", Author: "hive-app[bot]", Labels: []string{"hive-advisory"}, Bucket: "hive_advisory", Reason: "Hive advisory report", CreatedAt: created},
		github.RepoWorkIssue{Repo: "acme/console", Number: 11, Title: "Parked on a person", Author: "mina", Labels: []string{"needs-human", "stage/085-needs-decision"}, Bucket: "filtered", Reason: "needs-human", CreatedAt: created},
		github.RepoWorkIssue{Repo: "acme/console", Number: 12, Title: "Live claim", Author: "mina", Bucket: "claimed", Reason: "Live issue claim by alice", CreatedAt: created},
		// Already an actionable row: must not be duplicated.
		github.RepoWorkIssue{Repo: "acme/console", Number: 8, Title: "Flaky test (dup)", Bucket: "filtered"},
	}
	repo.NonActionablePrs = []any{
		github.RepoWorkPR{Repo: "acme/console", Number: 106, Title: "WIP draft", Author: "zoe", Labels: []string{"author/clanker"}, Draft: true, HiveAttributed: true, Bucket: "draft", Reason: "Draft", CreatedAt: created},
		&github.RepoWorkPR{Repo: "acme/console", Number: 107, Title: "Exempt", Author: "pat", Labels: []string{"do-not-merge"}, Bucket: "filtered", Reason: "Exempt label", CreatedAt: created},
	}
	s.statusMu.Unlock()

	resp := s.buildStageTracker(s.status, store, now)
	if len(resp.Items) != 14 {
		t.Fatalf("items = %d, want 14 (8 fixture + 4 parked issues + 2 sidelined PRs)", len(resp.Items))
	}
	seen := map[string]int{}
	for _, it := range resp.Items {
		seen[it.Kind+"#"+strconv.Itoa(it.Number)]++
	}
	for k, n := range seen {
		if n != 1 {
			t.Fatalf("%s listed %d times", k, n)
		}
	}
	issue9 := trackerItem(t, resp, "issue", 9)
	if issue9.Stage != trackerNumberCoveredByPR || issue9.Bucket != "claimed_by_pr" || issue9.BucketReason == "" || len(issue9.Labels) != 1 || issue9.CreatedAt == nil || !issue9.CreatedAt.Equal(created) {
		t.Fatalf("issue9 = %+v", issue9)
	}
	if len(issue9.LinkedPRs) != 1 || issue9.LinkedPRs[0].Number != 103 || issue9.LinkedPRs[0].Title != "Relay PR" {
		t.Fatalf("issue9 linked PRs = %+v", issue9.LinkedPRs)
	}
	issue10 := trackerItem(t, resp, "issue", 10)
	if issue10.Stage != 0 || issue10.Bucket != "hive_advisory" || issue10.AuthorKind != authorKindHive || issue10.Caption != "No stage recorded yet" {
		t.Fatalf("issue10 = %+v", issue10)
	}
	issue11 := trackerItem(t, resp, "issue", 11)
	// A pre-045 issue still wearing 085 keeps that stage until the reconciler
	// re-stages it; the tracker flags the mismatch as mirrored.
	if issue11.Stage != trackerNumberNeedsDecision || !issue11.Mirrored || !hasMod(issue11, modNeedsHuman) {
		t.Fatalf("label beats bucket: issue11 = %+v", issue11)
	}
	if issue12 := trackerItem(t, resp, "issue", 12); issue12.Stage != trackerNumberClaimed {
		t.Fatalf("issue12 stage = %d, want claimed", issue12.Stage)
	}
	if issue8 := trackerItem(t, resp, "issue", 8); issue8.Title != "Flaky test" || issue8.Bucket != "" {
		t.Fatalf("actionable row wins over its work-detail echo: %+v", issue8)
	}
	pr106 := trackerItem(t, resp, "pr", 106)
	if !hasMod(pr106, modDraft) || pr106.Bucket != "draft" || pr106.AuthorKind != authorKindClanker || pr106.AuthorKindSource != authorKindSrcLabel || pr106.Lane != laneContributor {
		t.Fatalf("draft pr106 = %+v", pr106)
	}
	if pr107 := trackerItem(t, resp, "pr", 107); pr107.Bucket != "filtered" || pr107.BucketReason != "Exempt label" || pr107.Stage != 0 {
		t.Fatalf("exempt pr107 = %+v", pr107)
	}
}

func TestStageTrackerMarksFailedEnumerationCountsStale(t *testing.T) {
	s, _ := stageTrackerFixture(t, time.Date(2026, 12, 14, 11, 24, 0, 0, time.UTC))
	get := func(ifNoneMatch string) (issues, prs int, reason, etag string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/stage-tracker", nil)
		req.Header.Set("If-None-Match", ifNoneMatch)
		rr := httptest.NewRecorder()
		s.handleStageTracker(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("stage tracker returned %d: %s", rr.Code, rr.Body.String())
		}
		var payload struct {
			Issues int    `json:"open_issues"`
			PRs    int    `json:"open_prs"`
			Reason string `json:"open_counts_stale_reason"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload.Issues, payload.PRs, payload.Reason, rr.Header().Get("ETag")
	}

	if issues, prs, reason, _ := get(""); issues == 0 || prs == 0 || reason != "" {
		t.Fatalf("initial good scan: issues=%d prs=%d stale reason=%q", issues, prs, reason)
	}

	cfg := &config.Config{Project: config.ProjectConfig{Org: "acme", Repos: []string{"console", "hive"}}}
	gov := governor.New(cfg.Governor, cfg.Agents, nil)
	empty := &github.ActionableResult{
		TotalByRepo: map[string]github.RepoCounts{"console": {}, "hive": {}},
	}
	publish := func(result *github.ActionableResult) {
		s.UpdateStatus(BuildFrontendStatus(gov.GetState(), result, nil, cfg, nil, gov, nil, nil, t.Context(), nil))
	}

	// When the first enumeration fails outright, there is no last-good
	// result to pass to the status builder.
	publish(nil)
	_, _, reason, etag := get("")
	if reason == "" {
		t.Fatal("a failed scan must not present empty counts as complete")
	}
	if _, _, cachedReason, _ := get(""); cachedReason != reason {
		t.Fatalf("cached response lost or changed the stale reason: %q", cachedReason)
	}

	// A later successful scan may really be empty. It must clear the
	// warning and invalidate the browser's cached response even at 0/0.
	publish(empty)
	if issues, prs, reason, _ := get(etag); issues != 0 || prs != 0 || reason != "" {
		t.Fatalf("recovered empty scan: issues=%d prs=%d stale reason=%q", issues, prs, reason)
	}
}

// TestStageTrackerCacheServesWithoutGitHub proves the cache contract:
// the first request builds (source=fresh), later requests inside the TTL
// are byte-identical cache hits with the same ETag, If-None-Match answers
// 304, the TTL knob rebuilds once it lapses, and a GitHub client that
// counts every request sees zero throughout. The REST accounting lists the
// endpoint with Charged 0.
func TestStageTrackerCacheServesWithoutGitHub(t *testing.T) {
	now := time.Date(2026, 10, 17, 9, 0, 0, 0, time.UTC)
	s, _ := stageTrackerFixture(t, now)
	deps := testDeps(t)
	deps.Config.Dashboard.StageTracker.CacheTTLS = 20
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("stage tracker reached GitHub: %s %s", r.Method, r.URL.Path)
		http.Error(w, "unexpected", http.StatusTeapot)
	}))
	t.Cleanup(gh.Close)
	deps.GHClient = github.NewClientForTest(gh.URL, "acme", []string{"console"}, covBLogger())
	s.deps = deps

	get := func(ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/stage-tracker", nil)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rr := httptest.NewRecorder()
		s.handleStageTracker(rr, req)
		return rr
	}
	before := stageTrackerRESTAccounting()
	first := get("")
	if first.Code != http.StatusOK || first.Header().Get("ETag") == "" || first.Header().Get("X-Hive-Stage-Tracker-Source") != "fresh" {
		t.Fatalf("first: %d etag=%q src=%q", first.Code, first.Header().Get("ETag"), first.Header().Get("X-Hive-Stage-Tracker-Source"))
	}
	if cc := first.Header().Get("Cache-Control"); cc != "private, max-age=20" {
		t.Fatalf("Cache-Control = %q", cc)
	}
	var fresh StageTrackerResponse
	if err := json.Unmarshal(first.Body.Bytes(), &fresh); err != nil {
		t.Fatal(err)
	}
	if fresh.Source != "fresh" || fresh.CacheTTLSeconds != 20 || fresh.GeneratedAt.IsZero() || len(fresh.Items) != 8 {
		t.Fatalf("fresh payload: source=%q ttl=%d at=%v items=%d", fresh.Source, fresh.CacheTTLSeconds, fresh.GeneratedAt, len(fresh.Items))
	}
	etag := first.Header().Get("ETag")
	if first.Header().Get("X-Hive-Stage-Tracker-Generated-At") == "" || first.Header().Get("Last-Modified") == "" {
		t.Fatalf("200 lacks generated-at headers: %v", first.Header())
	}
	wantAt := first.Header().Get("X-Hive-Stage-Tracker-Generated-At")

	second := get("")
	if second.Code != http.StatusOK || second.Header().Get("ETag") != etag || second.Header().Get("X-Hive-Stage-Tracker-Source") != "cache" {
		t.Fatalf("second: %d etag=%q src=%q", second.Code, second.Header().Get("ETag"), second.Header().Get("X-Hive-Stage-Tracker-Source"))
	}
	var cached StageTrackerResponse
	if err := json.Unmarshal(second.Body.Bytes(), &cached); err != nil {
		t.Fatal(err)
	}
	if cached.Source != "cache" || !cached.GeneratedAt.Equal(fresh.GeneratedAt) || len(cached.Items) != len(fresh.Items) {
		t.Fatalf("cached payload: source=%q at=%v (fresh %v)", cached.Source, cached.GeneratedAt, fresh.GeneratedAt)
	}
	if ma := second.Header().Get("Cache-Control"); !strings.HasPrefix(ma, "private, max-age=") {
		t.Fatalf("second Cache-Control = %q", ma)
	}
	if third := get(etag); third.Code != http.StatusNotModified || third.Body.Len() != 0 {
		t.Fatalf("If-None-Match: %d body=%d", third.Code, third.Body.Len())
	} else {
		at, err := time.Parse(time.RFC3339Nano, third.Header().Get("X-Hive-Stage-Tracker-Generated-At"))
		if err != nil || !at.Equal(fresh.GeneratedAt) || third.Header().Get("X-Hive-Stage-Tracker-Generated-At") != wantAt {
			t.Fatalf("304 generated-at header %q (err %v), want %q", third.Header().Get("X-Hive-Stage-Tracker-Generated-At"), err, wantAt)
		}
		if _, err := http.ParseTime(third.Header().Get("Last-Modified")); err != nil {
			t.Fatalf("304 Last-Modified %q: %v", third.Header().Get("Last-Modified"), err)
		}
		if third.Header().Get("X-Hive-Stage-Tracker-Source") == "" {
			t.Fatal("304 lacks the Source header")
		}
	}
	if miss := get(`"nope"`); miss.Code != http.StatusOK {
		t.Fatalf("stale validator: %d", miss.Code)
	}

	// Past the TTL the next request rebuilds.
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache.generatedAt = s.stageTrackerCache.generatedAt.Add(-21 * time.Second)
	s.stageTrackerCacheMu.Unlock()
	// The rebuilt payload differs only in generated_at, which the ETag
	// excludes, so the revalidation is a 304 even though the build was fresh.
	if again := get(etag); again.Code != http.StatusNotModified || again.Header().Get("X-Hive-Stage-Tracker-Source") != "fresh" {
		t.Fatalf("after TTL: %d src=%q", again.Code, again.Header().Get("X-Hive-Stage-Tracker-Source"))
	}

	// The REST accounting store is process-wide, so other tests in the
	// package also drive this caller; only the delta from this test counts.
	after := stageTrackerRESTAccounting()
	if after.Requests-before.Requests != 5 || after.Charged != before.Charged || after.NotModified-before.NotModified != 2 {
		t.Fatalf("accounting delta: before=%+v after=%+v", before, after)
	}
}

// stageTrackerRESTAccounting sums the REST accounting rows recorded under the
// stage tracker's caller across endpoints, without a limit that could drop it
// behind busier consumers.
func stageTrackerRESTAccounting() github.RESTConsumer {
	var sum github.RESTConsumer
	sum.Caller = stageTrackerRESTCaller
	for _, c := range github.RESTTopConsumers(1 << 20) {
		if c.Caller == stageTrackerRESTCaller {
			sum.Requests += c.Requests
			sum.Charged += c.Charged
			sum.NotModified += c.NotModified
		}
	}
	return sum
}

func TestStageTrackerCacheTTLDefaultsToEvalInterval(t *testing.T) {
	s := newTestServer()
	deps := testDeps(t)
	deps.Config.Governor.EvalIntervalS = 123
	s.deps = deps
	if got := s.stageTrackerCacheTTL(); got != 123*time.Second {
		t.Fatalf("default ttl = %v, want eval interval", got)
	}
	deps.Config.Dashboard.StageTracker.CacheTTLS = 7
	if got := s.stageTrackerCacheTTL(); got != 7*time.Second {
		t.Fatalf("knob ttl = %v", got)
	}
	s.deps = nil
	if got := s.stageTrackerCacheTTL(); got != 300*time.Second {
		t.Fatalf("no-config ttl = %v", got)
	}
}
