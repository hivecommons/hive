package dashboard

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// Workflow streams (hivecommons/hive#28729): a model may declare branch or
// release streams, each with its own merge method and gates. The compiler
// checks their shape and the profile resolves which stream an item's base
// branch follows; this file wires the forge-neutrality warning into the
// workflow API. A merge method the target repository's forge does not
// offer gives the #28760 warning — in the gate-not-enforced style
// (#28682), it names the fact and the fallback and never refuses — and
// leaves the merge to a person. Like the lineage warnings, these are
// returned next to the bind and import responses and never block them.

// CodeStreamMergeMethodUnavailable says a stream declares a merge method
// the repository's forge does not offer; the merge is left to a person.
const CodeStreamMergeMethodUnavailable = "stream-merge-method-unavailable"

// workflowForgeWarnings is the one warning list a bind or an import
// returns: the model's lineage assumptions (#28760) and its streams' merge
// methods (#28729), each checked against the forge the repository lives
// on. The warnings never refuse.
func workflowForgeWarnings(cfg *config.Config, repo string, m *workflowmodel.Model) []workflowmodel.Diagnostic {
	return append(workflowLineageWarnings(cfg, repo, m), workflowStreamWarnings(cfg, repo, m)...)
}

// workflowStreamWarnings evaluates m's declared streams against the forge
// repo lives on (repo "" is the hive's project forge) and returns one
// warning per stream whose merge method that forge's adapter does not
// report. Nil is never returned: an empty slice means every declared
// method is offered. A model without streams reports nothing.
func workflowStreamWarnings(cfg *config.Config, repo string, m *workflowmodel.Model) []workflowmodel.Diagnostic {
	out := []workflowmodel.Diagnostic{}
	if m == nil || !m.DeclaresStreams() {
		return out
	}
	kind := forge.Kind(cfg.ForgeKindForRepo(repo))
	whose := "this repository's forge"
	if strings.TrimSpace(repo) == "" {
		whose = "this hive's forge"
	}
	for _, s := range m.Spec.Streams {
		fact := forge.MergeStrategyFact(s.MergeMethod)
		if s.MergeMethod == "" || forge.ReportsFact(kind, fact) {
			continue
		}
		out = append(out, workflowmodel.Diagnostic{
			Code:     CodeStreamMergeMethodUnavailable,
			Severity: workflowmodel.DiagWarning,
			Subject:  s.ID,
			Detail: fmt.Sprintf("stream %q asks to merge with %q, which %s (%s) does not offer; the merge is left to a person",
				s.ID, s.MergeMethod, whose, kind),
		})
	}
	return out
}
