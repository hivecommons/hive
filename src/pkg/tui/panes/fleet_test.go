package panes

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/tui/client"
)

var errForbidden = &client.APIError{StatusCode: http.StatusForbidden, Method: http.MethodGet, Path: "/api/producers/hold"}

// loadedFleet returns an overlay holding snap as its accepted read.
func loadedFleet(t *testing.T, snap FleetSnapshot) FleetOverlay {
	t.Helper()
	o, id := NewFleetOverlay().BeginRefresh()
	o = o.SetSnapshot(id, snap)
	if o.Refreshing() {
		t.Fatal("overlay still refreshing after its read was accepted")
	}
	return o
}

func TestFleetOverlayOffersNothingUntilStateIsKnown(t *testing.T) {
	o := NewFleetOverlay()
	for c := FleetBreaker; c < fleetControlCount; c++ {
		if a, ok := o.ActionFor(c); ok || a != FleetActionNone {
			t.Fatalf("before any read, %v offers %v", c, a)
		}
		if got := o.stateText(c); got != "loading…" {
			t.Fatalf("stateText(%v) before a read = %q", c, got)
		}
	}
	if _, ok := o.BeginConfirm(); ok {
		t.Fatal("BeginConfirm opened a question before any read")
	}
	view := o.View(100)
	if !strings.Contains(view, "loading…") || !strings.Contains(view, "j/k move  esc close") {
		t.Fatalf("unloaded view missing loading/neutral footer:\n%s", view)
	}

	o = loadedFleet(t, FleetSnapshot{})
	o, _ = o.BeginRefresh()
	if _, ok := o.ActionFor(FleetBreaker); ok {
		t.Fatal("an action is offered while a re-read is outstanding")
	}
	if got := o.subtitle(); got != "refreshing…" {
		t.Fatalf("subtitle while refreshing = %q", got)
	}
}

func TestFleetOverlayDropsSupersededRead(t *testing.T) {
	o, stale := NewFleetOverlay().BeginRefresh()
	o, fresh := o.BeginRefresh()
	o = o.SetSnapshot(stale, FleetSnapshot{Breaker: client.BreakerState{Engaged: true}})
	if !o.Refreshing() {
		t.Fatal("a superseded read ended the outstanding one")
	}
	o = o.SetSnapshot(fresh, FleetSnapshot{})
	if a, _ := o.ActionFor(FleetBreaker); a != FleetEngageBreaker {
		t.Fatalf("breaker action = %v, want engage from the fresh (released) read", a)
	}
}

func TestFleetOverlayActionFollowsReportedState(t *testing.T) {
	tests := []struct {
		name string
		snap FleetSnapshot
		want [fleetControlCount]FleetAction
	}{
		{"all off", FleetSnapshot{}, [fleetControlCount]FleetAction{FleetEngageBreaker, FleetEnableDrain, FleetSetBoost}},
		{"all on", FleetSnapshot{
			Breaker: client.BreakerState{Engaged: true},
			Drain:   client.ProducerHold{Engaged: true},
			Boost:   client.GovernorBoost{Active: true},
		}, [fleetControlCount]FleetAction{FleetReleaseBreaker, FleetDisableDrain, FleetClearBoost}},
		{"all unreadable", FleetSnapshot{
			BreakerErr: errors.New("down"), DrainErr: errForbidden, BoostErr: errForbidden,
		}, [fleetControlCount]FleetAction{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := loadedFleet(t, tt.snap)
			for c := FleetBreaker; c < fleetControlCount; c++ {
				got, ok := o.ActionFor(c)
				if got != tt.want[c] || ok != (tt.want[c] != FleetActionNone) {
					t.Fatalf("ActionFor(%v) = %v,%v want %v", c, got, ok, tt.want[c])
				}
			}
		})
	}
	if a, ok := loadedFleet(t, FleetSnapshot{}).ActionFor(fleetControlCount); ok || a != FleetActionNone {
		t.Fatalf("out-of-range control offers %v", a)
	}
}

func TestFleetOverlayMoveClampsAndLocksDuringQuestion(t *testing.T) {
	o := loadedFleet(t, FleetSnapshot{})
	if o = o.Move(-1); o.Selected() != FleetBreaker {
		t.Fatalf("Move(-1) from top selected %v", o.Selected())
	}
	if o = o.Move(10); o.Selected() != FleetBoost {
		t.Fatalf("Move(10) selected %v, want last row", o.Selected())
	}
	o, ok := o.BeginConfirm()
	if !ok {
		t.Fatal("BeginConfirm refused a known state")
	}
	if o = o.Move(-1); o.Selected() != FleetBoost {
		t.Fatal("cursor moved while a confirmation was open")
	}
}

func TestFleetOverlayConfirmFlowSendsOneAction(t *testing.T) {
	o := loadedFleet(t, FleetSnapshot{Drain: client.ProducerHold{Engaged: true}}).Move(1)

	if _, _, ok := o.Confirm(); ok {
		t.Fatal("Confirm sent an action with no question open")
	}
	o, ok := o.BeginConfirm()
	if !ok || !o.Confirming() {
		t.Fatal("BeginConfirm did not open the question")
	}
	if _, again := o.BeginConfirm(); again {
		t.Fatal("a second BeginConfirm reopened the question")
	}
	view := o.View(100)
	for _, want := range []string{"Disable Drain mode?", "Restores the cadences", "y confirm  n/esc cancel"} {
		if !strings.Contains(view, want) {
			t.Fatalf("confirmation view missing %q:\n%s", want, view)
		}
	}

	if c := o.CancelConfirm(); c.Confirming() || c.Pending() {
		t.Fatal("CancelConfirm left the question open or a write pending")
	}

	o, action, ok := o.Confirm()
	if !ok || action != FleetDisableDrain || !o.Pending() || o.Confirming() {
		t.Fatalf("Confirm = %v,%v pending=%v confirming=%v", action, ok, o.Pending(), o.Confirming())
	}
	if _, _, again := o.Confirm(); again {
		t.Fatal("a second y sent another write")
	}
	if _, ok := o.BeginConfirm(); ok {
		t.Fatal("BeginConfirm opened while a write was in flight")
	}
	if c := o.CancelConfirm(); !c.Pending() {
		t.Fatal("CancelConfirm dropped the write in flight")
	}
	if got := o.footer(); got != "working…" {
		t.Fatalf("footer while pending = %q", got)
	}

	if stray := o.SetActionResult(FleetEnableDrain, nil); !stray.Pending() {
		t.Fatal("a result for another action closed the write in flight")
	}
	o = o.SetActionResult(FleetDisableDrain, nil)
	if o.Pending() || !strings.Contains(o.View(100), "Drain mode disabled") {
		t.Fatalf("accepted write not receipted:\n%s", o.View(100))
	}
}

func TestFleetOverlayFailedWriteIsReportedAsFailure(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"forbidden", errForbidden, "Engage the circuit breaker failed: owner access required"},
		{"other", errors.New("connection refused"), "Engage the circuit breaker failed: connection refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o, _ := loadedFleet(t, FleetSnapshot{}).BeginConfirm()
			o, action, _ := o.Confirm()
			o = o.SetActionResult(action, tt.err)
			view := o.View(200)
			if o.Pending() || !strings.Contains(view, tt.want) {
				t.Fatalf("view missing %q:\n%s", tt.want, view)
			}
			if strings.Contains(view, FleetEngageBreaker.Done()) {
				t.Fatalf("failed write shown as success:\n%s", view)
			}
		})
	}
}

func TestFleetOverlayStateText(t *testing.T) {
	const until = "2026-12-12T10:30:00+02:00"
	tests := []struct {
		name string
		snap FleetSnapshot
		c    FleetControl
		want string
	}{
		{"breaker released", FleetSnapshot{}, FleetBreaker, "released"},
		{"breaker holding none", FleetSnapshot{Breaker: client.BreakerState{Engaged: true}}, FleetBreaker, "ENGAGED — holding no agents"},
		{"breaker holding", FleetSnapshot{Breaker: client.BreakerState{Engaged: true, Agents: []string{"scanner", "fixer"}}}, FleetBreaker, "ENGAGED — holding 2: scanner, fixer"},
		{"breaker error", FleetSnapshot{BreakerErr: errors.New("timeout")}, FleetBreaker, "unavailable: timeout"},
		{"drain off", FleetSnapshot{}, FleetDrain, "off"},
		{"drain open-ended", FleetSnapshot{Drain: client.ProducerHold{Engaged: true}}, FleetDrain, "ENABLED until released"},
		{"drain timed with reason", FleetSnapshot{Drain: client.ProducerHold{Engaged: true, Until: until, Reason: "deploy"}}, FleetDrain, "ENABLED until 2026-12-12 08:30 UTC — deploy"},
		{"drain forbidden", FleetSnapshot{DrainErr: errForbidden}, FleetDrain, "unavailable: owner access required"},
		{"boost off", FleetSnapshot{}, FleetBoost, "off"},
		{"boost active", FleetSnapshot{Boost: client.GovernorBoost{Active: true, ExpiresAt: "soon", Agents: []string{"scanner"}, IssuesTaken: 3}}, FleetBoost, "ACTIVE until soon · scanner · 3 issues taken"},
		{"boost active no agents", FleetSnapshot{Boost: client.GovernorBoost{Active: true, ExpiresAt: until}}, FleetBoost, "ACTIVE until 2026-12-12 08:30 UTC · 0 issues taken"},
		{"boost forbidden", FleetSnapshot{BoostErr: errForbidden}, FleetBoost, "unavailable: owner access required"},
		{"unknown control", FleetSnapshot{}, fleetControlCount, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := loadedFleet(t, tt.snap).stateText(tt.c); got != tt.want {
				t.Fatalf("stateText = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFleetOverlayViewShowsRowsAndSelectedVerb(t *testing.T) {
	o := loadedFleet(t, FleetSnapshot{Breaker: client.BreakerState{Engaged: true}})
	view := o.View(100)
	for _, want := range []string{
		"Fleet controls", "state as last reported by the hive",
		"> Circuit breaker", "Drain mode", "Governor boost",
		"j/k move  enter release  esc close",
	} {
		if !strings.Contains(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}
	if narrow := o.View(4); narrow == "" {
		t.Fatal("narrow terminal rendered nothing")
	}
}
