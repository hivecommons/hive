package github

import (
	"strings"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/config"
)

// SessionPublishLabelReserved reports whether label is one an Inception
// (spek) session's publish may not put on the issues the hive files for it
// (hivecommons/hive#23564). The session writes the labels, so they get the
// label relay's rule and more: a control label no agent may set
// (reservedLabelForAgents: hive/*, stage/*, merge-method/*, the merge, gate
// and human-decision labels), a hold label (HoldLabels and the per-hive
// hive-pause/ label), and a provenance label (origin/*, agent/*, author/*),
// which the filing itself sets. autoMergeLabel is governor.labels.auto_merge
// ("" keeps the default).
func SessionPublishLabelReserved(label, autoMergeLabel string) bool {
	lower := strings.ToLower(strings.TrimSpace(label))
	if lower == "" {
		return false
	}
	return reservedLabelForAgents(lower, autoMergeLabel) ||
		HasHoldLabel([]string{lower}) ||
		strings.HasPrefix(lower, HiveHoldLabelPrefix) ||
		IsOriginLabel(lower) ||
		config.IsAgentLaneLabel(lower) ||
		strings.HasPrefix(lower, authorkind.Prefix)
}
