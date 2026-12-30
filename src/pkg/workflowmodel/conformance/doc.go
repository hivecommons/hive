// Package conformance holds the workflow engine to the workflows that run on
// it. It has no code of its own: its tests put every workflow this repository
// ships through the real store, binding, reconciler and label planner, from
// a filed issue to a merged pull request, and compare what happened with that
// workflow's transcript in testdata.
//
// The engine (pkg/stageengine, pkg/stagelabels, pkg/workflowmodel) is shared
// by every workflow, so a change made there for one of them can move all the
// others. When it does, the test of each workflow that moved fails and names
// it. A transcript changes only in a pull request that means to change that
// workflow:
//
//	HIVE_UPDATE_GOLDEN=1 go test ./pkg/workflowmodel/conformance/
//
// Merge lanes, review dispatch and the worker lanes do not read a workflow
// today, so they are outside this suite (src/docs/workflows/isolation.md).
package conformance
