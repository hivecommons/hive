package dashboard

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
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
	// Deterministic order: oldest connection first, so ordinals are stable.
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

	first := runs[0].ActiveItems
	if len(first) != 1 {
		t.Fatalf("older instance active items = %+v, want exactly its one primary task", first)
	}
	if first[0].Repo != "acme/one" || first[0].Number != 7 || first[0].Kind != "issue" || first[0].Title != "Fix the widget" {
		t.Errorf("active item = %+v, want acme/one#7 issue with its title", first[0])
	}
	if first[0].Status != "scanner" {
		t.Errorf("scanner item status = %q, want the role word", first[0].Status)
	}
	if first[0].URL != "https://github.com/acme/one/issues/7" {
		t.Errorf("issue URL = %q", first[0].URL)
	}

	second := runs[1].ActiveItems
	if len(second) != 2 {
		t.Fatalf("newer instance active items = %+v, want both repairs (multiple items must not collapse)", second)
	}
	// Sorted by task id: t-fix-a (acme/two#8) then t-fix-b (acme/two#9).
	if second[0].Number != 8 || second[1].Number != 9 {
		t.Errorf("repair order = %d, %d; want 8, 9", second[0].Number, second[1].Number)
	}
	for _, item := range second {
		if item.Kind != "pr" || item.Status != clankerStatusFixing {
			t.Errorf("repair item = %+v, want kind pr and status fixing", item)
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
	if !strings.Contains(string(raw), `"activeItems"`) || !strings.Contains(string(raw), `"instanceId"`) {
		t.Errorf("payload is missing the instance/active-items keys: %s", raw)
	}
}

// TestClankerActiveItemWordsAndIds pins the small projections the sidebar
// renders: the state word for each role/task shape, the target kind and URL,
// and the instance id fallback when a profile has no contributor id.
func TestClankerActiveItemWordsAndIds(t *testing.T) {
	cases := []struct {
		role, taskKind, want string
	}{
		{"scanner", "issue", "scanner"},
		{"reviewer", "issue", clankerStatusReviewing},
		{"scanner", taskKindFixPR, clankerStatusFixing},
		{"", "issue", clankerStatusInFlight},
	}
	for _, tc := range cases {
		if got := clankerActiveItemStatus(tc.role, tc.taskKind); got != tc.want {
			t.Errorf("clankerActiveItemStatus(%q, %q) = %q, want %q", tc.role, tc.taskKind, got, tc.want)
		}
	}

	item := clankerActiveItem(&WSTaskAssign{TaskID: "t", Kind: "pr", Repo: "acme/x", Number: 3, Title: "T"}, "reviewer")
	if item.Kind != "pr" || item.URL != "https://github.com/acme/x/pull/3" {
		t.Errorf("pr item = %+v, want kind pr and a pull URL", item)
	}
	// A target-less task still projects its kind and title without inventing
	// a URL.
	item = clankerActiveItem(&WSTaskAssign{TaskID: "t2", Kind: "issue", Title: "T"}, "scanner")
	if item.URL != "" || item.Kind != "issue" {
		t.Errorf("target-less item = %+v, want no URL and kind issue", item)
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
	if len(runs[0].ActiveItems) != 0 {
		t.Errorf("idle instance active items = %+v, want none", runs[0].ActiveItems)
	}
	if runs[0].InstanceID == "" {
		t.Error("an idle instance still needs a stable id for the sidebar")
	}
}

// TestClankerUnregisteredGrantIsVisible: a grant the hive accepted but no live
// instance fulfils is surfaced as a display-only hint, not silently dropped.
// A live relay for the same role+login clears it.
func TestClankerUnregisteredGrantIsVisible(t *testing.T) {
	hub, s := clankerTestHub(t)
	now := time.Now()
	s.deps.Config.Hub.ClankerAgentRoles = []string{"scanner"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}

	got := hub.ClankerUnregistered(now)
	if len(got) != 1 || got[0].Login != "alice" || got[0].Role != "scanner" {
		t.Fatalf("ClankerUnregistered = %+v, want alice/scanner", got)
	}
	if got[0].Reason != clankerUnregisteredNoInstance {
		t.Errorf("reason = %q, want %q", got[0].Reason, clankerUnregisteredNoInstance)
	}

	hub.mu.Lock()
	hub.connections["conn-live"] = &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice"},
		role:     "scanner",
		lastPong: now,
	}
	hub.mu.Unlock()
	if got := hub.ClankerUnregistered(now); len(got) != 0 {
		t.Fatalf("a live instance must clear the unregistered hint, got %+v", got)
	}

	// A grant for a role the hive does not permit never takes effect, so it
	// must not become an unregistered hint either.
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "bob", Role: "quality"}}
	hub.mu.Lock()
	delete(hub.connections, "conn-live")
	hub.mu.Unlock()
	if got := hub.ClankerUnregistered(now); len(got) != 0 {
		t.Fatalf("a grant outside clanker_agent_roles must stay silent, got %+v", got)
	}
}
