package config

import (
	"strings"
	"testing"
	"time"
)

func TestRepoDraftFirstPrecedence(t *testing.T) {
	on, off := true, false
	cfg := &Config{}
	cfg.Project.Org = "acme"
	cfg.Project.RepoPolicies = []RepoPolicy{{Repo: "widget", DraftFirst: &on}, {Repo: "gadget", DraftFirst: &off}, {Repo: "gizmo"}}
	for repo, want := range map[string]bool{"widget": true, "acme/widget": true, "gadget": false, "gizmo": false, "unlisted": false} {
		if got := cfg.RepoDraftFirst(repo); got != want {
			t.Errorf("off hive-wide: RepoDraftFirst(%q) = %v, want %v", repo, got, want)
		}
	}
	cfg.Project.DraftFirst = true
	for repo, want := range map[string]bool{"widget": true, "gadget": false, "gizmo": true, "unlisted": true} {
		if got := cfg.RepoDraftFirst(repo); got != want {
			t.Errorf("on hive-wide: RepoDraftFirst(%q) = %v, want %v", repo, got, want)
		}
	}
	var nilCfg *Config
	if nilCfg.RepoDraftFirst("widget") {
		t.Error("a nil config must read as off")
	}
}

func TestDraftFirstPolicyCountsAsOverride(t *testing.T) {
	on := true
	if repoPolicyHasNoOverrides(RepoPolicy{Repo: "a", DraftFirst: &on}) {
		t.Fatal("a row setting only draft_first must not be dropped as empty")
	}
}

func TestDraftFirstSettle(t *testing.T) {
	cfg := &Config{}
	if got := cfg.DraftFirstSettleDuration(); got != DefaultDraftFirstSettle {
		t.Fatalf("unset settle = %s, want %s", got, DefaultDraftFirstSettle)
	}
	cfg.Project.DraftFirstSettle = "30m"
	if err := cfg.validateDraftFirst(); err != nil {
		t.Fatalf("30m refused: %v", err)
	}
	if got := cfg.DraftFirstSettleDuration(); got != 30*time.Minute {
		t.Fatalf("settle = %s, want 30m", got)
	}
	for _, bad := range []string{"soon", "10s", "48h"} {
		cfg.Project.DraftFirstSettle = bad
		if err := cfg.validateDraftFirst(); err == nil || !strings.Contains(err.Error(), "project.draft_first_settle") {
			t.Errorf("%q accepted or error unclear: %v", bad, err)
		}
	}
}
