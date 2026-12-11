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

// stackRetargetTransport is the optional hook that knows which layers the
// hive re-targeted after the layer below closed unmerged and that have not
// been green on the new base yet (hgithub.Client.StackRetargetPending,
// hivecommons/hive#22847).
type stackRetargetTransport interface {
	StackRetargetPending(repo string, number int) (hgithub.StackRetarget, bool)
}

// Skip reasons of the stacked-PR gate.
const (
	stackCarriedSkipReason     = "carried"
	nativeStackLayerSkipReason = "native-stack-layer"
	stackRetargetSkipReason    = "stack-retargeted-awaiting-ci"
)

// stackedSkipReason refuses a PR the merge lanes must not merge on its own:
// one an open stack PR carries (the stack lands it), and a GitHub native
// stack layer above the lowest open layer (GitHub merges a stack bottom-up;
// the hive merges only the lowest open layer, after which GitHub re-targets
// the next one). Merged layers do not count. A layer the hive re-targeted to
// the stack's base after the layer below closed unmerged is refused until its
// checks are green on the new base: a green result from the old base does
// not count.
// "" when none applies.
func (c *Engine) stackedSkipReason(owner, repo string, pr *gh.PullRequest) string {
	if c == nil || pr == nil {
		return ""
	}
	full := owner + "/" + repo
	if rt, ok := c.transport.(stackRetargetTransport); ok && rt != nil {
		if r, pending := rt.StackRetargetPending(full, pr.GetNumber()); pending {
			if r.ClosedLayer > 0 {
				return fmt.Sprintf("%s-from-#%d", stackRetargetSkipReason, r.ClosedLayer)
			}
			return stackRetargetSkipReason
		}
	}
	// The label is the wait's durable half: it refuses the layer even when
	// this process does not remember the re-target (a restart).
	for _, l := range pr.Labels {
		if strings.EqualFold(l.GetName(), hgithub.StackRetargetLabel) {
			return stackRetargetSkipReason
		}
	}
	t, ok := c.transport.(stackedPRTransport)
	if !ok || t == nil {
		return ""
	}
	if cp, carried := t.CarriedIn(full, pr.GetNumber(), pr.GetHead().GetSHA()); carried {
		return fmt.Sprintf("%s-in-#%d", stackCarriedSkipReason, cp.Stack)
	}
	if e, native := t.NativeStackEntry(full, pr.GetNumber()); native && e.OpenPosition > 1 {
		return fmt.Sprintf("%s-%d-of-%d", nativeStackLayerSkipReason, e.OpenPosition, e.OpenSize)
	}
	return ""
}
