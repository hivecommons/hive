package dashboard

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/worksource"
)

// hivecommons/hive#20885: an issue the hive's own App filed carries the
// reporter-trust awaiting label (needs-triage). The candidate scan admits it
// (MatchContributeSkipLabelFor passes over that label for a trusted author,
// hivecommons/hive#13298), but the live gate re-applied the skip labels as if
// every author were untrusted, so the issue sat in the contributor queue and
// no contributor could ever be assigned it.

const gateTrustedIssue = 617

var incidentLabels = []string{"agent/scanner", "needs-triage", "needs-kind", "stage/010-actionable"}

func incidentEnvelope(number int, trusted bool) map[string]any {
	issue := intgIssue(number, "scanner finding", "app/hivecommons-hive", nil)
	labels := make([]any, len(incidentLabels))
	for i, l := range incidentLabels {
		labels[i] = l
	}
	issue["labels"] = labels
	issue["author_trusted"] = trusted
	return issue
}

func trustGateHub(t *testing.T) (*ContributeWSHub, *Server) {
	t.Helper()
	hub, s := covK2Hub(t)
	s.deps.Config.Hub.ContributeSkipLabels = config.DefaultContributeSkipLabels()
	return hub, s
}

// The incident end to end: the queue admits the trusted author's needs-triage
// issue and selection assigns it after the live read.
func TestAssignGate_TrustedNeedsTriageAssigned(t *testing.T) {
	hub, s := trustGateHub(t)
	setStatusIssues(s, incidentEnvelope(gateTrustedIssue, true))
	fake := &fakeAssignGate{gates: map[int]ghpkg.IssueAssignGate{
		gateTrustedIssue: {Labels: incidentLabels, AuthorTrusted: true},
	}}
	hub.assignGate = fake.read

	queue := hub.ReadyQueue(readyQueueDefaultLimit)
	if len(queue) != 1 || queue[0].Number != gateTrustedIssue {
		t.Fatalf("ReadyQueue = %+v, want #%d", queue, gateTrustedIssue)
	}
	msg := hub.selectTask(gateConn(hub, "worker"))
	if msg == nil || msg.Type != "task_assign" || msg.Number != gateTrustedIssue {
		t.Fatalf("selectTask = %+v, want task_assign for #%d", msg, gateTrustedIssue)
	}
	if fake.readCount(gateTrustedIssue) != 1 {
		t.Fatalf("issue read %d times, want exactly 1 before assignment", fake.readCount(gateTrustedIssue))
	}
}

// The trust that counts at assignment is the live read's, not the snapshot's:
// an issue the snapshot called trusted but the forge now reports with an
// untrusted author is refused for needs-triage.
func TestAssignGate_LiveUntrustedNeedsTriageRefused(t *testing.T) {
	hub, s := trustGateHub(t)
	setStatusIssues(s, incidentEnvelope(gateTrustedIssue, true))
	hub.assignGate = (&fakeAssignGate{gates: map[int]ghpkg.IssueAssignGate{
		gateTrustedIssue: {Labels: incidentLabels},
	}}).read

	msg := hub.selectTask(gateConn(hub, "worker"))
	if msg == nil || msg.Type != "task_unavailable" || msg.Filtered[filterLiveGate] != 1 {
		t.Fatalf("selectTask = %+v, want task_unavailable refused by the live gate", msg)
	}
}

// assignGateRefusal applies the contribute skip labels with the live read's
// author trust: only needs-triage is passed over for a trusted author, and a
// skip label or hold added after the snapshot still refuses.
func TestAssignGateRefusal_SkipLabelsByLiveAuthorTrust(t *testing.T) {
	for _, tc := range []struct {
		name string
		gate ghpkg.IssueAssignGate
		want string
	}{
		{"trusted, needs-triage", ghpkg.IssueAssignGate{Labels: incidentLabels, AuthorTrusted: true}, ""},
		{"untrusted, needs-triage", ghpkg.IssueAssignGate{Labels: incidentLabels}, "contribute skip label: needs-triage"},
		{"trusted, question added", ghpkg.IssueAssignGate{Labels: append([]string{"question"}, incidentLabels...), AuthorTrusted: true}, "contribute skip label: question"},
		{"trusted, blocked added", ghpkg.IssueAssignGate{Labels: append(append([]string{}, incidentLabels...), "blocked"), AuthorTrusted: true}, "contribute skip label: blocked"},
		{"trusted, hold added", ghpkg.IssueAssignGate{Reason: ghpkg.ClaimBlockReasonHold, Held: true, Labels: append(append([]string{}, incidentLabels...), "do-not-merge/hold"), AuthorTrusted: true}, ghpkg.ClaimBlockReasonHold},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, _ := trustGateHub(t)
			hub.assignGate = (&fakeAssignGate{gates: map[int]ghpkg.IssueAssignGate{gateTrustedIssue: tc.gate}}).read
			got, err := hub.assignGateRefusal(context.Background(), gateRepo, gateTrustedIssue, worksource.Ref{})
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("assignGateRefusal = %q, want %q", got, tc.want)
			}
		})
	}
}

// The held-task reconcile uses the same decision: a running task on a trusted
// author's needs-triage issue is left alone on every forge, while an
// untrusted author's, or a skip label added since assignment, still revokes
// the Forgejo task (the forge whose running tasks the skip labels revoke).
func TestReconcileHeldTasks_SkipLabelsByLiveAuthorTrust(t *testing.T) {
	for _, tc := range []struct {
		name   string
		forge  string
		gate   ghpkg.IssueAssignGate
		revoke bool
	}{
		{"github trusted needs-triage", config.ForgeGitHub, ghpkg.IssueAssignGate{Labels: incidentLabels, AuthorTrusted: true}, false},
		{"unset forge trusted needs-triage", "", ghpkg.IssueAssignGate{Labels: incidentLabels, AuthorTrusted: true}, false},
		{"forgejo trusted needs-triage", config.ForgeForgejo, ghpkg.IssueAssignGate{Labels: incidentLabels, AuthorTrusted: true}, false},
		{"forgejo untrusted needs-triage", config.ForgeForgejo, ghpkg.IssueAssignGate{Labels: incidentLabels}, true},
		{"forgejo trusted, question added", config.ForgeForgejo, ghpkg.IssueAssignGate{Labels: append([]string{"question"}, incidentLabels...), AuthorTrusted: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, s := trustGateHub(t)
			setStatusIssues(s)
			hub.assignGate = (&fakeAssignGate{gates: map[int]ghpkg.IssueAssignGate{gateTrustedIssue: tc.gate}}).read
			worker := assignedConn(hub, "worker", gateTrustedIssue)
			worker.mu.Lock()
			worker.currentTask.Forge = tc.forge
			worker.mu.Unlock()

			n := hub.reconcileHeldTasks(context.Background())
			if tc.revoke {
				if n != 1 {
					t.Fatalf("reconcile released %d sessions, want 1", n)
				}
				requireRevoked(t, worker, gateTrustedIssue)
				return
			}
			if n != 0 {
				t.Fatalf("reconcile released %d sessions, want 0", n)
			}
			worker.mu.Lock()
			defer worker.mu.Unlock()
			if worker.currentTask == nil || worker.currentTask.Number != gateTrustedIssue || worker.currentTaskGen != 7 {
				t.Fatalf("task on a trusted author's needs-triage issue was revoked: %+v", worker.currentTask)
			}
		})
	}
}
