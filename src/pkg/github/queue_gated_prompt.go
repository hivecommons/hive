package github

import (
	"strings"
	"sync/atomic"
)

// Queue-gated base prompt text (hivecommons/hive#22647, part of #22639).
//
// On a base gated by GitHub's merge queue, the queue tests every PR against
// the current base before it lands, so a PR that is only BEHIND gains
// nothing from a new base-sync head: the extra head just re-runs every
// pull_request workflow. The fix-pr prompt and the FIX-BEFORE-NEW kick block
// therefore tell the agent not to merge or rebase the base on such bases,
// and only on such bases.
//
// Whether a base is queue-gated is answered by one process-wide check that
// cmd/hive installs (SetQueueGatedBaseCheck): today the sweeps' merge-queue
// base memory, and the proactive probe of hivecommons/hive#22645 once it
// lands. With no check installed every base reads as not gated, so the text
// never appears.

// queueGatedBaseCheck is the installed check; nil means none.
var queueGatedBaseCheck atomic.Pointer[func(repo, base string) bool]

// SetQueueGatedBaseCheck installs the check QueueGatedBase consults and
// returns a func that restores the previous one (for tests). A nil fn
// uninstalls it.
func SetQueueGatedBaseCheck(fn func(repo, base string) bool) (restore func()) {
	var next *func(repo, base string) bool
	if fn != nil {
		next = &fn
	}
	prev := queueGatedBaseCheck.Swap(next)
	return func() { queueGatedBaseCheck.Store(prev) }
}

// QueueGatedBaseCheckInstalled reports whether a check is installed, so a
// caller can skip reading a PR's base when no answer could change the text.
func QueueGatedBaseCheckInstalled() bool {
	return queueGatedBaseCheck.Load() != nil
}

// QueueGatedBase reports whether base of repo ("owner/name") is gated by a
// merge queue. False for an empty base or when no check is installed.
func QueueGatedBase(repo, base string) bool {
	repo, base = strings.TrimSpace(repo), strings.TrimSpace(base)
	if repo == "" || base == "" {
		return false
	}
	fn := queueGatedBaseCheck.Load()
	if fn == nil || *fn == nil {
		return false
	}
	return (*fn)(repo, base)
}

// QueueGatedBaseSyncNote is the instruction the fix-pr prompt and the
// FIX-BEFORE-NEW kick block carry for a PR whose base is queue-gated. It
// names the base so a PR on a release branch is not told about main.
func QueueGatedBaseSyncNote(base string) string {
	branch := strings.TrimSpace(base)
	if branch == "" {
		branch = "the base branch"
	}
	return "the merge queue re-tests against " + branch + "; do not merge or rebase " + branch +
		" unless the PR conflicts or the failure is already fixed on " + branch
}
