package worksource

import (
	"slices"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// defaultLinearHoldLabels is a private copy of the owner's merge-hold set
// (stagelabels.MergeHoldLabels), so Linear and GitHub hold gating cannot
// drift and a test that mutates the owner's slice cannot leak into Linear
// tests (hivecommons/hive#29240).
var defaultLinearHoldLabels = slices.Clone(stagelabels.MergeHoldLabels)
