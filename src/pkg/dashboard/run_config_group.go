package dashboard

import (
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/modelfamily"
)

// Read-time grouping of run configurations (hivecommons/hive#23154).
//
// A stored RunConfig and its ID are immutable: they record exactly what the
// relay said, and a later grouping rule must never rewrite them. Statistics
// instead project each record onto the row it is counted under. The
// projection has two parts:
//
//   - Model spelling. Executor, prewalk and advisor model ids that differ
//     only in letter case or in a dash between two digits name one model
//     ("claude-sonnet-5-5" and "claude-sonnet-5.5"). The projection folds
//     those, while keeping a provider-routing prefix ("anthropic/...") and a
//     ":tag" suffix (":128k") distinct: those name a different setup.
//   - Role reporting. Only the omp relay reports prewalk and advisor state.
//     A legacy view of any other backend that names no planner or advisor
//     carries the same information as a current record's "roles: not
//     reported", so it joins that record's row instead of splitting it.
//     Legacy omp rows stay separate: there, the missing roles are a real gap.

// backendReportsRoles reports whether backend's relay reports prewalk and
// advisor state. Only omp does today (see run_config.go's role-state note).
func backendReportsRoles(backend string) bool {
	return strings.EqualFold(strings.TrimSpace(backend), ompBackendID)
}

// foldModelSpelling folds the spelling differences that split one model into
// look-alike configurations: letter case, a dash between two all-digit
// version segments ("claude-sonnet-5-5" → "claude-sonnet-5.5"), a trailing
// full stop ("gpt-6.2-sol." → "gpt-6.2-sol") and a trailing quantization or
// file-format suffix ("ornith-1.5-35b-a3b-gguf-q6-k" →
// "ornith-1.5-35b-a3b"), mirroring modelfamily.Canonical's folds
// (hivecommons/hive#24041). It deliberately keeps a provider-routing prefix
// and a ":tag" suffix, because those are part of the configuration identity
// (runConfigID's contract).
func foldModelSpelling(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return ""
	}
	base, tag := m, ""
	if i := strings.Index(m, ":"); i >= 0 {
		base, tag = m[:i], m[i:]
	}
	base = strings.TrimRight(base, ".")
	// Spaces and underscores segment like dashes, as in canonicalID, so a
	// "q4_k_m" quant suffix folds with the "-q4-k-m" spelling.
	base = strings.NewReplacer(" ", "-", "_", "-").Replace(base)
	parts := strings.Split(base, "-")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		if n := len(out); n > 0 && allASCIIDigits(p) && allASCIIDigits(lastDotSegment(out[n-1])) {
			out[n-1] += "." + p
			continue
		}
		out = append(out, p)
	}
	return modelfamily.StripQuantSuffix(strings.Join(out, "-")) + tag
}

func allASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func lastDotSegment(s string) string {
	if i := strings.LastIndex(s, "."); i >= 0 {
		return s[i+1:]
	}
	return s
}

// groupedRunConfig is the read-time projection of rc onto the row it is
// counted under. It never changes what is stored: the record and its ID keep
// the spelling and role states the relay reported.
func groupedRunConfig(rc RunConfig) RunConfig {
	rc = rc.current()
	if rc.Legacy && !backendReportsRoles(rc.Backend) &&
		rc.Prewalk.State == runRoleStateUnknown && rc.Advisor.State == runRoleStateUnknown {
		// No planner, no advisor, and a relay that never reports either:
		// this legacy view says exactly what a current "roles: not
		// reported" record says, so it joins that row.
		rc.Version = runConfigVersion
		rc.Legacy = false
		rc.Prewalk.State = runRoleStateUnreported
		rc.Advisor.State = runRoleStateUnreported
		if rc.Usage.Planner == runRoleUnknown {
			rc.Usage.Planner = runRoleUnreported
		}
		if rc.Usage.Advisor == runRoleUnknown {
			rc.Usage.Advisor = runRoleUnreported
		}
	}
	rc.ExecutorModel = foldModelSpelling(rc.ExecutorModel)
	rc.OrchestratorPlanner = foldModelSpelling(rc.OrchestratorPlanner)
	rc.OrchestratorExecutor = foldModelSpelling(rc.OrchestratorExecutor)
	if rc.Prewalk.State == roleStateEnabled {
		rc.Prewalk.Model = foldModelSpelling(rc.Prewalk.Model)
	}
	if rc.Advisor.State == roleStateEnabled {
		rc.Advisor.Model = foldModelSpelling(rc.Advisor.Model)
	}
	return rc.finalize()
}

// Heading is the bold one-line name of a run configuration: the canonical
// executor model, its effort, and the CLI backend, e.g.
// "claude-sonnet-5.5 (medium) · claude". Every surface uses it so two
// configurations of one model cannot share a heading just because their
// names happen to fold to the same model. The effort is always explicit
// (hivecommons/hive#23109): a missing one reads "unknown" and an unresolved
// default "default (unverified)".
func (rc RunConfig) Heading() string {
	return rc.headingWithEffort(modelStatsEffortLabel(rc.ExecutorEffort, 0))
}

// headingWithEffort is Heading with effortLabel in the parentheses, so a row
// that folds in verified-default runs reads "(medium · default)".
func (rc RunConfig) headingWithEffort(effortLabel string) string {
	model := modelfamily.Canonical(rc.ExecutorModel)
	if model == "" {
		model = modelfamily.Unknown
	}
	if effort := strings.TrimSpace(effortLabel); effort != "" {
		model += " (" + effort + ")"
	}
	if cli := strings.TrimSpace(rc.Backend); cli != "" {
		return model + " · " + cli
	}
	return model
}

// RoleDetail names the enabled assisting roles, so a caller can tell two
// assisted configurations of one model and CLI apart when their planner or
// advisor differs.
func (rc RunConfig) RoleDetail() string {
	var parts []string
	if rc.Prewalk.State == roleStateEnabled {
		parts = append(parts, "prewalk "+runConfigModelEffort(rc.Prewalk.Model, rc.Prewalk.Effort))
	}
	if rc.Advisor.State == roleStateEnabled {
		parts = append(parts, "advisor "+runConfigModelEffort(rc.Advisor.Model, rc.Advisor.Effort))
	}
	return strings.Join(parts, " · ")
}

// configHeadingDetail is the visible field that tells a configuration apart
// from another one with the same heading and setup: its assisted roles, else
// the provider prefix or ":tag" the canonical model drops, else its ID.
func configHeadingDetail(rc RunConfig, spellings []string, configID string) string {
	if detail := rc.OrchestratorLabel(); detail != "" {
		return detail
	}
	if detail := rc.RoleDetail(); detail != "" {
		return detail
	}
	canonical := modelfamily.Canonical(rc.ExecutorModel)
	raw := foldModelSpelling(rc.ExecutorModel)
	if raw != "" && raw != canonical {
		return raw
	}
	for _, s := range spellings {
		if folded := foldModelSpelling(s); folded != "" && folded != canonical {
			return folded
		}
	}
	return configID
}

// disambiguateGovernorConfigHeadings appends the field that differs to rows
// of one model that would otherwise render the same heading and setup pill.
func disambiguateGovernorConfigHeadings(configs []governorPRModelConfiguration) {
	keys := map[string]int{}
	for i := range configs {
		c := &configs[i]
		keys[c.Heading+"\x00"+prModelSummarySetup(c.Mode, c.Legacy)]++
	}
	for i := range configs {
		c := &configs[i]
		if keys[c.Heading+"\x00"+prModelSummarySetup(c.Mode, c.Legacy)] < 2 {
			continue
		}
		detail := c.headingDetail
		if detail == "" {
			detail = c.ConfigID
		}
		if detail != "" {
			c.Heading += " · " + detail
		}
	}
	// A detail can repeat for two configurations that differ only in a field
	// it does not render; the ID is unique, so it is the last resort.
	keys = map[string]int{}
	for i := range configs {
		c := &configs[i]
		keys[c.Heading+"\x00"+prModelSummarySetup(c.Mode, c.Legacy)]++
	}
	for i := range configs {
		c := &configs[i]
		if keys[c.Heading+"\x00"+prModelSummarySetup(c.Mode, c.Legacy)] > 1 && c.ConfigID != "" {
			c.Heading += " · " + c.ConfigID
		}
	}
}

// addModelSpelling records one raw executor-model spelling seen for a row.
func addModelSpelling(set map[string]bool, model string) {
	if m := strings.TrimSpace(model); m != "" {
		set[m] = true
	}
}

// sortedModelSpellings renders a spelling set for the tooltip, stable and
// case-insensitive so "seen as" reads the same on every render.
func sortedModelSpellings(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		li, lj := strings.ToLower(out[i]), strings.ToLower(out[j])
		if li != lj {
			return li < lj
		}
		return out[i] < out[j]
	})
	return out
}

// runConfigModelEffort renders a role's model and effort, dropping an effort
// suffix the model id already carries. It is the single renderer Label,
// Heading and RoleDetail share.
func runConfigModelEffort(model, effort string) string {
	if model == "" {
		// #23090: no model was reported, so it is unknown, and the
		// wire's "default" effort (the backend's own, unobserved)
		// says nothing more about it.
		model = "unknown"
		if strings.EqualFold(effort, effortLegacyDefaultEffort) {
			effort = ""
		}
	}
	if effort == "" {
		return model
	}
	lowerModel := strings.ToLower(model)
	lowerEffort := strings.ToLower(effort)
	for _, sep := range []string{"-", ":"} {
		suffix := sep + lowerEffort
		if len(model) > len(suffix) && strings.HasSuffix(lowerModel, suffix) {
			model = model[:len(model)-len(suffix)]
			break
		}
	}
	return model + " (" + effort + ")"
}
