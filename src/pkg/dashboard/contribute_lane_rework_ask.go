package dashboard

// laneReworkAsk names what a worker must repair on the row's current head.
func laneReworkAsk(it StageTrackerItem) string { return "" }

// laneReworkReasonIsWait reports a recorded stage reason that names a wait.
func laneReworkReasonIsWait(reason string) bool { return false }
