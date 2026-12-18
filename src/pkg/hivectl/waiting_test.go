package hivectl

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFetchWaiting(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		wantStatus string
		wantErr    bool
		wantItems  int
	}{
		{"open items", http.StatusOK, `{"schema":"hive.contributor.waiting/v1","items":[{"id":"a","kind":"review","number":3,"started_at":"2026-09-20T09:00:00Z","answered_at":null}]}`, WaitingStatusOK, false, 1},
		{"empty list", http.StatusOK, `{"items":null}`, WaitingStatusOK, false, 0},
		{"no endpoint (404)", http.StatusNotFound, ``, WaitingStatusUnsupported, false, 0},
		{"method not allowed", http.StatusMethodNotAllowed, ``, WaitingStatusUnsupported, false, 0},
		{"bad token is an error", http.StatusUnauthorized, ``, WaitingStatusError, true, 0},
		{"server error", http.StatusInternalServerError, ``, WaitingStatusError, true, 0},
		{"non-JSON", http.StatusOK, `<html>`, WaitingStatusError, true, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotAuth, gotPath string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			hub := "ws" + strings.TrimPrefix(srv.URL, "http") + "/contribute"
			status, items, err := FetchWaiting(context.Background(), hub, "tok", 5*time.Second)
			if (err != nil) != tc.wantErr || status != tc.wantStatus || len(items) != tc.wantItems {
				t.Fatalf("status=%s items=%d err=%v, want %s/%d/err=%v", status, len(items), err, tc.wantStatus, tc.wantItems, tc.wantErr)
			}
			if gotAuth != "Bearer tok" || gotPath != "/api/v1/contributor/me/waiting" {
				t.Errorf("request = %q %q", gotAuth, gotPath)
			}
		})
	}
}
