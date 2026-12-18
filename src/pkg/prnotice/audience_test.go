package prnotice

import (
	"strings"
	"testing"
)

func stageNotice() Notice {
	return Notice{
		Occurrence: "acme/hive#7|pr_stage_changed|071-needs-author|2026-12-18T12:00:00Z",
		Event:      EventSentBack,
		Repo:       "acme/hive",
		Number:     7,
		Author:     "bob",
		AuthorKind: "clanker",
		ToStage:    "071-needs-author",
		FromStage:  "070-fixing",
	}
}

func TestAudienceRules(t *testing.T) {
	n := stageNotice()
	type audienceCase struct {
		name  string
		watch []string
		pref  EventPref
		want  bool
	}
	cases := []audienceCase{
		{"watched, no filters", []string{"acme/hive#7"}, ntfyPref(), true},
		{"watched, filters elsewhere", []string{"acme/hive#7"}, EventPref{
			Enabled: true, Channels: []ChannelRef{{Kind: ChannelNtfy}}, Repos: []string{"other/repo"},
		}, true},
		{"unwatched, no filters", nil, ntfyPref(), false},
		{"unwatched, repo matches", nil, EventPref{
			Enabled: true, Channels: []ChannelRef{{Kind: ChannelNtfy}}, Repos: []string{"ACME/Hive"},
		}, true},
		{"unwatched, repo differs", nil, EventPref{
			Enabled: true, Channels: []ChannelRef{{Kind: ChannelNtfy}}, Repos: []string{"other/repo"},
		}, false},
		{"unwatched, bare stage slug", nil, EventPref{
			Enabled: true, Channels: []ChannelRef{{Kind: ChannelNtfy}}, Stages: []string{"needs-author"},
		}, true},
		{"unwatched, full stage value", nil, EventPref{
			Enabled: true, Channels: []ChannelRef{{Kind: ChannelNtfy}}, Stages: []string{"071-needs-author"},
		}, true},
		{"unwatched, stage differs", nil, EventPref{
			Enabled: true, Channels: []ChannelRef{{Kind: ChannelNtfy}}, Stages: []string{"needs-decision"},
		}, false},
		{"unwatched, author matches", nil, EventPref{
			Enabled: true, Channels: []ChannelRef{{Kind: ChannelNtfy}}, Authors: []string{"bob"},
		}, true},
		{"unwatched, author differs", nil, EventPref{
			Enabled: true, Channels: []ChannelRef{{Kind: ChannelNtfy}}, Authors: []string{"alice"},
		}, false},
		{"unwatched, kind matches", nil, EventPref{
			Enabled: true, Channels: []ChannelRef{{Kind: ChannelNtfy}}, AuthorKinds: []string{"clanker"},
		}, true},
		{"unwatched, kind as person", nil, EventPref{
			Enabled: true, Channels: []ChannelRef{{Kind: ChannelNtfy}}, AuthorKinds: []string{"person"},
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			users := []UserPrefs{userPrefs("ops", tc.watch, map[string]EventPref{EventSentBack: tc.pref})}
			got, _ := Audience(users, n, nil)
			if tc.want != (len(got) == 1) {
				t.Fatalf("recipients = %+v; want notified=%v", got, tc.want)
			}
			if tc.want && got[0].User != "ops" {
				t.Fatalf("recipient = %+v; want ops", got[0])
			}
		})
	}
}

func TestAudienceSkipsEventsNotEnabled(t *testing.T) {
	n := stageNotice()
	users := []UserPrefs{
		userPrefs("off", []string{"acme/hive#7"}, map[string]EventPref{
			EventSentBack: {Enabled: false, Channels: []ChannelRef{{Kind: ChannelNtfy}}},
		}),
		userPrefs("other-event", []string{"acme/hive#7"}, map[string]EventPref{
			EventMerged: ntfyPref(),
		}),
	}
	got, suppressed := Audience(users, n, nil)
	if len(got) != 0 {
		t.Fatalf("recipients = %+v; want none for a disabled event", got)
	}
	if len(suppressed) != 0 {
		t.Fatalf("suppressed = %+v; a disabled event must be silent, not audited", suppressed)
	}
}

func TestAudienceChannelDisabled(t *testing.T) {
	n := stageNotice()
	users := []UserPrefs{userPrefs("ops", []string{"acme/hive#7"}, map[string]EventPref{EventSentBack: slackPref()})}
	got, suppressed := Audience(users, n, func(ref ChannelRef) bool { return ref.Kind == ChannelNtfy })
	if len(got) != 0 {
		t.Fatalf("recipients = %+v; want none", got)
	}
	if len(suppressed) != 1 || suppressed[0].Reason != ReasonChannelDisabled || suppressed[0].User != "ops" {
		t.Fatalf("suppressed = %+v; want one channel_disabled row for ops", suppressed)
	}
}

func TestAudienceNoChannelChosen(t *testing.T) {
	n := stageNotice()
	users := []UserPrefs{userPrefs("ops", []string{"acme/hive#7"}, map[string]EventPref{
		EventSentBack: {Enabled: true},
	})}
	got, suppressed := Audience(users, n, nil)
	if len(got) != 0 {
		t.Fatalf("recipients = %+v; want none", got)
	}
	if len(suppressed) != 1 || suppressed[0].Reason != ReasonChannelDisabled {
		t.Fatalf("suppressed = %+v; want one channel_disabled row", suppressed)
	}
}

func TestAudienceScopeSuppressionNamesTheOperator(t *testing.T) {
	n := stageNotice()
	users := []UserPrefs{userPrefs("ops", nil, map[string]EventPref{EventSentBack: ntfyPref()})}
	got, suppressed := Audience(users, n, nil)
	if len(got) != 0 {
		t.Fatalf("recipients = %+v; want none", got)
	}
	if len(suppressed) != 1 || suppressed[0].Reason != ReasonScope || suppressed[0].User != "ops" {
		t.Fatalf("suppressed = %+v; want one scope row for ops", suppressed)
	}
	if suppressed[0].Detail == "" {
		t.Fatal("scope suppression carries no detail")
	}
}

func TestAudienceDedupesChannels(t *testing.T) {
	n := stageNotice()
	users := []UserPrefs{userPrefs("ops", []string{"acme/hive#7"}, map[string]EventPref{
		EventSentBack: {
			Enabled: true,
			Channels: []ChannelRef{
				{Kind: ChannelNtfy},
				{Kind: ChannelNtfy},
				{Kind: ChannelSlack, Name: "eng"},
			},
		},
	})}
	got, _ := Audience(users, n, nil)
	if len(got) != 1 || len(got[0].Channels) != 2 {
		t.Fatalf("channels = %+v; want ntfy and slack:eng once each", got)
	}
}

func TestEventFor(t *testing.T) {
	cases := []struct {
		transition Transition
		stage      string
		want       string
		ok         bool
	}{
		{TransitionMerged, "", EventMerged, true},
		{TransitionClosed, "", EventClosed, true},
		{TransitionStalled, StalledStage, EventStalled, true},
		{TransitionStageChanged, "071-needs-author", EventSentBack, true},
		{TransitionStageChanged, "072-returned-to-contributor", EventSentBack, true},
		{TransitionStageChanged, "085-needs-decision", EventNeedsDecision, true},
		{TransitionStageChanged, "090-ready-for-human-merge", EventReadyToMerge, true},
		{TransitionStageChanged, StalledStage, EventStalled, true},
		{TransitionStageChanged, "070-fixing", "", false},
		{TransitionStageChanged, "100-merge-queue", "", false},
		{TransitionStageChanged, "", "", false},
		{Transition("pr_comment"), "", "", false},
	}
	for _, tc := range cases {
		got, ok := EventFor(tc.transition, tc.stage)
		if ok != tc.ok || got != tc.want {
			t.Errorf("EventFor(%s, %q) = (%q, %v); want (%q, %v)", tc.transition, tc.stage, got, ok, tc.want, tc.ok)
		}
	}
}

func TestRenderBodyCarriesEveryFieldForItsEvent(t *testing.T) {
	stage := stageNotice()
	body := RenderBody(stage, []string{"ops", "@ana"})
	for _, want := range []string{
		"repo: acme/hive",
		"pr: #7",
		"author: bob (contributor clanker)",
		"stage: 070-fixing -> 071-needs-author",
		"for: @ops, @ana",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("stage body missing %q:\n%s", want, body)
		}
	}

	merged := Notice{
		Event: EventMerged, Repo: "acme/hive", Number: 9, Title: "Land it",
		URL: "https://example/pull/9", Author: "ana", AuthorKind: "human",
		MergedBy: "hive", MergePath: "queue",
	}
	body = RenderBody(merged, []string{"ops"})
	for _, want := range []string{
		"url: https://example/pull/9",
		"author: ana (person)",
		"merged by: hive",
		"merge path: queue",
		"for: @ops",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("merge body missing %q:\n%s", want, body)
		}
	}
}

func TestRenderSummaryListsItemsAndOperators(t *testing.T) {
	items := []BurstItem{
		{Occurrence: "a", Line: "[hive] PR #1 merged", Users: []string{"ana"}},
		{Occurrence: "b", Line: "[hive] PR #2 merged", Users: []string{"bo"}},
	}
	body := SummaryBody(items)
	for _, want := range []string{"2 PR notices", "[hive] PR #1 merged", "[hive] PR #2 merged", "for: @ana, @bo"} {
		if !strings.Contains(body, want) {
			t.Errorf("summary body missing %q:\n%s", want, body)
		}
	}
	if got := SummaryTitle(items); !strings.Contains(got, "2") {
		t.Errorf("summary title = %q; want the count", got)
	}
}

// TestAudienceHookChannelsRestrictDelivery: a notice carrying a hook's
// params.channels list reaches only those channel kinds; the operator's
// other channels are suppressed and audited, not silently skipped.
func TestAudienceHookChannelsRestrictDelivery(t *testing.T) {
	n := stageNotice()
	n.Channels = []string{ChannelNtfy}
	both := EventPref{Enabled: true, Channels: []ChannelRef{{Kind: ChannelNtfy}, {Kind: ChannelSlack, Name: "ops-room"}}}
	users := []UserPrefs{
		userPrefs("ops", []string{"acme/hive#7"}, map[string]EventPref{EventSentBack: both}),
		userPrefs("slack-only", []string{"acme/hive#7"}, map[string]EventPref{EventSentBack: slackPref()}),
	}
	got, suppressed := Audience(users, n, nil)
	if len(got) != 1 || got[0].User != "ops" || len(got[0].Channels) != 1 || got[0].Channels[0].Kind != ChannelNtfy {
		t.Fatalf("recipients = %+v; want ops on ntfy only", got)
	}
	if len(suppressed) != 2 {
		t.Fatalf("suppressed = %+v; want one row per slack channel turned away", suppressed)
	}
	for _, s := range suppressed {
		if s.Reason != ReasonChannelDisabled || s.Channel.Kind != ChannelSlack || !strings.Contains(s.Detail, "channels list") {
			t.Fatalf("suppressed row = %+v; want channel_disabled on slack naming the hook list", s)
		}
	}

	// An empty list is no restriction: the same operators keep every channel.
	n.Channels = nil
	got, suppressed = Audience(users, n, nil)
	if len(got) != 2 || len(suppressed) != 0 || len(got[0].Channels) != 2 {
		t.Fatalf("unrestricted: recipients = %+v suppressed = %+v; want both operators, every channel", got, suppressed)
	}
}

func TestNormalizeChannelKinds(t *testing.T) {
	got := normalizeChannelKinds([]string{" Ntfy", "slack", "", "ntfy"})
	if len(got) != 2 || got[0] != ChannelNtfy || got[1] != ChannelSlack {
		t.Fatalf("normalizeChannelKinds = %v; want [ntfy slack]", got)
	}
	if normalizeChannelKinds(nil) != nil {
		t.Fatal("nil in must stay nil, so an unrestricted notice stays unrestricted")
	}
}
