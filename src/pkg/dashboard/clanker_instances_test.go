package dashboard

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestClankerAgentPayloadIsPerInstanceWithActiveItems pins the operator's ask:
// the All agents payload must carry ONE entry per live connection (not one per
// login), each naming the instance and the items it is working on right now.
// The sidebar collapses these into a ×N row itself; the payload must not.
func TestClankerAgentPayloadIsPerInstanceWithActiveItems(t *testing.T) {
	hub, _ := clankerTestHub(t)
	now := time.Now()

	scanner := &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice"},
		role:        "scanner",
		lastPong:    now,
		connectedAt: now.Add(-2 * time.Minute),
		currentTask: &WSTaskAssign{
			TaskID: "t-issue",
			Kind:   "issue",
			Repo:   "acme/one",
			Number: 7,
			Title:  "Fix the widget",
		},
	}
	// The SAME person and role, a second instance, with two repairs in flight
	// (subagent fan-out). This is one login+role pair and MUST stay two rows.
	fixer := &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice"},
		role:        "scanner",
		lastPong:    now,
		connectedAt: now.Add(-time.Minute),
		fixTasks: map[string]*WSTaskAssign{
			"t-fix-b": {TaskID: "t-fix-b", Kind: taskKindFixPR, Repo: "acme/two", Number: 9, Title: "Repair B"},
			"t-fix-a": {TaskID: "t-fix-a", Kind: taskKindFixPR, Repo: "acme/two", Number: 8, Title: "Repair A"},
		},
	}
	hub.mu.Lock()
	hub.connections["conn-older"] = scanner
	hub.connections["conn-newer"] = fixer
	hub.mu.Unlock()

	runs := hub.ClankerAgents(now)
	if len(runs) != 2 {
		t.Fatalf("ClankerAgents = %+v, want one entry per connection (2), not one per login", runs)
	}
	// Deterministic order: oldest connection first, so ordinals are deterministic.
	if runs[0].InstanceID != "c-alice-1" || runs[1].InstanceID != "c-alice-2" {
		t.Fatalf("instance ids = %q, %q; want c-alice-1 and c-alice-2", runs[0].InstanceID, runs[1].InstanceID)
	}
	for _, r := range runs {
		if r.Login != "alice" || r.Role != "scanner" {
			t.Fatalf("row = %+v, want alice/scanner", r)
		}
		if r.Transport != ClankerTransportRelay {
			t.Errorf("relay row %q transport = %q, want %q", r.InstanceID, r.Transport, ClankerTransportRelay)
		}
	}

	first := runs[0].Items
	if len(first) != 1 {
		t.Fatalf("older instance active items = %+v, want exactly its one primary task", first)
	}
	if first[0].Repo != "acme/one" || first[0].Number != 7 || first[0].Kind != "issue" || first[0].Title != "Fix the widget" {
		t.Errorf("active item = %+v, want acme/one#7 issue with its title", first[0])
	}
	if first[0].URL != "https://github.com/acme/one/issues/7" {
		t.Errorf("issue URL = %q", first[0].URL)
	}

	second := runs[1].Items
	if len(second) != 2 {
		t.Fatalf("newer instance active items = %+v, want both repairs (multiple items must not collapse)", second)
	}
	// Sorted by repo then number: acme/two#8 then acme/two#9.
	if second[0].Number != 8 || second[1].Number != 9 {
		t.Errorf("repair order = %d, %d; want 8, 9", second[0].Number, second[1].Number)
	}
	for _, item := range second {
		if item.Kind != taskKindFixPR {
			t.Errorf("repair item = %+v, want kind %q", item, taskKindFixPR)
		}
		if item.URL != "https://github.com/acme/two/pull/"+strconv.Itoa(item.Number) {
			t.Errorf("repair URL = %q", item.URL)
		}
	}

	// No history: the row carries only the live items and no completion or
	// history field at all.
	raw, err := json.Marshal(runs)
	if err != nil {
		t.Fatalf("marshal runs: %v", err)
	}
	for _, forbidden := range []string{`"history"`, `"completed"`, `"done"`, `"prompt"`} {
		if strings.Contains(string(raw), forbidden) {
			t.Errorf("per-instance payload leaked %s (history is not wanted): %s", forbidden, raw)
		}
	}
	if !strings.Contains(string(raw), `"items"`) || !strings.Contains(string(raw), `"instanceId"`) {
		t.Errorf("payload is missing the instance/items keys: %s", raw)
	}
}

// TestClankerItemProjectionAndIds pins the small projections the sidebar
// renders: the target URL, the de-duplication of one target held twice, and
// the instance id fallback when a profile has no contributor id.
func TestClankerItemProjectionAndIds(t *testing.T) {
	item := frontendClankerItem(&WSTaskAssign{TaskID: "t", Kind: "pr", Repo: "acme/x", Number: 3, Title: "T"}, "task")
	if item.URL != "https://github.com/acme/x/pull/3" {
		t.Errorf("pr item = %+v, want a pull URL", item)
	}
	// A Forgejo task links under its own forge, never github.com; with no
	// forge URL it gets no link at all.
	item = frontendClankerItem(&WSTaskAssign{TaskID: "f", Kind: "pr", Repo: "o/r", Number: 5, Forge: "forgejo", ForgeURL: "https://codeberg.example/"}, "task")
	if item.URL != "https://codeberg.example/o/r/pulls/5" {
		t.Errorf("forgejo pr URL = %q", item.URL)
	}
	item = frontendClankerItem(&WSTaskAssign{TaskID: "f2", Kind: "issue", Repo: "o/r", Number: 6, Forge: "gitlab", ForgeURL: "https://gl.example"}, "task")
	if item.URL != "https://gl.example/o/r/-/issues/6" {
		t.Errorf("gitlab issue URL = %q", item.URL)
	}
	item = frontendClankerItem(&WSTaskAssign{TaskID: "f3", Kind: "issue", Repo: "o/r", Number: 7, Forge: "forgejo"}, "task")
	if item.URL != "" {
		t.Errorf("forgejo task without forge URL got %q, want no link", item.URL)
	}
	// A target-less task still projects its kind and title without inventing
	// a URL.
	item = frontendClankerItem(&WSTaskAssign{TaskID: "t2", Kind: "issue", Title: "T"}, "task")
	if item.URL != "" || item.Kind != "issue" {
		t.Errorf("target-less item = %+v, want no URL and kind issue", item)
	}

	// The same repo#number held as the primary task and a fix-pr task is one
	// item, not two.
	c := &ContributorConnection{
		currentTask: &WSTaskAssign{TaskID: "a", Kind: "issue", Repo: "acme/x", Number: 3},
		fixTasks:    map[string]*WSTaskAssign{"b": {TaskID: "b", Kind: taskKindFixPR, Repo: "Acme/X", Number: 3}},
	}
	if got := relayClankerItemsLocked(c); len(got) != 1 {
		t.Errorf("duplicate target items = %+v, want one", got)
	}

	if got := clankerInstanceID("", "bob", 2); got != "bob-2" {
		t.Errorf("clankerInstanceID fallback = %q, want bob-2", got)
	}
	if got := clankerInstanceID("c-abc", "bob", 1); got != "c-abc-1" {
		t.Errorf("clankerInstanceID = %q, want c-abc-1", got)
	}
}

// TestClankerIdleInstanceStaysVisible: an instance with nothing in hand is
// still an instance. It is reported with no active items so the sidebar can
// mark it idle instead of hiding it.
func TestClankerIdleInstanceStaysVisible(t *testing.T) {
	hub, _ := clankerTestHub(t)
	now := time.Now()
	hub.mu.Lock()
	hub.connections["conn-idle"] = &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "bob", ContributorID: "c-bob"},
		role:        "quality",
		lastPong:    now,
		connectedAt: now,
	}
	hub.mu.Unlock()

	runs := hub.ClankerAgents(now)
	if len(runs) != 1 {
		t.Fatalf("ClankerAgents = %+v, want the idle instance", runs)
	}
	if len(runs[0].Items) != 0 {
		t.Errorf("idle instance active items = %+v, want none", runs[0].Items)
	}
	if runs[0].InstanceID == "" {
		t.Error("an idle instance still needs a stable id for the sidebar")
	}
}
