package dashboard

// fixPRBaseMergeRule closes every fix-pr instruction (hivecommons/hive#28198):
// workers pushed merges of the base into pull requests with no conflict, and
// each one was a new head and a full CI run. The merge lanes update a branch
// when its merge needs that. A conflict, a check the base already fixed and an
// explicit ask in the task still call for the base; the first two are the rule
// github.QueueGatedBaseSyncNote gives for a merge-queue repository.
const fixPRBaseMergeRule = "\nBase branch: do NOT merge or rebase onto the base only because the PR is behind it. Every such push is a full CI run, and the hive updates the branch itself when a merge needs it. " +
	"Bring the base in only when: (1) the PR conflicts with it (GitHub reports `mergeable_state` `dirty`), and then resolve the conflicts; " +
	"(2) a failing check on the PR is already fixed on the base; or (3) a line of this task about this PR asks for it.\n"
