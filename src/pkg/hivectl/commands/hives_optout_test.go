package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// optOutHub answers the opt-out PUT and the confirming stats GET, recording
// what each call sent. The PUT echoes the requested opt_out back.
type optOutHub struct {
	status  int // answers the PUT; the stats GET always reuses statsFixture
	putBody atomic.Value
	gotAuth atomic.Value
}

func (h *optOutHub) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.gotAuth.Store(r.Header.Get("Authorization"))
		if r.URL.Path == "/api/v1/contributor/me/leaderboard-opt-out" {
			raw, _ := io.ReadAll(r.Body)
			h.putBody.Store(string(raw))
			var req struct {
				OptOut bool `json:"opt_out"`
			}
			_ = json.Unmarshal(raw, &req)
			w.WriteHeader(h.status)
			_, _ = w.Write([]byte(`{"leaderboard_opt_out":` + strconv.FormatBool(req.OptOut) + `}`))
			return
		}
		if r.URL.Path == "/api/v1/contributor/me/stats" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(strings.Replace(statsFixture, `"leaderboard":{"rank":2,"of":9,"opted_in":true}`, `"leaderboard":null`, 1)))
			return
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
		w.WriteHeader(http.StatusNotFound)
	})
}

func TestHivesOptOut(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		putStatus  int
		wantErr    string
		wantOut    []string
		wantNotOut []string
		wantBody   string
	}{
		{name: "opt out prints confirmation and the null leaderboard", args: []string{"hives", "optout", "acme"}, putStatus: 200,
			wantOut:  []string{"opted out of the leaderboard", "Leaderboard: not listed"},
			wantBody: `{"opt_out":true}`},
		{name: "opt back in sends opt_out false", args: []string{"hives", "optout", "acme", "--opt-in"}, putStatus: 200,
			wantOut:  []string{"listed on the leaderboard"},
			wantBody: `{"opt_out":false}`},
		{name: "json prints the hive.result envelope", args: []string{"hives", "optout", "acme", "-o", "json"}, putStatus: 200,
			wantOut: []string{`"schema": "hive.result/v1"`, `"leaderboard_opt_out": true`}},
		{name: "hive without the endpoint", args: []string{"hives", "optout", "acme"}, putStatus: 404,
			wantErr: "this hive does not offer the leaderboard opt-out"},
		{name: "refused token", args: []string{"hives", "optout", "acme"}, putStatus: 401,
			wantErr: "refused the registration token"},
		{name: "unknown hive", args: []string{"hives", "optout", "nope"}, putStatus: 200, wantErr: `no hive named "nope"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hub := &optOutHub{status: tc.putStatus}
			srv := httptest.NewServer(hub.handler(t))
			defer srv.Close()
			h := newHivesHarness(t)
			seedStatsHive(t, h, srv.URL)

			err := h.run(t, "", tc.args...)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantBody != "" {
				if got, _ := hub.putBody.Load().(string); got != tc.wantBody {
					t.Fatalf("PUT body = %s, want %s", got, tc.wantBody)
				}
			}
			if hub.gotAuth.Load() != "Bearer reg-token" {
				t.Fatalf("auth = %v, want the profile's registration token as a bearer", hub.gotAuth.Load())
			}
			for _, want := range tc.wantOut {
				if !strings.Contains(h.out.String(), want) {
					t.Fatalf("output missing %q:\n%s", want, h.out.String())
				}
			}
			for _, bad := range tc.wantNotOut {
				if strings.Contains(h.out.String(), bad) {
					t.Fatalf("output has %q:\n%s", bad, h.out.String())
				}
			}
			if strings.Contains(strings.Join(tc.args, " "), "json") {
				var got struct {
					Schema string `json:"schema"`
					Data   struct {
						LeaderboardOptOut bool `json:"leaderboard_opt_out"`
					} `json:"data"`
				}
				if err := json.Unmarshal(h.out.Bytes(), &got); err != nil || got.Schema != "hive.result/v1" || !got.Data.LeaderboardOptOut {
					t.Fatalf("json did not round-trip: %v %+v", err, got)
				}
			}
		})
	}
}
