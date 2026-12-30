package delegatedecision

import "github.com/hivecommons/hive/pkg/authorkind"

// DirectionCarrier reports a PR the dashboard's
// RecordOperatorPullRequestDecision accepts a direction on: one the hive
// authored, one labelled author/hive or author/clanker, or one opened by a
// login that runs a registered relay whose contributor profile has proved
// it owns that login (VerifiedRelayAuthor) — the same set the endpoint's
// prOpenedByClanker admits, so a dialog that greys Send back refuses no PR
// the endpoint takes. An author/human stamp outranks the registry.
// Adoption alone does not count; that call refuses an adopted PR with
// none of these.
func DirectionCarrier(in Input, authorLabels authorkind.Names) bool {
	kind := authorkind.FromLabels(in.Labels, authorLabels)
	return in.HiveAuthored || kind == authorkind.Hive || kind == authorkind.Clanker ||
		kind == authorkind.Unknown && in.VerifiedRelayAuthor
}
