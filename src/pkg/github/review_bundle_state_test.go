package github

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/evidence"
)

// ReviewBundleStateFromEvidence is the verified bundle's own reading of a
// head: complete only when every configured perspective posted, and
// changes_requested only when no perspective routed the head to a person
// (hivecommons/hive#25460).
func TestReviewBundleStateFromEvidence(t *testing.T) {
	perspectives := []string{"correctness", "security", "intent-alignment", "style", "docs-currency"}
	at := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	verdicts := func(overrides map[string]string) []evidence.Verdict {
		out := make([]evidence.Verdict, 0, len(perspectives))
		for _, p := range perspectives {
			v := "approve"
			if o, ok := overrides[p]; ok {
				v = o
			}
			out = append(out, evidence.Verdict{Perspective: p, Verdict: v, RecordedAt: at})
		}
		return out
	}
	bundle := func(vs []evidence.Verdict) *evidence.Bundle {
		return &evidence.Bundle{
			Repo: "o/r", Number: 25460, HeadSHA: "head25460",
			Policy:   evidence.Policy{Perspectives: perspectives},
			Verdicts: vs,
		}
	}
	cases := []struct {
		name     string
		b        *evidence.Bundle
		complete bool
		verdict  string
	}{
		{name: "nil bundle", b: nil},
		{
			name:     "complete changes_requested",
			b:        bundle(verdicts(map[string]string{"style": "changes_requested"})),
			complete: true, verdict: "changes_requested",
		},
		{
			name:     "complete approve",
			b:        bundle(verdicts(nil)),
			complete: true, verdict: "approve",
		},
		{
			name:     "partial coverage is not a decision",
			b:        bundle(verdicts(map[string]string{"style": "changes_requested"})[1:]),
			complete: false,
		},
		{
			name:     "requires_human outranks a sibling's changes request",
			b:        bundle(verdicts(map[string]string{"correctness": "changes_requested", "security": "requires_human"})),
			complete: true, verdict: "requires_human",
		},
		{
			name:     "no perspective set recorded is incomplete",
			b:        &evidence.Bundle{Repo: "o/r", Number: 1, HeadSHA: "h", Verdicts: verdicts(map[string]string{"style": "changes_requested"})},
			complete: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ReviewBundleStateFromEvidence(tc.b)
			if got.Complete != tc.complete || got.Verdict != tc.verdict {
				t.Fatalf("state = %+v, want complete=%t verdict=%q", got, tc.complete, tc.verdict)
			}
			if tc.b != nil && got.Head != tc.b.HeadSHA {
				t.Fatalf("head = %q, want %q", got.Head, tc.b.HeadSHA)
			}
		})
	}
}

// A later approve for the same perspective replaces an earlier change
// request: the newest verdict is the one that counts.
func TestReviewBundleStateUsesLatestVerdictPerPerspective(t *testing.T) {
	at := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	b := &evidence.Bundle{
		Repo: "o/r", Number: 7, HeadSHA: "h",
		Policy: evidence.Policy{Perspectives: []string{"style"}},
		Verdicts: []evidence.Verdict{
			{Perspective: "style", Verdict: "changes_requested", RecordedAt: at},
			{Perspective: "style", Verdict: "approve", RecordedAt: at.Add(time.Minute)},
		},
	}
	if got := ReviewBundleStateFromEvidence(b); !got.Complete || got.Verdict != "approve" {
		t.Fatalf("state = %+v, want complete approve", got)
	}
}
