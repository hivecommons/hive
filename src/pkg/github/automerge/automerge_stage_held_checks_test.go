package automerge

import (
	"slices"
	"testing"
)

// TestHumanHeldChecks pins the rule: native-queue-policy is a held check only
// while the PR wears needs-human.
func TestHumanHeldChecks(t *testing.T) {
	cases := []struct {
		name   string
		labels []string
		red    []string
		want   []string
	}{
		{"held, policy red (hivecommons/hive#26180)", []string{"size/M", "needs-human"}, []string{"native-queue-policy"}, []string{"native-queue-policy"}},
		{"held, policy and a real check red", []string{"needs-human"}, []string{"unit", "native-queue-policy"}, []string{"native-queue-policy"}},
		{"label case differs", []string{"Needs-Human"}, []string{"native-queue-policy"}, []string{"native-queue-policy"}},
		{"not held", []string{"size/M"}, []string{"native-queue-policy"}, nil},
		{"held, policy not red", []string{"needs-human"}, []string{"unit"}, nil},
		{"held, nothing red", []string{"needs-human"}, nil, nil},
	}
	for _, c := range cases {
		if got := humanHeldChecks(c.labels, c.red); !slices.Equal(got, c.want) {
			t.Fatalf("%s: humanHeldChecks = %v, want %v", c.name, got, c.want)
		}
	}
}
