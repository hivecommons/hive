package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/hooks"
)

// TestSyncNotificationHooksAddsPREventsHooks pins the managed hook contract
// (#25215): enabling notifications.pr_events creates the three
// dashboard-notify-pr-* hooks with route: operators, disabling removes them,
// and hooks the operator wrote by hand are untouched.
func TestSyncNotificationHooksAddsPREventsHooks(t *testing.T) {
	cfg := &config.Config{
		Hooks: []config.HookRule{
			{Name: "manual-hook", On: "review_rejected", Action: "notify"},
			{Name: "dashboard-notify-stale", On: "pr_merged", Action: "notify"},
		},
	}
	cfg.Notifications.Events = []string{"sweep_completed"}
	cfg.Notifications.PREvents.Enabled = true

	syncNotificationHooks(cfg)

	byName := map[string]config.HookRule{}
	for _, h := range cfg.Hooks {
		byName[h.Name] = h
	}
	if _, ok := byName["manual-hook"]; !ok {
		t.Fatal("a hand-written hook must be kept")
	}
	if _, ok := byName["dashboard-notify-stale"]; ok {
		t.Fatal("a stale managed hook must be removed")
	}
	if _, ok := byName["dashboard-notify-pr-stage-changed"]; !ok {
		t.Fatal("stage-changed PR hook missing")
	}
	for _, name := range []string{
		"dashboard-notify-pr-stage-changed",
		"dashboard-notify-pr-merged",
		"dashboard-notify-pr-closed",
	} {
		h, ok := byName[name]
		if !ok {
			t.Fatalf("%s missing", name)
		}
		if h.Action != string(hooks.ActionNotify) {
			t.Errorf("%s action = %q", name, h.Action)
		}
		if h.Params[hooks.NotifyParamRoute] != hooks.NotifyRouteOperators {
			t.Errorf("%s route = %q, want operators", name, h.Params[hooks.NotifyParamRoute])
		}
	}
	// The existing event hook still behaves exactly as before.
	if h, ok := byName["dashboard-notify-sweep_completed"]; !ok {
		t.Fatal("the existing notification event hook must stay")
	} else if len(h.Params) != 0 {
		t.Errorf("the existing event hook gained params: %v", h.Params)
	}

	// Disabling PR events removes the managed PR hooks only.
	cfg.Notifications.PREvents.Enabled = false
	syncNotificationHooks(cfg)
	byName = map[string]config.HookRule{}
	for _, h := range cfg.Hooks {
		byName[h.Name] = h
	}
	for _, name := range []string{
		"dashboard-notify-pr-stage-changed",
		"dashboard-notify-pr-merged",
		"dashboard-notify-pr-closed",
	} {
		if _, ok := byName[name]; ok {
			t.Errorf("%s must be removed when PR events are disabled", name)
		}
	}
	if _, ok := byName["manual-hook"]; !ok {
		t.Error("disabling PR events must not touch hand-written hooks")
	}
	if _, ok := byName["dashboard-notify-sweep_completed"]; !ok {
		t.Error("disabling PR events must not touch the event hooks")
	}
}
