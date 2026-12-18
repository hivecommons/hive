package github

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/writeback"
)

func containsLabel(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}

// TestSweepPartialRemainderBlockedOnOpenDependencies pins hivecommons/hive#22571
// (projectbluefin/media-writer#325): a hive/partially-addressed issue whose
// remainder can only land after other open work must get `blocked` with a
// blocked-on marker per open blocker, not stay actionable.
func TestSweepPartialRemainderBlockedOnOpenDependencies(t *testing.T) {
	org, repo := "hivecommons", "hive"
	fixtures := []taskListSweepFixture{
		// Remainder named in the merged PR body.
		{Number: 870, Body: "Port finding." + hiveTrailer, Labels: []string{PartiallyAddressedLabel}, AuthorLogin: "hive-app[bot]"},
		// Remainder named only in the hive's partial verification note.
		{Number: 871, Body: "Port finding." + hiveTrailer, Labels: []string{PartiallyAddressedLabel}, AuthorLogin: "hive-app[bot]"},
	}
	merged := []taskListMergedPR{
		{Number: 970, Title: "partial port", Body: "Refs #870\n\n## What remains\n\nThe stage 4 hunks (`windows/payload/graduate/removewin.go`) remain until the blocked engine (#224) and dialog (#226) land on `main`."},
		{Number: 971, Title: "partial port", Body: "Refs #871 — deliberately partial port"},
	}
	server, obs := taskListSweepServer(t, org, repo, fixtures, merged)
	defer server.Close()
	obs.remote[224] = sweepRemoteItem{State: "open"}
	obs.remote[226] = sweepRemoteItem{State: "open", IsPR: true}
	obs.comments[871] = []sweepMockComment{{ID: 1_000_871, Body: "Still open: `removewin.go` does not exist on `main`. It arrives with #224, which is open and labelled `blocked`.\n\nNext step: port the rest once #224 merges.\n\n" + VerificationMarker(VerificationVerdictPartial, 971)}}
	c := newTestClient(t, server, org, []string{repo})

	for i := 0; i < 2; i++ {
		if _, err := c.SweepCompletedTaskListIssues(context.Background(), TaskListSweepOptions{}); err != nil {
			t.Fatalf("sweep %d: %v", i+1, err)
		}
	}

	if !containsLabel(obs.labelsAdded[870], BlockedLabel) {
		t.Fatalf("labelsAdded[870] = %v; want %s", obs.labelsAdded[870], BlockedLabel)
	}
	var blocked []string
	for _, body := range obs.commentsPosted[870] {
		if strings.Contains(body, partialRemainderBlockedMarker) {
			blocked = append(blocked, body)
		}
	}
	if len(blocked) != 1 {
		t.Fatalf("blocked comments on #870 = %d; want exactly 1 across two sweeps: %v", len(blocked), obs.commentsPosted[870])
	}
	if !strings.Contains(blocked[0], blockedOnIssueMarker("hivecommons/hive", 224)) {
		t.Errorf("#870 comment lacks the issue marker for #224: %q", blocked[0])
	}
	if !strings.Contains(blocked[0], BlockedOnMarker("hivecommons/hive", 226)) {
		t.Errorf("#870 comment lacks the pr marker for #226: %q", blocked[0])
	}
	if r, n, ok := parseBlockedOnIssueMarker(blocked[0]); !ok || r != "hivecommons/hive" || n != 224 {
		t.Errorf("blocked sweep cannot read #870's issue marker: %s#%d ok=%v", r, n, ok)
	}

	if !containsLabel(obs.labelsAdded[871], BlockedLabel) {
		t.Fatalf("labelsAdded[871] = %v; want %s from the verification note", obs.labelsAdded[871], BlockedLabel)
	}
	found := false
	for _, body := range obs.commentsPosted[871] {
		if strings.Contains(body, partialRemainderBlockedMarker) && strings.Contains(body, blockedOnIssueMarker("hivecommons/hive", 224)) {
			found = true
		}
	}
	if !found {
		t.Errorf("#871 got no blocked-on comment for #224: %v", obs.commentsPosted[871])
	}
	if len(obs.closed) != 0 {
		t.Errorf("closed = %v; a blocked remainder must not close the issue", obs.closed)
	}
}

// TestSweepPartialRemainderBlockHeldByWritebackGate: the `blocked` label and
// its blocked-on comment are unsolicited writes, so a write-back policy that
// refuses them leaves the issue untouched (no label, no marker comment).
func TestSweepPartialRemainderBlockHeldByWritebackGate(t *testing.T) {
	org, repo := "hivecommons", "hive"
	fixtures := []taskListSweepFixture{
		{Number: 890, Body: "Port finding." + hiveTrailer, Labels: []string{PartiallyAddressedLabel}, AuthorLogin: "hive-app[bot]"},
	}
	merged := []taskListMergedPR{
		{Number: 990, Title: "partial port", Body: "Refs #890 — the rest remains until #224 lands"},
	}
	server, obs := taskListSweepServer(t, org, repo, fixtures, merged)
	defer server.Close()
	obs.remote[224] = sweepRemoteItem{State: "open"}
	// The gate reads the issue itself to build its item; serve it so the
	// refusal, not a failed lookup, is what keeps the writes out.
	obs.remote[890] = sweepRemoteItem{State: "open"}
	c := newTestClient(t, server, org, []string{repo})
	c.SetWritebackGate(writeback.New(writeback.Config{PerRepo: map[string]writeback.RepoOverride{org + "/" + repo: {Mode: writeback.RepoModeOff}}}, writeback.Deps{}, ""))

	if _, err := c.SweepCompletedTaskListIssues(context.Background(), TaskListSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if containsLabel(obs.labelsAdded[890], BlockedLabel) {
		t.Errorf("labelsAdded[890] = %v; a refused gate must not add %s", obs.labelsAdded[890], BlockedLabel)
	}
	for _, body := range obs.commentsPosted[890] {
		if strings.Contains(body, partialRemainderBlockedMarker) {
			t.Errorf("#890 got a blocked-on comment through a refused gate: %q", body)
		}
	}
}

// TestSweepPartialRemainderNotBlocked covers the cases that must leave the
// issue as it is: every named blocker closed, a blocker already named on the
// issue (by a person or an earlier placement), and an issue that is not
// partially addressed.
func TestSweepPartialRemainderNotBlocked(t *testing.T) {
	org, repo := "hivecommons", "hive"
	fixtures := []taskListSweepFixture{
		{Number: 880, Body: "Finding." + hiveTrailer, Labels: []string{PartiallyAddressedLabel}, AuthorLogin: "hive-app[bot]"},
		{Number: 881, Body: "Finding." + hiveTrailer, Labels: []string{PartiallyAddressedLabel}, AuthorLogin: "hive-app[bot]"},
		{Number: 882, Body: "Finding." + hiveTrailer, AuthorLogin: "hive-app[bot]"},
		{Number: 883, Body: "Finding." + hiveTrailer, Labels: []string{PartiallyAddressedLabel}, AuthorLogin: "hive-app[bot]"},
	}
	merged := []taskListMergedPR{
		{Number: 980, Title: "partial", Body: "Refs #880 — the rest remains until #225 lands"},
		{Number: 981, Title: "partial", Body: "Refs #881 — the rest remains until #224 lands"},
		{Number: 982, Title: "partial", Body: "Refs #882 — the rest remains until #224 lands"},
		// No dependency wording: #224 is only mentioned in passing.
		{Number: 983, Title: "partial", Body: "Refs #883 — see #224 for background; the rest is a docs edit"},
	}
	server, obs := taskListSweepServer(t, org, repo, fixtures, merged)
	defer server.Close()
	obs.remote[224] = sweepRemoteItem{State: "open"}
	obs.remote[225] = sweepRemoteItem{State: "closed"}
	obs.comments[881] = []sweepMockComment{{ID: 1_000_881, Body: "<!-- hive:blocked-on issue=hivecommons/hive#226 -->\nBlocked on #226."}}
	c := newTestClient(t, server, org, []string{repo})

	if _, err := c.SweepCompletedTaskListIssues(context.Background(), TaskListSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	for _, n := range []int{880, 881, 882, 883} {
		if containsLabel(obs.labelsAdded[n], BlockedLabel) {
			t.Errorf("labelsAdded[%d] = %v; want no %s", n, obs.labelsAdded[n], BlockedLabel)
		}
		for _, body := range obs.commentsPosted[n] {
			if strings.Contains(body, partialRemainderBlockedMarker) {
				t.Errorf("#%d got a blocked-on comment: %q", n, body)
			}
		}
	}
	for _, n := range obs.fetched {
		if n == 224 {
			t.Errorf("fetched #224 for an issue that should not look up blockers; fetched = %v", obs.fetched)
		}
	}
}

func TestRemainderBlockerRefs(t *testing.T) {
	const repo = "o/r"
	cases := []struct {
		name string
		text string
		skip map[int]bool
		want []VerdictBlocker
	}{
		{"until and after", "Hunks remain until the engine (#224) and dialog (#226) land.", nil,
			[]VerdictBlocker{{repo, 224}, {repo, 226}}},
		{"cross-repo depends on", "This depends on other/x#5.", nil, []VerdictBlocker{{"other/x", 5}}},
		{"no dependency word", "See #224 for background.", nil, nil},
		{"dependency only in another sentence", "See #224. The rest waits on a design.", nil, nil},
		{"self and merged PRs skipped", "Remains until #10 and #339 and #7 land.", map[int]bool{339: true}, []VerdictBlocker{{repo, 7}}},
		{"code span ignored", "Arrives with `#224`.", nil, nil},
		{"dedupe", "Once #224 merges, and after #224 lands.", nil, []VerdictBlocker{{repo, 224}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := remainderBlockerRefs(tc.text, repo, 10, tc.skip)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("remainderBlockerRefs(%q) = %v; want %v", tc.text, got, tc.want)
			}
		})
	}
}
