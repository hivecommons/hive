package panes_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// The overlay's relay rules (#24315), against the pane alone.

func relayFixture() []panes.HiveRow {
	rows := hiveFixture()
	rows[0].Relays = []panes.RelayRow{
		{Name: "acme-opus", Hive: "acme", Backend: "claude", Model: "claude-opus-4-6", Effort: "high", QuotaReserve: hivectl.QuotaReserve{MinRemainingPct: "10", WeeklyMinRemainingPct: "30"}},
		{Name: "acme-codex", Hive: "acme", Backend: "codex", Model: "gpt-5"},
	}
	return rows
}

func loadedRelays(backends ...string) panes.HivesOverlay {
	return panes.NewHivesOverlay().
		SetHives(relayFixture(), "/cfg/profiles.yml", "/cfg/contributor.env", "ranked").
		SetCheckedBackends(backends)
}

// cursorOn moves the cursor to the relay named name.
func cursorOn(t *testing.T, o panes.HivesOverlay, name string) panes.HivesOverlay {
	t.Helper()
	o = o.Move(-99)
	for range 10 {
		if r, ok := o.SelectedRelay(); ok && r.Name == name {
			return o
		}
		o = o.Move(1)
	}
	t.Fatalf("relay %s is not in the list", name)
	return o
}

func TestHivesRelayLinesAreWalkedButAreNotHives(t *testing.T) {
	o := loadedRelays("claude")
	if _, ok := o.SelectedRelay(); ok {
		t.Error("a hive line reported a relay")
	}
	o = o.Move(1)
	relay, ok := o.SelectedRelay()
	if !ok || relay.Name != "acme-opus" {
		t.Fatalf("second line = %+v (ok=%v), want acme-opus", relay, ok)
	}
	if _, ok := o.Selected(); ok {
		t.Error("a relay line reported a hive, so hive actions would act on it")
	}
	if _, _, ok := o.Submit(); ok {
		t.Error("enter on a relay line emitted a hive action")
	}

	view := o.View(120)
	for _, want := range []string{"└ acme-opus", "claude · claude-opus-4-6 · high", "codex · gpt-5 · default", "checking…", "2 of 5", "o start/stop"} {
		if !strings.Contains(view, want) {
			t.Errorf("list view is missing %q:\n%s", want, view)
		}
	}

	// The cursor stays on the relay across a reload that reorders the hives.
	rows := relayFixture()
	rows[0], rows[1] = rows[1], rows[0]
	o = o.SetHives(rows, "/cfg/profiles.yml", "/cfg/contributor.env", "ranked")
	if relay, ok := o.SelectedRelay(); !ok || relay.Name != "acme-opus" {
		t.Errorf("after a reorder the cursor is on %+v (ok=%v)", relay, ok)
	}
}

func TestHivesRelayStatusAndStartingMarks(t *testing.T) {
	o := loadedRelays("claude")
	if same := o.SetRelayStatus("nope", panes.RelayStatusRunning); len(same.Rows()[0].Relays) != 2 {
		t.Fatal("a status for an unknown relay changed the rows")
	}
	o = o.SetRelayStatus("ACME-OPUS", panes.RelayStatusStopped).
		SetRelayStatus("acme-codex", panes.RelayStatusUnknown).
		SetRelayStarting("acme-opus", true)
	if !o.RelayStarting("acme-opus") {
		t.Fatal("the starting mark was not recorded")
	}
	view := o.View(120)
	if !strings.Contains(view, "starting…") || !strings.Contains(view, "unknown") {
		t.Errorf("relay states are not rendered:\n%s", view)
	}
	// Seen running clears the mark.
	o = o.SetRelayStatus("acme-opus", panes.RelayStatusRunning)
	if o.RelayStarting("acme-opus") || o.Rows()[0].Relays[0].Status != panes.RelayStatusRunning {
		t.Errorf("a running relay is still starting: %+v", o.Rows()[0].Relays[0])
	}
	if !strings.Contains(o.View(120), "running") {
		t.Errorf("running is not rendered:\n%s", o.View(120))
	}
	// A reload that drops the relay drops its mark too.
	o = o.SetRelayStarting("acme-codex", true).SetRelayStarting("acme-opus", true)
	o = o.SetHives(hiveFixture(), "/cfg/profiles.yml", "/cfg/contributor.env", "ranked")
	if o.RelayStarting("acme-codex") || o.RelayStarting("acme-opus") {
		t.Error("a starting mark survived the relay's removal")
	}
	o = o.SetRelayStarting("x", true).SetRelayStarting("x", false)
	if o.RelayStarting("x") {
		t.Error("clearing a starting mark kept it")
	}
}

func TestHivesToggleRelay(t *testing.T) {
	o := cursorOn(t, loadedRelays("claude"), "acme-opus")

	// Status not read yet: nothing happens.
	next, _, ok := o.ToggleRelay()
	if ok || !strings.Contains(next.View(120), "not known yet") {
		t.Fatalf("toggle of an unread relay: ok=%v\n%s", ok, next.View(120))
	}

	stopped := o.SetRelayStatus("acme-opus", panes.RelayStatusStopped)
	next, action, ok := stopped.ToggleRelay()
	if !ok || action.Kind != panes.HivesActionStartRelay || action.Relay != "acme-opus" || !next.Pending() {
		t.Fatalf("start = %+v (ok=%v)", action, ok)
	}
	if _, _, again := next.ToggleRelay(); again {
		t.Error("a second toggle was accepted while one was pending")
	}

	running := o.SetRelayStatus("acme-opus", panes.RelayStatusRunning)
	if _, action, ok := running.ToggleRelay(); !ok || action.Kind != panes.HivesActionStopRelay {
		t.Fatalf("stop = %+v (ok=%v)", action, ok)
	}

	starting := stopped.SetRelayStarting("acme-opus", true)
	if next, _, ok := starting.ToggleRelay(); ok || !strings.Contains(next.View(120), "already starting") {
		t.Errorf("toggle of a starting relay: ok=%v\n%s", ok, next.View(120))
	}

	if _, _, ok := loadedRelays().ToggleRelay(); ok {
		t.Error("toggle on a hive line emitted an action")
	}
}

func TestHivesAddRelayForm(t *testing.T) {
	// From the relay line, the form adds to the relay's hive.
	o, ok := cursorOn(t, loadedRelays("claude", "codex"), "acme-codex").BeginAddRelay()
	if !ok || !o.Typing() {
		t.Fatal("n did not open the relay form")
	}
	view := o.View(120)
	for _, want := range []string{"Add a relay to acme", "[claude]", "claude, codex", "add relay"} {
		if !strings.Contains(view, want) {
			t.Errorf("relay form is missing %q:\n%s", want, view)
		}
	}
	if _, again := o.BeginAddRelay(); again {
		t.Error("n reopened the form while it was open")
	}

	// Incomplete: no model.
	o = o.Type("acme-x")
	if next, _, ok := o.Submit(); ok || !strings.Contains(next.View(120), "needs a name, a backend and a model") {
		t.Fatalf("an incomplete relay was accepted:\n%s", next.View(120))
	}
	// Backend not checked here.
	o = o.NextField(1)
	for range "claude" {
		o = o.Backspace()
	}
	o = o.Type("gemini").NextField(1).Type("gpt-5").NextField(1).Type("high")
	if next, _, ok := o.Submit(); ok || !strings.Contains(next.View(120), "(checked: claude, codex)") {
		t.Fatalf("an unchecked backend was accepted:\n%s", next.View(120))
	}
	o = o.NextField(-1).NextField(-1)
	for range "gemini" {
		o = o.Backspace()
	}
	o = o.Type("codex")
	next, action, ok := o.Submit()
	if !ok || action.Kind != panes.HivesActionAddRelay || action.Name != "acme" || action.Relay != "acme-x" ||
		action.Backend != "codex" || action.Model != "gpt-5" || action.Effort != "high" || !next.Pending() {
		t.Fatalf("add relay = %+v (ok=%v)", action, ok)
	}

	// Name rules, mirrored from hivectl.
	for _, bad := range []string{"bad name", ".", "..", strings.Repeat("a", 65), "ünïcode"} {
		f, _ := loadedRelays("claude").BeginAddRelay()
		f = f.Type(bad).NextField(2).Type("m")
		if next, _, ok := f.Submit(); ok || !strings.Contains(next.View(120), "may use only letters") {
			t.Errorf("relay name %q was accepted:\n%s", bad, next.View(120))
		}
	}

	// Nothing checked on this machine yet.
	f, _ := loadedRelays().BeginAddRelay()
	if !strings.Contains(f.View(120), "none yet") {
		t.Errorf("an empty checked list is not explained:\n%s", f.View(120))
	}
	f = f.Type("r1").NextField(1).Type("claude").NextField(1).Type("m")
	if next, _, ok := f.Submit(); ok || !strings.Contains(next.View(120), "run 'just contribute-check claude' first") {
		t.Errorf("a backend was accepted with none checked:\n%s", next.View(120))
	}

	// Cancel drops the form.
	if c := f.Cancel(); c.Typing() {
		t.Error("cancel left the relay form open")
	}

	// No rows: nothing to add to.
	if _, ok := panes.NewHivesOverlay().SetHives(nil, "", "", "ranked").BeginAddRelay(); ok {
		t.Error("n opened the relay form with no hive")
	}
}

// Bob picks its own model, so the form takes a Bob relay without one.
func TestHivesAddBobRelayFormNeedsNoModel(t *testing.T) {
	o, ok := loadedRelays("bob").BeginAddRelay()
	if !ok {
		t.Fatal("n did not open the relay form")
	}
	next, action, ok := o.Type("acme-bob").Submit()
	if !ok || action.Kind != panes.HivesActionAddRelay || action.Backend != "bob" || action.Model != "" {
		t.Fatalf("add a bob relay = %+v (ok=%v)\n%s", action, ok, next.View(120))
	}
}

func TestHivesEditRelayForm(t *testing.T) {
	base := cursorOn(t, loadedRelays("claude", "codex"), "acme-opus")

	running := base.SetRelayStatus("acme-opus", panes.RelayStatusRunning)
	if next, ok := running.BeginEditRelay(); ok || !strings.Contains(next.View(120), "stop it (o)") {
		t.Fatalf("edit of a running relay opened: ok=%v\n%s", ok, next.View(120))
	}
	if _, ok := loadedRelays().BeginEditRelay(); ok {
		t.Error("m on a hive line opened the relay form")
	}

	o, ok := base.SetRelayStatus("acme-opus", panes.RelayStatusStopped).BeginEditRelay()
	if !ok {
		t.Fatal("m did not open the edit form on a stopped relay")
	}
	view := o.View(120)
	for _, want := range []string{`Edit relay "acme-opus" on acme`, "acme-opus (fixed)", "save relay", "quota reserve (%)  [10]"} {
		if !strings.Contains(view, want) {
			t.Errorf("edit form is missing %q:\n%s", want, view)
		}
	}
	// Tabbing wraps past the fixed name field, both ways.
	o = o.NextField(-1)             // skip fixed name and wrap to the weekly reserve
	o = o.NextField(1)              // skip fixed name and wrap to backend
	o = o.NextField(1).NextField(1) // model, effort
	for range "high" {
		o = o.Backspace()
	}
	o = o.Type("low").NextField(1).Backspace().Backspace().Type("101")
	if invalid, _, ok := o.Submit(); ok || !strings.Contains(invalid.View(120), "0 to 100") {
		t.Fatal("edit accepted a reserve above 100")
	}
	o = o.Backspace().Backspace().Backspace().Type("0")
	next, action, ok := o.Submit()
	if !ok || action.Kind != panes.HivesActionEditRelay || action.Name != "acme-opus" || action.Relay != "acme-opus" ||
		action.Model != "claude-opus-4-6" || action.Effort != "low" ||
		action.QuotaReserve != (hivectl.QuotaReserve{MinRemainingPct: "0", WeeklyMinRemainingPct: "30"}) {
		t.Fatalf("edit = %+v (ok=%v)", action, ok)
	}
	next = next.SetActionError(errors.New("hub said no"))
	if !next.Typing() || !strings.Contains(next.View(120), "hub said no") {
		t.Errorf("a failed edit left the form:\n%s", next.View(120))
	}
	if done := next.SetActionResult("✓ saved"); done.Typing() || !strings.Contains(done.View(120), "✓ saved") {
		t.Errorf("a saved edit did not return to the list:\n%s", done.View(120))
	}
}

func TestHivesEditRelayFormToBobDropsTheModel(t *testing.T) {
	o, ok := cursorOn(t, loadedRelays("claude", "bob"), "acme-opus").BeginEditRelay()
	if !ok {
		t.Fatal("m did not open the edit form")
	}
	for range "claude" {
		o = o.Backspace()
	}
	o = o.Type("bob")
	if next, action, ok := o.Submit(); !ok || action.Backend != "bob" || action.Model != "" {
		t.Fatalf("edit to bob = %+v (ok=%v), want no model\n%s", action, ok, next.View(120))
	}

	// A model typed over the pre-filled one is a choice, so it is kept.
	o = o.NextField(1)
	for range "claude-opus-4-6" {
		o = o.Backspace()
	}
	if _, action, ok := o.Type("my-model").Submit(); !ok || action.Model != "my-model" {
		t.Fatalf("edit to bob with a typed model = %+v (ok=%v), want my-model", action, ok)
	}
}

func TestHivesRemoveRelayConfirmation(t *testing.T) {
	base := cursorOn(t, loadedRelays("claude"), "acme-codex")

	if next, ok := base.SetRelayStarting("acme-codex", true).BeginRemoveRelay(); ok || !strings.Contains(next.View(120), "stop it (o)") {
		t.Fatalf("removal of a starting relay opened: ok=%v", ok)
	}
	if _, ok := loadedRelays().BeginRemoveRelay(); ok {
		t.Error("removal opened on a hive line")
	}

	o, ok := base.BeginRemoveRelay()
	if !ok {
		t.Fatal("d did not open the relay removal")
	}
	view := o.View(120)
	for _, want := range []string{`Remove relay "acme-codex" from acme?`, "Type the relay name (acme-codex)", "enter remove"} {
		if !strings.Contains(view, want) {
			t.Errorf("removal view is missing %q:\n%s", want, view)
		}
	}
	if _, _, ok := o.Type("acme").Submit(); ok {
		t.Error("a partial name removed the relay")
	}
	next, action, ok := o.Type(" ACME-CODEX ").Submit()
	if !ok || action.Kind != panes.HivesActionRemoveRelay || action.Relay != "acme-codex" || !next.Pending() {
		t.Fatalf("remove = %+v (ok=%v)", action, ok)
	}
	failed := next.SetActionError(errors.New("relay is running"))
	if !strings.Contains(failed.View(120), "relay is running") {
		t.Errorf("a failed removal is not shown:\n%s", failed.View(120))
	}
}

func TestHivesRelayRunningRefusalNamesTheStopKey(t *testing.T) {
	msg := panes.RelayRunningRefusal("acme-opus")
	if !strings.Contains(msg, `"acme-opus"`) || !strings.Contains(msg, "(o)") {
		t.Errorf("refusal = %q", msg)
	}
}
