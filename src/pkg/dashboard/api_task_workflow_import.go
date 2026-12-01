package dashboard

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/hivecommons/hive/pkg/taskworkflow"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// Task workflow import (hivecommons/hive#20648, design "Import from Tekton
// and GitHub Actions"). POST /api/task-workflows/import converts pasted
// GitHub Actions workflows or Tekton files into TaskWorkflow drafts.
//
// It only parses. Nothing in the files is executed or fetched. A draft has
// no agent and no prompt, so it cannot be enabled until an owner completes
// it; with save set, drafts are stored DISABLED and never over an existing
// workflow. Starting a run, or enabling, stays a separate owner action.

// taskImportMaxBodyBytes bounds the request: the file limit plus room for
// JSON escaping of the file text.
const taskImportMaxBodyBytes = 2*taskworkflow.MaxImportTotalBytes + 64*1024

// taskWorkflowImportBody is the import request.
type taskWorkflowImportBody struct {
	// Files maps a path (such as .github/workflows/ci.yml or
	// .tekton/pipeline.yaml) to the file's text.
	Files map[string]string `json:"files"`
	// System forces "github-actions" or "tekton"; empty detects per file.
	System string `json:"system,omitempty"`
	// Name is the draft name (a prefix when several drafts result).
	Name string `json:"name,omitempty"`
	// Pipeline keeps only the pipeline with this name or id.
	Pipeline string `json:"pipeline,omitempty"`
	// Save stores every draft, disabled.
	Save bool `json:"save,omitempty"`
}

// taskWorkflowImportDraft is one draft in the response.
type taskWorkflowImportDraft struct {
	taskworkflow.ImportedDraft
	YAML        string                     `json:"yaml"`
	Diagnostics []workflowmodel.Diagnostic `json:"diagnostics"`
	Saved       *taskworkflow.Definition   `json:"saved,omitempty"`
}

// taskImportAuditMax caps a source path or pipeline name in an audit line.
const taskImportAuditMax = 128

func clipAudit(v string) string {
	if len(v) <= taskImportAuditMax {
		return v
	}
	return v[:taskImportAuditMax]
}

func (s *Server) handleTaskWorkflowImport(w http.ResponseWriter, r *http.Request) {
	eng, ok := s.taskEngine(w)
	if !ok || !requireOwnerRole(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, taskImportMaxBodyBytes)
	var body taskWorkflowImportBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			jsonError(w, "import request is larger than "+strconv.Itoa(taskImportMaxBodyBytes)+" bytes", http.StatusRequestEntityTooLarge)
			return
		}
		jsonError(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	if len(body.Files) == 0 {
		jsonError(w, "set files: an object of path to file text", http.StatusBadRequest)
		return
	}
	paths := make([]string, 0, len(body.Files))
	for p := range body.Files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	files := make([]taskworkflow.ImportFileInput, 0, len(paths))
	for _, p := range paths {
		files = append(files, taskworkflow.ImportFileInput{Path: p, Data: []byte(body.Files[p])})
	}
	res, err := taskworkflow.Import(files, taskworkflow.ImportOptions{System: body.System, Name: body.Name, Pipeline: body.Pipeline})
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, taskworkflow.ErrImportTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		jsonError(w, err.Error(), status)
		return
	}

	env := eng.Env()
	out := make([]taskWorkflowImportDraft, 0, len(res.Drafts))
	for _, d := range res.Drafts {
		out = append(out, taskWorkflowImportDraft{
			ImportedDraft: d,
			YAML:          taskWorkflowYAML(d.Workflow),
			Diagnostics:   nonNilDiags(taskworkflow.Validate(d.Workflow, env)),
		})
	}

	if body.Save && len(out) > 0 {
		// Refuse the whole save when any name is taken: an import never
		// replaces, and so never disables, an existing workflow.
		for _, d := range out {
			if _, err := eng.Store().Definition(d.Workflow.Metadata.Name); err == nil {
				jsonError(w, "a task workflow named "+d.Workflow.Metadata.Name+" already exists; set name to import under another name", http.StatusConflict)
				return
			} else if !errors.Is(err, taskworkflow.ErrNotFound) {
				jsonError(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		user := requestUser(r)
		var saved []string
		for i := range out {
			d := &out[i]
			def := &taskworkflow.Definition{Name: d.Workflow.Metadata.Name, Enabled: false, Workflow: *d.Workflow, SavedBy: user, SavedAt: time.Now().UTC()}
			if err := eng.Store().CreateDefinition(def); err != nil {
				status := http.StatusBadRequest
				if errors.Is(err, taskworkflow.ErrExists) {
					status = http.StatusConflict
				}
				jsonStatusResponse(w, status, map[string]any{"ok": false, "error": err.Error(), "workflow": def.Name, "saved": saved})
				return
			}
			d.Saved = def
			saved = append(saved, def.Name)
			s.auditFromRequest(r, "task_workflow_imported", auditDetail("workflow", def.Name, "revision", strconv.Itoa(def.Revision),
				"enabled", "false", "system", d.Source.System, "source", clipAudit(d.Source.Path), "pipeline", clipAudit(d.Source.Pipeline)), "")
		}
	}
	jsonResponse(w, map[string]any{"drafts": out, "findings": res.Findings})
}
