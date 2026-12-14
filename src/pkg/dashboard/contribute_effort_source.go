package dashboard

import "strings"

// Reasoning-effort provenance (hivecommons/hive#22390, hub child #22397):
// where a relay's reported reasoning_effort came from. The relay sends the
// optional reasoning_effort_source field beside reasoning_effort on
// auth_response and task_progress; the hub stores it on the live contributor
// record, the profile and each per-run record, and never infers it: an absent
// or unrecognized value is unknown, and a legacy "default" effort with no
// source stays legacy/unknown rather than reading as an observed value.
const (
	// effortSourceExplicitOverride: the operator's AGENT_REASONING_EFFORT.
	effortSourceExplicitOverride = "explicit_override"
	// effortSourceObserved: the CLI's own session records (transcript
	// effort fields, usage records, rollout turn contexts, thinking-level
	// changes).
	effortSourceObserved = "observed"
	// effortSourceInferredDefault: a default read from a config the CLI
	// itself reads (codex config.toml, omp config.yml).
	effortSourceInferredDefault = "inferred_default"
	// effortSourceUnknown: the relay could not safely determine a value, or
	// predates the field. Also the stored value for anything unrecognized.
	effortSourceUnknown = "unknown"
	// effortSourceLegacyDefault is the DISPLAY label for a legacy record:
	// the "default" placeholder effort a pre-provenance relay reported, with
	// no source. It is never a stored provenance value; it is what fleet,
	// run-history and model-stat views show so such a row is never read as
	// an observed effort (#22390 child #22398).
	effortSourceLegacyDefault = "default-legacy"
	// effortLegacyDefaultEffort is the effort placeholder older relays
	// report when nothing is known (#21723).
	effortLegacyDefaultEffort = "default"
)

// normalizeReasoningEffortSource maps a relay-reported provenance onto the
// closed vocabulary above. Anything absent or unrecognized is unknown: the
// hub never guesses provenance (#22397).
func normalizeReasoningEffortSource(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case effortSourceExplicitOverride:
		return effortSourceExplicitOverride
	case effortSourceObserved:
		return effortSourceObserved
	case effortSourceInferredDefault:
		return effortSourceInferredDefault
	}
	return effortSourceUnknown
}

// sanitizeReasoningEffortSource normalizes AND bounds a relay-reported
// provenance the way every other capability field is bounded
// (sanitizeCapabilityField), so client text can neither spill past its field
// nor smuggle a value outside the vocabulary.
func sanitizeReasoningEffortSource(v string) string {
	return sanitizeCapabilityField(normalizeReasoningEffortSource(v))
}

// effortSourceLabel renders a stored provenance plus its effort value for the
// fleet, activity and run-history views: "high · observed", or
// "default-legacy" for the legacy placeholder with no source. Values outside
// the vocabulary fall back to unknown, and a non-legacy unknown with no effort
// renders just the source so an empty effort never shows a bare separator.
func effortSourceLabel(effort, source string) string {
	effort = strings.TrimSpace(effort)
	source = normalizeReasoningEffortSource(source)
	if effort == "" {
		if source == effortSourceUnknown {
			return ""
		}
		return source
	}
	if isLegacyDefaultEffort(effort, source) {
		return effortSourceLegacyDefault
	}
	return effort + " · " + source
}

// isLegacyDefaultEffort reports whether an effort/source pair is the legacy
// placeholder: the "default" effort a pre-provenance relay reported, with no
// source. Such a record is never displayed as an observed value (#22398).
func isLegacyDefaultEffort(effort, source string) bool {
	return strings.EqualFold(strings.TrimSpace(effort), effortLegacyDefaultEffort) &&
		normalizeReasoningEffortSource(source) == effortSourceUnknown
}

// --- Effort-provenance filter on the model statistics (#22398) -------------
//
// The per-effort split of /api/governor/pr-models ranks (model, effort) pairs
// on run records. A MEASURED ranking counts only runs whose effort provenance
// is observed or explicit_override; inferred records are kept apart, and an
// optional combined view adds them back with the rows marked. The ?effort_source=
// query parameter selects the view.

const (
	// effortSourceFilterMeasured: observed and explicit_override only. The
	// default, so an inferred or legacy record never silently contaminates a
	// measured effort ranking.
	effortSourceFilterMeasured = "measured"
	// effortSourceFilterAll: the combined view. Every run counts; rows that
	// include inferred or unknown-provenance runs carry their counts so the
	// table can mark them.
	effortSourceFilterAll = "all"
)

// normalizeEffortSourceFilter canonicalises ?effort_source= for the
// model-stat endpoints: "measured" (the default), "all", or one stored
// provenance value (observed, explicit_override, inferred_default, unknown).
func normalizeEffortSourceFilter(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	switch v {
	case effortSourceFilterMeasured, effortSourceFilterAll:
		return v
	}
	if v == normalizeReasoningEffortSource(v) {
		return v
	}
	return effortSourceFilterMeasured
}

// effortSourceOfClass reports the stored provenance a run record carries:
// the normalized effort_source, unknown when the record predates the field.
func effortSourceOfClass(rec TaskRunRecord) string {
	return normalizeReasoningEffortSource(rec.EffortSource)
}

// runMatchesEffortSourceFilter reports whether rec's provenance is admitted
// by the resolved model-stat filter: measured keeps observed and
// explicit_override only; all keeps everything; anything else is an exact
// stored-provenance match.
func runMatchesEffortSourceFilter(rec TaskRunRecord, filter string) bool {
	switch filter = normalizeEffortSourceFilter(filter); filter {
	case effortSourceFilterAll:
		return true
	case effortSourceFilterMeasured:
		src := effortSourceOfClass(rec)
		return src == effortSourceObserved || src == effortSourceExplicitOverride
	default:
		return effortSourceOfClass(rec) == filter
	}
}

// filterRunsByEffortSource keeps only the run records the model-stat filter
// admits. The input is never mutated.
func filterRunsByEffortSource(runs []TaskRunRecord, filter string) []TaskRunRecord {
	filter = normalizeEffortSourceFilter(filter)
	out := make([]TaskRunRecord, 0, len(runs))
	for _, rec := range runs {
		if runMatchesEffortSourceFilter(rec, filter) {
			out = append(out, rec)
		}
	}
	return out
}
