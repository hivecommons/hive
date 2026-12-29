package advisor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthAndUnmatchedRoutes(t *testing.T) {
	h := (&Server{}).Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, HealthPath, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health = %d, want 200", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unmatched = %d, want 404", rec.Code)
	}
}

func TestRouteOfAndBounds(t *testing.T) {
	if got := routeOf("POST /v1/advise"); got != "/v1/decide" {
		t.Fatalf("routeOf = %q", got)
	}
	if got := routeOf(""); got != routeUnmatched {
		t.Fatalf("routeOf empty = %q", got)
	}
	if boundedMethod("BREW") != methodOther || boundedMethod("POST") != "POST" {
		t.Fatal("boundedMethod")
	}
	if statusClass(502) != "5xx" || statusClass(404) != "4xx" || statusClass(200) != "2xx" {
		t.Fatal("statusClass")
	}
}

func TestPanicIsRecordedAndRethrown(t *testing.T) {
	h := instrumentRequests(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	defer func() {
		if recover() != "boom" {
			t.Fatal("panic not rethrown")
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil))
}

func TestCountSkipBoundsReason(t *testing.T) {
	// Must not panic for known or unknown reasons on the no-op provider.
	countSkip(context.Background(), SkipTimeout)
	countSkip(context.Background(), "free text with an agent name")
}
