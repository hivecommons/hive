package writeback

import "testing"

// person_takeover_notice was split out of supersession_notice
// (hivecommons/hive#23229): with no override of its own it resolves to
// whatever supersession_notice resolves to, and its own override wins
// field by field without touching supersession_notice.
func TestPersonTakeoverNoticeInheritsSupersessionNotice(t *testing.T) {
	five, six, yes, no := 5, 6, true, false
	cases := []struct {
		name               string
		kinds              map[string]KindPolicyOverride
		wantTakeover       KindPolicy
		wantSupersessionIs KindPolicy
	}{
		{
			name:               "defaults",
			wantTakeover:       KindPolicy{MinLevel: 5, RequireLabel: true},
			wantSupersessionIs: KindPolicy{MinLevel: 5, RequireLabel: true},
		},
		{
			name:               "operator tuned supersession_notice only",
			kinds:              map[string]KindPolicyOverride{"supersession_notice": {MinLevel: &six, RequireLabel: &no}},
			wantTakeover:       KindPolicy{MinLevel: 6},
			wantSupersessionIs: KindPolicy{MinLevel: 6},
		},
		{
			name:               "own override lifts the label only for the takeover notice",
			kinds:              map[string]KindPolicyOverride{"person_takeover_notice": {RequireLabel: &no}},
			wantTakeover:       KindPolicy{MinLevel: 5},
			wantSupersessionIs: KindPolicy{MinLevel: 5, RequireLabel: true},
		},
		{
			name: "own field wins over the inherited one, the rest is inherited",
			kinds: map[string]KindPolicyOverride{
				"supersession_notice":    {MinLevel: &six, RequireLabel: &yes},
				"person_takeover_notice": {RequireLabel: &no},
			},
			wantTakeover:       KindPolicy{MinLevel: 6},
			wantSupersessionIs: KindPolicy{MinLevel: 6, RequireLabel: true},
		},
		{
			name:               "own min_level",
			kinds:              map[string]KindPolicyOverride{"person_takeover_notice": {MinLevel: &five, RequireLabel: &no}},
			wantTakeover:       KindPolicy{MinLevel: 5},
			wantSupersessionIs: KindPolicy{MinLevel: 5, RequireLabel: true},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := Config{Kinds: tc.kinds}
			if err := c.Validate(); err != nil {
				t.Fatalf("validate: %v", err)
			}
			if got := c.Policy(KindPersonTakeoverNotice); got != tc.wantTakeover {
				t.Fatalf("person_takeover_notice = %+v, want %+v", got, tc.wantTakeover)
			}
			if got := c.Policy(KindSupersessionNotice); got != tc.wantSupersessionIs {
				t.Fatalf("supersession_notice = %+v, want %+v", got, tc.wantSupersessionIs)
			}
		})
	}
}

// Lifting the label for the takeover notice leaves every other
// supersession_notice write on an unlabelled PR refused.
func TestPersonTakeoverNoticeLabelLiftLeavesSupersessionGated(t *testing.T) {
	no := false
	cfg := Config{Kinds: map[string]KindPolicyOverride{"person_takeover_notice": {RequireLabel: &no}}}
	g := New(cfg, Deps{LevelFor: func(string) int { return 6 }}, "")
	pr := Item{Number: 7, IsPR: true, Author: "someone"}
	if d := g.Decide("org/repo", pr, KindPersonTakeoverNotice); !d.Allowed {
		t.Fatalf("person_takeover_notice refused: %+v", d)
	}
	if d := g.Decide("org/repo", pr, KindSupersessionNotice); d.Allowed || d.Reason != ReasonNeedsLabel {
		t.Fatalf("supersession_notice on an unlabelled PR: %+v, want refused for want of the label", d)
	}
}
