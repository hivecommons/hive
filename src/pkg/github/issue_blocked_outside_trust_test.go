package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A recheck date lifts `blocked` and answers a worker's report, so only a
// marker from the hive, a trusted author or a known contributor counts
// (hivecommons/hive#27558).
func TestOutsideEventMarkerCountsOnlyFromTrustedAuthors(t *testing.T) {
	past := time.Date(2026, 12, 24, 13, 1, 37, 0, time.UTC)
	marker := BlockedOutsideEventMarker("an upstream release", past)
	owner := BlockedOwnerMarker("the owner to rotate the token")
	type comment struct {
		ID          int               `json:"id"`
		Body        string            `json:"body"`
		User        map[string]string `json:"user"`
		Association string            `json:"author_association"`
		CreatedAt   time.Time         `json:"created_at"`
	}
	by := func(login, association, body string, at time.Time) comment {
		return comment{Body: body, User: map[string]string{"login": login}, Association: association, CreatedAt: at}
	}
	posted := past.Add(-24 * time.Hour)
	for _, tc := range []struct {
		name     string
		number   int
		comments []comment
		lifted   bool
		reason   string
	}{
		{"the hive", 9611, []comment{by(testBot, "NONE", marker, posted)}, true, ""},
		{"a maintainer", 9612, []comment{by("maintainer", "MEMBER", marker, posted)}, true, ""},
		{"a known contributor without write access", 9613, []comment{by("worker", "NONE", marker, posted)}, true, ""},
		{"a stranger", 9614, []comment{by("stranger", "NONE", marker, posted)}, false, ""},
		{"a stranger after an owner-action marker", 9615, []comment{
			by(testBot, "NONE", owner, posted),
			by("stranger", "NONE", marker, posted.Add(time.Hour)),
		}, false, blockedOwnerFilterReason("the owner to rotate the token")},
		// The relay's marker must not read as a repeat of the stranger's.
		{"a stranger just before a relay's owner-action marker", 9616, []comment{
			by("stranger", "NONE", marker, posted),
			by("worker", "NONE", owner+"\n\n"+relayMarkerFooter, posted.Add(time.Minute)),
		}, false, blockedOwnerFilterReason("the owner to rotate the token")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldWaits := HoldSourcesPath
			HoldSourcesPath = filepath.Join(t.TempDir(), HoldSourcesFile)
			t.Cleanup(func() { HoldSourcesPath = oldWaits })
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
					_ = json.NewEncoder(w).Encode(tc.comments)
				case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/labels/hold":
					_, _ = io.WriteString(w, `{"name":"hold"}`)
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/timeline"):
					_, _ = io.WriteString(w, `[]`)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
					_, _ = io.WriteString(w, `{"id":9}`)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
					_, _ = io.WriteString(w, `[]`)
				case r.Method == http.MethodDelete:
					_, _ = io.WriteString(w, `[]`)
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{}`)
				}
			}))
			defer srv.Close()
			c := testClient(t, srv.URL)
			c.appBotLogin = testBot
			c.SetParkTextContributor(func(login string) bool { return login == "worker" })
			rows := []RepoWorkIssue{{Repo: "o/r", Number: tc.number, Labels: []string{"blocked"}, Bucket: workBucketFiltered, Reason: "blocked"}}
			res := ReconcileBlockedIssues(context.Background(), c, &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{"o/r": {Issues: rows}}}, nil)
			if lifted := res.Unblocked == 1; lifted != tc.lifted || res.Errors != 0 {
				t.Fatalf("result = %+v, want lifted %v and no errors", res, tc.lifted)
			}
			want := time.Time{}
			if tc.lifted {
				want = past
			}
			if got := blockerClosedAt(t, "o/r", tc.number); !got.Equal(want) {
				t.Errorf("BlockerClosedAt = %v, want %v", got, want)
			}
			if tc.reason != "" {
				if got := blockedReasonRead(c, "o/r", tc.number, ""); got != tc.reason {
					t.Errorf("reason = %q, want %q", got, tc.reason)
				}
			}
		})
	}
}
