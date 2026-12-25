package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The flagged change of the reviewed head hA, and the same change after a
// merge of the base branch added six lines above it.
const (
	sentinelMovePatchA = "@@ -741,6 +741,7 @@ approvers\n   - alice\n   - bob\n   - carol\n+  - eve\n   - dan\n   - erin\n   - frank\n"
	sentinelMovePatchB = "@@ -747,6 +747,7 @@ approvers\n   - alice\n   - bob\n   - carol\n+  - eve\n   - dan\n   - erin\n   - frank\n"
)

// sentinelMoveFixture alerts on hA, has a maintainer remove the label, and
// moves the PR to hB, whose commits are commits and whose one flagged file has
// patchB. A nil commits makes the PR's commit list unreadable. It adds the
// commit list and the compares to the shared sentinel test server.
func sentinelMoveFixture(t *testing.T, commits []map[string]any, patchB string) (*sentinelFixture, func() *Client) {
	t.Helper()
	owners := func(patch string) []map[string]any {
		return []map[string]any{{"filename": "OWNERS", "status": "modified", "patch": patch}}
	}
	f := &sentinelFixture{
		prs:         []map[string]any{sentinelPR(9, "eve", "hA")},
		files:       map[int][]map[string]any{9: owners(sentinelMovePatchA)},
		labelExists: true,
	}
	inner := newSentinelServer(t, f)
	t.Cleanup(inner.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/pulls/9/commits" && commits != nil:
			_ = json.NewEncoder(w).Encode(commits)
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/compare/"):
			patch := sentinelMovePatchA
			if strings.HasSuffix(strings.ToLower(r.URL.Path), "...hb") {
				patch = patchB
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"files": owners(patch)})
		default:
			inner.Config.Handler.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := func() *Client {
		c := newTestClient(t, srv, "o", []string{"o/r"})
		c.SetAppBotLogin("hive[bot]")
		return c
	}
	res, err := client().SweepSentinel(context.Background(), defaultSentinelOpts(nil))
	if err != nil || len(res.Flagged) != 1 || len(f.comments[9]) != 1 {
		t.Fatalf("hA must be alerted: res=%+v err=%v comments=%v", res, err, f.comments[9])
	}
	f.mu.Lock()
	f.commentUsers = map[int][]string{9: {"hive[bot]"}}
	f.prs[0] = sentinelPR(9, "eve", "hB")
	f.files[9] = owners(patchB)
	f.timeline = map[int][]map[string]any{9: {
		sentinelTimelineLabel("labeled", "hive[bot]", "Bot", "2026-10-25T01:00:00Z"),
		sentinelTimelineLabel("unlabeled", "maint1", "User", "2026-10-25T02:00:00Z"),
	}}
	f.checkSuites = map[string][]string{"hB": {"2026-10-25T03:00:00Z"}}
	f.mu.Unlock()
	return f, client
}

// hB only merges the base branch, and the merge moved the flagged change to
// other line numbers. The maintainer's clearance of hA still covers it.
func TestSweepSentinelClearanceSurvivesBaseMergeThatShiftsLines(t *testing.T) {
	commits := []map[string]any{carryCommit("hA", "base0"), carryCommit("hB", "hA", "base1")}
	f, client := sentinelMoveFixture(t, commits, sentinelMovePatchB)
	for pass := 0; pass < 2; pass++ {
		res, err := client().SweepSentinel(context.Background(), defaultSentinelOpts(nil))
		if err != nil || len(res.Flagged) != 0 {
			t.Fatalf("pass %d: a base merge that only shifts line numbers re-alerted a cleared change: flagged=%d err=%v", pass, len(res.Flagged), err)
		}
		if got := f.labels[9]; len(got) != 1 {
			t.Fatalf("pass %d: the label must not be applied again: %v", pass, got)
		}
		if len(f.comments[9]) != 1 || !strings.Contains(f.comments[9][0], SentinelMarker+" hB") ||
			!strings.Contains(f.comments[9][0], "@maint1 removed the `sentinel-alert` label after reviewing an earlier head") {
			t.Fatalf("pass %d: the comment must be the carried clearance for hB: %v", pass, f.comments[9])
		}
	}
}

// The clearance does not carry when the new head is anything but a clean base
// merge, when the flagged change differs in more than line numbers, or when
// the hive cannot read the commits.
func TestSweepSentinelShiftedClearanceRejected(t *testing.T) {
	merge := []map[string]any{carryCommit("hA", "base0"), carryCommit("hB", "hA", "base1")}
	cases := []struct {
		name    string
		commits []map[string]any
		patchB  string
	}{
		{"an ordinary commit", []map[string]any{carryCommit("hA", "base0"), carryCommit("hB", "hA")}, sentinelMovePatchB},
		{"a commit before the merge", []map[string]any{carryCommit("hA", "base0"), carryCommit("hX", "hA"), carryCommit("hB", "hX", "base1")}, sentinelMovePatchB},
		{"a rebase", []map[string]any{carryCommit("hB", "base1")}, sentinelMovePatchB},
		{"a merge that changes the flagged line", merge, strings.Replace(sentinelMovePatchB, "eve", "mallory", 1)},
		{"a merge that changes only its indentation", merge, strings.Replace(sentinelMovePatchB, "+  - eve", "+- eve", 1)},
		{"a merge that changes the lines around it", merge, strings.Replace(sentinelMovePatchB, "   - carol", "   - grace", 1)},
		{"commits that cannot be read", nil, sentinelMovePatchB},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, client := sentinelMoveFixture(t, tc.commits, tc.patchB)
			res, err := client().SweepSentinel(context.Background(), defaultSentinelOpts(nil))
			if err != nil || len(res.Flagged) != 1 {
				t.Fatalf("hB must be alerted on again: flagged=%d err=%v", len(res.Flagged), err)
			}
			if got := f.labels[9]; len(got) != 2 {
				t.Fatalf("the label must be applied again: %v", got)
			}
		})
	}
}
