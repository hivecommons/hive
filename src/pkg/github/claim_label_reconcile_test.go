package github

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/issueclaim"
)

// claimLabelReconcileServer serves one open issue wearing (while present says so)
// hive/claimed-by-human, its comments, and the label DELETE.
func claimLabelReconcileServer(t *testing.T, present *atomic.Bool, comments []string, deletes *atomic.Int32) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widgets/issues/7", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		labels := []map[string]string{}
		if present.Load() {
			labels = append(labels, map[string]string{"name": claims.ClaimedByHumanLabel})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 7, "state": "open", "title": "t", "labels": labels,
			"updated_at": claimUpdated.Format(time.RFC3339),
		})
	})
	mux.HandleFunc("/repos/acme/widgets/issues/7/comments", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		type wireComment struct {
			ID   int               `json:"id"`
			Body string            `json:"body"`
			User map[string]string `json:"user"`
		}
		out := make([]wireComment, 0, len(comments))
		for i, body := range comments {
			out = append(out, wireComment{ID: i + 1, Body: body, User: map[string]string{"login": claimBotLogin}})
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	// Prefix route: the client percent-encodes the label (hive%2Fclaimed-by-human), and ServeMux matches the escaped path.
	mux.HandleFunc("/repos/acme/widgets/issues/7/labels/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("unexpected %s on the label", r.Method)
		}
		deletes.Add(1)
		present.Store(false)
		w.WriteHeader(http.StatusNoContent)
	})
	return httptest.NewServer(mux)
}

func staleHumanLabelInput() IssueStageInput {
	return IssueStageInput{
		Repo:      "acme/widgets",
		Number:    7,
		Labels:    []string{claims.ClaimedByHumanLabel},
		UpdatedAt: claimUpdated,
	}
}

// A hive/claimed-by-human label the live claim ledger holds nothing behind
// is removed, once, so the issue is offerable again (hivecommons/hive#24141).
func TestReconcileStaleHumanClaimLabel_NoLedgerClaimRemovesLabel(t *testing.T) {
	resetStaleClaimLabelReports()
	now := claimUpdated.Add(10 * time.Minute)
	var present atomic.Bool
	present.Store(true)
	var deletes atomic.Int32
	srv := claimLabelReconcileServer(t, &present, nil, &deletes)
	defer srv.Close()

	c := newTestClient(t, srv, "acme", []string{"widgets"})
	enableClaims(c, time.Hour)
	c.SetMutationBoundary(replayTestBoundary(t))
	c.SetIssueClaimLedger(func(string, int) (issueclaim.Claim, bool) { return issueclaim.Claim{}, false })
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	in := staleHumanLabelInput()
	if !c.reconcileStaleHumanClaimLabel(context.Background(), in, now, logger) {
		t.Fatal("a claim label with no live ledger claim must be removed")
	}
	if present.Load() {
		t.Fatal("the label is still on the issue")
	}
	if got := deletes.Load(); got != 1 {
		t.Fatalf("label deletes = %d, want 1", got)
	}
	// Idempotent: the next cycle sees no label and writes nothing.
	in.Labels = nil
	if c.reconcileStaleHumanClaimLabel(context.Background(), in, now, logger) {
		t.Fatal("a second pass removed something")
	}
	if got := deletes.Load(); got != 1 {
		t.Fatalf("second pass issued another delete: %d", got)
	}
	// The removal is reported once, with the item named for the audit trail.
	if n := bytes.Count(buf.Bytes(), []byte("acme/widgets")); n != 1 {
		t.Fatalf("stale claim label logged %d times, want once: %s", n, buf.String())
	}
}

// An orphan assignee — an assignment the ledger does not back — is not
// evidence either: it must not keep the claim label alive.
func TestReconcileStaleHumanClaimLabel_OrphanAssigneeDoesNotProtect(t *testing.T) {
	resetStaleClaimLabelReports()
	now := claimUpdated.Add(10 * time.Minute)
	var present atomic.Bool
	present.Store(true)
	var deletes atomic.Int32
	srv := claimLabelReconcileServer(t, &present, []string{"just talk"}, &deletes)
	defer srv.Close()

	c := newTestClient(t, srv, "acme", []string{"widgets"})
	c.SetMutationBoundary(replayTestBoundary(t))
	enableClaims(c, time.Hour)
	c.SetIssueClaimLedger(func(string, int) (issueclaim.Claim, bool) { return issueclaim.Claim{}, false })

	in := staleHumanLabelInput()
	in.Assignees = []string{"clubanderson"}
	if !c.reconcileStaleHumanClaimLabel(context.Background(), in, now, nil) {
		t.Fatal("an orphan assignee must not keep the stale claim label")
	}
	if present.Load() {
		t.Fatal("the label is still on the issue")
	}
}

// An issue the ledger holds a claim on is untouched.
func TestReconcileStaleHumanClaimLabel_LiveClaimUntouched(t *testing.T) {
	resetStaleClaimLabelReports()
	now := claimUpdated.Add(10 * time.Minute)
	var present atomic.Bool
	present.Store(true)
	var deletes atomic.Int32
	srv := claimLabelReconcileServer(t, &present, nil, &deletes)
	defer srv.Close()

	c := newTestClient(t, srv, "acme", []string{"widgets"})
	c.SetMutationBoundary(replayTestBoundary(t))
	c.SetIssueClaimLedger(func(string, int) (issueclaim.Claim, bool) {
		return issueclaim.Claim{Identity: "clubanderson", ExpiresAt: now.Add(time.Hour), Source: issueclaim.SourceLease}, true
	})

	if c.reconcileStaleHumanClaimLabel(context.Background(), staleHumanLabelInput(), now, nil) {
		t.Fatal("a live ledger claim must not be reconciled away")
	}
	if !present.Load() || deletes.Load() != 0 {
		t.Fatalf("a live claim was disturbed: present=%v deletes=%d", present.Load(), deletes.Load())
	}
}

// A holder still renewing a marker claim keeps the label even while the
// ledger has nothing recorded: the marker is an explicit statement.
func TestReconcileStaleHumanClaimLabel_LiveMarkerClaimUntouched(t *testing.T) {
	resetStaleClaimLabelReports()
	now := claimUpdated.Add(10 * time.Minute)
	var present atomic.Bool
	present.Store(true)
	var deletes atomic.Int32
	marker := issueclaim.CommentBody("clubanderson", now.Add(-time.Minute), now.Add(time.Hour))
	srv := claimLabelReconcileServer(t, &present, []string{marker}, &deletes)
	defer srv.Close()

	c := newTestClient(t, srv, "acme", []string{"widgets"})
	c.SetMutationBoundary(replayTestBoundary(t))
	enableClaims(c, time.Hour)
	c.SetIssueClaimLedger(func(string, int) (issueclaim.Claim, bool) { return issueclaim.Claim{}, false })

	if c.reconcileStaleHumanClaimLabel(context.Background(), staleHumanLabelInput(), now, nil) {
		t.Fatal("a live marker claim must not be reconciled away")
	}
	if !present.Load() || deletes.Load() != 0 {
		t.Fatalf("a live marker claim was disturbed: present=%v deletes=%d", present.Load(), deletes.Load())
	}
}

// A hive with no claim ledger cannot tell "no claim" from "not recorded", so
// the label is left alone: claims-off hives behave exactly as before.
func TestReconcileStaleHumanClaimLabel_NoLedgerLeavesLabelAlone(t *testing.T) {
	resetStaleClaimLabelReports()
	now := claimUpdated.Add(10 * time.Minute)
	var present atomic.Bool
	present.Store(true)
	var deletes atomic.Int32
	srv := claimLabelReconcileServer(t, &present, nil, &deletes)
	defer srv.Close()

	c := newTestClient(t, srv, "acme", []string{"widgets"})
	c.SetMutationBoundary(replayTestBoundary(t))
	if c.reconcileStaleHumanClaimLabel(context.Background(), staleHumanLabelInput(), now, nil) {
		t.Fatal("without a ledger the reconciler must not remove the label")
	}
	if !present.Load() || deletes.Load() != 0 {
		t.Fatal("the label was removed on a hive with no ledger")
	}
}

// The production shape on a claims-off hive: the ledger lookup is installed on
// every client but answers "no claim" because no ledger exists. That is "cannot
// tell", not "no claim", so the label — the only claim signal there — stays.
func TestReconcileStaleHumanClaimLabel_LookupWithoutLedgerLeavesLabelAlone(t *testing.T) {
	resetStaleClaimLabelReports()
	now := claimUpdated.Add(10 * time.Minute)
	var present atomic.Bool
	present.Store(true)
	var deletes atomic.Int32
	srv := claimLabelReconcileServer(t, &present, nil, &deletes)
	defer srv.Close()

	c := newTestClient(t, srv, "acme", []string{"widgets"})
	c.SetMutationBoundary(replayTestBoundary(t))
	c.SetIssueClaimLedger(func(string, int) (issueclaim.Claim, bool) { return issueclaim.Claim{}, false })
	c.SetIssueClaimLedgerReady(func() bool { return false })
	if c.reconcileStaleHumanClaimLabel(context.Background(), staleHumanLabelInput(), now, nil) {
		t.Fatal("with no ledger behind the lookup the reconciler must not remove the label")
	}
	if !present.Load() || deletes.Load() != 0 {
		t.Fatal("the label was removed on a hive whose ledger does not exist")
	}
	if _, installed := c.HasLiveIssueClaim("acme/widgets", 7, now); installed {
		t.Fatal("an absent ledger must report installed=false")
	}
}
