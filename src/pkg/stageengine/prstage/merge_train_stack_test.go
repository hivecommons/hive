package prstage

import (
	"reflect"
	"testing"
)

func TestMergeTrainStackReasonRoundTrip(t *testing.T) {
	for want, s := range map[string]MergeTrainStack{
		"base-refresh:stack:testing:3/3:101+102:":            {State: "testing", Position: 3, Of: 3, OnTopOf: []int{101, 102}},
		"base-refresh:stack:no-proof:1/2::lint: go (1/2)":    {State: "no-proof", Position: 1, Of: 2, Check: "lint: go (1/2)"},
		"base-refresh:stack:waiting:0/3::":                   {State: "waiting", Of: 3},
		"base-refresh:stack:refused:0/0::ref-not-proven":     {State: "refused", Check: "ref-not-proven"},
		"base-refresh:stack:conflict:0/1:7:does-not-combine": {State: "conflict", Of: 1, OnTopOf: []int{7}, Check: "does-not-combine"},
	} {
		if got := s.Reason(); got != want {
			t.Errorf("Reason() = %q, want %q", got, want)
		}
		if got, ok := ParseMergeTrainStack(want); !ok || !reflect.DeepEqual(got, s) {
			t.Errorf("Parse(%q) = %+v %v", want, got, ok)
		}
	}
	for _, bad := range []string{"", "base-refresh:preparing", "base-refresh:stack:testing", "base-refresh:stack:testing:x/3::", "base-refresh:stack:testing:1/3:a:"} {
		if got, ok := ParseMergeTrainStack(bad); ok {
			t.Errorf("Parse(%q) = %+v", bad, got)
		}
	}
}

func TestMergeTrainStackWords(t *testing.T) {
	for reason, want := range map[string]string{
		"base-refresh:stack:testing:3/3:101+102:":     "merge train · position 3 of 3 · tested on top of #101, #102 · required checks running",
		"base-refresh:stack:proven:2/3:101:":          "merge train · position 2 of 3 · tested on top of #101 · required checks passed, merges when the ones ahead have merged",
		"base-refresh:stack:no-proof:1/1::build":      "merge train · position 1 of 1 · tested on the current base · no proof yet: required check build has not reported on its merge result",
		"base-refresh:stack:waiting:0/3::":            "merge train · ready, waiting for a place among the ones being tested",
		"base-refresh:stack:conflict:0/1:101:unclean": "merge train · tested on top of #101 · conflicts there; tried again when the base moves",
		"base-refresh:stack:stalled:0/2::":            "merge train · tested but did not merge in time; the ones behind it go first for now",
		"base-refresh:stack:refused:0/0::base-moved":  "merge train · tested again before it merges: base moved",
	} {
		s, ok := ParseMergeTrainStack(reason)
		if got := s.Words(); !ok || got != want {
			t.Errorf("%s\n got %q\nwant %q", reason, got, want)
		}
	}
	for _, bad := range []string{"base-refresh:stack:testing:1/x::"} {
		if _, ok := ParseMergeTrainStack(bad); ok {
			t.Errorf("parsed %q", bad)
		}
	}
}
