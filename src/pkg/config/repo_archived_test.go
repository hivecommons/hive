package config

import (
	"slices"
	"testing"
)

func archivedTestConfig() *Config {
	return &Config{Project: ProjectConfig{Org: "acme", Repos: []string{"console", "other/lib"}}}
}

func TestArchivedRepoIsPausedUntilUnarchived(t *testing.T) {
	c := archivedTestConfig()

	if !c.SetRepoArchived("Console", true) {
		t.Fatal("marking a repo archived must report a change")
	}
	if c.SetRepoArchived("acme/console", true) {
		t.Error("marking it again must be a no-op")
	}
	rp, paused := c.RepoPauseFor("acme/console")
	if !paused || rp.By != ArchivedPauseBy || rp.Reason != ArchivedPauseReason || rp.At == nil {
		t.Fatalf("pause = %+v, paused = %v, want the hive's archived pause", rp, paused)
	}
	if _, operator := c.OperatorRepoPauseFor("console"); operator {
		t.Error("an archived repo has no operator pause")
	}
	if got := c.ActiveRepos(); !slices.Equal(got, []string{"other/lib"}) {
		t.Errorf("ActiveRepos = %v, want only other/lib", got)
	}
	if got := c.PausedRepoNames(); !slices.Equal(got, []string{"console"}) {
		t.Errorf("PausedRepoNames = %v, want [console]", got)
	}
	if len(c.Project.PausedRepos) != 0 {
		t.Errorf("paused_repos = %v, an archived pause must never be written to config", c.Project.PausedRepos)
	}

	if !c.SetRepoArchived("console", false) {
		t.Fatal("unarchiving must report a change")
	}
	if c.IsRepoPaused("console") {
		t.Error("an unarchived repo must resume")
	}
}

func TestOperatorPauseOutlastsUnarchive(t *testing.T) {
	c := archivedTestConfig()
	c.Project.PausedRepos = []RepoPause{{Repo: "console", By: "andy", Reason: "freeze"}}
	c.SetRepoArchived("console", true)

	if rp, _ := c.RepoPauseFor("console"); rp.By != "andy" {
		t.Errorf("pause by %q, want the operator's entry to win", rp.By)
	}
	if got := c.PausedRepoNames(); !slices.Equal(got, []string{"console"}) {
		t.Errorf("PausedRepoNames = %v, want console listed once", got)
	}
	c.SetRepoArchived("console", false)
	if !c.IsRepoPaused("console") {
		t.Error("unarchiving must not lift the operator's pause")
	}
}

func TestArchivedStateSurvivesReloadAndSnapshot(t *testing.T) {
	c := archivedTestConfig()
	c.SetRepoArchived("console", true)

	c.ReplaceFromReload(archivedTestConfig())
	if !c.IsRepoArchived("console") {
		t.Fatal("a config reload must not forget that a repo is archived")
	}
	snap, err := c.Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if !snap.IsRepoArchived("console") {
		t.Error("a snapshot must carry the archived repos")
	}
}

func TestPruneArchivedReposDropsUnwatched(t *testing.T) {
	c := archivedTestConfig()
	c.SetRepoArchived("console", true)
	c.SetRepoArchived("other/lib", true)
	c.Project.Repos = []string{"other/lib"}
	c.PruneArchivedRepos()

	if c.IsRepoArchived("console") {
		t.Error("a repo no longer watched must be forgotten")
	}
	if !c.IsRepoArchived("other/lib") {
		t.Error("a watched archived repo must be kept")
	}
}
