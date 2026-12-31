package dashboard

// The merge-hold half of the PR-band classification, split out of bands.go
// so both files stay inside the file-size ratchet: the private copy of the
// owner's merge-hold spellings and the substring detector that consumes it
// (hivecommons/hive#29240).

import (
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// holdLabelSpellings is a private copy of the owner's merge-hold set so
// a test that mutates stagelabels.MergeHoldLabels cannot leak into band
// classification; it is never re-spelled here (hivecommons/hive#29240).
var holdLabelSpellings = slices.Clone(stagelabels.MergeHoldLabels)

func holdLabels(labels []string, hiveID string) []string {
	canonical := strings.ToLower(github.CanonicalHiveHoldLabel(hiveID))
	out := make([]string, 0)
	for _, label := range labels {
		lower := strings.ToLower(label)
		// A `hive-pause/` label holds only the hive it names. Any other one is
		// a stale foreign hold whose hive is gone and can never lift it, so it
		// must not read as a hold here either — and it must not fall through
		// to the substring rule, where a hosted id's "placeHOLDer" reads as a
		// generic `hold` (hivecommons/hive#25178 family; rows 18524, 20809, 21298, 24964).
		if strings.HasPrefix(lower, github.HiveHoldLabelPrefix) {
			if lower == canonical {
				out = append(out, label)
			}
			continue
		}
		if stagelabels.IsDoNotMerge(lower) || containsAnyHoldLabel(lower, holdLabelSpellings) || github.IsHiveGateLabel(label) {
			out = append(out, label)
		}
	}
	return out
}

func containsAnyHoldLabel(s string, needles []string) bool {
	for _, needle := range needles {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}
