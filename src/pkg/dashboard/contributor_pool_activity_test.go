package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestWorkingByContributorCountsTasksInHand: the left menu's "working on"
// number is work actually in hand, not presence. An open connection with no
// task contributes nothing, a primary task counts once, and every fix task in
// flight counts, across all of a contributor's connections.
func TestWorkingByContributorCountsTasksInHand(t *testing.T) {
	hub, _ := clankerTestHub(t)
	now := time.Now()
	idle := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "Alice"},
		lastPong: now,
	}
	busy := &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "bob"},
		lastPong:    now,
		currentTask: &WSTaskAssign{},
		fixTasks:    map[string]*WSTaskAssign{"fix-1": {}, "fix-2": {}},
	}
	// A second relay on the same account adds to the same person's count.
	second := &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "ALICE"},
		lastPong:    now,
		currentTask: &WSTaskAssign{},
	}
	hub.mu.Lock()
	hub.connections["c-idle"] = idle
	hub.connections["c-busy"] = busy
	hub.connections["c-second"] = second
	hub.mu.Unlock()

	got := hub.WorkingByContributor()
	if got["alice"] != 1 {
		t.Errorf("alice working = %d, want 1 (login keys are canonical lowercase)", got["alice"])
	}
	if got["bob"] != 3 {
		t.Errorf("bob working = %d, want 3 (one primary + two fix tasks)", got["bob"])
	}
	if _, ok := got["carol"]; ok {
		t.Errorf("an absent contributor must not appear: %+v", got)
	}

	var nilHub *ContributeWSHub
	if nilHub.WorkingByContributor() != nil {
		t.Error("a nil hub must return nil, not an empty map")
	}
}

// TestContributorPoolStatusReportsActivity: the hover's counts ride the pool
// status the left menu already receives, so no new endpoint was added. Ids are
// keyed by canonical lowercase login; a zero completion is absent rather than
// carried, and a profile with no id is absent rather than mapped to "".
func TestContributorPoolStatusReportsActivity(t *testing.T) {
	_, s := clankerTestHub(t)
	hub := s.contributeHub
	now := time.Now()
	hub.mu.Lock()
	hub.connections["c-alice"] = &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "Alice", ContributorID: "c-aaaa1111"},
		lastPong:    now,
		currentTask: &WSTaskAssign{},
	}
	hub.mu.Unlock()

	profiles := []ContributorProfile{
		{GitHubUsername: "Alice", ContributorID: "c-aaaa1111", TasksCompleted: 7},
		{GitHubUsername: "bob", ContributorID: "", TasksCompleted: 0},
	}
	status := s.contributorPoolStatus(profiles, 15*time.Minute)
	if status.IDByLogin["alice"] != "c-aaaa1111" {
		t.Errorf("id_by_login[alice] = %q, want c-aaaa1111", status.IDByLogin["alice"])
	}
	if _, ok := status.IDByLogin["bob"]; ok {
		t.Error("a profile with no contributor id must not be mapped to an empty id")
	}
	if status.CompletedByLogin["alice"] != 7 {
		t.Errorf("completed_by_login[alice] = %d, want 7", status.CompletedByLogin["alice"])
	}
	if _, ok := status.CompletedByLogin["bob"]; ok {
		t.Error("a zero completion must be absent, not carried")
	}
	if status.WorkingByLogin["alice"] != 1 {
		t.Errorf("working_by_login[alice] = %d, want 1", status.WorkingByLogin["alice"])
	}

	// The wire names the left menu reads, so a rename cannot silently empty
	// the hover.
	raw, err := json.Marshal(status)
	if err != nil {
		t.Fatalf("marshal pool status: %v", err)
	}
	for _, key := range []string{"id_by_login", "working_by_login", "completed_by_login"} {
		if !strings.Contains(string(raw), `"`+key+`"`) {
			t.Errorf("pool status JSON is missing %q: %s", key, raw)
		}
	}
}
