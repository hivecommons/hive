package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/api"
)

// The lane broker is a dependency the health endpoint must surface: a dead
// NATS used to leave `crux serve` green while every lane request failed
// (#26096). The route degrades, it does not fail, so the status must not
// move with the broker state — only the new field does.
func TestHealthReportsLaneBrokerConnection(t *testing.T) {
	s, _, _ := laneAPIFixture(t)
	get := func() (api.Health, int) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, api.PathHealth, nil)
		req.Header.Set("Authorization", "Bearer "+s.Token)
		s.Handler().ServeHTTP(rec, req)
		var h api.Health
		if err := json.Unmarshal(rec.Body.Bytes(), &h); err != nil {
			t.Fatalf("decode health: %v (%s)", err, rec.Body.String())
		}
		return h, rec.Code
	}
	h, code := get()
	if h.Lanes == nil || !h.Lanes.Connected || h.Lanes.State != "connected" {
		t.Fatalf("health lanes: %+v", h.Lanes)
	}
	s.Lanes.Close()
	h, codeAfter := get()
	if h.Lanes == nil || h.Lanes.Connected || h.Lanes.State != "closed" {
		t.Fatalf("health lanes after broker close: %+v", h.Lanes)
	}
	if codeAfter != code {
		t.Fatalf("health status moved with the broker state: %d then %d", code, codeAfter)
	}
}

// The client message is sanitized by design; the underlying cause must
// survive on the server side, or a CAS conflict storm is indistinguishable
// from a broker outage (#26096).
func TestWriteLaneErrorLogsUnderlyingCause(t *testing.T) {
	s, clients, _ := laneAPIFixture(t)
	var logged bytes.Buffer
	s.Logger = slogTo(&logged)
	// outsider holds no work capability on the exchange lane, so the claim
	// is refused with ErrForbidden and mapped to a generic 403 message.
	_, err := clients["outsider"].ClaimLane(context.Background(), "exchange", "workers")
	requireLaneStatus(t, err, http.StatusForbidden)
	if text := logged.String(); !strings.Contains(text, "lane request failed") || !strings.Contains(text, "lane capability denied") {
		t.Fatalf("underlying lane error not logged: %s", text)
	}
}
