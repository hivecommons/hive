package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

// TestFleetControlRequests pins each fleet-control call's method, path and
// body against the routes registered in src/pkg/dashboard (api.go and
// api_governor_boost.go), and that the response decodes. The server mux
// matches on the method, so a wrong method would never reach the handler.
func TestFleetControlRequests(t *testing.T) {
	tests := []struct {
		name     string
		call     func(*Client) (any, error)
		method   string
		path     string
		body     string
		response string
		want     any
	}{
		{
			name:     "breaker read",
			call:     func(c *Client) (any, error) { return c.Breaker(context.Background()) },
			method:   http.MethodGet,
			path:     "/api/breaker",
			response: `{"ok":true,"engaged":true,"agents":["scanner","fixer"]}`,
			want:     BreakerState{OK: true, Engaged: true, Agents: []string{"scanner", "fixer"}},
		},
		{
			name:     "breaker engage",
			call:     func(c *Client) (any, error) { return c.EngageBreaker(context.Background()) },
			method:   http.MethodPost,
			path:     "/api/breaker/engage",
			response: `{"ok":true,"engaged":true,"agents":["scanner"]}`,
			want:     BreakerState{OK: true, Engaged: true, Agents: []string{"scanner"}},
		},
		{
			name:     "breaker release",
			call:     func(c *Client) (any, error) { return c.ReleaseBreaker(context.Background()) },
			method:   http.MethodPost,
			path:     "/api/breaker/release",
			response: `{"ok":true,"engaged":false,"agents":[]}`,
			want:     BreakerState{OK: true, Agents: []string{}},
		},
		{
			name:     "drain read",
			call:     func(c *Client) (any, error) { return c.ProducerHold(context.Background()) },
			method:   http.MethodGet,
			path:     "/api/producers/hold",
			response: `{"engaged":true,"until":"2026-12-12T18:00:00Z","reason":"release freeze","saved_count":2,"set_by":"owner","producers":["scanner"]}`,
			want: ProducerHold{Engaged: true, Until: "2026-12-12T18:00:00Z", Reason: "release freeze",
				SavedCount: 2, SetBy: "owner", Producers: []string{"scanner"}},
		},
		{
			name:     "drain enable",
			call:     func(c *Client) (any, error) { return c.SetProducerHold(context.Background(), true) },
			method:   http.MethodPost,
			path:     "/api/producers/hold",
			body:     `{"action":"hold"}`,
			response: `{"engaged":true,"saved_count":1}`,
			want:     ProducerHold{Engaged: true, SavedCount: 1},
		},
		{
			name:     "drain disable",
			call:     func(c *Client) (any, error) { return c.SetProducerHold(context.Background(), false) },
			method:   http.MethodPost,
			path:     "/api/producers/hold",
			body:     `{"action":"release"}`,
			response: `{"engaged":false,"saved_count":0}`,
			want:     ProducerHold{},
		},
		{
			name:     "boost read",
			call:     func(c *Client) (any, error) { return c.GovernorBoost(context.Background()) },
			method:   http.MethodGet,
			path:     "/api/governor/boost",
			response: `{"active":true,"expiresAt":"2026-12-13T10:00:00Z","agents":["scanner"],"issuesTaken":3,"queueIssues":9}`,
			want: GovernorBoost{Active: true, ExpiresAt: "2026-12-13T10:00:00Z", Agents: []string{"scanner"},
				IssuesTaken: 3, QueueIssues: 9},
		},
		{
			name:     "boost set",
			call:     func(c *Client) (any, error) { return c.StartGovernorBoost(context.Background()) },
			method:   http.MethodPost,
			path:     "/api/governor/boost",
			body:     `{}`,
			response: `{"active":true,"issuesTaken":0,"queueIssues":4}`,
			want:     GovernorBoost{Active: true, QueueIssues: 4},
		},
		{
			name:     "boost clear",
			call:     func(c *Client) (any, error) { return c.StopGovernorBoost(context.Background()) },
			method:   http.MethodDelete,
			path:     "/api/governor/boost",
			response: `{"active":false,"issuesTaken":0,"queueIssues":4}`,
			want:     GovernorBoost{QueueIssues: 4},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotMethod, gotPath, gotBody string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath = r.Method, r.URL.Path
				raw, _ := io.ReadAll(r.Body)
				gotBody = string(raw)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tt.response)
			}))
			defer server.Close()

			got, err := tt.call(newTestClient(t, server, "tok"))
			if err != nil {
				t.Fatalf("call = %v, want nil", err)
			}
			if gotMethod != tt.method || gotPath != tt.path {
				t.Errorf("request = %s %s, want %s %s", gotMethod, gotPath, tt.method, tt.path)
			}
			if gotBody != tt.body {
				t.Errorf("body = %q, want %q", gotBody, tt.body)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("result = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestFleetControlForbidden: a non-owner's write comes back as a 403 the
// overlay can name, not as a zero-valued success.
func TestFleetControlForbidden(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"owner role required"}`, http.StatusForbidden)
	}))
	defer server.Close()
	c := newTestClient(t, server, "tok")

	calls := map[string]func() error{
		"engage":  func() error { _, err := c.EngageBreaker(context.Background()); return err },
		"drain":   func() error { _, err := c.SetProducerHold(context.Background(), true); return err },
		"boost":   func() error { _, err := c.StartGovernorBoost(context.Background()); return err },
		"unboost": func() error { _, err := c.StopGovernorBoost(context.Background()); return err },
	}
	for name, call := range calls {
		if err := call(); !IsForbidden(err) {
			t.Errorf("%s: err = %v, want a 403 APIError", name, err)
		}
	}
}
