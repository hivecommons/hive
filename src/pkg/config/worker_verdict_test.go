package config

import "testing"

func TestWorkerVerdictMode(t *testing.T) {
	for in, want := range map[string]string{
		"":          WorkerVerdictLegacy,
		"legacy":    WorkerVerdictLegacy,
		"report":    WorkerVerdictReport,
		" Report ":  WorkerVerdictReport,
		"evaluate":  WorkerVerdictEvaluate,
		"EVALUATE":  WorkerVerdictEvaluate,
		"on":        WorkerVerdictLegacy,
		"evaluated": WorkerVerdictLegacy,
	} {
		if got := (DecisionsConfig{WorkerVerdict: in}).WorkerVerdictMode(); got != want {
			t.Errorf("WorkerVerdictMode(%q) = %q, want %q", in, got, want)
		}
	}
}
