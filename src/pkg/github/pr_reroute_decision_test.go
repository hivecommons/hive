package github

import "testing"

// `/hive decision reroute [@login]` is the GitHub answer to the reroute
// question on a fork PR the hive cannot adopt (hivecommons/hive#23077).
func TestRerouteDecision(t *testing.T) {
	for _, tc := range []struct {
		text    string
		to      string
		reroute bool
	}{
		{"reroute", "", true},
		{"Reroute.", "", true},
		{"reroute @octo", "octo", true},
		{"reroute to @octo", "octo", true},
		{"reroute octo", "octo", true},
		{"reroute any", "", true},
		{"reroute @octo please", "octo", true},
		{"approve", "", false},
		{"please reroute", "", false},
		{"", "", false},
	} {
		to, ok := rerouteDecision(unparkCommand{Kind: unparkCommandDecision, Text: tc.text})
		if ok != tc.reroute || to != tc.to {
			t.Errorf("%q: got (%q, %t), want (%q, %t)", tc.text, to, ok, tc.to, tc.reroute)
		}
	}
	if _, ok := rerouteDecision(unparkCommand{Kind: unparkCommandApprove, Text: "reroute"}); ok {
		t.Error("a non-decision command read as a reroute")
	}
}
