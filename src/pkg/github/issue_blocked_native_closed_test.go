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

// nativeBlockerServer is blockedRepairServer (issue #80, `blocked` applied by
// the hive's bot at 2026-10-29T04:17:25Z, no blocked-on marker) that also
// serves #80's native "blocked by" list and keeps the notes posted on it.
type nativeBlockerServer struct {
	*blockedRepairServer
	status   int    // of the blocked_by read; 0 is 200
	blockers string // the blocked_by payload
	notes    []string
}

func (f *nativeBlockerServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const issue = "/repos/" + blockedRepairTestRepo + "/issues/80"
	switch {
	case r.Method == "GET" && r.URL.Path == issue+"/dependencies/blocked_by":
		w.Header().Set("Content-Type", "application/json")
		if f.status != 0 {
			w.WriteHeader(f.status)
		}
		_, _ = io.WriteString(w, f.blockers)
		return
	case r.Method == "POST" && r.URL.Path == issue+"/comments":
		var body struct {
			Body string `json:"body"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.notes = append(f.notes, body.Body)
		f.mu.Unlock()
	}
	f.blockedRepairServer.ServeHTTP(w, r)
}

func sweepNativeBlockers(t *testing.T, status int, blockers string) (*nativeBlockerServer, BlockedIssueResult) {
	t.Helper()
	f := &nativeBlockerServer{
		blockedRepairServer: &blockedRepairServer{blocked: true, actor: testBot, createdAt: blockedRepairNewIssue},
		status:              status,
		blockers:            blockers,
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := NewClientForTest(srv.URL, "acme", []string{"widgets"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.appBotLogin = testBot
	res, err := c.SweepBlockedIssues(context.Background(), BlockedSweepOptions{Repos: []string{blockedRepairTestRepo}})
	if err != nil {
		t.Fatalf("SweepBlockedIssues: %v", err)
	}
	return f, res
}

const nativeBlockerRepoURL = `"repository_url":"https://api.github.com/repos/acme/widgets"`

// The incident of hivecommons/hive#26779: the only thing an issue waited on
// was its GitHub "blocked by" link, that blocker closed, and the sweep asked a
// maintainer what the issue was waiting for.
func TestBlockedSweepLiftsWhenNativeBlockerCloses(t *testing.T) {
	f, res := sweepNativeBlockers(t, 0, `[{"number":79,"state":"closed","closed_at":"2026-10-30T06:29:09Z",`+nativeBlockerRepoURL+`}]`)
	if res.Unblocked != 1 || res.AskedHuman != 0 || res.Errors != 0 {
		t.Fatalf("Unblocked=%d AskedHuman=%d Errors=%d, want 1 0 0: the native blocker closed after the block", res.Unblocked, res.AskedHuman, res.Errors)
	}
	want := "DELETE /repos/acme/widgets/issues/80/labels/blocked\nPOST /repos/acme/widgets/issues/80/comments"
	if got := strings.Join(f.wrote(), "\n"); got != want {
		t.Fatalf("writes =\n%s\nwant only the lift and its note:\n%s", got, want)
	}
	if len(f.notes) != 1 || !strings.Contains(f.notes[0], "acme/widgets#79") {
		t.Fatalf("notes = %q, want one that names acme/widgets#79", f.notes)
	}
}

// A blocker that was closed before the hive blocked the issue does not explain
// the block. Lifting it would send the issue round the queue every day
// (projectbluefin/utah#771), so a maintainer is asked as before.
func TestBlockedSweepAsksWhenNativeBlockerClosedBeforeTheBlock(t *testing.T) {
	_, res := sweepNativeBlockers(t, 0, `[{"number":79,"state":"closed","closed_at":"2026-10-28T06:29:09Z",`+nativeBlockerRepoURL+`}]`)
	if res.Unblocked != 0 || res.AskedHuman != 1 || res.Errors != 0 {
		t.Fatalf("Unblocked=%d AskedHuman=%d Errors=%d, want 0 1 0", res.Unblocked, res.AskedHuman, res.Errors)
	}
}

// One blocker still open, or a list that cannot be read, keeps the block and
// writes nothing.
func TestBlockedSweepKeepsBlockWhileNativeBlockerOpenOrUnread(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		blockers string
		errors   int
	}{
		{"one of two still open", 0, `[{"number":79,"state":"closed","closed_at":"2026-10-30T06:29:09Z",` + nativeBlockerRepoURL + `},{"number":78,"state":"open",` + nativeBlockerRepoURL + `}]`, 0},
		{"unreadable", http.StatusUnprocessableEntity, `{"message":"cannot read"}`, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, res := sweepNativeBlockers(t, tc.status, tc.blockers)
			if res.Unblocked != 0 || res.AskedHuman != 0 || res.Errors != tc.errors {
				t.Fatalf("Unblocked=%d AskedHuman=%d Errors=%d, want 0 0 %d", res.Unblocked, res.AskedHuman, res.Errors, tc.errors)
			}
			if w := f.wrote(); len(w) != 0 {
				t.Fatalf("writes = %v, want none", w)
			}
		})
	}
}
