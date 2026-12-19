package automerge

// forkRerouteReplyInstruction is how ForkRerouteQuestion tells a maintainer
// to reroute by comment. suppressedStageMove swaps it for
// forkRerouteDashboardInstruction when the write-back gate keeps the stage
// label off the PR, because the reply is read only on a labelled PR.
const forkRerouteReplyInstruction = "reply `/hive decision reroute` (any online contributor) or `/hive decision reroute @login` (a named one)."

const forkRerouteDashboardInstruction = "choose Reroute on this PR's dashboard row, or use the admin MCP operation `repository.item_decision` with `decision: reroute`. A `/hive decision reroute` reply is not read here, because the stage label it needs is not on this PR."
