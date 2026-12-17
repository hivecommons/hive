package github

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/issueclaim"
)

func TestReconcileExpiredContributorClaim(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		labeler     string
		hive        string
		author      string
		activeTask  bool
		activeClaim bool
		repair      bool
	}{
		{name: "orphaned contributor", labeler: "hive[bot]", hive: "local", author: "hive[bot]", repair: true},
		{name: "hand-applied label", labeler: "maintainer", hive: "local", author: "hive[bot]"},
		{name: "other hive", labeler: "hive[bot]", hive: "other", author: "hive[bot]"},
		{name: "untrusted marker", labeler: "hive[bot]", hive: "local", author: "someone"},
		{name: "live relay or lease", labeler: "hive[bot]", hive: "local", author: "hive[bot]", activeTask: true},
		{name: "renewed local claim", labeler: "hive[bot]", hive: "local", author: "hive[bot]", activeClaim: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const issuePath = "/repos/acme/widgets/issues/7"
			claim := claims.Claim{Holder: "relay", Kind: claims.KindContributor, Hive: tc.hive, ClaimedAt: now.Add(-time.Hour), ExpiresAt: now.Add(-30 * time.Minute)}
			body := claims.LedgerComment("", claims.LedgerEvent{Claim: claim, At: claim.ClaimedAt})
			labelPresent := true
			var mu sync.Mutex
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == issuePath:
					var labels []map[string]string
					if labelPresent {
						labels = append(labels, map[string]string{"name": claims.ClaimedByHumanLabel})
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "open", "labels": labels})
				case r.Method == http.MethodGet && r.URL.Path == issuePath+"/timeline":
					_ = json.NewEncoder(w).Encode([]map[string]any{{
						"event": "labeled", "actor": map[string]string{"login": tc.labeler}, "created_at": claim.ClaimedAt,
						"label": map[string]string{"name": claims.ClaimedByHumanLabel},
					}})
				case r.Method == http.MethodGet && r.URL.Path == issuePath+"/comments":
					_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "body": body, "user": map[string]string{"login": tc.author}}})
				case r.Method == http.MethodDelete && r.URL.Path == issuePath+"/labels/"+claims.ClaimedByHumanLabel:
					labelPresent = false
					w.WriteHeader(http.StatusNoContent)
				case r.Method == http.MethodPatch && r.URL.Path == "/repos/acme/widgets/issues/comments/1":
					var edit struct{ Body string }
					if err := json.NewDecoder(r.Body).Decode(&edit); err != nil {
						t.Error(err)
					}
					body = edit.Body
					_, _ = w.Write([]byte(`{"id":1}`))
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			c := NewClientForTest(srv.URL, "acme", []string{"widgets"}, nil)
			c.SetAppBotLogin("hive[bot]")
			c.SetContributorTaskActive(func(string, int, time.Time) bool { return tc.activeTask })
			c.SetIssueClaimLedgerHive(func() string { return "local" })
			c.SetIssueClaimLedger(func(string, int) (issueclaim.Claim, bool) {
				return issueclaim.Claim{Identity: "relay", ExpiresAt: now.Add(time.Minute)}, tc.activeClaim
			})

			in := IssueStageInput{Repo: "acme/widgets", Number: 7, Labels: []string{claims.ClaimedByHumanLabel}}
			if repaired := c.reconcileExpiredContributorClaim(t.Context(), in, now, nil); repaired != tc.repair {
				t.Fatalf("repaired = %v, want %v", repaired, tc.repair)
			}
			mu.Lock()
			defer mu.Unlock()
			release, released := issueclaim.ParseReleaseMarker(body)
			if released != tc.repair || labelPresent == tc.repair {
				t.Fatalf("label present = %v, ledger = %q, want repaired = %v", labelPresent, body, tc.repair)
			}
			if released && (release.Identity != "relay" || release.Kind != string(claims.KindContributor) || !release.At.Equal(claim.ExpiresAt)) {
				t.Fatalf("unexpected release: %+v", release)
			}
		})
	}
}
