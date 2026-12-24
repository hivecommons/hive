package github

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Finished parents the hive does not close itself (hivecommons/hive#26631).
//
// closeDecomposedParent leaves some parents alone although every child is
// closed. It used to say so only in the debug log, so the parent stayed open
// with nothing asked of anybody. It now notes the reason here, and the board
// asks the owner whether to close it.

// The reasons, as the board words them.
const (
	finishedParentOff       = "Closing finished parents is switched off for this repository."
	finishedParentFolded    = "Its children were meant to ship as one change, and not every one was closed by a merged pull request."
	finishedParentUndone    = "No child was closed as completed."
	finishedParentUnplanned = "Its plan names tasks that were never filed as child issues."
	finishedParentRefused   = "The hive tried to close it and could not."
)

type finishedParentWait struct {
	why string
	at  time.Time
}

var (
	finishedParentMu    sync.Mutex
	finishedParentWaits = map[string]finishedParentWait{}
)

func finishedParentKey(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

// noteFinishedParent records why a parent with every child closed stays open.
func noteFinishedParent(repo string, number int, why string) {
	finishedParentMu.Lock()
	defer finishedParentMu.Unlock()
	finishedParentWaits[finishedParentKey(repo, number)] = finishedParentWait{why: why, at: time.Now()}
}

func forgetFinishedParent(repo string, number int) {
	finishedParentMu.Lock()
	defer finishedParentMu.Unlock()
	delete(finishedParentWaits, finishedParentKey(repo, number))
}

func finishedParent(repo string, number int) (finishedParentWait, bool) {
	finishedParentMu.Lock()
	defer finishedParentMu.Unlock()
	w, ok := finishedParentWaits[finishedParentKey(repo, number)]
	return w, ok
}

// FinishedParentWaits reports why the hive leaves the parent repo#number
// ("owner/name") open although all of its children are closed. ok is false when
// the last stage pass did not find it in that state, or a person reopened it.
func FinishedParentWaits(repo string, number int) (why string, ok bool) {
	w, ok := finishedParent(repo, number)
	return w.why, ok
}

// finishedParentLabelReason words a label or policy exemption
// (parentAutoCloseExemptFor) for the board.
func finishedParentLabelReason(exempt string) string {
	if label, ok := strings.CutPrefix(exempt, "labelled "); ok {
		return "The hive does not close an issue labelled " + label + " by itself."
	}
	return finishedParentOff
}

// childClosers names the merged pull request that closed each child. all is
// false when one has none.
func (c *Client) childClosers(ctx context.Context, owner, name string, children []ChildRef) (closers map[ChildRef]int, all bool) {
	closers = map[ChildRef]int{}
	for _, ref := range children {
		childOwner, childName := owner, name
		if ref.Repo != "" {
			childOwner, childName = c.splitRepo(ref.Repo)
		}
		if closer, found := c.closedByPullRequestReference(ctx, childOwner, childName, ref.Number, 0); found {
			closers[ref] = closer.Number
		}
	}
	return closers, len(closers) == len(children)
}
