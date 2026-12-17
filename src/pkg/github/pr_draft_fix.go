package github

import (
	"strconv"
	"strings"
	"sync"
)

// DraftFix is a branch another agent pushed with work for a PR it was then
// not allowed to open (the duplicate guard redirected it to that PR). The
// branch sits on the remote but nothing applies it, so the escalation comment
// and the redirect comment name it instead of letting it be forgotten
// (hivecommons/hive#24923).
type DraftFix struct {
	Branch string
}

var draftFixes = struct {
	sync.Mutex
	byPR map[string][]DraftFix
}{byPR: map[string][]DraftFix{}}

func draftFixKey(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

// RecordDraftFix remembers branch as a draft fix for repo (owner/name) PR
// number. It is in-process state: a hive restart forgets it, and the redirect
// comment on the PR still carries the branch name.
func RecordDraftFix(repo string, number int, branch string) {
	branch = strings.TrimSpace(branch)
	if branch == "" || number <= 0 {
		return
	}
	key := draftFixKey(repo, number)
	draftFixes.Lock()
	defer draftFixes.Unlock()
	for _, d := range draftFixes.byPR[key] {
		if d.Branch == branch {
			return
		}
	}
	draftFixes.byPR[key] = append(draftFixes.byPR[key], DraftFix{Branch: branch})
}

// DraftFixesFor returns the draft fix branches recorded for repo (owner/name)
// PR number, oldest first.
func DraftFixesFor(repo string, number int) []DraftFix {
	draftFixes.Lock()
	defer draftFixes.Unlock()
	return append([]DraftFix(nil), draftFixes.byPR[draftFixKey(repo, number)]...)
}
