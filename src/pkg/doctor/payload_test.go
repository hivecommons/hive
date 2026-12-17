package doctor

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/fleetreport"
)

// The filed payload is the requirement with teeth: an in-hive agent must be
// able to start work from the issue alone. This pins hive identity, version,
// commit, the failing signal, what was checked, the repro and the attribution.
func TestPayloadBodyCarriesIdentityVersionAndSignal(t *testing.T) {
	payload := validPayload("relay-state")
	body := payload.Body()
	for _, want := range []string{
		"hive id",
		"hive-123",
		"hive slug",
		fleetreport.HiveNameField,
		"Night Shift",
		fleetreport.SpokeField,
		"https://night.example.test",
		"project organization",
		"example-org",
		"ACMM level",
		"L5",
		"hive version",
		"v6.271.0",
		"abc1234",
		"cluster_id",
		"cluster-a",
		"signal",
		"`relay-state`",
		"what was checked",
		"queue-depth: 0 offered, 12 in flight",
		"repro / evidence",
		"/api/contribute/status",
		"joerunde",
		payload.Marker(),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body is missing %q:\n%s", want, body)
		}
	}
	if !strings.HasPrefix(payload.Title(), TitlePrefix+"relay-state:") {
		t.Errorf("title = %q, want the %q prefix and the signal", payload.Title(), TitlePrefix)
	}
}

func TestPayloadMarkerIsPerHiveAndSignal(t *testing.T) {
	a := validPayload("status")
	b := validPayload("status")
	b.HiveID = "hive-456"
	if a.Marker() == b.Marker() {
		t.Fatal("the same signal on two hives must not share a dedupe marker")
	}
	if !strings.Contains(a.Marker(), "hive-123::status") {
		t.Errorf("marker = %q, want hive id and signal", a.Marker())
	}
}

func TestSourceSignalsAreClosedAndReal(t *testing.T) {
	for _, signal := range SourceSignals() {
		if !IsDiagnosticSignal(signal) {
			t.Errorf("SourceSignals returned %q but IsDiagnosticSignal says no", signal)
		}
	}
	if IsDiagnosticSignal("made-up") {
		t.Error("an invented signal must not be a diagnostic")
	}
	if len(SourceSignals()) == 0 {
		t.Fatal("the doctor must have diagnostics to read")
	}
	// Every source names a concrete endpoint or command.
	for _, line := range SourceLines() {
		if !strings.Contains(line, "GET /api/") && !strings.Contains(line, "hive-gh") {
			t.Errorf("source %q names no endpoint or command", line)
		}
	}
}

func TestSignalTitleMatches(t *testing.T) {
	payload := validPayload("relay-state")
	if !SignalTitleMatches(payload.Title(), "relay-state") {
		t.Errorf("title %q must match its signal", payload.Title())
	}
	if SignalTitleMatches(payload.Title(), "health") {
		t.Error("a title for one signal must not match another")
	}
	if !strings.Contains(ActionList(), "file-issue") || !strings.Contains(ActionList(), "diagnose") {
		t.Errorf("ActionList = %q, want the declared actions", ActionList())
	}
	if _, refused := Refusal("teleport"); refused {
		t.Error("an unknown action is not a declared refusal")
	}
}
