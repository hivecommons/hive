package stagelabels

// AdoptedCommitRule tells a contributor's agent how to build on a commit the
// hive made (hivecommons/hive#27633). A pull request started from a hive
// candidate branch with authorship kept passes the DCO check, but its squash
// would land the bot-signed commit under the contributor's name, so the
// sign-off gate sent it back.
const AdoptedCommitRule = "If you start from a commit a hive or another bot made (a candidate branch, a closed hive PR), do not keep its authorship: " +
	"make it your own before you push, with 'git commit --amend --reset-author -s' on that commit, and change its bot 'Signed-off-by:' line to 'Co-authored-by:'. " +
	"Do this only to a bot's commits; a person's commit keeps its author and sign-off."
