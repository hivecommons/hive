package crux

// AgyOrchestratorPair is the planner and executor (each with its effort)
// saved in an agent's agy settings. agy's Orchestrator ids run two models in
// one conversation, and the pair is not on the command line: it is chosen
// with /model and saved under ~/.gemini/antigravity-cli/
// (hivecommons/hive#23583). A field is "" when the settings do not hold it;
// the caller decides how to record that.
type AgyOrchestratorPair struct {
	PlannerModel   string
	PlannerEffort  string
	ExecutorModel  string
	ExecutorEffort string
}
