package proxy

import (
	"strings"
	"testing"
)

// A lane's push to a merge train's branch is refused although the hive opened
// that pull request, and before any lookup (hivecommons/hive#28351).
func TestLanePushToATrainBranchIsRefused(t *testing.T) {
	hivePR := `[{"number":300,"user":{"login":"hive-app[bot]","type":"Bot"}}]`
	push := func(ref string) string {
		p, _, _ := personPRProxy(hivePR, nil)
		p.SetAppBotIdentityFunc(func() (int64, string) { return 1, "hive-app[bot]" })
		return runPersonPRCheck(t, p, testPushCommands(t, []string{oldOID + " " + newOID + " " + ref}))
	}
	if got := push("refs/heads/hive-train-pr/v6/10"); !strings.Contains(got, "merge train") {
		t.Fatalf("push to a train branch = %q, want it refused", got)
	}
	if got := push("refs/heads/fix/10"); got != "" {
		t.Fatalf("push to the hive's own fix branch = %q, want it allowed", got)
	}
	p, _, _ := personPRProxy(hivePR, nil)
	p.SetAppBotIdentityFunc(func() (int64, string) { return 1, "hive-app[bot]" })
	if got := p.personPRTargetRefusal("write", "refs/heads/hive-train-pr/v6/10", "o/r", pushHeadPR{Number: 300}); !strings.Contains(got, "merge train") {
		t.Fatalf("update-branch on a train = %q, want it refused", got)
	}
}

// trainBranchRefusalText is pinned exactly because pkg/github refuses the
// same branch with the same middle sentence (TrainPRBranchPushRefusal in
// train_pull_request.go) and cannot be imported here: each side's test holds
// its copy still, so a change on one side shows as a diff against the
// other's pin (hivecommons/hive#28351).
func TestTrainBranchRefusalTextAndPrefixArePinned(t *testing.T) {
	if trainPRBranchPrefix != "hive-train-pr/" {
		t.Errorf("trainPRBranchPrefix = %q, want the pkg/github copy's hive-train-pr/", trainPRBranchPrefix)
	}
	if got, want := trainBranchRefusalText("write", "refs/heads/hive-train-pr/v6/10"),
		`write refused: refs/heads/hive-train-pr/v6/10 is a merge train's own branch and only the merge engine writes it: a push there closes the train. Push the fix to the branch of the pull request that causes the failure`; got != want {
		t.Errorf("train refusal = %q, want %q", got, want)
	}
}
