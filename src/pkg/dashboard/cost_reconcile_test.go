package dashboard

import (
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/hivecommons/hive/pkg/tokens"
)

// TestHandleCostReconcile_GatedOff proves the ADR-0027 P4 report does not exist
// for an operator who has not opted in: with no wire ledger the route 404s.
func TestHandleCostReconcile_GatedOff(t *testing.T) {
	s, deps := apiServer(t)
	deps.Tokens = tokens.NewCollector(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))

	if rec := doGet(s, "/api/cost/reconcile"); rec.Code != http.StatusNotFound {
		t.Fatalf("want 404 with the wire ledger off, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestHandleCostReconcile_NoCollector proves the route degrades to 404 rather
// than nil-panicking when no token collector is wired.
func TestHandleCostReconcile_NoCollector(t *testing.T) {
	s, deps := apiServer(t)
	deps.Tokens = nil

	if rec := doGet(s, "/api/cost/reconcile"); rec.Code != http.StatusNotFound {
		t.Fatalf("want 404 with no collector, got %d", rec.Code)
	}
}
