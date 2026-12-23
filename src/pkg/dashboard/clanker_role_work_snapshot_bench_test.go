package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The lane fixture is the size measured on a hosted hive on 2026-12-22, when
// GET /api/contribute/role-work?role=scanner stopped answering inside a
// worker's 15s limit: 15 repositories, about 240 open issues, 130 open pull
// requests and 60 live lane claims.
const (
	laneBenchRepos        = 15
	laneBenchIssues       = 240
	laneBenchPRs          = 130
	laneBenchClaims       = 60
	laneBenchFixQueued    = 20
	laneBenchBeadStores   = 4
	laneBenchBeadsPerRepo = 2000
	laneBenchLogin        = "alice"
	// laneBenchWorkers is the scanner worker pool that polls the lane.
	laneBenchWorkers = 32
	// laneBenchGraceIssues is how many issues are younger than the owner
	// grace (15 minutes) at about one new issue a minute: the ones whose
	// admission reads the forge.
	laneBenchGraceIssues = 15
	// laneBenchForgeLatency is the simulated round trip of one of those
	// reads. It is an assumption, not a measurement of the hosted hive.
	laneBenchForgeLatency = 100 * time.Millisecond
)

// laneBenchServer builds a server whose scanner lane is the measured size:
// actionable issues in the scanner band, owner-authored pull requests returned
// for rework, a fix queue, a file-backed claim ledger with live claims and a
// bead ledger the admission sweep reads.
//
// forgeLatency is slept by the owner-grace hook for each issue younger than
// the grace window, the way the wired hook reads the issue from the forge
// (github.Client.ContributorGraceGuard); the returned counter counts those
// reads.
func laneBenchServer(tb testing.TB, forgeLatency time.Duration) (*Server, *atomic.Int64) {
	tb.Helper()
	dir := tb.TempDir()
	tb.Setenv("HIVE_CONTRIBUTORS_DIR", dir)
	// The override is swapped through the guarded setter: the hub's cleanup
	// loop of an earlier test's server can still be resolving the ledger path
	// on a background goroutine, and a bare assignment races it under -race
	// (hivecommons/hive#25961).
	oldLedger := clankerLaneClaimsPathOverride()
	setClankerLaneClaimsPathOverride(filepath.Join(dir, clankerLaneClaimsFileName))
	tb.Cleanup(func() { setClankerLaneClaimsPathOverride(oldLedger) })

	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	cfg := &config.Config{
		Project: config.ProjectConfig{Org: "myorg", AIAuthor: "bot"},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"scanner":  {Role: "scanner", Enabled: true},
				"reviewer": {Role: "reviewer", Enabled: true},
			},
		},
	}
	cfg.Hub.ClankerAgentRoles = []string{"reviewer", "scanner"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{
		{Login: laneBenchLogin, Role: "scanner"},
		{Login: laneBenchLogin, Role: "reviewer"},
	}
	stores := map[string]*beads.Store{}
	for i := 0; i < laneBenchBeadStores; i++ {
		stores[fmt.Sprintf("agent-%02d", i)] = laneBenchBeadStore(tb, laneBenchBeadsPerRepo, 100000*(i+1))
	}
	s := NewServer(0, logger)
	s.deps = &Dependencies{
		Config:     cfg,
		Logger:     logger,
		BeadStores: stores,
		Scheduler:  scheduler.New(cfg, logger),
		OwnerLogin: func(login string) bool { return login == "owner" },
	}
	forgeReads := &atomic.Int64{}
	s.deps.ContributorHold = func(_ string, _ int, createdAt time.Time) string {
		if createdAt.IsZero() || time.Since(createdAt) >= config.DefaultContributorGrace {
			return ""
		}
		forgeReads.Add(1)
		if forgeLatency > 0 {
			// The simulated round trip itself, not a wait on a condition.
			<-time.After(forgeLatency)
		}
		return ""
	}
	now := time.Now().UTC()
	store := stagelabels.NewStore("", time.Now)
	s.stageStore = store
	s.presenceLookup = func(string) (automerge.ContributorPresence, bool) {
		return automerge.ContributorPresence{}, false
	}
	hub := NewContributeWSHub(logger, s)
	tb.Cleanup(hub.Close)
	s.contributeHub = hub

	profile, err := json.Marshal(&ContributorProfile{GitHubUsername: laneBenchLogin, ContributorID: "c-alice", TrustTier: "trusted"})
	if err != nil {
		tb.Fatalf("marshal profile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, laneBenchLogin+".json"), profile, 0o600); err != nil {
		tb.Fatalf("write profile: %v", err)
	}

	status := minimalPayload()
	status.HiveID = "hive"
	repos := make([]FrontendRepo, laneBenchRepos)
	for i := range repos {
		name := fmt.Sprintf("repo%02d", i)
		repos[i] = FrontendRepo{Name: name, Full: "myorg/" + name}
	}
	for n := 1; n <= laneBenchIssues; n++ {
		r := &repos[n%laneBenchRepos]
		r.ActionableIssues = append(r.ActionableIssues, map[string]any{
			"number": float64(n), "title": fmt.Sprintf("actionable issue %d", n), "author": "bob",
			"url":        fmt.Sprintf("https://github.com/%s/issues/%d", r.Full, n),
			"labels":     []any{"stage/010-actionable", "kind/bug"},
			"created_at": laneBenchIssueCreatedAt(now, n).Format(time.RFC3339),
		})
	}
	for n := 1; n <= laneBenchPRs; n++ {
		number := 10000 + n
		r := &repos[n%laneBenchRepos]
		pr := ghpkg.PullRequest{
			Number: number, Title: fmt.Sprintf("pull request %d", number), Author: "owner",
			HeadSHA: fmt.Sprintf("%040x", number),
			Labels:  []string{"stage/072-returned-to-contributor", "author/clanker"},
		}
		if n%2 == 0 {
			// Half the open pull requests wait on review, not on rework.
			pr.Author = "bot"
			pr.Labels = []string{"stage/040-in-review"}
		} else {
			store.Observe(stagelabels.Key(r.Full, number), stagelabels.ReturnedToContributor, "check-failing:x")
		}
		r.OpenPrs = append(r.OpenPrs, FrontendPR{PullRequest: pr})
	}
	status.Repos = repos
	s.UpdateStatus(status)

	for n := 1; n <= laneBenchFixQueued; n++ {
		number := 20000 + n
		hub.fixQueue().Enqueue("", fixqueue.Item{
			Repo: repos[n%laneBenchRepos].Full, Number: number,
			HeadSHA: fmt.Sprintf("%040x", number), OpenedAt: now.Add(-time.Hour),
		})
	}
	claims := s.clankerLaneClaims()
	for n := 1; n <= laneBenchClaims; n++ {
		role := "scanner"
		if n%3 == 0 {
			role = "reviewer"
		}
		claims.Claim(role, repos[n%laneBenchRepos].Full, n, string(clankerLaneIssues), fmt.Sprintf("%s#worker-%d", laneBenchLogin, n))
	}
	// The stage tracker runs the same admission ladder and is cached for an
	// evaluation interval: build it now, so what a caller measures afterwards
	// is the lane alone.
	if _, ok := s.contributeTrackerItems(context.Background()); !ok {
		tb.Fatal("no stage tracker for the lane fixture")
	}
	forgeReads.Store(0)
	return s, forgeReads
}

// laneBenchIssueCreatedAt makes the first laneBenchGraceIssues issues a few
// minutes old and the rest hours old.
func laneBenchIssueCreatedAt(now time.Time, n int) time.Time {
	if n <= laneBenchGraceIssues {
		return now.Add(-time.Duration(n) * time.Second)
	}
	return now.Add(-time.Duration(n) * time.Hour)
}

// laneBenchBeadStore writes n beads to a new store; one in ten answers to an
// issue identity, as on a mature ledger.
func laneBenchBeadStore(tb testing.TB, n, firstIssue int) *beads.Store {
	tb.Helper()
	dir := tb.TempDir()
	all := make([]map[string]any, 0, n)
	stamp := time.Now().UTC().Format(time.RFC3339)
	for i := 0; i < n; i++ {
		bead := map[string]any{
			"id": fmt.Sprintf("bd-%d-%d", firstIssue, i), "title": "t", "type": "task",
			"status": "open", "priority": 2, "created_at": stamp, "updated_at": stamp,
		}
		if i%10 == 0 {
			bead["external_ref"] = fmt.Sprintf("gh-myorg/repo00#%d", firstIssue+i)
		}
		all = append(all, bead)
	}
	data, err := json.Marshal(all)
	if err != nil {
		tb.Fatalf("marshal beads: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "beads.json"), data, 0o600); err != nil {
		tb.Fatalf("write beads: %v", err)
	}
	store, err := beads.NewStore(dir)
	if err != nil {
		tb.Fatalf("open bead store: %v", err)
	}
	return store
}

// laneBenchList calls GET /api/contribute/role-work as login and decodes it.
func laneBenchList(tb testing.TB, s *Server, login, role string) clankerRoleWorkResponse {
	tb.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/role-work?role="+role+"&limit=200", nil)
	req.Header.Set("X-Hive-User", login)
	rec := httptest.NewRecorder()
	s.handleClankerRoleWork(rec, req)
	if rec.Code != http.StatusOK {
		tb.Fatalf("role-work %s = %d: %s", role, rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		tb.Fatalf("decode role-work: %v", err)
	}
	return resp
}

// laneBenchClaim posts one claim as login and returns the HTTP status and the
// answer's "status" field.
func laneBenchClaim(tb testing.TB, s *Server, login, role, repo string, number int, instance string) (int, map[string]any) {
	tb.Helper()
	body, err := json.Marshal(clankerRoleClaimRequest{Role: role, Repo: repo, Number: number, Instance: instance})
	if err != nil {
		tb.Fatalf("marshal claim: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/role-work/claim", bytes.NewReader(body))
	req.Header.Set("X-Hive-User", login)
	rec := httptest.NewRecorder()
	s.handleClankerRoleWorkClaim(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// laneBenchRound runs fn from laneBenchWorkers goroutines at once, the way a
// worker fleet polls the lane in the same second.
func laneBenchRound(fn func()) {
	var wg sync.WaitGroup
	for w := 0; w < laneBenchWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn()
		}()
	}
	wg.Wait()
}

// laneBenchForgeLatencies are the simulated costs of one forge read made by
// the admission ladder's owner-grace guard: none (the hive's own CPU and
// local disk only) and a round trip to a forge.
var laneBenchForgeLatencies = []time.Duration{0, laneBenchForgeLatency}

// BenchmarkRoleWorkScannerLaneBuild costs ONE build of the scanner lane at
// the measured size: what every listing paid before the lane was shared.
//
//	go test ./pkg/dashboard -run '^$' -bench RoleWorkScanner -benchtime 3x
func BenchmarkRoleWorkScannerLaneBuild(b *testing.B) {
	for _, latency := range laneBenchForgeLatencies {
		b.Run("forge="+latency.String(), func(b *testing.B) {
			s, forge := laneBenchServer(b, latency)
			b.ReportAllocs()
			forge.Store(0)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				s.clankerUnclaimedItems(context.Background(), "scanner", clankerLaneWorkMaxLimit)
			}
			b.ReportMetric(float64(forge.Load())/float64(b.N), "forge-reads/op")
		})
	}
}

// BenchmarkRoleWorkScannerPollRoundUnshared is one polling round the way it
// ran before: laneBenchWorkers workers list the lane in the same second and
// each builds it for itself.
func BenchmarkRoleWorkScannerPollRoundUnshared(b *testing.B) {
	for _, latency := range laneBenchForgeLatencies {
		b.Run("forge="+latency.String(), func(b *testing.B) {
			s, forge := laneBenchServer(b, latency)
			forge.Store(0)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				laneBenchRound(func() {
					s.clankerUnclaimedItems(context.Background(), "scanner", clankerLaneWorkMaxLimit)
				})
			}
			b.ReportMetric(float64(forge.Load())/float64(b.N), "forge-reads/op")
		})
	}
}

// BenchmarkRoleWorkScannerPollRound is the same round through the handler,
// with no snapshot to start from: the worst case for the shared lane, one
// build that every worker waits for.
func BenchmarkRoleWorkScannerPollRound(b *testing.B) {
	for _, latency := range laneBenchForgeLatencies {
		b.Run("forge="+latency.String(), func(b *testing.B) {
			s, forge := laneBenchServer(b, latency)
			forge.Store(0)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				s.laneSnapshots().invalidate()
				b.StartTimer()
				laneBenchRound(func() { laneBenchList(b, s, laneBenchLogin, "scanner") })
			}
			b.ReportMetric(float64(forge.Load())/float64(b.N), "forge-reads/op")
		})
	}
}

// BenchmarkRoleWorkScannerListing costs one listing served from a snapshot
// that is already built: the usual case inside clankerLaneSnapshotTTL.
func BenchmarkRoleWorkScannerListing(b *testing.B) {
	s, forge := laneBenchServer(b, laneBenchForgeLatency)
	resp := laneBenchList(b, s, laneBenchLogin, "scanner")
	if resp.LaneTotal == 0 {
		b.Fatalf("empty lane: %+v", resp)
	}
	s.laneSnapshots().ttl = time.Hour
	forge.Store(0)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		laneBenchList(b, s, laneBenchLogin, "scanner")
	}
	b.ReportMetric(float64(forge.Load())/float64(b.N), "forge-reads/op")
}

// BenchmarkRoleWorkScannerClaim costs one scanner claim of a rework pull
// request (the dearest claim: it is not an actionable issue, so the claim
// reads the tracker) followed by its release.
func BenchmarkRoleWorkScannerClaim(b *testing.B) {
	s, _ := laneBenchServer(b, 0)
	items, _, _, _, _ := s.clankerUnclaimedItems(context.Background(), "scanner", 0)
	var target clankerRoleWorkItem
	for _, it := range items {
		if it.Source == clankerLaneSourceRework && it.ClaimedBy == "" {
			target = it
			break
		}
	}
	if target.Number == 0 {
		b.Fatalf("no rework item offered among %d", len(items))
	}
	claims := s.clankerLaneClaims()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		code, out := laneBenchClaim(b, s, laneBenchLogin, "scanner", target.Repo, target.Number, "bench")
		if code != http.StatusOK || out["status"] != "claimed" {
			b.Fatalf("claim = %d %v", code, out)
		}
		b.StopTimer()
		claims.Release("scanner", target.Repo, target.Number, laneClaimHolder(laneBenchLogin, "bench"))
		b.StartTimer()
	}
}
