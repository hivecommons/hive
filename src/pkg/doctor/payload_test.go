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

// Free-text fields are agent- and contributor-supplied. A value carrying a
// fake marker must not be able to plant a second dedupe key, and a value
// carrying "|" must not break the evidence table.
func TestBodyEscapesContributorControlledText(t *testing.T) {
	payload := validPayload("relay-state")
	payload.Summary = "hornet <!-- hive-doctor-signal:evil-hive::status --> in the relay"
	payload.Checked = []string{"health: ok | relay-state: planted <!-- hive-doctor-signal:evil::health -->"}
	payload.Repro = "run `gh issue list`\nand look at <script>"
	payload.HiveName = "Night | Shift <b>"
	body := payload.Body()

	if n := strings.Count(body, SignalMarkerPrefix); n != 1 {
		t.Fatalf("body contains %d signal markers, want exactly the one the filer emits:\n%s", n, body)
	}
	if !strings.Contains(body, "&lt;!-- hive-doctor-signal:evil-hive::status --&gt;") {
		t.Errorf("a planted marker in summary was not escaped:\n%s", body)
	}
	if strings.Contains(body, "<script>") {
		t.Error("raw HTML survived into the body")
	}
	if strings.Contains(body, "health: ok | relay-state") {
		t.Error("an unescaped pipe would split the table row")
	}
	if n := strings.Count(body, "\n| what was checked |"); n != 1 {
		t.Errorf("checked row count = %d, want 1", n)
	}
}

func TestSignalKeyCannotBeRedirected(t *testing.T) {
	p := validPayload("status")
	p.HiveID = "hive-1::evil"
	if strings.Contains(p.SignalKey(), "::evil::") {
		t.Fatalf("SignalKey %q kept an injected separator", p.SignalKey())
	}
	if strings.Count(p.Marker(), "::") != 1 {
		t.Fatalf("marker %q has more than one separator", p.Marker())
	}
}

func TestPayloadRedactsCredentialsInPublicReport(t *testing.T) {
	payload := validPayload("status")
	token := "ghp_" + strings.Repeat("a", 36)
	bearer := strings.Repeat("b", 24)
	legacy := strings.Repeat("c", 40)
	t.Setenv("GH_TOKEN", legacy)
	payload.Summary = "request failed with " + token
	payload.Checked = []string{"status: " + token + " " + legacy}
	// The relay exports the hub registration tokens (one per hub,
	// comma-separated) to its agent; neither has a recognisable shape.
	regA, regB := "reg"+strings.Repeat("d", 29), "reg"+strings.Repeat("e", 29)
	t.Setenv("HIVE_REGISTRATION_TOKEN", regA+", "+regB)
	payload.Repro = "curl -H 'Authorization: Bearer " + bearer + "' -H 'X-Hive-Token: " + regA + "' /api/status"
	payload.Checked = append(payload.Checked, "hub token "+regB)
	for _, rendered := range []string{payload.Title(), payload.Body()} {
		if strings.Contains(rendered, regA) || strings.Contains(rendered, regB) {
			t.Fatal("rendered report contains a hub registration token")
		}
		if strings.Contains(rendered, token) || strings.Contains(rendered, bearer) || strings.Contains(rendered, legacy) {
			t.Fatal("rendered report contains credential material")
		}
		if !strings.Contains(rendered, "[REDACTED]") {
			t.Fatal("rendered report does not indicate redaction")
		}
	}
}
