package main

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// The heartbeat's GitHub App budget block must describe the installation
// whose budget the transport actually spends, so its gate is the live
// client's App auth, never the raw config fields (#26772 review): a
// placeholder app_id (config.PlaceholderAppID passes a bare `AppID > 0`
// test) or a real-App hive whose key never resolved runs its transport on a
// PAT, and that PAT's user-account core bucket must not be reported under
// the configured App/installation IDs as installation budget pressure.

// seedCoreBudgetReading records one daemon-credential core response so
// CoreRateLimitEvidence holds exactly that reading. The store is
// process-global and its evidence picks the LOWEST remaining across windows
// reported within the peer span, so the seed first empties the shared
// snapshot: without the reset the gate test's 4999/5000 seeding (this file,
// earlier in source order) either folds into this window — the two seeds'
// reset headers land in the same Unix second, and observeCoreLocked keeps
// the minimum remaining while overwriting the limit — or outbids it as a
// separate window, and the assertion below reads a stale minimum. The
// seeded reset is a real-clock hour out, so the window does not expire
// before the assertion; proxy_rest_accounting_test seeds its own 1234 after
// this file runs and only asserts its own record's visibility.
func seedCoreBudgetReading(t *testing.T, limit int) {
	t.Helper()
	github.ResetRESTAccountingCoreForTest()
	h := http.Header{}
	h.Set("X-RateLimit-Resource", "core")
	h.Set("X-RateLimit-Remaining", strconv.Itoa(limit-1))
	h.Set("X-RateLimit-Limit", strconv.Itoa(limit))
	h.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
	github.RecordRESTRequest("hive", http.MethodGet, "/repos/acme/widgets/issues", http.StatusOK, h)
}

func appBudgetTestConfig(appID int64) *config.Config {
	cfg := &config.Config{}
	cfg.HiveID = "hive-app-budget"
	cfg.Project.Org = "acme"
	cfg.Project.Repos = []string{"widgets"}
	cfg.Governor.Labels.Exempt = []string{"wip"}
	cfg.Governor.Labels.AutoMerge = "ship-it"
	cfg.GitHub.AppID = appID
	cfg.GitHub.InstallationID = 12345
	cfg.GitHub.AppSlug = "acme-hive"
	return cfg
}

func TestGitHubAppBudgetForHeartbeatGatesOnLiveAppAuth(t *testing.T) {
	// A PAT-backed client must never produce a budget block, however the
	// config reads: the placeholder sentinel and a real-but-keyless App ID
	// both land on a token client (initGitHubAuth builds one whenever AppAuth
	// is nil and a token exists), and a PAT's user-account bucket (limit
	// 5000/h) is not an installation budget.
	for _, tc := range []struct {
		name   string
		appID  int64
		client bool // false: no client at all (key never resolved, no token)
	}{
		{"placeholder app id on a PAT client", config.PlaceholderAppID, true},
		{"real app id on a PAT client", 4242, true},
		{"real app id with no client", 4242, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := appBudgetTestConfig(tc.appID)
			cfg.GitHub.Token = "pat-token"
			b, _ := newDepsTestBoot(t, cfg)
			b.bootGitHubWith(bootGitHubDeps{
				initGitHubAuth: func(context.Context, *config.Config, *slog.Logger) githubAuth {
					if !tc.client {
						return githubAuth{Failure: "no key delivered", State: github.AppStateKeyMissing}
					}
					return githubAuth{Client: fakeGitHubClient(t)}
				},
			})
			seedCoreBudgetReading(t, 5000)
			if got := b.githubAppBudgetForHeartbeat(); got != nil {
				t.Fatalf("budget block = %+v, want nil: a reading that is not an installation budget must not be reported", got)
			}
		})
	}
}

func TestGitHubAppBudgetForHeartbeatReportsLiveInstallation(t *testing.T) {
	cfg := appBudgetTestConfig(4242)
	b, _ := newDepsTestBoot(t, cfg)
	auth := testAppAuth(t, cfg)
	b.bootGitHubWith(bootGitHubDeps{
		initGitHubAuth: func(_ context.Context, c *config.Config, logger *slog.Logger) githubAuth {
			client := github.NewClientFromAppWithBotLogin(auth, c.Project.Org, c.Project.Repos, logger, c.GitHub.BotLogin())
			return githubAuth{Client: client, AppAuth: auth}
		},
	})
	seedCoreBudgetReading(t, 15000)
	got := b.githubAppBudgetForHeartbeat()
	if got == nil {
		t.Fatal("nil budget block for an App-authed client with a core reading")
	}
	if got.AppID != 4242 || got.InstallationID != 12345 {
		t.Fatalf("ids = %d/%d, want the live App auth's 4242/12345", got.AppID, got.InstallationID)
	}
	if got.AppSlug != "acme-hive" {
		t.Fatalf("app slug = %q, want acme-hive", got.AppSlug)
	}
	if got.Remaining != 14999 || got.Limit != 15000 {
		t.Fatalf("reading = %d/%d, want the seeded 14999/15000", got.Remaining, got.Limit)
	}
}
