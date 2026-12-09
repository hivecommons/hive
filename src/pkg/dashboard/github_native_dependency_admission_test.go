package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/convergence"
)

// ── #22618: GitHub native "blocked by" edges gate contributor admission ──────
//
// The enumerator puts GitHub "blocked by" links on the issue as depends_on
// edges (#9839). These tests run with NO bead store and therefore no bead
// record for the dependent, the shape that let a blocked issue be assigned:
// both the ReadyQueue projection and the live selectTask assignment gate must
// honour the native edge on their own.

// setDependentEdges replaces dakota#601's depends_on edges in the hub's
// status snapshot, exactly as a fresh enumeration would.
func setDependentEdges(t *testing.T, s *Server, edges []any) {
	t.Helper()
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	for _, raw := range s.status.Repos[0].ActionableIssues {
		item := raw.(map[string]any)
		if item["number"] == float64(601) {
			item["depends_on"] = edges
			return
		}
	}
	t.Fatal("dependent issue #601 not found in status snapshot")
}

func TestGitHubNativeBlockerWithholdsWithoutBeadRecord(t *testing.T) {
	hub, s := depTestHub(t, nil)
	setDependentEdges(t, s, []any{map[string]any{"key": "dakota#599", "resolved": false}})

	assertQueue(t, hub, 700)
	assertAssigns(t, hub, 700)

	// Closing the blocker on GitHub reaches the hub as a resolved edge on the
	// next enumeration; the dependent becomes eligible with no queue surgery.
	setDependentEdges(t, s, []any{map[string]any{"key": "dakota#599", "resolved": true}})
	assertQueue(t, hub, 601, 700)
	assertAssigns(t, hub, 601)
}

func TestGitHubNativeBlockerRefusedByLiveAssignment(t *testing.T) {
	hub, s := depTestHub(t, nil)
	edges := []any{map[string]any{"key": "projectbluefin/other#7", "resolved": false}}
	setDependentEdges(t, s, edges)
	// Leave only the blocked dependent on offer, so the assignment gate has
	// nothing else to pick and must refuse rather than hand it out.
	s.statusMu.Lock()
	s.status.Repos[0].ActionableIssues = s.status.Repos[0].ActionableIssues[:1]
	s.statusMu.Unlock()

	if msg := hub.selectTask(depTestConn()); msg != nil && msg.Type == "task_assign" {
		t.Fatalf("selectTask assigned #%d while its GitHub blocker is open", msg.Number)
	}
}

func TestGitHubMalformedBlockerIsNotSatisfied(t *testing.T) {
	hub, s := depTestHub(t, nil)
	setDependentEdges(t, s, []any{map[string]any{"key": "not-an-issue", "resolved": true}})

	assertQueue(t, hub, 700)
	assertAssigns(t, hub, 700)

	decision := hub.evaluateContributorNeutralAdmission(hub.newAdmissionSweep(), contributorAdmissionCandidate{
		repoFull: "projectbluefin/dakota", repoName: "dakota", number: 601,
		dependsOn: dependenciesFromIssueMap(map[string]any{
			"depends_on": []any{map[string]any{"key": "", "resolved": true}},
		}),
	})
	if decision.admitted || decision.reason != contributorAdmissionReasonDependencyUnknown {
		t.Fatalf("an unreadable blocker must withhold as dependency_unknown: %+v", decision)
	}
	if decision.convergence.Reason != convergence.ReasonDependencyUnknown || len(decision.convergence.Blockers) != 1 {
		t.Fatalf("unreadable blocker must be named in the diagnostic: %+v", decision.convergence)
	}
}

func TestGitHubIssueWithoutBlockersStillAdmitted(t *testing.T) {
	hub, _ := depTestHub(t, nil)
	assertQueue(t, hub, 601, 700)
	assertAssigns(t, hub, 601)
}
