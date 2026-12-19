package hivectl

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSetContributorLeaderboardOptOut(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		token      string
		optOut     bool
		wantErr    string
		wantNoHive bool
		wantStored bool
	}{
		{name: "opt out", status: 200, body: `{"leaderboard_opt_out":true}`, token: "tok", optOut: true, wantStored: true},
		{name: "opt back in", status: 200, body: `{"leaderboard_opt_out":false}`, token: "tok", optOut: false},
		{name: "404 is unsupported", status: 404, body: "nope", token: "tok", wantNoHive: true},
		{name: "405 is unsupported", status: 405, body: "nope", token: "tok", wantNoHive: true},
		{name: "legacy catch-all 401 is unsupported", status: 401, body: "Invalid or missing GitHub token", token: "tok", wantNoHive: true},
		{name: "other 401 is a refused token", status: 401, body: "revoked", token: "tok", wantErr: "refused the registration token"},
		{name: "500 reports the status", status: 500, body: "boom", token: "tok", wantErr: "HTTP 500"},
		{name: "non-JSON body", status: 200, body: "<html>", token: "tok", wantErr: "non-JSON"},
		{name: "missing token", token: "", wantErr: "no registration token"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var gotAuth, gotPath, gotMethod, gotBody string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				mu.Lock()
				gotAuth, gotPath, gotMethod, gotBody = r.Header.Get("Authorization"), r.URL.Path, r.Method, string(body)
				mu.Unlock()
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			stored, err := SetContributorLeaderboardOptOut(context.Background(), srv.URL, tc.token, tc.optOut, 0)
			switch {
			case tc.wantNoHive:
				if !errors.Is(err, ErrLeaderboardOptOutUnsupported) {
					t.Fatalf("err = %v, want ErrLeaderboardOptOutUnsupported", err)
				}
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				if stored != tc.wantStored {
					t.Fatalf("stored = %v, want %v", stored, tc.wantStored)
				}
				mu.Lock()
				defer mu.Unlock()
				if gotAuth != "Bearer tok" || gotPath != leaderboardOptOutPath || gotMethod != http.MethodPut {
					t.Fatalf("sent %s %s auth %q: the token goes as a bearer and nothing selects another contributor", gotMethod, gotPath, gotAuth)
				}
				wantBody := `{"opt_out":true}`
				if !tc.optOut {
					wantBody = `{"opt_out":false}`
				}
				if gotBody != wantBody {
					t.Fatalf("body = %s, want %s", gotBody, wantBody)
				}
			}
		})
	}
}

func TestSetContributorLeaderboardOptOutBadHubAndTimeout(t *testing.T) {
	if _, err := SetContributorLeaderboardOptOut(context.Background(), "not a url", "tok", true, time.Second); err == nil {
		t.Fatal("want an error for an invalid hub URL")
	}
	// The PUT carries a body, and the server only arms the background read
	// that notices a client disconnect once the body hits EOF, so drain it
	// before blocking: without the drain the handler never sees the abort
	// and the deferred srv.Close() waits forever (#25507).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		<-r.Context().Done()
	}))
	defer srv.Close()
	if _, err := SetContributorLeaderboardOptOut(context.Background(), srv.URL, "tok", true, 50*time.Millisecond); err == nil || !strings.Contains(err.Error(), "leaderboard opt-out") {
		t.Fatalf("err = %v, want a transport error", err)
	}
}
