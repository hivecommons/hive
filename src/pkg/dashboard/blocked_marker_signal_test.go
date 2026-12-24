package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// projectbluefin/finpilot#624 (the hive's own `pr=projectbluefin/actions#697`
// comment marker) and #390 (a maintainer's) still read "labelled blocked —
// the label records no reason". The row's enumeration reason names the
// blocker; the band signal now says it.
func TestBlockedRowSignalNamesMarker(t *testing.T) {
	now := time.Date(2026, 11, 5, 22, 0, 0, 0, time.UTC)
	cfg := config.DashboardIssueBandsConfig{}
	for _, tc := range []struct {
		reason string
		want   string
	}{
		{reason: "blocked on projectbluefin/actions#697", want: "waiting on projectbluefin/actions#697 (clears itself)"},
		// A same-repository PR is "#N" (hivecommons/hive#23073).
		{reason: "blocked on projectbluefin/finpilot#456", want: "waiting on #456 (clears itself)"},
		{reason: "blocked until 2026-11-07T00:00:00Z", want: "blocked until 2026-11-07T00:00:00Z — re-checked then"},
		// An outside event is nobody's turn (hivecommons/hive#26504).
		{reason: "blocked outside-event: the first outside usage report", want: "waiting on an outside event: the first outside usage report"},
		{reason: "blocked outside-event:", want: "waiting on an outside event"},
		{reason: "blocked", want: blockedNoReasonSignal},
		{reason: "", want: blockedNoReasonSignal},
	} {
		row := github.RepoWorkIssue{Repo: "projectbluefin/finpilot", Number: 624, Labels: []string{"blocked", "triage/accepted"}, Bucket: "filtered", Reason: tc.reason}
		info := nonActionableIssueInfo(row, "finpilot", cfg, now, nil)
		got := blockedSignals11716(info)
		if len(got) != 1 || got[0] != tc.want {
			t.Errorf("reason %q: blocked signals = %q, want [%q]", tc.reason, got, tc.want)
		}
	}
}

func TestBlockedReasonSignal(t *testing.T) {
	for reason, want := range map[string]string{
		"blocked on o/r#5":       "waiting on o/r#5 (clears itself)",
		"blocked on x/y#7":       "waiting on #7 (clears itself)",
		"blocked":                "",
		"hold label":             "",
		"blocked until ":         "",
		"blocked on o/r#notanum": "",
		"  blocked on o/r#12  ":  "waiting on o/r#12 (clears itself)",
		"blocked until tomorrow": "blocked until tomorrow — re-checked then",
		"blocked outside-event: an upstream change": "waiting on an outside event: an upstream change",
		"blocked owner-action: grant a permission":  "",
	} {
		if got := blockedReasonSignal(reason, "x/y"); got != want {
			t.Errorf("blockedReasonSignal(%q) = %q, want %q", reason, got, want)
		}
	}
}
