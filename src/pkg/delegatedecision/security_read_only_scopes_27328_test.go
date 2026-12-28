package delegatedecision

import (
	"slices"
	"strings"
	"testing"
)

// hivecommons/hive#27328: a security hand-off whose entire diff is proved
// read-level workflow permission additions is released — the one narrow
// exception to "a security-routed head is a person's" — and everything the
// proof did not cover keeps the park.
func TestSecurityReadOnlyScopesRelease(t *testing.T) {
	base := Input{Kind: KindPR, Number: 582, Title: "✨ ci: grant actions: read to the audit workflow",
		CIGreen: true, HiveAuthored: true, TrustedAuthor: true,
		ReviewerRequiresHuman: true, SecurityRequiresPerson: true, SecuritySoleHoldout: true,
		SecurityReadOnlyScopes: []string{"actions: read"}}
	d := Run(base)
	if d.Rule != RuleSecurityReadOnlyScopes || d.Verdict != VerdictApprove || d.KeepsPark {
		t.Fatalf("decision = %+v, want %s approving", d, RuleSecurityReadOnlyScopes)
	}
	if !slices.ContainsFunc(d.Actions, func(a Action) bool { return a.Kind == ActionApproveReview }) {
		t.Fatalf("the release must approve the head: %+v", d.Actions)
	}
	if !strings.Contains(d.Text, "actions: read") {
		t.Fatalf("the decision text must name the exact permission lines: %q", d.Text)
	}
	if e, ok := Explain(d.Rule); !ok || e.Kind != GlossaryRule {
		t.Fatalf("rule %q has no glossary entry", d.Rule)
	}
}

func TestSecurityReadOnlyScopesReleaseRefusedShapes(t *testing.T) {
	cases := []struct {
		name  string
		tweak func(in *Input)
	}{
		{name: "no proved additions", tweak: func(in *Input) { in.SecurityReadOnlyScopes = nil }},
		{name: "security not the sole holdout", tweak: func(in *Input) { in.SecuritySoleHoldout = false }},
		{name: "not security-routed at all", tweak: func(in *Input) {
			in.SecurityRequiresPerson = false
			in.SecuritySoleHoldout = false
			in.SecurityReadOnlyScopes = nil
		}},
		{name: "checks not green", tweak: func(in *Input) { in.CIGreen = false }},
		{name: "DCO missing", tweak: func(in *Input) { in.DCOMissing = true }},
		{name: "sentinel alert", tweak: func(in *Input) { in.SentinelAlert = true }},
		{name: "untrusted author", tweak: func(in *Input) { in.TrustedAuthor = false; in.HiveAuthored = false }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := Input{Kind: KindPR, Number: 582, Title: "✨ ci: grant actions: read to the audit workflow",
				CIGreen: true, HiveAuthored: true, TrustedAuthor: true,
				ReviewerRequiresHuman: true, SecurityRequiresPerson: true, SecuritySoleHoldout: true,
				SecurityReadOnlyScopes: []string{"actions: read"}}
			tc.tweak(&in)
			d := Run(in)
			if d.Rule == RuleSecurityReadOnlyScopes || d.Verdict == VerdictApprove {
				t.Fatalf("%s: must not be released: %+v", tc.name, d)
			}
			// Without the proof the head is a person's again, exactly as
			// before the opt-in.
			if in.SecurityRequiresPerson && in.HumanOnly == "" && d.Rule != RuleHumanOnly {
				t.Fatalf("%s: a security-routed head without the proof stays %s, got %q", tc.name, RuleHumanOnly, d.Rule)
			}
		})
	}
}

// The proof is the caller's: a head the caller did not prove (empty
// SecurityReadOnlyScopes) keeps today's person-only answer even when
// everything else would allow the release.
func TestSecurityReadOnlyScopesRequiresProof(t *testing.T) {
	in := Input{Kind: KindPR, Number: 381, Title: "🐛 buzzsaw: critical alert on the deploy manifest",
		CIGreen: true, HiveAuthored: true, TrustedAuthor: true,
		ReviewerRequiresHuman: true, SecurityRequiresPerson: true, SecuritySoleHoldout: true}
	d := Run(in)
	if d.Rule != RuleHumanOnly || !d.KeepsPark {
		t.Fatalf("an unproved security hand-off stays a person's: %+v", d)
	}
}
