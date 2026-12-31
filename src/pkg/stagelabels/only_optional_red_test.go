package stagelabels

import (
	"slices"
	"testing"
)

// The one ruling on "only checks the base does not require are red", shared by
// the workflow-fence approval and the hand-off of a bot's pull request. A base
// that requires no check by name has no optional red either (#29211).
func TestOnlyOptionalRed(t *testing.T) {
	required := map[string]bool{"test": true}
	for _, tc := range []struct {
		name     string
		evidence Evidence
		required map[string]bool
		want     []string
	}{
		{"an optional check is red", Evidence{Checks: CheckSummary{Known: true, Red: []string{" e2e "}}}, required, []string{"e2e"}},
		{"a required check is red too", Evidence{Checks: CheckSummary{Known: true, Red: []string{"e2e", "test"}}}, required, nil},
		{"the required set could not be read", Evidence{Checks: CheckSummary{Known: true, Red: []string{"e2e"}}}, nil, nil},
		{"nothing is required by name", Evidence{Checks: CheckSummary{Known: true, Red: []string{"e2e"}}}, map[string]bool{}, nil},
		{"the checks could not be read", Evidence{Checks: CheckSummary{Red: []string{"e2e"}}}, required, nil},
		{"nothing is red", Evidence{Checks: CheckSummary{Known: true}}, required, nil},
		{"a fork guard and a held check are not the author's", Evidence{ForkGuard: []string{"test"}, HeldChecks: []string{"policy"}, Checks: CheckSummary{Known: true, Red: []string{"test", "policy"}}}, required, nil},
		{"a fork guard beside an optional check", Evidence{ForkGuard: []string{"test"}, Checks: CheckSummary{Known: true, Red: []string{"test", "e2e"}}}, required, []string{"e2e"}},
	} {
		got, ok := tc.evidence.OnlyOptionalRed(tc.required)
		if ok != (tc.want != nil) || !slices.Equal(got, tc.want) {
			t.Errorf("%s: OnlyOptionalRed = %q, %v; want %q", tc.name, got, ok, tc.want)
		}
	}
}
