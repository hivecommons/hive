package stallfallback

import (
	"strings"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// PersonReasons lists the reason classes recorded on head whose next fallback
// is to ask a person. They are the ones an adjudicator's de-escalation of that
// head answers (hivecommons/hive#26540).
//
// Two kinds are left out. A reason whose next step is still Adopt or Reroute
// is work the hive has yet to try. A reason the table reserves for a person
// (NeverAuto: the sentinel rows) is not an adjudicator's to settle.
func PersonReasons(rec stagelabels.Record, head string) []string {
	head = strings.TrimSpace(head)
	var out []string
	seen := map[string]bool{}
	add := func(reason string) {
		class := strings.TrimSpace(stagelabels.ReasonClass(reason))
		if class == "" || seen[class] {
			return
		}
		seen[class] = true
		rule := RuleFor(class)
		if rule.NeverAuto && rule.Reason != "" {
			return
		}
		if rule.Action != NeedsHuman {
			if _, applied := rec.StallFallbackFor(class, head); !applied {
				return
			}
		}
		out = append(out, class)
	}
	for _, hop := range rec.History {
		if h := strings.TrimSpace(hop.Head); h == "" || h == head {
			add(hop.Reason)
		}
	}
	add(rec.Reason)
	return out
}
