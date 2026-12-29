package hub

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestHubAutoUpgradeCooldown covers #27896: a freshly started hub must not roll
// itself again straight away, because each roll 500s every hosted dashboard.
func TestHubAutoUpgradeCooldown(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	resetSHACaches(t)

	oldPath := latestSHAsPath
	latestSHAsPath = t.TempDir() + "/latest-shas.json"
	defer func() { latestSHAsPath = oldPath }()

	const sha = "0123456789abcdef0123456789abcdef01234567"
	fakeGitHubGHCR(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusOK)
		case strings.Contains(r.URL.Path, "/token"):
			w.Write([]byte(`{"token":"anon"}`))
		case strings.Contains(r.URL.Path, "/branches/"):
			w.Write([]byte(`{"commit":{"sha":"` + sha + `","commit":{"message":"m"}}}`))
		default:
			w.Write([]byte(`{}`))
		}
	})
	setAutoUpgrade(t, true)

	var rolls []string
	oldImgCheck := hubImageExists
	hubImageExists = func(target string, _ *slog.Logger) bool {
		rolls = append(rolls, target)
		return false // only the decision to roll is under test
	}
	t.Cleanup(func() { hubImageExists = oldImgCheck })

	// A cancelled context runs the poller's startup pass and returns.
	s := newTickTestServer()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before := time.Now()
	s.StartLatestSHAPoller(ctx)
	after := time.Now()

	want := []string{shortSHA(sha)}
	s.pollLatestSHAsTick(context.Background(), before.Add(defaultHubUpgradeCooldown-time.Second))
	if len(rolls) != 0 {
		t.Fatalf("hub auto-upgrade rolled inside the cooldown: %v", rolls)
	}

	s.pollLatestSHAsTick(context.Background(), after.Add(defaultHubUpgradeCooldown))
	if !slices.Equal(rolls, want) {
		t.Fatalf("after the cooldown rolls = %v, want %v", rolls, want)
	}

	rolls = nil
	t.Setenv("HIVE_HUB_UPGRADE_COOLDOWN_SECONDS", "60")
	s.pollLatestSHAsTick(context.Background(), before.Add(time.Minute-time.Second))
	if len(rolls) != 0 {
		t.Fatalf("hub auto-upgrade rolled inside the configured cooldown: %v", rolls)
	}
	s.pollLatestSHAsTick(context.Background(), after.Add(time.Minute))
	if !slices.Equal(rolls, want) {
		t.Fatalf("after the configured cooldown rolls = %v, want %v", rolls, want)
	}

	rolls = nil
	t.Setenv("HIVE_HUB_UPGRADE_COOLDOWN_SECONDS", "-1")
	s.pollLatestSHAsTick(context.Background(), after)
	if !slices.Equal(rolls, want) {
		t.Fatalf("with the cooldown disabled rolls = %v, want %v", rolls, want)
	}

	rolls = nil
	t.Setenv("HIVE_HUB_UPGRADE_COOLDOWN_SECONDS", "")
	s.handleHubSelfUpgrade(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodPost, "/api/saas/hub/upgrade", nil))
	if !slices.Equal(rolls, want) {
		t.Fatalf("manual upgrade inside the cooldown rolls = %v, want %v", rolls, want)
	}
}
