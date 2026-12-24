package tokens

import (
	"errors"
	"testing"
)

type fakeDiffSource struct {
	name string
	agg  *AggregateSummary
	err  error
}

func (f fakeDiffSource) Name() string                     { return f.name }
func (f fakeDiffSource) Scan() (*AggregateSummary, error) { return f.agg, f.err }

func diffTestAgg(rows ...SessionSummary) *AggregateSummary {
	agg := &AggregateSummary{ByAgent: map[string]int64{}, ByModel: map[string]int64{}, ByAgentDetail: map[string]*AgentModelBucket{}, ByModelDetail: map[string]*AgentModelBucket{}}
	MergeAggregates(agg, &AggregateSummary{Sessions: rows})
	return agg
}

func TestSourceDiffReportsDeltasWithoutChangingTotals(t *testing.T) {
	c := NewCollector(t.TempDir(), nil)
	current := diffTestAgg(
		SessionSummary{SessionID: "a", Agent: "scanner", Model: "m1", InputTokens: 10, OutputTokens: 5, TotalTokens: 15, Backend: BackendClaude},
		SessionSummary{SessionID: "b", Agent: "ci", Model: "m1", InputTokens: 1, TotalTokens: 1, Backend: BackendCopilot},
	)
	before := current.TotalTokens
	c.diff.settings = SourceDiffSettings{Mode: "hybrid", Version: "20.0.20", Backends: []string{"claude", "copilot"}}
	c.diff.sources = map[string]Source{
		"claude":  fakeDiffSource{name: "claude", agg: diffTestAgg(SessionSummary{SessionID: "a", Agent: "scanner", Model: "m1", InputTokens: 12, OutputTokens: 5, TotalTokens: 17, Backend: BackendClaude})},
		"copilot": fakeDiffSource{name: "copilot", err: errors.New("boom")},
	}
	c.runSourceDiff(currentByBackend(current))

	rep := c.Diagnostics().SourceDiff
	if rep == nil || !rep.ReportOnly || rep.Mode != "hybrid" || rep.CCUsageVersion != "20.0.20" || len(rep.CoveredBackends) != 2 {
		t.Fatalf("report header = %+v", rep)
	}
	if len(rep.Backends) != 2 || rep.Backends[0].Backend != "claude" {
		t.Fatalf("backends = %+v", rep.Backends)
	}
	cl := rep.Backends[0]
	if cl.Current.Total != 15 || cl.CCUsage.Total != 17 || cl.DeltaTotal != 2 {
		t.Errorf("claude totals = %+v", cl)
	}
	if len(cl.ByAgent) != 1 || cl.ByAgent[0].Key != "scanner" || cl.ByAgent[0].Delta != 2 {
		t.Errorf("by agent = %+v", cl.ByAgent)
	}
	co := rep.Backends[1]
	if co.Error != "boom" || co.Current.Total != 1 || co.CCUsage.Total != 0 {
		t.Errorf("copilot failure = %+v", co)
	}
	if current.TotalTokens != before {
		t.Errorf("current totals changed: %d -> %d", before, current.TotalTokens)
	}
}

func TestSetSourceDiffOffForModeCurrent(t *testing.T) {
	c := NewCollector(t.TempDir(), nil)
	if err := c.SetSourceDiff(SourceDiffSettings{Mode: "current", ParallelDiff: []string{"claude"}}); err != nil {
		t.Fatal(err)
	}
	c.maybeRunSourceDiff(diffTestAgg())
	if c.SourceDiff() != nil || c.diff.running {
		t.Error("mode current must not run the parallel run")
	}
	if err := c.SetSourceDiff(SourceDiffSettings{Mode: "hybrid", Path: "relative", Version: "1", ParallelDiff: []string{"claude"}}); err == nil {
		t.Error("relative binary path must be refused")
	}
}

func TestDiffEntriesOrdersByAbsoluteDelta(t *testing.T) {
	got := diffEntries(map[string]int64{"a": 10, "b": 5, "same": 3}, map[string]int64{"a": 11, "b": 0, "c": 7, "same": 3})
	if len(got) != 3 || got[0].Key != "c" || got[1].Key != "b" || got[2].Key != "a" {
		t.Fatalf("entries = %+v", got)
	}
}
