package github

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestGetPRMergeStateFoldsChecksAndDCO pins the fields merge-now fails closed
// on (hivecommons/hive#25431): zero checks read is known but not green, a DCO
// context is a real gate even though it is summarized apart, and an
// unreadable check set is not known at all.
func TestGetPRMergeStateFoldsChecksAndDCO(t *testing.T) {
	for _, tc := range []struct {
		name            string
		statusJSON      string
		checkRunsJSON   string
		checkRunsStatus int
		wantCIKnown     bool
		wantCITotal     int
		wantCIPending   int
		wantCIRed       bool
		wantRed         []string
	}{
		{
			name:          "no checks reported",
			statusJSON:    `{"state":"pending","statuses":[]}`,
			checkRunsJSON: `{"total_count":0,"check_runs":[]}`,
			wantCIKnown:   true,
		},
		{
			name:          "green check",
			statusJSON:    `{"state":"success","statuses":[{"context":"ci/test","state":"success"}]}`,
			checkRunsJSON: `{"total_count":0,"check_runs":[]}`,
			wantCIKnown:   true,
			wantCITotal:   1,
		},
		{
			name:          "failing DCO is red",
			statusJSON:    `{"state":"failure","statuses":[{"context":"ci/test","state":"success"},{"context":"DCO","state":"failure"}]}`,
			checkRunsJSON: `{"total_count":0,"check_runs":[]}`,
			wantCIKnown:   true,
			wantCITotal:   1,
			wantCIRed:     true,
			wantRed:       []string{"DCO"},
		},
		{
			name:          "pending DCO waits",
			statusJSON:    `{"state":"pending","statuses":[{"context":"ci/test","state":"success"},{"context":"DCO","state":"pending"}]}`,
			checkRunsJSON: `{"total_count":0,"check_runs":[]}`,
			wantCIKnown:   true,
			wantCITotal:   1,
			wantCIPending: 1,
		},
		{
			name:            "unreadable checks",
			statusJSON:      `{"state":"success","statuses":[]}`,
			checkRunsStatus: http.StatusInternalServerError,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/pulls/8"):
					_ = json.NewEncoder(w).Encode(map[string]any{
						"state": "open", "mergeable_state": "clean",
						"head": map[string]any{"sha": "head"},
						"base": map[string]any{"ref": "v6"},
					})
				case strings.HasSuffix(r.URL.Path, "/status"):
					_, _ = io.WriteString(w, tc.statusJSON)
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					if tc.checkRunsStatus != 0 {
						w.WriteHeader(tc.checkRunsStatus)
						_, _ = io.WriteString(w, `{"message":"boom"}`)
						return
					}
					_, _ = io.WriteString(w, tc.checkRunsJSON)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			c := NewClientForTest(srv.URL, "org", []string{"repo"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			st, err := c.GetPRMergeState(context.Background(), "org/repo", 8)
			if err != nil {
				t.Fatalf("GetPRMergeState: %v", err)
			}
			if st.CIKnown != tc.wantCIKnown || st.CITotal != tc.wantCITotal || st.CIPending != tc.wantCIPending || st.CIRed != tc.wantCIRed {
				t.Fatalf("state = %+v, want CIKnown=%v CITotal=%d CIPending=%d CIRed=%v",
					st, tc.wantCIKnown, tc.wantCITotal, tc.wantCIPending, tc.wantCIRed)
			}
			if got := strings.Join(st.RedChecks, ","); got != strings.Join(tc.wantRed, ",") {
				t.Fatalf("RedChecks = %q, want %q", got, strings.Join(tc.wantRed, ","))
			}
		})
	}
}
