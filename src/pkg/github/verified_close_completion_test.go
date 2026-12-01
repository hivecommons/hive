package github

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestVerifiedClose_LaterCompleteSupersedesPartial(t *testing.T) {
	partial := scannerNote(VerificationMarker(VerificationVerdictPartial, 21))
	complete := timelineEvent("commented", "hive[bot]", "Bot",
		"All remaining criteria are satisfied.\n"+VerificationMarker(VerificationVerdictComplete, 21, 22),
		"2026-11-19T07:00:00Z")
	for _, tc := range []struct {
		name       string
		prs        map[int]string
		closedPRs  []int
		wantClose  bool
		wantReason string
	}{
		{
			name:      "all cited PRs merged",
			prs:       map[int]string{21: "2026-11-19T06:00:00Z", 22: "2026-11-19T06:30:00Z"},
			closedPRs: []int{21, 22},
			wantClose: true,
		},
		{
			name:       "remainder PR still open",
			prs:        map[int]string{21: "2026-11-19T06:00:00Z", 22: ""},
			closedPRs:  []int{21},
			wantReason: "PR #22 is open",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, second, comments, added, _ := runVerifyCloseSweeps(t, verifyCloseCase{
				labels:       []string{PartiallyAddressedLabel, VerifiedOpenLabel},
				timeline:     []map[string]any{partial, complete},
				pullRequests: tc.prs,
				closedPRs:    tc.closedPRs,
			})
			if first {
				t.Fatal("a later complete verdict must still wait for the settle interval")
			}
			if second != tc.wantClose {
				t.Fatalf("closed=%v, want %v; comments=%v", second, tc.wantClose, comments)
			}
			if tc.wantClose {
				evidence := strings.Join(comments, "\n")
				if !strings.Contains(evidence, "PR #21: merged") || !strings.Contains(evidence, "PR #22: merged") {
					t.Fatalf("close must cite the original and remainder PRs: %v", comments)
				}
			} else if !slices.Contains(added, VerifyCloseLabel) || !strings.Contains(strings.Join(comments, "\n"), tc.wantReason) {
				t.Fatalf("must park for the unmerged PR, not historical disagreement: labels=%v comments=%v", added, comments)
			}
		})
	}
}

func TestVerifyCloseTimelineFacts_LatestVerdictKeepsGuards(t *testing.T) {
	c := NewClientForTest("https://api.example", "acme", []string{"widgets"}, testLogger())
	c.SetAppBotLogin("hive[bot]")
	at := time.Date(2026, 11, 19, 7, 0, 0, 0, time.UTC)
	note := func(verdict string, when time.Time) IssueEvent {
		return IssueEvent{Event: "commented", Actor: "hive[bot]", ActorIsBot: true,
			At: when, Body: VerificationMarker(verdict, 21)}
	}
	conflicting := note(VerificationVerdictPartial, at)
	conflicting.Body += "\n" + VerificationMarker(VerificationVerdictComplete, 21)
	for _, tc := range []struct {
		name   string
		events []IssueEvent
		facts  verifyCloseFacts
		want   verifyCloseAction
	}{
		{
			name:   "reporter confirmation",
			events: []IssueEvent{note(VerificationVerdictPartial, at), note(VerificationVerdictComplete, at.Add(time.Hour))},
			facts:  verifyCloseFacts{ReporterGate: "human-filed bug opted into reporter confirmation"},
			want:   verifyClosePark,
		},
		{
			name:   "later partial keeps remainder actionable",
			events: []IssueEvent{note(VerificationVerdictComplete, at), note(VerificationVerdictPartial, at.Add(time.Hour))},
			want:   verifyClosePartial,
		},
		{
			name:   "partial alone remains open",
			events: []IssueEvent{note(VerificationVerdictPartial, at)},
			want:   verifyClosePartial,
		},
		{
			name:   "conflicting markers in one note",
			events: []IssueEvent{conflicting},
			want:   verifyClosePark,
		},
		{
			name:   "undated conflicting verdict",
			events: []IssueEvent{note(VerificationVerdictPartial, time.Time{}), note(VerificationVerdictComplete, at)},
			want:   verifyClosePark,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.facts
			c.verifyCloseTimelineFacts(tc.events, "acme/widgets", &f)
			for i := range f.PRs {
				f.PRs[i].Merged = true
			}
			if action, reason := decideVerifyClose(f); action != tc.want {
				t.Fatalf("action=%d (%s), want %d", action, reason, tc.want)
			}
			if tc.facts.ReporterGate != "" && f.VerdictsDisagree {
				t.Fatal("the reporter gate, not historical verdict disagreement, must park completion")
			}
		})
	}
}
