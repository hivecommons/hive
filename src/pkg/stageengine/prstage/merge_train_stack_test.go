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
