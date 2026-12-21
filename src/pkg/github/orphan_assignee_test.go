package github

import (
	"bytes"
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/issueclaim"
)

// An assignee the live claim ledger does not back must not withhold the
// issue: the claim reader ignores it, so every consumer that reads ClaimedBy
// (the ready queue's assignment gate, the stage derivation) sees no claim
// (hivecommons/hive#24141, #24445, #25068). The assignment itself is left on
// the issue: it is a person's own workspace signal, and clearing it would
// race the person for no gain.
func TestIssueClaimFor_OrphanAssigneeIgnoredWhenLedgerInstalled(t *testing.T) {
	resetOrphanAssigneeReports()
	now := claimUpdated.Add(time.Minute)
	server, _ := claimServer(t, []string{"just talk"})
	c := newTestClient(t, server, "acme", []string{"widgets"})
	enableClaims(c, time.Hour)
	c.SetIssueClaimLedger(func(string, int) (issueclaim.Claim, bool) { return issueclaim.Claim{}, false })

	issue := claimIssue()
	issue.Assignees = []string{"bob"}
	var buf bytes.Buffer
	c.logger = slog.New(slog.NewTextHandler(&buf, nil))

	if _, found, err := c.issueClaimFor(context.Background(), "acme", "widgets", &issue, time.Hour, now); err != nil || found {
		t.Fatalf("orphan assignee read as a live claim (found=%v err=%v)", found, err)
	}
	if n := bytes.Count(buf.Bytes(), []byte("widgets")); n != 1 {
		t.Fatalf("orphan assignee logged %d times, want once: %s", n, buf.String())
	}

	// The assignment is untouched: the reader ignored it, it did not clear it.
	if len(issue.Assignees) != 1 || issue.Assignees[0] != "bob" {
		t.Fatalf("assignees changed: %v", issue.Assignees)
	}
}

// The same assignee IS the holder when the ledger backs the claim, so the
// assignment still withholds the issue exactly as before.
func TestIssueClaimFor_AssigneeBackedByLedgerClaims(t *testing.T) {
	resetOrphanAssigneeReports()
	now := claimUpdated.Add(time.Minute)
	server, _ := claimServer(t, []string{"just talk"})
	c := newTestClient(t, server, "acme", []string{"widgets"})
	enableClaims(c, time.Hour)
	c.SetIssueClaimLedger(func(string, int) (issueclaim.Claim, bool) {
		return issueclaim.Claim{Identity: "bob", ExpiresAt: now.Add(time.Hour), Source: issueclaim.SourceLease}, true
	})

	issue := claimIssue()
	issue.Assignees = []string{"bob"}
	claim, found, err := c.issueClaimFor(context.Background(), "acme", "widgets", &issue, time.Hour, now)
	if err != nil || !found || claim.Identity != "bob" {
		t.Fatalf("claim = %+v found=%v err=%v, want bob's live claim", claim, found, err)
	}
}

// With no ledger installed the assignee inference is the only claim signal
// there is, so it claims exactly as it did before this change.
func TestIssueClaimFor_AssigneeClaimsWithoutLedger(t *testing.T) {
	resetOrphanAssigneeReports()
	now := claimUpdated.Add(time.Minute)
	server, _ := claimServer(t, []string{"just talk"})
	c := newTestClient(t, server, "acme", []string{"widgets"})
	enableClaims(c, time.Hour)

	issue := claimIssue()
	issue.Assignees = []string{"bob"}
	claim, found, err := c.issueClaimFor(context.Background(), "acme", "widgets", &issue, time.Hour, now)
	if err != nil || !found || claim.Identity != "bob" || claim.Source != issueclaim.SourceAssignee {
		t.Fatalf("claim = %+v found=%v err=%v, want the assignee claim", claim, found, err)
	}
}

// The production shape on a claims-off hive: the lookup is installed but no
// ledger exists behind it, so the assignee still claims as it did before.
func TestIssueClaimFor_AssigneeClaimsWhenLookupHasNoLedger(t *testing.T) {
	resetOrphanAssigneeReports()
	now := claimUpdated.Add(time.Minute)
	server, _ := claimServer(t, []string{"just talk"})
	c := newTestClient(t, server, "acme", []string{"widgets"})
	enableClaims(c, time.Hour)
	c.SetIssueClaimLedger(func(string, int) (issueclaim.Claim, bool) { return issueclaim.Claim{}, false })
	c.SetIssueClaimLedgerReady(func() bool { return false })

	issue := claimIssue()
	issue.Assignees = []string{"bob"}
	claim, found, err := c.issueClaimFor(context.Background(), "acme", "widgets", &issue, time.Hour, now)
	if err != nil || !found || claim.Identity != "bob" || claim.Source != issueclaim.SourceAssignee {
		t.Fatalf("claim = %+v found=%v err=%v, want the assignee claim", claim, found, err)
	}
}
