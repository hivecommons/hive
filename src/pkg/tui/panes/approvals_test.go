package panes

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"

	"github.com/hivecommons/hive/pkg/tui/client"
)

func approvalRows(ids ...string) []client.ApprovalRow {
	rows := make([]client.ApprovalRow, len(ids))
	for i, id := range ids {
		rows[i] = client.ApprovalRow{ID: id, Agent: "agent-" + id, Tool: "gh-merge", Repo: "acme/app", Number: i + 1,
			Title: "Merge " + id, QueuedAt: "2026-12-12T10:00:00Z", Rationale: "needs review"}
	}
	return rows
}

// loadedApprovals returns an overlay holding a read of rows as its accepted read.
func loadedApprovals(t *testing.T, rows ...client.ApprovalRow) ApprovalsOverlay {
	t.Helper()
	o, id := NewApprovalsOverlay().BeginRefresh()
	o = o.SetSnapshot(id, client.Approvals{Enabled: true, Count: len(rows), Items: rows}, nil)
	if o.Refreshing() {
		t.Fatal("overlay still refreshing after its read was accepted")
	}
	return o
}

func TestApprovalsOffersNothingUntilTheListIsKnown(t *testing.T) {
	o := NewApprovalsOverlay()
	if _, ok := o.BeginConfirm(true); ok {
		t.Fatal("BeginConfirm opened a question before any read")
	}
	if view := o.View(100, 30); !strings.Contains(view, "loading…") || !strings.Contains(view, "r refresh  esc close") {
		t.Fatalf("unloaded view:\n%s", view)
	}

	o = loadedApprovals(t, approvalRows("a1")...)
	o, _ = o.BeginRefresh()
	if o.Actionable() {
		t.Fatal("a decision is offered while a re-read is outstanding")
	}
	if view := o.View(100, 30); !strings.Contains(view, "refreshing…") {
		t.Fatalf("refreshing view does not say so:\n%s", view)
	}
}

// TestApprovalsShowsWhyNothingIsOffered: a non-owner, a disabled desk and an
// empty inbox each say so and offer no decision.
func TestApprovalsShowsWhyNothingIsOffered(t *testing.T) {
	forbidden := &client.APIError{StatusCode: http.StatusForbidden, Method: http.MethodGet, Path: "/api/approvals"}
	tests := []struct {
		name string
		desk client.Approvals
		err  error
		want string
	}{
		{"read-only operator", client.Approvals{}, forbidden, "unavailable: owner access required"},
		{"unreachable", client.Approvals{}, errors.New("connection refused"), "unavailable: connection refused"},
		{"desk off", client.Approvals{Enabled: false}, nil, "not enabled on this hive"},
		{"empty", client.Approvals{Enabled: true}, nil, "No pending approvals."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o, id := NewApprovalsOverlay().BeginRefresh()
			o = o.SetSnapshot(id, tt.desk, tt.err)
			if o.Actionable() {
				t.Fatal("a decision is offered")
			}
			if _, ok := o.BeginConfirm(true); ok {
				t.Fatal("BeginConfirm opened a question")
			}
			view := o.View(100, 30)
			if !strings.Contains(view, tt.want) {
				t.Errorf("view does not show %q:\n%s", tt.want, view)
			}
			if strings.Contains(view, "a approve") {
				t.Errorf("view advertises approve:\n%s", view)
			}
		})
	}
}

func TestApprovalsRowsIdentifyEachRequest(t *testing.T) {
	row := client.ApprovalRow{
		ID: "ap-1", Agent: "fixer", Tool: "gh-merge", Repo: "acme/app", Number: 42, Title: "Bump deps",
		Rationale: "merge\nneeds   review", QueuedAt: "2026-12-12T10:00:00Z", ExpiresAt: "2026-12-13T10:00:00Z",
		Rule: "deps", RuleAction: "approve", PolicyBug: true, ACMMLevel: 6,
	}
	o, id := NewApprovalsOverlay().BeginRefresh()
	o = o.SetSnapshot(id, client.Approvals{Enabled: true, Items: []client.ApprovalRow{row}, PolicyBugCount: 1}, nil)
	view := o.View(120, 30)
	for _, want := range []string{
		"fixer · gh-merge · acme/app#42 — Bump deps",
		"POLICY BUG: queued at L6 · queued 2026-12-12 10:00 UTC · expires 2026-12-13 10:00 UTC",
		"1 pending · 1 queued at L6+",
		"a approve  x deny",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("view does not show %q:\n%s", want, view)
		}
	}
	wantDetail := "POLICY BUG: queued at L6 · queued 2026-12-12 10:00 UTC · expires 2026-12-13 10:00 UTC · " +
		"rule deps → approve · merge needs review"
	if got := approvalDetail(row); got != wantDetail {
		t.Errorf("approvalDetail = %q, want %q", got, wantDetail)
	}

	for _, tt := range []struct {
		row  client.ApprovalRow
		want string
	}{
		{client.ApprovalRow{ID: "only-id"}, "only-id"},
		{client.ApprovalRow{Agent: "a", Repo: "acme/app"}, "a · acme/app"},
		{client.ApprovalRow{Agent: "a", Number: 7}, "a · #7"},
	} {
		if got := approvalLabel(tt.row); got != tt.want {
			t.Errorf("approvalLabel(%+v) = %q, want %q", tt.row, got, tt.want)
		}
	}
}

// TestApprovalsDecisionTargetsSelectionOrCursor: with nothing selected a
// decision addresses the row under the cursor; with a selection it addresses
// exactly the selection, in list order.
func TestApprovalsDecisionTargetsSelectionOrCursor(t *testing.T) {
	o := loadedApprovals(t, approvalRows("a1", "a2", "a3")...)
	o = o.Move(1)
	o, ok := o.BeginConfirm(false)
	if !ok {
		t.Fatal("x on a loaded list opened no question")
	}
	view := o.View(100, 30)
	if !strings.Contains(view, "Deny 1 request?") || !strings.Contains(view, "• agent-a2") || strings.Contains(view, "• agent-a1") {
		t.Fatalf("confirmation does not name the cursor's request alone:\n%s", view)
	}
	_, d, ok := o.Confirm()
	if !ok || d.Approve || !slices.Equal(d.IDs, []string{"a2"}) {
		t.Fatalf("Confirm = %+v, %v; want deny [a2]", d, ok)
	}

	o = loadedApprovals(t, approvalRows("a1", "a2", "a3")...)
	o = o.Move(2).ToggleSelect().Move(-2).ToggleSelect()
	if got := o.Selected(); !slices.Equal(got, []string{"a1", "a3"}) {
		t.Fatalf("Selected() = %v", got)
	}
	o, _ = o.BeginConfirm(true)
	view = o.View(100, 30)
	if !strings.Contains(view, "Approve 2 requests?") || strings.Contains(view, "• agent-a2") {
		t.Fatalf("confirmation does not name exactly the selection:\n%s", view)
	}
	_, d, _ = o.Confirm()
	if !d.Approve || !slices.Equal(d.IDs, []string{"a1", "a3"}) {
		t.Fatalf("decision = %+v, want approve [a1 a3]", d)
	}
}

// TestApprovalsConfirmationFreezesItsTargets: while a question is open the
// cursor and the selection cannot change, a cancel sends nothing, and a stray
// confirm without a question sends nothing.
func TestApprovalsConfirmationFreezesItsTargets(t *testing.T) {
	o := loadedApprovals(t, approvalRows("a1", "a2")...)
	if _, _, ok := o.Confirm(); ok {
		t.Fatal("Confirm with no open question returned a decision")
	}
	o, _ = o.BeginConfirm(true)
	if o.Move(1).Cursor() != 0 || len(o.ToggleSelect().Selected()) != 0 || len(o.ToggleSelectAll().Selected()) != 0 {
		t.Fatal("the cursor or selection moved under an open question")
	}
	if _, ok := o.BeginConfirm(false); ok {
		t.Fatal("a second question replaced the open one")
	}
	if !strings.Contains(o.View(100, 30), "y confirm  n/esc cancel") {
		t.Fatal("open question does not say how to answer it")
	}
	o = o.CancelConfirm()
	if o.Confirming() || o.Pending() {
		t.Fatal("cancel left a question or a request open")
	}

	o, _ = o.BeginConfirm(true)
	o, _, _ = o.Confirm()
	if !o.Pending() || !o.CancelConfirm().Pending() {
		t.Fatal("a request in flight was cancellable")
	}
	if !strings.Contains(o.View(100, 30), "working…") {
		t.Fatal("request in flight is not shown")
	}
}

func TestApprovalsSelectAllToggles(t *testing.T) {
	o := loadedApprovals(t, approvalRows("a1", "a2", "a3")...)
	o = o.ToggleSelectAll()
	if got := o.Selected(); len(got) != 3 {
		t.Fatalf("select all selected %v", got)
	}
	if !strings.Contains(o.View(100, 30), "a approve 3  x deny 3") {
		t.Fatalf("footer does not count the selection:\n%s", o.View(100, 30))
	}
	if got := o.ToggleSelectAll().Selected(); len(got) != 0 {
		t.Fatalf("second toggle left %v selected", got)
	}
	if got := o.ToggleSelect().ToggleSelect().Selected(); len(got) != 3 {
		t.Fatalf("toggling one row twice changed the selection to %v", got)
	}
}

func TestApprovalsRefusesASelectionLargerThanOneBulkRequest(t *testing.T) {
	ids := make([]string, client.MaxBulkApprovals+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("id-%03d", i)
	}
	o := loadedApprovals(t, approvalRows(ids...)...).ToggleSelectAll()
	o, ok := o.BeginConfirm(true)
	if ok || o.Confirming() {
		t.Fatal("a question opened for more ids than one bulk request carries")
	}
	if !strings.Contains(o.Err(), "resolve at most 200 at once") {
		t.Fatalf("Err() = %q", o.Err())
	}
}

// TestApprovalsReportsOnlyWhatTheServerConfirmed is the acceptance rule: a
// refused request is a failure with no receipt, a partial bulk names each id
// that was not resolved, and an id the server did not report on is not counted
// as resolved.
func TestApprovalsReportsOnlyWhatTheServerConfirmed(t *testing.T) {
	forbidden := &client.APIError{StatusCode: http.StatusForbidden, Method: http.MethodPost, Path: "/api/approvals/bulk"}
	tests := []struct {
		name       string
		results    []client.ApprovalItemResult
		err        error
		wantNotice string
		wantErr    []string
	}{
		{
			name:       "all resolved",
			results:    []client.ApprovalItemResult{{ID: "a1", OK: true}, {ID: "a2", OK: true}},
			wantNotice: "Approved 2 requests",
		},
		{
			name:    "refused",
			err:     forbidden,
			wantErr: []string{"Approve 2 requests failed: owner access required"},
		},
		{
			name:    "partial",
			results: []client.ApprovalItemResult{{ID: "a1", OK: true}, {ID: "a2", Error: "already resolved"}},
			wantErr: []string{"Approved 1 of 2 requests; 1 not resolved:", "a2: already resolved"},
		},
		{
			name:    "none resolved, one unreported",
			results: []client.ApprovalItemResult{{ID: "a1"}},
			wantErr: []string{"Approve failed for all 2 requests:", "a1: not resolved", "a2: no result reported"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := loadedApprovals(t, approvalRows("a1", "a2")...).ToggleSelectAll()
			o, _ = o.BeginConfirm(true)
			o, d, _ := o.Confirm()

			// A result for a different decision is not this request's answer.
			if stale := o.SetActionResult(ApprovalDecision{Approve: false, IDs: d.IDs}, nil, nil); !stale.Pending() {
				t.Fatal("a result for another decision ended the request in flight")
			}

			o = o.SetActionResult(d, tt.results, tt.err)
			if o.Pending() || len(o.Selected()) != 0 {
				t.Fatal("the request or selection outlived its result")
			}
			if o.Notice() != tt.wantNotice {
				t.Errorf("Notice() = %q, want %q", o.Notice(), tt.wantNotice)
			}
			for _, want := range tt.wantErr {
				if !strings.Contains(o.Err(), want) {
					t.Errorf("Err() = %q, want it to contain %q", o.Err(), want)
				}
			}
			if tt.wantErr == nil && o.Err() != "" {
				t.Errorf("Err() = %q on full success", o.Err())
			}
			if tt.wantErr != nil && strings.Contains(o.View(100, 30), "Approved 2") {
				t.Errorf("a failure is shown as a full receipt:\n%s", o.View(100, 30))
			}
		})
	}
}

// TestApprovalsRefreshKeepsCursorAndPrunesSelection: after a re-read the cursor
// stays on the same request, the selection keeps only requests still pending,
// and a superseded read is dropped.
func TestApprovalsRefreshKeepsCursorAndPrunesSelection(t *testing.T) {
	o := loadedApprovals(t, approvalRows("a1", "a2", "a3")...)
	o = o.Move(2).ToggleSelect().Move(-1).ToggleSelect() // cursor a2; a2, a3 selected

	o, stale := o.BeginRefresh()
	o, fresh := o.BeginRefresh()
	o = o.SetSnapshot(stale, client.Approvals{Enabled: true}, nil)
	if !o.Refreshing() || len(o.Rows()) != 3 {
		t.Fatal("a superseded read replaced the list")
	}
	o = o.SetSnapshot(fresh, client.Approvals{Enabled: true, Items: approvalRows("a0", "a2")}, nil)
	if got := o.Rows()[o.Cursor()].ID; got != "a2" {
		t.Errorf("cursor on %q after refresh, want a2", got)
	}
	if got := o.Selected(); !slices.Equal(got, []string{"a2"}) {
		t.Errorf("Selected() after refresh = %v, want [a2]", got)
	}

	o, id := o.Move(1).BeginRefresh()
	o = o.SetSnapshot(id, client.Approvals{Enabled: true, Items: approvalRows("b1")}, nil)
	if o.Cursor() != 0 {
		t.Errorf("cursor = %d past the shorter list", o.Cursor())
	}
}

// TestApprovalsViewFitsTheTerminal: a long inbox scrolls instead of growing the
// overlay past the terminal, keeping the cursor's row in view.
func TestApprovalsViewFitsTheTerminal(t *testing.T) {
	ids := make([]string, 30)
	for i := range ids {
		ids[i] = fmt.Sprintf("r%02d", i)
	}
	o := loadedApprovals(t, approvalRows(ids...)...).Move(25)
	for _, size := range [][2]int{{60, 20}, {100, 30}} {
		view := o.View(size[0], size[1])
		if h := lipgloss.Height(view); h > size[1] {
			t.Errorf("at %dx%d the overlay is %d lines", size[0], size[1], h)
		}
		if w := lipgloss.Width(view); w > size[0] {
			t.Errorf("at %dx%d the overlay is %d columns", size[0], size[1], w)
		}
		if !strings.Contains(view, "agent-r25") {
			t.Errorf("at %dx%d the cursor's row is not shown:\n%s", size[0], size[1], view)
		}
		if !strings.Contains(view, "showing") {
			t.Errorf("at %dx%d the view does not say it is scrolled:\n%s", size[0], size[1], view)
		}
	}

	confirming, _ := o.ToggleSelectAll().BeginConfirm(true)
	if view := confirming.View(60, 20); lipgloss.Height(view) > 20 || !strings.Contains(view, "…and 25 more") {
		t.Errorf("a 30-target confirmation does not fit or does not summarise:\n%s", view)
	}
}
