package panes_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// loadedControls returns an overlay for agent with snap applied.
func loadedControls(agent string, snap panes.AgentControlsSnapshot) panes.AgentControlsOverlay {
	o, id := panes.NewAgentControlsOverlay(agent, "").BeginRefresh()
	return o.SetSnapshot(id, snap)
}

// moveTo puts the row cursor on row.
func moveTo(o panes.AgentControlsOverlay, row panes.AgentControl) panes.AgentControlsOverlay {
	return o.Move(-100).Move(int(row))
}

func TestAgentControlsModelScopedEffortComesFromTheCatalog(t *testing.T) {
	o := loadedControls("scanner", panes.AgentControlsSnapshot{
		Settings: client.AgentSettings{Name: "scanner", CLI: "copilot", Model: "gpt-5", ReasoningEffort: "low"},
		Catalog: []client.BackendCatalogEntry{{
			ID:                      "copilot",
			ReasoningEfforts:        map[string][]string{"openai/gpt-5": {"low", "medium"}},
			DefaultReasoningEfforts: map[string]string{"gpt-5": "medium"},
		}},
	})
	o, ok := moveTo(o, panes.AgentControlEffort).Enter()
	if !ok || !o.Choosing() {
		t.Fatal("a copilot model the catalog lists levels for should offer an effort list")
	}
	view := o.View(100, 0)
	for _, want := range []string{"default (model: medium)", "low (current)", "medium"} {
		if !strings.Contains(view, want) {
			t.Errorf("effort list is missing %q:\n%s", want, view)
		}
	}
	// The cursor starts on the current level; choosing it is not a change.
	if next, ok := o.Enter(); ok || next.Confirming() {
		t.Error("choosing the level already in effect must not open a confirmation")
	}
	next, ok := o.Move(1).Enter()
	if !ok || next.Proposed() != (panes.AgentChange{Kind: panes.AgentChangeEffort, Agent: "scanner", Value: "medium"}) {
		t.Fatalf("proposed = %+v, want medium for scanner", next.Proposed())
	}
}

func TestAgentControlsEffortUnavailableOffersNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		snap panes.AgentControlsSnapshot
		want string
	}{
		{
			name: "backend without an effort control",
			snap: panes.AgentControlsSnapshot{Settings: client.AgentSettings{Name: "a", CLI: "goose"}},
			want: "no effort control for goose",
		},
		{
			name: "catalog read failed",
			snap: panes.AgentControlsSnapshot{
				Settings:   client.AgentSettings{Name: "a", CLI: "omp", Model: "m"},
				CatalogErr: &client.APIError{StatusCode: 503, Method: "GET", Path: "/api/config/backends"},
			},
			want: "unavailable",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := moveTo(loadedControls("a", tc.snap), panes.AgentControlEffort)
			if !strings.Contains(o.View(100, 0), tc.want) {
				t.Errorf("effort row does not say %q:\n%s", tc.want, o.View(100, 0))
			}
			if next, ok := o.Enter(); ok || next.Choosing() || next.Confirming() {
				t.Error("an effort row with no known levels must offer nothing")
			}
		})
	}
}

func TestAgentControlsUnknownSettingsOfferOnlyStatelessWrites(t *testing.T) {
	o := loadedControls("scanner", panes.AgentControlsSnapshot{SettingsErr: errors.New("boom")})
	for _, row := range []panes.AgentControl{panes.AgentControlEffort, panes.AgentControlBackend, panes.AgentControlPinBackend, panes.AgentControlPinModel} {
		if _, ok := moveTo(o, row).Enter(); ok {
			t.Errorf("row %d acted without a settings read", row)
		}
	}
	next, ok := moveTo(o, panes.AgentControlResetRestarts).Enter()
	if !ok || next.Proposed() != (panes.AgentChange{Kind: panes.AgentChangeResetRestarts, Agent: "scanner"}) {
		t.Errorf("reset restarts needs no state; proposed = %+v", next.Proposed())
	}
}

func TestAgentControlsPinFollowsReportedState(t *testing.T) {
	o := loadedControls("scanner", panes.AgentControlsSnapshot{
		Settings: client.AgentSettings{Name: "scanner", CLI: "claude", Model: "opus", PinnedBoth: true},
	})
	next, _ := moveTo(o, panes.AgentControlPinModel).Enter()
	if got := next.Proposed(); got.Kind != panes.AgentChangeUnpin || got.Value != client.PinDimensionModel {
		t.Errorf("a whole-agent pin should offer unpinning the model, got %+v", got)
	}

	o = loadedControls("scanner", panes.AgentControlsSnapshot{
		Settings: client.AgentSettings{Name: "scanner", CLI: "claude", Model: "opus"},
	})
	next, _ = moveTo(o, panes.AgentControlPinModel).Enter()
	if q := next.Proposed().Question(client.AgentSettings{Model: "opus"}); q != "Pin scanner's model at opus?" {
		t.Errorf("question = %q", q)
	}
}

func TestAgentControlsSupersededReadIsDropped(t *testing.T) {
	o, first := panes.NewAgentControlsOverlay("scanner", "").BeginRefresh()
	o, second := o.BeginRefresh()
	o = o.SetSnapshot(first, panes.AgentControlsSnapshot{Settings: client.AgentSettings{Name: "scanner", CLI: "stale"}})
	if !o.Refreshing() {
		t.Fatal("an older read must not complete a newer refresh")
	}
	o = o.SetSnapshot(second, panes.AgentControlsSnapshot{Settings: client.AgentSettings{Name: "scanner", CLI: "codex"}})
	if v := o.View(100, 0); strings.Contains(v, "stale") || !strings.Contains(v, "codex") {
		t.Errorf("view does not show the newest read:\n%s", v)
	}
}

func TestAgentControlsLongChoiceListFitsTheTerminal(t *testing.T) {
	gateways := make([]string, 30)
	for i := range gateways {
		gateways[i] = "gw-" + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	o := loadedControls("scanner", panes.AgentControlsSnapshot{
		Settings: client.AgentSettings{Name: "scanner", CLI: "claude"},
		Gateways: gateways,
	})
	o, _ = moveTo(o, panes.AgentControlBackend).Enter()
	o = o.Move(100) // last entry
	view := o.View(100, 24)
	if h := lipgloss.Height(view); h > 24 {
		t.Errorf("overlay is %d lines tall in a 24-line terminal", h)
	}
	if !strings.Contains(view, "> "+gateways[len(gateways)-1]) {
		t.Errorf("the window does not follow the cursor to the last entry:\n%s", view)
	}
}

func TestAgentControlsReceiptUsesServerAnswer(t *testing.T) {
	applied := false
	change := panes.AgentChange{Kind: panes.AgentChangeBackend, Agent: "scanner", Value: "codex"}
	got := change.Receipt(client.AgentControlResult{Agent: "scanner", Backend: "codex", Applied: &applied, Message: "saved; applies when scanner starts"})
	if got != "scanner backend → codex: saved; applies when scanner starts" {
		t.Errorf("receipt = %q", got)
	}
	restart := panes.AgentChange{Kind: panes.AgentChangeRestart, Agent: "scanner"}
	if got := restart.Receipt(client.AgentControlResult{KickCancelled: true}); !strings.Contains(got, "pending kick was cancelled") {
		t.Errorf("restart receipt = %q, want it to say the kick was cancelled", got)
	}
}
