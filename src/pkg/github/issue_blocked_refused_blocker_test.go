package github

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/writeback"
)

// refusedBlockerServer is blockedRepairServer (issue #80, filed by a person,
// without the opt-in label) that also serves the item a worker named as its
// blocker, acme/speech#371, and #80's native "blocked by" list.
type refusedBlockerServer struct {
	*blockedRepairServer
	blocker string // the JSON of acme/speech#371, "" for a 404
}

func (f *refusedBlockerServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const links = "/repos/" + blockedRepairTestRepo + "/issues/80/dependencies/blocked_by"
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == "GET" && r.URL.Path == "/repos/acme/speech/issues/371" && f.blocker != "":
		_, _ = io.WriteString(w, f.blocker)
	case r.Method == "GET" && r.URL.Path == links:
		_, _ = io.WriteString(w, `[]`)
	case r.Method == "POST" && r.URL.Path == links:
		f.set(func(s *blockedRepairServer) {
			s.calls = append(s.calls, "POST "+links)
			s.blockedBy = true
		})
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{}`)
	default:
		f.blockedRepairServer.ServeHTTP(w, r)
	}
}

// Observed 2026-12-26 on hivecommons/hive#27113 (hive v6): a worker reported
// the issue blocked on hivecommons/quorum#371. The write-back gate refused to
// record that, because a person had filed the issue, and 31 seconds later the
// sweep told a maintainer that the worker had named nothing.
func TestBlockedSweepRecordsTheBlockerAWorkerNamed(t *testing.T) {
	const issue = "/repos/acme/widgets/issues/80"
	ask := []string{"POST " + issue + "/labels", "DELETE " + issue + "/labels/blocked", "POST " + issue + "/comments"}
	for _, tc := range []struct {
		name, blocker, actor string
		paused               bool // the first sweep finds the repository paused
		asked                int
		writes               []string
	}{
		{"open issue", `{"id":9371,"number":371,"state":"open"}`, testBot, false, 0, []string{"POST " + issue + "/dependencies/blocked_by"}},
		{"open pull request", `{"id":9371,"number":371,"state":"open","pull_request":{"url":"https://api.github.com/repos/acme/speech/pulls/371"}}`, testBot, false, 0, []string{"POST " + issue + "/comments"}},
		{"repository paused at first", `{"id":9371,"number":371,"state":"open"}`, testBot, true, 0, []string{"POST " + issue + "/dependencies/blocked_by"}},
		{"a person's label", `{"id":9371,"number":371,"state":"open"}`, blockedRepairPerson, false, 0, nil},
		{"already closed", `{"id":9371,"number":371,"state":"closed"}`, testBot, false, 1, ask},
		{"cannot be read", "", testBot, false, 1, ask},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &refusedBlockerServer{
				blockedRepairServer: &blockedRepairServer{blocked: true, actor: tc.actor, createdAt: blockedRepairNewIssue},
				blocker:             tc.blocker,
			}
			srv := httptest.NewServer(f)
			t.Cleanup(srv.Close)
			var logs bytes.Buffer
			c := NewClientForTest(srv.URL, "acme", []string{"widgets", "speech"}, slog.New(slog.NewTextHandler(&logs, nil)))
			c.appBotLogin = testBot
			paused := tc.paused
			gate := writeback.New(writeback.Config{}, writeback.Deps{
				LevelFor:  func(string) int { return 6 },
				RepoPause: func(string) (writeback.RepoPauseInfo, bool) { return writeback.RepoPauseInfo{}, paused },
				Now:       func() time.Time { return blockedRepairFirstSeen },
			}, "")
			gate.ObserveRepo(blockedRepairTestRepo)
			c.SetWritebackGate(gate)
			t.Cleanup(func() { forgetBlockedOnSeen(blockedRepairTestRepo, blockedRepairIssue) })
			// The setup below notes a refused blocker for this issue; a case
			// whose sweep never consumes it (a person's label) would leave it
			// in the package-global map for whichever test runs next.
			t.Cleanup(func() { forgetRefusedVerdictBlocker(blockedRepairTestRepo, blockedRepairIssue) })

			_, err := c.RecordVerdictBlocker(context.Background(), blockedRepairTestRepo, blockedRepairIssue, VerdictBlocker{Repo: "acme/speech", Number: 371})
			if !errors.Is(err, writeback.ErrSuppressed) || len(f.wrote()) != 0 {
				t.Fatalf("setup: the gate did not refuse the worker's report: err=%v writes=%v", err, f.wrote())
			}
			if tc.paused {
				if res := blockedRepairSweep(t, c); res.AskedHuman != 0 || len(f.wrote()) != 0 {
					t.Fatalf("the sweep wrote to a paused repository: res=%+v writes=%v", res, f.wrote())
				}
				paused = false
			}

			if res := blockedRepairSweep(t, c); res.AskedHuman != tc.asked {
				t.Fatalf("asked a person %d time(s) about a blocker the worker named, want %d\nlog:\n%s", res.AskedHuman, tc.asked, logs.String())
			}
			if got, want := strings.Join(f.wrote(), "\n"), strings.Join(tc.writes, "\n"); got != want {
				t.Fatalf("writes =\n%s\nwant:\n%s", got, want)
			}
		})
	}
}
