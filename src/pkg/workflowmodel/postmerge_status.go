package workflowmodel

// Post-merge status resolution (hivecommons/hive#28725).
//
// A merged pull request's pipeline.status is resolved from its post-merge
// columns: green when every column's evidence says the pipelines bound to
// it ran and succeeded over the merge commit; otherwise the first column
// in chain order that has not succeeded decides. The walk is pure and
// forge-neutral — every observer system (GitHub Actions runs, Tekton
// PipelineRuns) reports per column through the same range attribution
// core (AttributeRuns) and hands its verdicts here, so a model whose
// columns are read by two systems resolves exactly like one read by either.

// Post-merge status spellings: the values of the pipeline.status fact.
const (
	PostMergeGreen   = "green"
	PostMergeRed     = "red"
	PostMergeRunning = "running"
	PostMergeUnknown = "unknown"
)

// PostMergeColumnVerdict is one post-merge column's evidence about one
// merged pull request, in the shape every observer system reports after
// range attribution.
type PostMergeColumnVerdict struct {
	// Status is the column's attribution status: success, failed or
	// unknown.
	Status AttributionStatus
	// Running is set when the column is not settled and a run that covers
	// the merge commit is still queued or in progress.
	Running bool
	// Reason says why the column is not green, without the column prefix:
	// the attribution reason, the run that failed, or the run in flight.
	// Empty when Status is success.
	Reason string
}

// MergePostMergeColumnVerdicts combines what two observer systems read
// for one column. Success anywhere settles the column: a bound pipeline
// that ran and succeeded over the merge commit is the evidence the state
// waits for, whatever the other system says about its own runs. Short of
// that, a failure is kept over a run still in flight (red is evidence; a
// run going is not), and a run still in flight over nothing read.
func MergePostMergeColumnVerdicts(a, b PostMergeColumnVerdict) PostMergeColumnVerdict {
	switch {
	case a.Status == AttributionSuccess:
		return a
	case b.Status == AttributionSuccess:
		return b
	case a.Status == AttributionFailed:
		return a
	case b.Status == AttributionFailed:
		return b
	case a.Running:
		return a
	case b.Running:
		return b
	}
	if a.Reason == "" {
		return b
	}
	return a
}

// ResolvePostMergeStatus walks one merged pull request's post-merge
// columns in chain order and returns its pipeline.status with the column
// that decided it and why it is not green. A column missing from cols is
// unknown with no run observed; a chain with no column at all is green,
// because nothing was declared after merge.
func ResolvePostMergeStatus(chain []string, cols map[string]PostMergeColumnVerdict) (status, column, reason string) {
	for _, id := range chain {
		v, ok := cols[id]
		if !ok || v.Status == "" {
			v = PostMergeColumnVerdict{Status: AttributionUnknown, Reason: "no run observed"}
		}
		switch v.Status {
		case AttributionSuccess:
			continue
		case AttributionFailed:
			return PostMergeRed, id, id + ": " + v.Reason
		}
		if v.Running {
			return PostMergeRunning, id, id + ": " + v.Reason
		}
		r := v.Reason
		if r == "" {
			r = "no run observed"
		}
		return PostMergeUnknown, id, id + ": " + r
	}
	return PostMergeGreen, "", ""
}

// PostMergeStateIDs returns the model's post-merge state ids — the
// ingested states after the merge that bind at least one pipeline, in
// chain order. They are the columns a post-merge observation resolves.
// The pre-merge CI state is not one of them, and neither is a state that
// binds no pipeline: neither declares anything to read after merge.
func PostMergeStateIDs(m *Model) []string {
	if m == nil {
		return nil
	}
	var out []string
	for _, s := range m.Spec.States {
		if s.Origin != OriginIngested || s.ID == StateCI || len(s.Pipelines) == 0 {
			continue
		}
		out = append(out, s.ID)
	}
	return out
}
