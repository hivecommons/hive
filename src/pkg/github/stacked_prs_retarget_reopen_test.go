package github

import (
	"fmt"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/writeback"
)

// The CI re-trigger of a re-targeted layer (hivecommons/hive#22847).

func retargetNote(state string) []map[string]any {
	marker := fmt.Sprintf("%s#10 base=main at=%s", stackRetargetMarkerPrefix, retargetEditAt.Format(time.RFC3339))
	if state != "" {
		marker += " reopen=" + state
	}
	return []map[string]any{{"id": 1, "user": map[string]any{"login": retargetAppLogin}, "body": marker + " -->\nRe-targeted this PR."}}
}

// retargetedLayer is #11 after its re-target: on main, labelled.
func retargetedLayer() *gh.PullRequest {
	pr := nextLayer(retargetAppLogin, StackRetargetedLabel)
	pr.Base.Ref = gh.Ptr("main")
	return pr
}

func writesMatching(writes []string, substr string) int {
	n := 0
	for _, w := range writes {
		if strings.Contains(w, substr) {
			n++
		}
	}
	return n
}

func TestStackRetargetReopen_ClosesAndReopensOnceWhenNoCIStarted(t *testing.T) {
	f := &fakeRetargetGitHub{pulls: map[int]map[string]any{}, comments: retargetNote("")}
	c := newRetargetClient(t, f)
	withRetargetClock(t, retargetEditAt.Add(11*time.Minute))
	c.sweepStackRetargets(t.Context(), "acme", "widget", []*gh.PullRequest{retargetedLayer()}, retargetPolicy(config.StackModeDependent))

	pending, closeAt, reopenAt, done := -1, -1, -1, -1
	for i, w := range f.writes {
		switch {
		case strings.HasPrefix(w, "PATCH /issues/comments/1") && strings.Contains(w, "reopen=pending"):
			pending = i
		case strings.Contains(w, `PATCH /pulls/11 {"state":"closed"}`):
			closeAt = i
		case strings.Contains(w, `PATCH /pulls/11 {"state":"open"}`):
			reopenAt = i
		case strings.HasPrefix(w, "PATCH /issues/comments/1") && strings.Contains(w, "reopen=done"):
			done = i
		}
	}
	if pending < 0 || closeAt < 0 || reopenAt < 0 || done < 0 || !(pending < closeAt && closeAt < reopenAt && reopenAt < done) {
		t.Fatalf("want mark pending, close, reopen, mark done in that order; writes:\n%s", strings.Join(f.writes, "\n"))
	}
	if !strings.Contains(f.writes[done], "closed and reopened this PR once") || writesMatching(f.writes, "POST /issues/11/comments") != 0 {
		t.Errorf("the existing note must be edited in place, with no new comment:\n%s", strings.Join(f.writes, "\n"))
	}

	// Once per re-target: neither this process nor a restarted one closes
	// it again (the note now says reopen=done).
	f.writes = nil
	c.sweepStackRetargets(t.Context(), "acme", "widget", []*gh.PullRequest{retargetedLayer()}, retargetPolicy(config.StackModeDependent))
	restarted := newRetargetClient(t, f)
	restarted.sweepStackRetargets(t.Context(), "acme", "widget", []*gh.PullRequest{retargetedLayer()}, retargetPolicy(config.StackModeDependent))
	if writesMatching(f.writes, `"state":"closed"`) != 0 {
		t.Errorf("closed a second time:\n%s", strings.Join(f.writes, "\n"))
	}
}

func TestStackRetargetReopen_DoesNothingWhenItMightNotBeSafe(t *testing.T) {
	queued := map[string]any{"id": 1, "name": "test", "status": "queued"}
	started := map[string]any{"id": 2, "name": "test", "status": "in_progress", "started_at": retargetEditAt.Add(time.Minute).Format(time.RFC3339)}
	cases := []struct {
		name   string
		after  time.Duration
		mutate func(*gh.PullRequest, *fakeRetargetGitHub)
	}{
		{"within 10 minutes", 9 * time.Minute, nil},
		{"a check is queued", time.Hour, func(_ *gh.PullRequest, f *fakeRetargetGitHub) { f.checkRuns = []map[string]any{queued} }},
		{"a check started at the new base", time.Hour, func(_ *gh.PullRequest, f *fakeRetargetGitHub) { f.checkRuns = []map[string]any{started} }},
		{"draft", time.Hour, func(pr *gh.PullRequest, _ *fakeRetargetGitHub) { pr.Draft = gh.Ptr(true) }},
		{"locked", time.Hour, func(pr *gh.PullRequest, _ *fakeRetargetGitHub) { pr.Locked = gh.Ptr(true) }},
		{"branch unreadable", time.Hour, func(_ *gh.PullRequest, f *fakeRetargetGitHub) { f.noBranch = true }},
		{"no hive note to record it in", time.Hour, func(_ *gh.PullRequest, f *fakeRetargetGitHub) { f.comments = nil }},
	}
	for _, tc := range cases {
		f := &fakeRetargetGitHub{pulls: map[int]map[string]any{}, comments: retargetNote("")}
		c := newRetargetClient(t, f)
		withRetargetClock(t, retargetEditAt.Add(tc.after))
		pr := retargetedLayer()
		if tc.mutate != nil {
			tc.mutate(pr, f)
		}
		c.sweepStackRetargets(t.Context(), "acme", "widget", []*gh.PullRequest{pr}, retargetPolicy(config.StackModeDependent))
		if writesMatching(f.writes, "/pulls/11") != 0 || writesMatching(f.writes, "reopen=") != 0 {
			t.Errorf("%s: wrote %v", tc.name, f.writes)
		}
	}
}

func TestStackRetargetReopen_FailedReopenIsRetriedEveryPass(t *testing.T) {
	f := &fakeRetargetGitHub{pulls: map[int]map[string]any{}, comments: retargetNote(""), reopenFails: 5}
	c := newRetargetClient(t, f)
	withRetargetClock(t, retargetEditAt.Add(time.Hour))
	c.sweepStackRetargets(t.Context(), "acme", "widget", []*gh.PullRequest{retargetedLayer()}, retargetPolicy(config.StackModeDependent))
	if got := writesMatching(f.writes, `"state":"open"`); got != 3 {
		t.Fatalf("immediate reopen attempts = %d, want 3:\n%s", got, strings.Join(f.writes, "\n"))
	}
	// #11 is closed now, so it is not in the open list; every pass retries.
	f.pulls[11] = map[string]any{"number": 11, "state": "closed", "merged": false}
	for pass := 0; pass < 3; pass++ {
		c.sweepStackRetargets(t.Context(), "acme", "widget", nil, retargetPolicy(config.StackModeDependent))
	}
	joined := strings.Join(f.writes, "\n")
	if got := writesMatching(f.writes, `"state":"open"`); got != 6 {
		t.Errorf("reopen attempts = %d, want 3 immediate + 2 failed passes + 1 success:\n%s", got, joined)
	}
	if got := writesMatching(f.writes, `"state":"closed"`); got != 1 {
		t.Errorf("closes = %d, want 1:\n%s", got, joined)
	}
	if !strings.Contains(fmt.Sprint(f.comments[0]["body"]), "reopen=done") {
		t.Errorf("note not marked done after the reopen: %v", f.comments[0]["body"])
	}
	// Reopened: no more reads or attempts.
	f.writes, f.gets = nil, 0
	c.sweepStackRetargets(t.Context(), "acme", "widget", nil, retargetPolicy(config.StackModeDependent))
	if len(f.writes) != 0 || f.gets != 0 {
		t.Errorf("after the reopen: writes %v, GETs %d", f.writes, f.gets)
	}
}

func TestStackRetargetReopen_RestartFindsALayerLeftClosed(t *testing.T) {
	closedPR := map[string]any{"number": 11, "state": "closed", "user": map[string]any{"login": retargetAppLogin},
		"pull_request": map[string]any{"url": "https://api.github.com/repos/acme/widget/pulls/11"}}
	// A restart must reopen the layer whatever the stacking mode: with
	// `mode: off` the re-trigger never runs, but a layer an earlier process
	// closed still has to be reopened.
	for _, mode := range []string{config.StackModeDependent, config.StackModeOff} {
		f := &fakeRetargetGitHub{
			pulls: map[int]map[string]any{11: {"number": 11, "state": "closed", "merged": false,
				"user": map[string]any{"login": retargetAppLogin}}},
			comments: retargetNote("pending"),
			closed:   []map[string]any{closedPR},
		}
		c := newRetargetClient(t, f)
		withRetargetClock(t, retargetEditAt.Add(time.Hour))
		c.sweepStackRetargets(t.Context(), "acme", "widget", nil, retargetPolicy(mode))
		if got := writesMatching(f.writes, `PATCH /pulls/11 {"state":"open"}`); got != 1 {
			t.Errorf("mode %s: reopens = %d, want 1 (writes %v)", mode, got, f.writes)
		}
		if writesMatching(f.writes, `"state":"closed"`) != 0 {
			t.Errorf("mode %s: closed something: %v", mode, f.writes)
		}
	}
}

// A relay-recorded layer the re-trigger closed is found and reopened after
// a restart, like an App layer; without the record it is left alone
// (hivecommons/hive#22911).
func TestStackRetargetReopen_RelayLayerRestartRecovery(t *testing.T) {
	for _, tc := range []struct {
		name    string
		record  RelayOpenedPRLookup
		reopens int
	}{
		{"relay layer with a record", relayOpenedRecord(11), 1},
		{"person layer, no record", nil, 0},
	} {
		closedPR := map[string]any{"number": 11, "state": "closed", "user": map[string]any{"login": "alice"},
			"pull_request": map[string]any{"url": "https://api.github.com/repos/acme/widget/pulls/11"}}
		f := &fakeRetargetGitHub{
			pulls: map[int]map[string]any{11: {"number": 11, "state": "closed", "merged": false,
				"user": map[string]any{"login": "alice"}}},
			comments: retargetNote("pending"),
			closed:   []map[string]any{closedPR},
		}
		c := newRetargetClient(t, f)
		if tc.record != nil {
			c.SetRelayOpenedPRLookup(tc.record)
		}
		withRetargetClock(t, retargetEditAt.Add(time.Hour))
		c.sweepStackRetargets(t.Context(), "acme", "widget", nil, retargetPolicy(config.StackModeDependent))
		if got := writesMatching(f.writes, `PATCH /pulls/11 {"state":"open"}`); got != tc.reopens {
			t.Errorf("%s: reopens = %d, want %d (writes %v)", tc.name, got, tc.reopens, f.writes)
		}
		if writesMatching(f.writes, `"state":"closed"`) != 0 {
			t.Errorf("%s: closed something: %v", tc.name, f.writes)
		}
	}
}

// A relay-recorded layer gets the same close-and-reopen CI re-trigger as an
// App layer (hivecommons/hive#22911), behind an installed write-back gate.
func TestStackRetargetReopen_RelayLayerClosesAndReopensOnce(t *testing.T) {
	f := &fakeRetargetGitHub{pulls: map[int]map[string]any{}, comments: retargetNote("")}
	c := newRetargetClient(t, f)
	c.SetRelayOpenedPRLookup(relayOpenedRecord(11))
	c.SetWritebackGate(writeback.New(writeback.Config{}, writeback.Deps{LevelFor: func(string) int { return 4 }}, ""))
	withRetargetClock(t, retargetEditAt.Add(11*time.Minute))
	pr := retargetedLayer()
	pr.User.Login = gh.Ptr("alice")
	c.sweepStackRetargets(t.Context(), "acme", "widget", []*gh.PullRequest{pr}, retargetPolicy(config.StackModeDependent))
	joined := strings.Join(f.writes, "\n")
	pending := strings.Index(joined, "reopen=pending")
	closeAt := strings.Index(joined, `PATCH /pulls/11 {"state":"closed"}`)
	reopenAt := strings.Index(joined, `PATCH /pulls/11 {"state":"open"}`)
	done := strings.Index(joined, "reopen=done")
	if pending < 0 || closeAt < 0 || reopenAt < 0 || done < 0 || !(pending < closeAt && closeAt < reopenAt && reopenAt < done) {
		t.Fatalf("want mark pending, close, reopen, mark done in that order; writes:\n%s", joined)
	}
}

func TestRetargetReopenMarker(t *testing.T) {
	body := retargetNote("")[0]["body"].(string)
	pending, ok := withRetargetReopenState(body, "pending")
	if !ok || retargetReopenState(pending) != "pending" {
		t.Fatalf("pending = %q", pending)
	}
	done, _ := withRetargetReopenState(pending, "done")
	if retargetReopenState(done) != "done" || strings.Count(done, "reopen=") != 1 {
		t.Fatalf("done = %q", done)
	}
	if m := stackRetargetAtRE.FindStringSubmatch(done); m == nil || m[1] != retargetEditAt.Format(time.RFC3339) {
		t.Fatalf("at= lost from %q", done)
	}
	if _, ok := withRetargetReopenState("no marker", "done"); ok {
		t.Fatal("a body without the marker accepted a reopen mark")
	}
}
