package dashboard

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// statusIncidentPane is the pane-captured agent activity line from the
// 2026-12-15 hosted-hive report, kept in the shape that broke a strict parser: a
// multi-line TUI capture whose grep pattern carries a single backslash before
// `|`. JSON has no `\|` escape, so a body that inserted this text without
// encoding/json was invalid from that byte onward.
const statusIncidentPane = "● Verifying README claims against workflows and links\n" +
	"  ⎿  $ cd /tmp/benchmarks; grep -n \"cron\\|schedule\" .github/workflows/*.yml; head -20"

// hostileStatusTexts are the values a hand-rolled escaper gets wrong.
func hostileStatusTexts() []string {
	return []string{
		statusIncidentPane,
		"pipe alternation \\| inside a string",
		"control \x01 byte",
		"lone backslash at end \\",
		"invalid utf8 \xff byte",
		"backtick ` and ${VAR}",
	}
}

// statusJSONRoundTrip is what encoding/json decodes back for encoding/json's
// own input: invalid UTF-8 becomes U+FFFD, every other byte survives.
func statusJSONRoundTrip(s string) string {
	return strings.ToValidUTF8(s, "�")
}

// TestStatusJSONIsValidWithHostilePaneText guards the whole-document invariant:
// GET /api/status is one json.Marshal, so pane text carrying a backslash, a
// control byte, a trailing backslash or invalid UTF-8 must still parse and the
// parsed value must round-trip. It covers the identity and gzip paths a browser
// actually uses.
func TestStatusJSONIsValidWithHostilePaneText(t *testing.T) {
	s := newTestServer()
	payload := minimalPayload()
	payload.Agents = []FrontendAgent{{
		Name:             "scanner",
		State:            "running",
		Busy:             "working",
		LiveSummary:      statusIncidentPane,
		DetailSummary:    statusIncidentPane,
		StructuredStatus: "BLOCKED",
		StatusEvidence:   "blocked: " + statusIncidentPane,
	}}
	s.UpdateStatus(payload)

	rec := doGet(s, "/api/status")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	body := rec.Body.Bytes()
	if !json.Valid(body) {
		t.Fatalf("GET /api/status body is invalid JSON with a %d-byte payload", len(body))
	}
	assertStatusPaneRoundTrip(t, body)

	// The browser path: Accept-Encoding: gzip must decode to the same document.
	gzRec := httptest.NewRecorder()
	gzReq := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	gzReq.Header.Set("Accept-Encoding", "gzip")
	s.mux.ServeHTTP(gzRec, gzReq)
	if gzRec.Code != http.StatusOK {
		t.Fatalf("gzip GET /api/status = %d, want 200", gzRec.Code)
	}
	if got := gzRec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	zr, err := gzip.NewReader(bytes.NewReader(gzRec.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	unzipped, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	if !json.Valid(unzipped) {
		t.Fatalf("gzip GET /api/status body is invalid JSON (%d bytes)", len(unzipped))
	}
	assertStatusPaneRoundTrip(t, unzipped)
}

func assertStatusPaneRoundTrip(t *testing.T, body []byte) {
	t.Helper()
	var got StatusPayload
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal /api/status: %v", err)
	}
	if len(got.Agents) != 1 {
		t.Fatalf("agents = %d, want 1", len(got.Agents))
	}
	want := statusJSONRoundTrip(statusIncidentPane)
	if got.Agents[0].LiveSummary != want {
		t.Errorf("liveSummary round-trip = %q, want %q", got.Agents[0].LiveSummary, want)
	}
	if got.Agents[0].DetailSummary != want {
		t.Errorf("detailSummary round-trip = %q, want %q", got.Agents[0].DetailSummary, want)
	}
	if got.Agents[0].StatusEvidence != "blocked: "+want {
		t.Errorf("statusEvidence round-trip = %q, want %q", got.Agents[0].StatusEvidence, "blocked: "+want)
	}
}

// TestStatusJSONKeepsEveryHostileShape is the table form: each value on its own,
// so a failure names the exact shape that was inserted raw.
func TestStatusJSONKeepsEveryHostileShape(t *testing.T) {
	for _, text := range hostileStatusTexts() {
		encoded, err := json.Marshal(FrontendAgent{Name: "scanner", DetailSummary: text})
		if err != nil {
			t.Fatalf("marshal agent with %q: %v", text, err)
		}
		if !json.Valid(encoded) {
			t.Fatalf("agent JSON with %q is invalid: %q", text, encoded)
		}
		var got FrontendAgent
		if err := json.Unmarshal(encoded, &got); err != nil {
			t.Fatalf("unmarshal agent with %q: %v", text, err)
		}
		if want := statusJSONRoundTrip(text); got.DetailSummary != want {
			t.Errorf("detailSummary = %q, want %q", got.DetailSummary, want)
		}
	}
}
