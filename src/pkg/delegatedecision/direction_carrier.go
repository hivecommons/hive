package delegatedecision

import "github.com/hivecommons/hive/pkg/authorkind"

// DirectionCarrier reports a PR an agent can take a direction on: one the
// hive authored or adopted, or one labelled author/hive or author/clanker,
// which the dashboard's RecordOperatorPullRequestDecision accepts.
func DirectionCarrier(in Input, authorLabels authorkind.Names) bool {
	kind := authorkind.FromLabels(in.Labels, authorLabels)
	return in.HiveAuthored || in.AdoptedByHive || kind == authorkind.Hive || kind == authorkind.Clanker
}
