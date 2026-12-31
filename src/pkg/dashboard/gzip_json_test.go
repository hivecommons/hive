package dashboard

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serveGzipJSON(h http.HandlerFunc, accept, match string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/api/stage-tracker", nil)
	if accept != "" {
		r.Header.Set("Accept-Encoding", accept)
	}
	if match != "" {
		r.Header.Set("If-None-Match", match)
	}
	rec := httptest.NewRecorder()
	gzipJSON(h)(rec, r)
	return rec
}

func TestGzipJSONCompressesLargeAnswers(t *testing.T) {
	body := `{"items":[` + strings.Repeat(`{"repo":"org/repo","stage":50},`, 5000) + `{}]}`
	h := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"abc"`)
		_, _ = io.WriteString(w, body)
	}

	rec := serveGzipJSON(h, "gzip, br", "")
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if rec.Body.Len()*5 > len(body) {
		t.Errorf("compressed answer is %d of %d bytes", rec.Body.Len(), len(body))
	}
	if got := rec.Header().Get("ETag"); got != `W/"abc"` {
		t.Errorf("ETag = %q, want a weak validator", got)
	}
	zr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil || string(plain) != body {
		t.Fatalf("body does not round-trip (err %v)", err)
	}

	for _, accept := range []string{"", "gzip;q=0", "br"} {
		rec = serveGzipJSON(h, accept, "")
		if rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != body {
			t.Errorf("Accept-Encoding %q: the answer must be plain", accept)
		}
		if rec.Header().Get("Vary") != "Accept-Encoding" {
			t.Errorf("Accept-Encoding %q: Vary missing", accept)
		}
	}
}

func TestGzipJSONLeavesOtherAnswersAlone(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"not modified": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotModified)
		},
		"error": func(w http.ResponseWriter, _ *http.Request) {
			jsonError(w, "stage tracker unavailable", http.StatusInternalServerError)
		},
		"text": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, "plain")
		},
	} {
		want := httptest.NewRecorder()
		h(want, httptest.NewRequest(http.MethodGet, "/", nil))
		got := serveGzipJSON(h, "gzip", "")
		if got.Header().Get("Content-Encoding") != "" || got.Code != want.Code || got.Body.String() != want.Body.String() {
			t.Errorf("%s: got %d %q", name, got.Code, got.Body.String())
		}
	}
}

// The board's own handler reads the validator the client sends back, weak
// prefix included, so an unchanged board still costs no body.
func TestStageTrackerGzipStillAnswersNotModified(t *testing.T) {
	now := mergedLedgerNow().UTC()
	s, _ := stageTrackerFixture(t, now)
	first := serveGzipJSON(s.handleStageTracker, "gzip", "")
	if first.Code != http.StatusOK || first.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("first read: %d %q", first.Code, first.Header().Get("Content-Encoding"))
	}
	again := serveGzipJSON(s.handleStageTracker, "gzip", first.Header().Get("ETag"))
	if again.Code != http.StatusNotModified || again.Body.Len() != 0 {
		t.Fatalf("second read: %d with %d bytes, want an empty 304", again.Code, again.Body.Len())
	}
}
