package proxy

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
)

// paneCaptureIncident is the pane-captured agent activity line from the
// 2026-12-15 hosted-hive report, verbatim in shape: a multi-line TUI capture
// whose grep pattern carries a single backslash before `|`. Inside a JSON string
// `\|` is not a valid escape, so a hand-built `"message":"%s"` turned the whole
// document into garbage and every strict parser (the dashboard's JSON.parse
// included) rejected it.
const paneCaptureIncident = "● Verifying README claims against workflows and links\n" +
	"  ⎿  $ cd /tmp/benchmarks; grep -n \"cron\\|schedule\" .github/workflows/*.yml; head -20"

// hostileJSONTexts are the inputs a hand-rolled escaper gets wrong: a backslash
// before a non-escape character, a raw control byte, a lone trailing backslash
// (it escapes the closing quote), invalid UTF-8, a backtick, and the full
// pane-capture shape above.
func hostileJSONTexts() []string {
	return []string{
		paneCaptureIncident,
		"pipe alternation \\| inside a string",
		"control \x01 byte",
		"lone backslash at end \\",
		"invalid utf8 \xff byte",
		"backtick ` and ${VAR}",
		"quote \" newline\n tab\t end",
	}
}

// jsonRoundTripText is what encoding/json decodes back: invalid UTF-8 is
// replaced with U+FFFD, everything else is byte-identical.
func jsonRoundTripText(s string) string {
	return strings.ToValidUTF8(s, "�")
}

func TestInferenceErrorJSONIsValidAndRoundTrips(t *testing.T) {
	for _, text := range hostileJSONTexts() {
		body := inferenceErrorJSON("api_error", text)
		if !json.Valid(body) {
			t.Fatalf("inferenceErrorJSON(%q) produced invalid JSON: %q", text, body)
		}
		var got inferenceErrorEnvelope
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("inferenceErrorJSON(%q) did not parse: %v (body %q)", text, err, body)
		}
		if got.Type != "error" || got.Error.Type != "api_error" {
			t.Errorf("inferenceErrorJSON(%q) envelope = %+v, want type=error api_error", text, got)
		}
		if want := jsonRoundTripText(text); got.Error.Message != want {
			t.Errorf("inferenceErrorJSON(%q) message = %q, want %q", text, got.Error.Message, want)
		}
	}
}

// writeHTTPError is the raw-CONNECT error writer: its body goes straight onto
// the wire to a CLI, so it has the same validity requirement as the handler
// envelopes.
func TestWriteHTTPErrorBodyIsValidJSON(t *testing.T) {
	p := &GitHubProxy{}
	for _, text := range hostileJSONTexts() {
		server, client := net.Pipe()
		written := make(chan struct{})
		go func() {
			p.writeHTTPError(server, http.StatusBadGateway, text)
			close(written)
		}()
		resp, err := http.ReadResponse(bufio.NewReader(client), nil)
		if err != nil {
			server.Close()
			client.Close()
			t.Fatalf("read writeHTTPError response for %q: %v", text, err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		<-written
		server.Close()
		client.Close()
		if err != nil {
			t.Fatalf("read writeHTTPError body for %q: %v", text, err)
		}
		// The body must be length-framed, not EOF-framed: a CLI reading a
		// CONNECT-tunnel error cannot see a close that never comes.
		if resp.ContentLength != int64(len(body)) {
			t.Fatalf("writeHTTPError(%q) framed body with Content-Length %d, want %d: the read above depends on EOF otherwise", text, resp.ContentLength, len(body))
		}
		if !json.Valid(body) {
			t.Fatalf("writeHTTPError(%q) body is invalid JSON: %q", text, body)
		}
		var got inferenceErrorEnvelope
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("writeHTTPError(%q) body did not parse: %v (body %q)", text, err, body)
		}
		if want := jsonRoundTripText(text); got.Error.Message != want {
			t.Errorf("writeHTTPError(%q) message = %q, want %q", text, got.Error.Message, want)
		}
	}
}

// No inference error body may be assembled from format strings: every textual
// part must reach the wire through encoding/json. This asserts the invariant at
// the source level so a new hand-built envelope cannot slip back in.
func TestNoHandBuiltInferenceErrorEnvelopes(t *testing.T) {
	for _, file := range []string{
		"github_proxy.go",
		"github_proxy_inference.go",
		"inference_path.go",
	} {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		for _, marker := range []string{
			"Sprintf(`{\"type\":\"error\"",
			"Sprintf(\"{\\\"type\\\":\\\"error\\\"",
		} {
			if strings.Contains(string(src), marker) {
				t.Errorf("%s hand-builds an error envelope (%s); use inferenceErrorJSON so the body is json.Marshal output", file, marker)
			}
		}
	}
}
