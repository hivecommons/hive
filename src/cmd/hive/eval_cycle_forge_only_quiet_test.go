package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/cruxtest"
	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// newQuietForgejoAPI is a tolerant fake of a quiet Forgejo: every list is
// empty and every object is a minimal document, so nothing the cycle reads
// can be a reason to warn.
func newQuietForgejoAPI(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "/repos/acme/widgets"):
			_, _ = w.Write([]byte(`{"name":"widgets","full_name":"acme/widgets","default_branch":"main","owner":{"login":"acme"}}`))
		case strings.Contains(p, "/issues") || strings.Contains(p, "/pulls") ||
			strings.Contains(p, "/commits") || strings.Contains(p, "/labels") ||
			strings.Contains(p, "/statuses") || strings.Contains(p, "/comments"):
			_, _ = w.Write([]byte(`[]`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestRunEvalCycle_ForgeOnlyQuietHiveLogsNoWarnings runs a full eval cycle on
// a healthy, quiet Forgejo-only hive and asserts it logs no WARN or ERROR
// line. Such a hive runs the cycle with no GitHub client, so a GitHub-only
// sweep that is not gated on that logs a warning every cycle for work that
// can never run (hivecommons/hive#20515: the SHA hold and the duplicate-PR
// guard did). This catches the next such sweep added to the cycle.
func TestRunEvalCycle_ForgeOnlyQuietHiveLogsNoWarnings(t *testing.T) {
	github.ResetRateLimitPacingForTest()
	t.Cleanup(github.ResetRateLimitPacingForTest)
	resetClaimLedgerForTest(t)
	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)
	// The cycle saves the review-outcomes ledger; keep it off /data, which
	// the CI runner cannot create.
	origOutcomes := review.ReviewOutcomesPath
	review.ReviewOutcomesPath = filepath.Join(t.TempDir(), review.ReviewOutcomesFile)
	t.Cleanup(func() { review.ReviewOutcomesPath = origOutcomes })
	// It also writes the merge-eligible and ci-failing work files; keep them
	// off /var/run, which a non-root CI runner cannot create either.
	origMerge, origFail := mergeEligiblePath, ciFailingPath
	metricsDir := t.TempDir()
	mergeEligiblePath = filepath.Join(metricsDir, "merge-eligible.json")
	ciFailingPath = filepath.Join(metricsDir, "ci-failing.json")
	t.Cleanup(func() { mergeEligiblePath, ciFailingPath = origMerge, origFail })

	// The cycle also rewrites merge-eligible.json and ci-failing.json under
	// /var/run/hive-metrics. On a hosted CI runner that directory cannot be
	// created, and since #26531 a failed ci-failing write logs an ERROR —
	// which this test would read as an unhealthy hive. On a live hive host
	// the opposite happens: the test would clobber the running hive's own
	// work files. Point both at a temp dir either way.
	origMerge, origFail, origIntent := mergeEligiblePath, ciFailingPath, intentVerdictsPath
	dir := t.TempDir()
	mergeEligiblePath = filepath.Join(dir, "merge-eligible.json")
	ciFailingPath = filepath.Join(dir, "ci-failing.json")
	intentVerdictsPath = filepath.Join(dir, "intent-verdicts.json")
	t.Cleanup(func() {
		mergeEligiblePath, ciFailingPath, intentVerdictsPath = origMerge, origFail, origIntent
	})

	srv := newQuietForgejoAPI(t)
	cfg := &config.Config{}
	cfg.HiveID = "forge-only-quiet"
	cfg.Project.Org = "acme"
	cfg.Project.AIAuthor = "hive-bot"
	cfg.Project.Forge = config.ForgeForgejo
	cfg.Project.Repos = []string{"widgets"}
	cfg.Forgejo.URL = srv.URL
	cfg.Forgejo.TokenEnv = forgejoTestTokenEnv
	cfg.Agents = map[string]config.AgentConfig{}
	if !cfg.AllReposOffGitHub() {
		t.Fatal("fixture must be a forge-only hive")
	}

	quiet := restoreTestLogger()
	gov := governor.New(cfg.Governor, cfg.Agents, quiet)
	sched := scheduler.New(cfg, quiet)
	agentMgr := cruxtest.NewRuntime(cfg.Agents, quiet, crux.ProjectContext{})
	dashSrv := dashboard.NewServer(0, quiet)
	last := new(atomic.Pointer[github.ActionableResult])

	logger, logs := evalCycleTestLogger()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	runEvalCycle(ctx, cfg, nil, gov, sched, agentMgr, dashSrv,
		nil, // notifier
		map[string]*beads.Store{},
		nil, // tokenCollector
		nil, // metricsCollector
		nil, // nousState
		last,
		nil, // lastMergeVerdicts
		nil, // advisoryStore
		map[string]int{},
		nil, // restartedAgents
		nil, // approvalDesk
		evalSourceEnumerate,
		logger)

	out := logs()
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "level=WARN") || strings.Contains(line, "level=ERROR") {
			t.Errorf("a healthy forge-only hive must not warn on its eval cycle:\n%s", line)
		}
	}
	if t.Failed() {
		t.Logf("full cycle log:\n%s", out)
	}
}

func TestEnforceSHAHoldForCycleSkipsWithoutGitHubClient(t *testing.T) {
	logger, logs := evalCycleTestLogger()
	enforceSHAHoldForCycle(context.Background(), &config.Config{}, nil, logger)
	out := logs()
	if strings.Contains(out, "level=WARN") || strings.Contains(out, "SHA hold enforcement failed") {
		t.Fatalf("a nil GitHub client must skip the SHA hold quietly, got:\n%s", out)
	}
	if !strings.Contains(out, "skipping SHA hold enforcement") {
		t.Fatalf("the skip must be logged at debug level, got:\n%s", out)
	}
}
