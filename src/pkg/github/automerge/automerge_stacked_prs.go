package automerge

import (
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// stackedPRTransport is the optional transport hook that knows which PRs a
// stack PR carries and where a PR sits in a GitHub native stack
// (hgithub.Client.CarriedIn / NativeStackEntry, hivecommons/hive#22615).
// A transport without it (tests, other forges) sees no stacks.
type stackedPRTransport interface {
	CarriedIn(repo string, number int, headSHA string) (hgithub.CarriedPR, bool)
	NativeStackEntry(repo string, number int) (hgithub.NativeStackEntry, bool)
}

// Skip reasons of the stacked-PR gate.
const (
	stackCarriedSkipReason     = "carried"
	nativeStackLayerSkipReason = "native-stack-layer"
	// stackRetargetedSkipReason refuses a layer the hive re-targeted after
	// the layer below it closed unmerged, until CI is green at the new base
	// (hgithub.StackRetargetedLabel, hivecommons/hive#22847).
	stackRetargetedSkipReason = "stack-retargeted"
)

// stackedSkipReason refuses a PR the merge lanes must not merge on its own:
// one an open stack PR carries (the stack lands it), and a GitHub native
// stack layer above the lowest open layer (GitHub merges a stack bottom-up;
// the hive merges only the lowest open layer, after which GitHub re-targets
// the next one). Merged layers do not count. A layer the hive re-targeted
// after the layer below closed unmerged is refused while it carries
// hgithub.StackRetargetedLabel: the label comes off only once every check
// has run again at the new base and passed, so an old-base green never
// merges it. "" when none applies.
func (c *Engine) stackedSkipReason(owner, repo string, pr *gh.PullRequest) string {
	if c == nil || pr == nil {
		return ""
	}
	// A member of an open train pull request waits for it to land
	// (hivecommons/hive#26761), whatever head containment says yet.
	if reason := c.trainPRHoldReason(owner, repo, pr.GetNumber(), pr.GetHead().GetSHA()); reason != "" {
		return reason
	}
	for _, l := range pr.Labels {
		if strings.EqualFold(l.GetName(), hgithub.StackRetargetedLabel) {
			return stackRetargetedSkipReason
		}
	}
	t, ok := c.transport.(stackedPRTransport)
	if !ok || t == nil {
		return ""
	}
	full := owner + "/" + repo
	if cp, carried := t.CarriedIn(full, pr.GetNumber(), pr.GetHead().GetSHA()); carried {
		return fmt.Sprintf("%s-in-#%d", stackCarriedSkipReason, cp.Stack)
	}
	if e, native := t.NativeStackEntry(full, pr.GetNumber()); native && e.OpenPosition > 1 {
		return fmt.Sprintf("%s-%d-of-%d", nativeStackLayerSkipReason, e.OpenPosition, e.OpenSize)
	}
	return ""
}
