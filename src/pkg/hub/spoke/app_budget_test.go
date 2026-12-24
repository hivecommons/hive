package spoke

import (
	"testing"
	"time"
)

func TestGitHubAppBudgetFromCoreReading(t *testing.T) {
	observed := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	reset := observed.Add(25 * time.Minute)

	t.Run("app installation reports", func(t *testing.T) {
		got := GitHubAppBudgetFromCoreReading(12345, 67890, "acme-hive", 14200, 15000, reset, observed)
		if got == nil {
			t.Fatal("nil report for an App-authed hive with a reading")
		}
		if got.AppID != 12345 || got.InstallationID != 67890 || got.AppSlug != "acme-hive" {
			t.Errorf("identity = %d/%d/%q", got.AppID, got.InstallationID, got.AppSlug)
		}
		if got.Remaining != 14200 || got.Limit != 15000 {
			t.Errorf("budget = %d/%d, want 14200/15000", got.Remaining, got.Limit)
		}
		if got.ResetAt != reset.Format(time.RFC3339) {
			t.Errorf("reset_at = %q", got.ResetAt)
		}
		if got.CapturedAt != observed.Format(time.RFC3339) {
			t.Errorf("captured_at = %q", got.CapturedAt)
		}
	})

	t.Run("pat hive reports nothing", func(t *testing.T) {
		// A PAT-authed hive has no installation; its core bucket is the
		// user account's and must not read as App budget pressure.
		if got := GitHubAppBudgetFromCoreReading(0, 0, "", 5000, 5000, reset, observed); got != nil {
			t.Errorf("got %+v for a PAT-authed hive, want nil", got)
		}
	})

	t.Run("half-configured app reports nothing", func(t *testing.T) {
		// app_id without installation_id (or the reverse) cannot name the
		// budget the hub aggregates by.
		if got := GitHubAppBudgetFromCoreReading(12345, 0, "", 5000, 5000, reset, observed); got != nil {
			t.Errorf("got %+v without an installation id, want nil", got)
		}
		if got := GitHubAppBudgetFromCoreReading(0, 67890, "", 5000, 5000, reset, observed); got != nil {
			t.Errorf("got %+v without an app id, want nil", got)
		}
	})

	t.Run("zero times serialize empty", func(t *testing.T) {
		got := GitHubAppBudgetFromCoreReading(1, 2, "", 10, 0, time.Time{}, time.Time{})
		if got.ResetAt != "" || got.CapturedAt != "" {
			t.Errorf("reset/captured = %q/%q, want empty for zero times", got.ResetAt, got.CapturedAt)
		}
	})
}
