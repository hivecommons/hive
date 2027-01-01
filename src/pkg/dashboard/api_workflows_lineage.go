package dashboard

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// Workflow lineage (hivecommons/hive#28760): the metadata.lineage block
// says where a workflow came from and what it assumes about its forge.
// This file wires it into the workflow API — the ingest routes write it,
// binding and importing evaluate its assumptions against the repository's
// forge and warn, and duplicating a workflow records what it was copied
// from. The block describes and never decides: the compiler never reads
// it, and the warnings never refuse.

// Tools that write or change a lineage block, and the version of the
// writing. Bump the version when what a tool records changes.
const (
	lineageToolCluster   = "workflow-cluster-ingest"
	lineageToolSpec      = "workflow-spec-ingest"
	lineageToolDuplicate = "workflow-duplicate"
	lineageToolVersion   = "1"
)

// lineageReadAt is the date a lineage block records its read at.
func lineageReadAt(now time.Time) string { return now.UTC().Format("2006-01-02") }

// workflowIngestForge returns the forge the dashboard's repository ingest
// reads through: the GitHub adapter, on the host the hive's GitHub block
// resolves to (github.com or a GHES host). A nil config is public GitHub.
func workflowIngestForge(cfg *config.Config) (kind, host string) {
	if cfg == nil {
		return string(forge.KindGitHub), "github.com"
	}
	return string(forge.KindGitHub), cfg.GitHub.HostLabel()
}

// workflowLineageWarnings evaluates m's lineage assumptions against the
// forge repo lives on (repo "" is the hive's project forge) and returns
// one warning per assumption the forge's adapter does not report, in the
// style of the compiler's gate-not-enforced (#28682): it names the fact
// and the fallback, and never refuses. A model with no lineage block gets
// one warning saying so, not silence. Nil is never returned: an empty
// slice means every assumption holds.
func workflowLineageWarnings(cfg *config.Config, repo string, m *workflowmodel.Model) []workflowmodel.Diagnostic {
	out := []workflowmodel.Diagnostic{}
	if m == nil {
		return out
	}
	if m.Metadata.Lineage == nil {
		return append(out, workflowmodel.Diagnostic{
			Code:     workflowmodel.CodeLineageMissing,
			Severity: workflowmodel.DiagWarning,
			Subject:  m.Metadata.Name,
			Detail:   "source and assumptions not recorded",
		})
	}
	return workflowAssumptionWarnings(cfg, repo, m.Metadata.Lineage)
}

func workflowAssumptionWarnings(cfg *config.Config, repo string, lineage *workflowmodel.Lineage) []workflowmodel.Diagnostic {
	out := []workflowmodel.Diagnostic{}
	if lineage == nil {
		return out
	}
	kind := forge.Kind(cfg.ForgeKindForRepo(repo))
	whose := "this repository's forge"
	if strings.TrimSpace(repo) == "" {
		whose = "this hive's forge"
	}
	for _, a := range lineage.Assumptions {
		if forge.ReportsFact(kind, forge.Fact(a.Fact)) {
			continue
		}
		what := a.Text
		if what == "" {
			what = a.Fact
		}
		detail := fmt.Sprintf("assumes %s, which %s (%s) does not report", what, whose, kind)
		if a.Elsewhere != "" {
			detail += "; " + a.Elsewhere
		}
		out = append(out, workflowmodel.Diagnostic{
			Code:     workflowmodel.CodeAssumptionNotAvailable,
			Severity: workflowmodel.DiagWarning,
			Subject:  a.ID,
			Detail:   detail,
		})
	}
	return out
}

// duplicateWorkflow copies m under target with provenance local, version 1
// as the preferred slot, recording where it was copied from (#28760): the
// copy's lineage says it was forked from name@version and inherits the
// source's forge, repository, inputs and assumptions, but not its made
// block or its editedSince flag — a fresh copy has not been edited yet.
func duplicateWorkflow(m *workflowmodel.Model, target, name, version string) (*workflowmodel.Model, error) {
	target = strings.ToLower(strings.TrimSpace(target))
	if target == "" {
		return nil, fmt.Errorf("name for the copy is required")
	}
	if target == m.Metadata.Name {
		return nil, fmt.Errorf("copy name %q is the original's name", target)
	}
	dup := *m
	dup.Metadata.Name = target
	// Version 1 is the preferred slot, not a demanded one: the handler
	// saves through SaveImportedVersion, which allocates the next free
	// integer version when target@1 already exists instead of replacing it.
	dup.Spec.Meta.Version = "1"
	dup.Spec.Meta.Provenance = workflowmodel.ProvenanceLocal
	if dup.Spec.Meta.Description != "" {
		dup.Spec.Meta.Description += " "
	}
	dup.Spec.Meta.Description += "(copy of " + name + "@" + version + ")"
	lineage := workflowmodel.Lineage{}
	if m.Metadata.Lineage != nil {
		lineage = *m.Metadata.Lineage
	}
	lineage.ForkedFrom = &workflowmodel.LineageFork{Name: name, Version: version}
	lineage.Made = &workflowmodel.LineageMade{
		How: workflowmodel.LineageHowForked, Tool: lineageToolDuplicate, Version: lineageToolVersion,
	}
	lineage.EditedSince = false
	dup.Metadata.Lineage = &lineage
	return &dup, nil
}

// handleWorkflowDuplicate saves a copy of name@version under the body's
// name, provenance local, recording the copy's origin in its lineage
// block. The copy lands at version 1 when that slot is free and at the
// next free integer version otherwise — the store's imported-version mode,
// the same one a bundle import uses — so an existing workflow is never
// overwritten by a duplicate. The library's Duplicate button posts here;
// the copy behaves as the original until somebody edits it (#28642).
func (s *Server) handleWorkflowDuplicate(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	st := s.workflowStore(w)
	if st == nil {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	name, version := r.PathValue("name"), r.PathValue("version")
	src, _, err := st.Get(name, version)
	if err != nil {
		workflowStoreError(w, err)
		return
	}
	m, err := duplicateWorkflow(src, body.Name, name, version)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	e, err := st.SaveImportedVersion(m, requestUser(r), time.Now().UTC())
	if err != nil {
		workflowStoreError(w, err)
		return
	}
	s.auditFromRequest(r, "workflow_duplicate", fmt.Sprintf("%s@%s -> %s", name, version, e.Key()), "")
	jsonStatusResponse(w, http.StatusCreated, map[string]interface{}{"entry": e})
}
