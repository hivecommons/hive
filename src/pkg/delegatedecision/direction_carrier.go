package delegatedecision

import "github.com/hivecommons/hive/pkg/authorkind"

// DirectionCarrier reports a PR the dashboard's
// RecordOperatorPullRequestDecision accepts a direction on: one the hive
// authored, or one labelled author/hive or author/clanker. Adoption alone
// does not count; that call refuses an adopted PR with neither.
func DirectionCarrier(in Input, authorLabels authorkind.Names) bool {
	kind := authorkind.FromLabels(in.Labels, authorLabels)
	return in.HiveAuthored || kind == authorkind.Hive || kind == authorkind.Clanker
}
