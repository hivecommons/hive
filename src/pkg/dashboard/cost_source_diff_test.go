package dashboard

import (
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/hivecommons/hive/pkg/tokens"
)

// TestHandleCostSourceDiff_GatedOff proves the stage-3 report does not exist
// for an operator who has not opted in: with tokens.source at its default
// (no parallel run configured, or none completed) the route 404s.
func TestHandleCostSourceDiff_GatedOff(t *testing.T) {
	s, deps := apiServer(t)
	deps.Tokens = tokens.NewCollector(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))

	if rec := doGet(s, "/api/cost/source-diff"); rec.Code != http.StatusNotFound {
		t.Fatalf("want 404 with the parallel run off, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestHandleCostSourceDiff_NoCollector proves the route degrades to 404 rather
// than nil-panicking when no token collector is wired.
func TestHandleCostSourceDiff_NoCollector(t *testing.T) {
	s, deps := apiServer(t)
	deps.Tokens = nil

	if rec := doGet(s, "/api/cost/source-diff"); rec.Code != http.StatusNotFound {
		t.Fatalf("want 404 with no collector, got %d: %s", rec.Code, rec.Body.String())
	}
}
