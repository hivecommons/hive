package dashboard

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// An issue can be taken by a worker of its role and by a worker with no role.
// The model preference compares the two, whichever of them asks first.
func TestModelPreferenceAcrossRoles(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		simple                      bool
		unlistedRole, preferredRole string
	}{
		{"role asks first, simple workflow", true, rotationTestRole, ""},
		{"role asks first, detailed workflow", false, rotationTestRole, ""},
		{"no role asks first", true, "", rotationTestRole},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub := modelPreferenceHive(t, tc.simple)
			unlisted := modelPreferenceRelay(hub, "alice", "conn-alice", unlistedModelForTest)
			unlisted.role, unlisted.clankerAgent = tc.unlistedRole, tc.unlistedRole != ""
			preferred := modelPreferenceRelay(hub, "bob", "conn-bob", preferredModelForTest)
			preferred.role, preferred.clankerAgent = tc.preferredRole, tc.preferredRole != ""
			hub.selectTask(preferred)
			rotationSetIssues(s, 1)
			wantKeptForPreferredModel(t, "the unlisted model", hub.selectTask(unlisted))
			wantHandedIssue(t, "the preferred model", hub.selectTask(preferred), 1)
		})
	}
}

// The role-work claim of hivecommons/hive#27382: a scanner farm that sends no
// model, while a relay with no role waits on a preferred model.
func TestModelPreferenceAcrossRolesREST(t *testing.T) {
	s, hub := modelPreferenceHive(t, false)
	preferred := modelPreferenceRelay(hub, "bob", "conn-bob", preferredModelForTest)
	preferred.role, preferred.clankerAgent = "", false
	hub.selectTask(preferred)
	rotationSetIssues(s, 1)
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": rotationTestRole, "repo": oneWorkerRepo, "number": 1, "instance": "farm-w1"})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"withheld_reason":"`+preferenceReason+`"`) {
		t.Fatalf("claim = %d, want 409 with the item kept for the worker with no role", rec.Code)
	}
	wantHandedIssue(t, "the preferred model", hub.selectTask(preferred), 1)
}

// Across roles, too: one item per idle worker, one wait per item, and nothing
// for a worker whose role cannot take the item.
func TestModelPreferenceAcrossRolesIsBounded(t *testing.T) {
	setup := func(t *testing.T) (*Server, *ContributeWSHub, *ContributorConnection, *ContributorConnection) {
		s, hub := modelPreferenceHive(t, true)
		preferred := modelPreferenceRelay(hub, "bob", "conn-bob", preferredModelForTest)
		preferred.role, preferred.clankerAgent = "", false
		return s, hub, modelPreferenceRelay(hub, "alice", "conn-alice", unlistedModelForTest), preferred
	}
	t.Run("one item per idle worker", func(t *testing.T) {
		s, hub, unlisted, preferred := setup(t)
		hub.selectTask(preferred)
		rotationSetIssues(s, 1, 2)
		msg := hub.selectTask(unlisted)
		if msg == nil || msg.Type != "task_assign" {
			t.Fatalf("with two items the unlisted model got %+v, want one of them", msg)
		}
		s.contributorRotationStore().mu.Lock()
		kept := len(s.contributorRotationStore().lanes[""].reserved)
		s.contributorRotationStore().mu.Unlock()
		if kept != 1 {
			t.Fatalf("%d items kept for the worker with no role, want 1", kept)
		}
		wantHandedIssue(t, "the preferred model", hub.selectTask(preferred), 3-msg.Number)
	})
	t.Run("one wait per item", func(t *testing.T) {
		s, hub, unlisted, preferred := setup(t)
		hub.selectTask(preferred)
		rotationSetIssues(s, 1)
		wantKeptForPreferredModel(t, "the unlisted model", hub.selectTask(unlisted))
		rot := s.contributorRotationStore()
		rot.mu.Lock()
		for _, lane := range rot.lanes {
			for _, res := range lane.reserved {
				res.until = time.Now().Add(-time.Second)
			}
		}
		rot.mu.Unlock()
		// A preferred worker of the asker's own role must not start a second wait.
		rot.Ask(rotationAsk{Role: rotationTestRole, Worker: "relay:dave", Login: "dave", Model: preferredModelForTest}, time.Now())
		wantHandedIssue(t, "the unlisted model", hub.selectTask(unlisted), 1)
	})
	t.Run("role that takes no issues", func(t *testing.T) {
		s, hub, unlisted, _ := setup(t)
		s.contributorRotationStore().Ask(rotationAsk{Role: "strategist", Worker: "relay:carol", Login: "carol", Model: preferredModelForTest}, time.Now())
		rotationSetIssues(s, 1)
		wantHandedIssue(t, "the unlisted model", hub.selectTask(unlisted), 1)
	})
}
