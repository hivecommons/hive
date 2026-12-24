package automerge

import hgithub "github.com/hivecommons/hive/pkg/github"

// humanHeldChecks names the held checks the human route skips
// (hgithub.HeldPolicyChecks): read as a CI failure, the label's own 085 park
// became 070 check-failing (hivecommons/hive#26180, #26328).
func humanHeldChecks(labels, red []string) []string {
	return hgithub.HeldPolicyChecks(labels, red)
}
