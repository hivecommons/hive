package automerge

import (
	"fmt"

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
)

// stackedSkipReason refuses a PR the merge lanes must not merge on its own:
// one an open stack PR carries (the stack lands it), and a GitHub native
// stack layer above the lowest open layer (GitHub merges a stack bottom-up;
// the hive merges only the lowest open layer, after which GitHub re-targets
// the next one). Merged layers do not count.
// "" when neither applies.
func (c *Engine) stackedSkipReason(owner, repo string, pr *gh.PullRequest) string {
	if c == nil || pr == nil {
		return ""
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
