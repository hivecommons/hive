package policies

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The farm tells its scanner to push only to pull requests its own login
// opened. Taking anybody else's cost a turn that could only end as
// not_writable, and that report parks the pull request for every worker.
func TestFarmScannerLeavesPullRequestsItMayNotPush(t *testing.T) {
	const lane = `{"items":[
	{"repo":"acme/widget","number":1,"title":"an issue","source":"issue_lane","author":"alice"},
	{"repo":"acme/widget","number":2,"title":"own","source":"rework_author_owned","head_sha":"a2","author":"Farm-Login"},
	{"repo":"acme/widget","number":3,"title":"another owner","source":"rework_author_owned","head_sha":"a3","author":"alice"},
	{"repo":"acme/widget","number":4,"title":"another owner, red","source":"fix_ci","head_sha":"a4","author":"alice"},
	{"repo":"acme/widget","number":5,"title":"the hive opened it","source":"rework_author_owned","head_sha":"a5","author":"hive-app[bot]","hive_authored":true},
	{"repo":"acme/widget","number":6,"title":"no author on the row","source":"fix_ci","head_sha":"a6"}
]}`
	const script = `set -euo pipefail
source "$1/lib/lane-claims.sh"
eval "$(sed -n "/^reviewable_rows() {/,/^}/p" "$1/reviewer-farm.sh")"
ROLE=scanner REPOS="" SELF_LOGIN="$2" SELF_IS_OWNER=true
printf "%s" "$3" | reviewable_rows | cut -d "$(printf "\037")" -f 2 | paste -sd, -`
	bin := filepath.Join("..", "..", "..", "bin")
	for _, tc := range []struct{ name, login, want string }{
		{"known login", "farm-login", "1,2,6"},
		{"a hive that does not name the login", "", "1,2,3,4,5,6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := exec.Command("bash", "-c", script, "bash", bin, tc.login, lane).CombinedOutput()
			if err != nil {
				t.Fatalf("reviewable_rows: %v\n%s", err, out)
			}
			if got := strings.TrimSpace(string(out)); got != tc.want {
				t.Fatalf("the farm would take rows %s, want %s", got, tc.want)
			}
		})
	}
}
