package main

import "github.com/hivecommons/hive/pkg/github/automerge"

func (b *boot) basePreparationReader() func(string, string) (automerge.BasePreparationSnapshot, error) {
	reader := b.automergeVisibilityReader()
	return reader.BasePreparationSnapshot
}

// mergeTrainStackReader lists the durable merge-train stack ledgers for the
// Activity Monitor (hivecommons/hive#26342). It shares the sweep engines'
// preparation store, so it reads the very ledgers the lanes write.
func (b *boot) mergeTrainStackReader() func() ([]automerge.MergeTrainStackLedger, error) {
	reader := b.automergeVisibilityReader()
	return reader.MergeTrainStackLedgers
}

func (b *boot) automergeVisibilityReader() *automerge.Engine {
	return automerge.New(nil, automerge.Options{
		RequireCurrentBase: func(repo string) bool {
			return b.cfg != nil && b.cfg.AutoMerge.RequireCurrentBaseFor(repo)
		},
		StageLabelPolicy: stageLabelPolicyFunc(b.cfg),
	})
}
