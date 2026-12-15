package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func jsonServer(t *testing.T, path string, status int, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			t.Errorf("path = %q, want %q", r.URL.Path, path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestGovernorAndAlertsDecodesBothHalves(t *testing.T) {
	server := jsonServer(t, "/api/status", http.StatusOK, `{
	  "governor":{"active":true,"mode":"busy","issues":3,"prs":1},
	  "systemAlerts":[{"id":"gh-down","severity":"error","message":"GitHub unreachable"},
	                  {"id":"disk","severity":"warning","message":"disk 90%"}]}`)

	status, alerts, err := newTestClient(t, server, "tok").GovernorAndAlerts(context.Background())
	if err != nil {
		t.Fatalf("GovernorAndAlerts() = %v", err)
	}
	if !status.Active || status.Mode != "busy" || status.QueueDepth() != 4 {
		t.Errorf("governor = %+v", status.GovernorState)
	}
	if len(alerts) != 2 || alerts[0].ID != "gh-down" || alerts[0].Severity != "error" || alerts[1].Message != "disk 90%" {
		t.Errorf("alerts = %+v", alerts)
	}
}

// The server omits systemAlerts when there are none, so a successful read
// without the key is a known empty list, distinct from a failed read.
func TestGovernorAndAlertsAbsentListIsKnownEmpty(t *testing.T) {
	server := jsonServer(t, "/api/status", http.StatusOK, `{"governor":{"active":true,"mode":"idle"}}`)
	_, alerts, err := newTestClient(t, server, "tok").GovernorAndAlerts(context.Background())
	if err != nil {
		t.Fatalf("GovernorAndAlerts() = %v", err)
	}
	if alerts == nil || len(alerts) != 0 {
		t.Fatalf("alerts = %#v, want a non-nil empty list", alerts)
	}
}

func TestGovernorAndAlertsFailureIsAnError(t *testing.T) {
	server := jsonServer(t, "/api/status", http.StatusBadGateway, `upstream down`)
	if _, alerts, err := newTestClient(t, server, "tok").GovernorAndAlerts(context.Background()); err == nil {
		t.Fatalf("GovernorAndAlerts() = %#v, nil; an unavailable status must not read as no alerts", alerts)
	}
}

// TestVersionUpgradeOnlyWhenReported pins that upgrade availability comes from
// the server's own verdict and is never inferred from missing fields.
func TestVersionUpgradeOnlyWhenReported(t *testing.T) {
	for name, tc := range map[string]struct {
		body        string
		wantRunning string
		wantUpgrade bool
		wantTarget  string
	}{
		"go spoke behind": {
			body:        `{"release":"6.2.0","short":"abc1234","behind":true,"target":{"short":"def5678"},"stableV4Short":"def5678"}`,
			wantRunning: "v6.2.0", wantUpgrade: true, wantTarget: "def5678",
		},
		"go spoke up to date": {
			body:        `{"release":"v6.2.0","short":"abc1234","behind":false,"commitsBehind":0,"target":{"short":"abc1234"}}`,
			wantRunning: "v6.2.0",
		},
		"commits behind count": {
			body:        `{"short":"abc1234","commitsBehind":3,"stableV4Short":"def5678"}`,
			wantRunning: "abc1234", wantUpgrade: true, wantTarget: "def5678",
		},
		"legacy numeric behind": {
			body:        `{"short":"abc1234","behind":2,"dirty":false}`,
			wantRunning: "abc1234", wantUpgrade: true,
		},
		"legacy zero behind": {
			body:        `{"short":"abc1234","behind":0}`,
			wantRunning: "abc1234",
		},
		"no upgrade fields at all": {
			body:        `{"short":"abc1234","latestShort":"def5678"}`,
			wantRunning: "abc1234",
		},
		"unknown release falls back to commit": {
			body:        `{"release":"unknown","hash":"0123456789abcdef"}`,
			wantRunning: "0123456",
		},
		"legacy placeholder is not a version": {
			body: `{"hash":"?","short":"?","behind":0}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			server := jsonServer(t, "/api/version", http.StatusOK, tc.body)
			got, err := newTestClient(t, server, "tok").Version(context.Background())
			if err != nil {
				t.Fatalf("Version() = %v", err)
			}
			if got.Running != tc.wantRunning || got.UpgradeAvailable != tc.wantUpgrade || got.UpgradeTarget != tc.wantTarget {
				t.Errorf("Version() = %+v, want running=%q upgrade=%v target=%q",
					got, tc.wantRunning, tc.wantUpgrade, tc.wantTarget)
			}
		})
	}
}

func TestVersionFailureIsAnError(t *testing.T) {
	server := jsonServer(t, "/api/version", http.StatusNotFound, ``)
	if got, err := newTestClient(t, server, "tok").Version(context.Background()); err == nil {
		t.Fatalf("Version() = %+v, nil; want an error", got)
	}
}
