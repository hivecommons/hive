package github

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestFiledForHelpReleaseAfter_RefusedBeforeAdmittedAfter is the issue's
// acceptance test (hivecommons/hive#23105): with
// project.filed_for_help_release_after: 24h, the filer's own start of its
// filed-for-help issue is refused at 23h and admitted at 25h.
func TestFiledForHelpReleaseAfter_RefusedBeforeAdmittedAfter(t *testing.T) {
	filed := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	f := &createClaimFake{issueBody: "someone take this\n\n" + FiledForHelpMarker("scanner"), issueCreated: filed}
	srv := f.server(t)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	c.SetFiledForHelpRelease(false, 24*time.Hour)

	reason, err := c.dispatchBlockReason(context.Background(), "o/r", 99, "scanner", false, filed.Add(23*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(reason, ClaimBlockReasonFiledForHelpPrefix+"scanner") {
		t.Fatalf("at 23h the filer's start = %q, want refused as filed for outside help", reason)
	}

	reason, err = c.dispatchBlockReason(context.Background(), "o/r", 99, "scanner", false, filed.Add(25*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(reason, ClaimBlockReasonFiledForHelpPrefix) {
		t.Fatalf("at 25h the filer's start = %q, want the filed-for-help refusal lifted", reason)
	}
}

// TestFiledForHelpRelease_DefaultKeepsBinding: with no setting the filer is
// refused however old the issue is (today's behaviour, #17299).
func TestFiledForHelpRelease_DefaultKeepsBinding(t *testing.T) {
	filed := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f := &createClaimFake{issueBody: FiledForHelpMarker("scanner"), issueCreated: filed}
	srv := f.server(t)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)

	reason, err := c.dispatchBlockReason(context.Background(), "o/r", 99, "scanner", false, filed.Add(365*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(reason, ClaimBlockReasonFiledForHelpPrefix+"scanner") {
		t.Fatalf("unset release: filer's start = %q, want refused", reason)
	}
}

// The PR-backed start (IssueAgentClaimBlockReason) honors the same release.
func TestFiledForHelpRelease_AgentClaimGate(t *testing.T) {
	f := &createClaimFake{issueBody: FiledForHelpMarker("scanner"), issueCreated: time.Now().Add(-48 * time.Hour)}
	srv := f.server(t)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)

	if reason, err := c.IssueAgentClaimBlockReason(context.Background(), "o/r", 99, "scanner"); err != nil || !strings.HasPrefix(reason, ClaimBlockReasonFiledForHelpPrefix+"scanner") {
		t.Fatalf("unset release: agent claim = %q, %v; want refused", reason, err)
	}
	c.SetFiledForHelpRelease(false, 24*time.Hour)
	if reason, err := c.IssueAgentClaimBlockReason(context.Background(), "o/r", 99, "scanner"); err != nil || reason != "" {
		t.Fatalf("released after 24h: agent claim = %q, %v; want admitted", reason, err)
	}
}

func TestFiledForHelpRefusal(t *testing.T) {
	filed := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	marker := "scanner"
	cases := []struct {
		name    string
		agent   string
		off     bool
		after   time.Duration
		created time.Time
		now     time.Time
		refused bool
	}{
		{"no setting", "scanner", false, 0, filed, filed.Add(1000 * time.Hour), true},
		{"other agent", "quality", false, 0, filed, filed, false},
		{"replica of filer", "scanner-2", false, 0, filed, filed, true},
		{"off", "scanner", true, 0, filed, filed, false},
		{"before release", "scanner", false, 24 * time.Hour, filed, filed.Add(23 * time.Hour), true},
		{"at release", "scanner", false, 24 * time.Hour, filed, filed.Add(24 * time.Hour), false},
		{"unknown filing time", "scanner", false, 24 * time.Hour, time.Time{}, filed, true},
	}
	for _, tc := range cases {
		got := FiledForHelpRefusal(marker, tc.agent, tc.off, tc.after, tc.created, tc.now)
		if (got != "") != tc.refused {
			t.Errorf("%s: refusal = %q, want refused=%v", tc.name, got, tc.refused)
		}
	}
	if got := FiledForHelpRefusal("", "scanner", false, 0, filed, filed); got != "" {
		t.Errorf("no marker: refusal = %q, want none", got)
	}
}

// TestIssueRequestWatcher_ReleaseOffWritesNoMarker: with
// project.filed_for_help_release_after: off an unclaimed create is not
// marked, so the filer may claim it at once.
func TestIssueRequestWatcher_ReleaseOffWritesNoMarker(t *testing.T) {
	f := &createClaimFake{}
	srv := f.server(t)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	c.SetFiledForHelpRelease(true, 0)
	dir := withIssueDir(t)

	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[scanner] next step", Body: "the scanner will do this — additional report details", Agent: "scanner",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessIssueRequestsOnce(context.Background())

	if f.created != 1 {
		t.Fatalf("created = %d, want 1", f.created)
	}
	if got := ParseFiledForHelpMarker(f.createdBody); got != "" {
		t.Fatalf("release off: marker %q written (body %q)", got, f.createdBody)
	}
	if resp := readIssueResult(t, reqPath); !resp.OK {
		t.Fatalf("expected OK result, got %+v", resp)
	}
}

// TestFiledForHelpRefusal_ReleasePendingNoOwnerAsk: when
// project.filed_for_help_release_after will hand the issue back, the refusal
// names the release time and tells the agent not to ask a maintainer to
// remove the marker (hivecommons/hive#23105, requested change 4). Without
// the setting the refusal still points at a maintainer.
func TestFiledForHelpRefusal_ReleasePendingNoOwnerAsk(t *testing.T) {
	filed := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	got := FiledForHelpRefusal("scanner", "scanner", false, 24*time.Hour, filed, filed.Add(23*time.Hour))
	if !strings.HasPrefix(got, ClaimBlockReasonFiledForHelpPrefix+"scanner") {
		t.Fatalf("refusal = %q, want the filed-for-help prefix", got)
	}
	if !strings.Contains(got, "2026-12-11T15:00:00Z") {
		t.Errorf("refusal = %q, want the release time 2026-12-11T15:00:00Z", got)
	}
	if !strings.Contains(got, "do not ask a maintainer") || strings.Contains(got, "unless a maintainer removes") {
		t.Errorf("refusal = %q, want it to tell the agent to wait, not to ask a maintainer", got)
	}

	def := FiledForHelpRefusal("scanner", "scanner", false, 0, filed, filed.Add(23*time.Hour))
	if !strings.Contains(def, "unless a maintainer removes the filed-for-help marker") {
		t.Errorf("default refusal = %q, want it to keep pointing at a maintainer", def)
	}
}

// TestFiledForHelpRelease_StripsMarkerAndNotes: with 24h, the admission gate
// never edits the issue (a caller may still refuse the claim after it); once
// the filer's claim lands at 25h, the release drops the marker and posts one
// note, and at 23h it edits nothing (hivecommons/hive#23286).
func TestFiledForHelpRelease_StripsMarkerAndNotes(t *testing.T) {
	now := time.Now()
	f := &createClaimFake{issueBody: "someone take this\n\n" + FiledForHelpMarker("scanner"), issueCreated: now.Add(-23 * time.Hour)}
	srv := f.server(t)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	c.SetFiledForHelpRelease(false, 24*time.Hour)

	c.ReleaseFiledForHelpForClaim(context.Background(), "o/r", 99, "scanner")
	f.mu.Lock()
	if len(f.bodyEdits) != 0 || len(f.comments) != 0 {
		t.Fatalf("at 23h: edits=%v comments=%v, want none", f.bodyEdits, f.comments)
	}
	f.issueCreated = now.Add(-25 * time.Hour)
	f.mu.Unlock()

	if reason, err := c.dispatchBlockReason(context.Background(), "o/r", 99, "scanner", false, now); err != nil || reason != "" {
		t.Fatalf("at 25h: reason=%q err=%v, want admitted", reason, err)
	}
	f.mu.Lock()
	if len(f.bodyEdits) != 0 || len(f.comments) != 0 {
		t.Fatalf("admission alone: edits=%v comments=%v, want none until the claim lands", f.bodyEdits, f.comments)
	}
	f.mu.Unlock()

	c.ReleaseFiledForHelpForClaim(context.Background(), "o/r", 99, "scanner")
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.bodyEdits) != 1 || strings.Contains(f.bodyEdits[0], "filed-for-help") || !strings.Contains(f.bodyEdits[0], "someone take this") {
		t.Fatalf("body edits at 25h = %q, want one edit without the marker", f.bodyEdits)
	}
	if len(f.comments) != 1 || !strings.Contains(f.comments[0], "released") {
		t.Fatalf("comments at 25h = %q, want one release note", f.comments)
	}
}

// A claim the ledger refuses after the gate admitted it (another replica, a
// person) leaves the marker in place and posts nothing.
func TestFiledForHelpRelease_RefusedClaimKeepsMarker(t *testing.T) {
	f := &createClaimFake{issueBody: FiledForHelpMarker("scanner"), issueCreated: time.Now().Add(-48 * time.Hour)}
	srv := f.server(t)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	c.SetFiledForHelpRelease(false, 24*time.Hour)
	c.SetIssueClaimCommit(func(context.Context, string, int, string) (bool, string, error) { return false, "scanner-2", nil })

	if err := c.claimIssueForAgent(context.Background(), "o/r", 99, "scanner", time.Now); err == nil {
		t.Fatal("claim = nil error, want the ledger's refusal")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.bodyEdits) != 0 || len(f.comments) != 0 {
		t.Fatalf("refused claim: edits=%v comments=%v, want none", f.bodyEdits, f.comments)
	}
}

// Without a ledger the relay's own claim is final once written, so it
// releases the marker itself.
func TestFiledForHelpRelease_NoLedgerClaimReleases(t *testing.T) {
	f := &createClaimFake{issueBody: FiledForHelpMarker("scanner"), issueCreated: time.Now().Add(-48 * time.Hour)}
	srv := f.server(t)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	c.SetFiledForHelpRelease(false, 24*time.Hour)

	if err := c.claimIssueForAgent(context.Background(), "o/r", 99, "scanner", time.Now); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	notes := 0
	for _, body := range f.comments {
		if strings.Contains(body, "dropped the filed-for-help marker") {
			notes++
		}
	}
	if len(f.bodyEdits) != 1 || notes != 1 {
		t.Fatalf("no-ledger claim: edits=%v comments=%v, want one marker strip and one release note", f.bodyEdits, f.comments)
	}
}

// A marker naming another agent is not the release's doing: nothing is edited.
func TestFiledForHelpRelease_OtherAgentMarkerUntouched(t *testing.T) {
	f := &createClaimFake{issueBody: FiledForHelpMarker("reviewer"), issueCreated: time.Now().Add(-48 * time.Hour)}
	srv := f.server(t)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	c.SetFiledForHelpRelease(false, 24*time.Hour)

	c.ReleaseFiledForHelpForClaim(context.Background(), "o/r", 99, "scanner")
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.bodyEdits) != 0 || len(f.comments) != 0 {
		t.Fatalf("edits=%v comments=%v, want none", f.bodyEdits, f.comments)
	}
}

// Production always installs a claim commit; with the claims ledger disabled
// (the default) it admits without recording, so no OnClaimed hook fires and
// the relay must release the marker itself.
func TestFiledForHelpRelease_UnrecordedCommitClaimReleases(t *testing.T) {
	f := &createClaimFake{issueBody: FiledForHelpMarker("scanner"), issueCreated: time.Now().Add(-48 * time.Hour)}
	srv := f.server(t)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	c.SetFiledForHelpRelease(false, 24*time.Hour)
	c.SetIssueClaimCommit(func(context.Context, string, int, string) (bool, string, error) {
		return true, IssueClaimUnrecorded, nil
	})

	if err := c.claimIssueForAgent(context.Background(), "o/r", 99, "scanner", time.Now); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.bodyEdits) != 1 || strings.Contains(f.bodyEdits[0], "filed-for-help") {
		t.Fatalf("unrecorded claim: edits=%q, want one marker strip", f.bodyEdits)
	}
}

// A ledger-recorded claim leaves the release to the ledger's OnClaimed hook.
func TestFiledForHelpRelease_RecordedCommitClaimDefersToHook(t *testing.T) {
	f := &createClaimFake{issueBody: FiledForHelpMarker("scanner"), issueCreated: time.Now().Add(-48 * time.Hour)}
	srv := f.server(t)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	c.SetFiledForHelpRelease(false, 24*time.Hour)
	c.SetIssueClaimCommit(func(context.Context, string, int, string) (bool, string, error) { return true, "", nil })

	if err := c.claimIssueForAgent(context.Background(), "o/r", 99, "scanner", time.Now); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.bodyEdits) != 0 {
		t.Fatalf("recorded claim: edits=%q, want none (the hook releases)", f.bodyEdits)
	}
}
