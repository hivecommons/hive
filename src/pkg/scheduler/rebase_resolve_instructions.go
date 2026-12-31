package scheduler

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Kept apart from policy_overlays.go only to hold the Go file-size ratchet;
// the code is unchanged.

// rebaseResolveInstructions is the fixer's rebase-resolve task for a
// conflicting PR (hivecommons/hive#15103): rebase onto the base branch,
// resolve, force-with-lease to the PR's own branch, never open a new PR.
// attempt/max is the loop guard the fixer sees so it knows a second dirty
// head ends the hive's attempts.
func rebaseResolveInstructions(baseRef string, attempt, max int, trustedAuthor bool) string {
	base := strings.TrimSpace(baseRef)
	if base == "" {
		base = "the base branch"
	} else {
		base = "origin/" + base
	}
	if attempt < 1 {
		attempt = 1
	}
	if max < attempt {
		max = attempt
	}
	var b strings.Builder
	fmt.Fprintf(&b, "rebase-resolve (attempt %d/%d): `gh pr checkout`, `git rebase %s`, resolve every conflict keeping both sides' intent, re-run the build and tests, then `git push --force-with-lease` to the PR's OWN branch. Do not open a new PR; do not squash away the author's commits.", attempt, max, base)
	b.WriteString(" " + stagelabels.SessionNotesRebaseRule)
	if trustedAuthor {
		b.WriteString(" This is a trusted author's PR the hive carries on their behalf: replay their commits with their authorship and sign-off intact, and add no commit or Signed-off-by of your own.")
	}
	if attempt >= max {
		b.WriteString(" Last attempt: if the head is still conflicting after this push the hive stops and asks a person.")
	}
	return b.String()
}
