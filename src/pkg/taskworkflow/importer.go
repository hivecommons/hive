package taskworkflow

import (
	"bytes"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/githubactions"
	"github.com/hivecommons/hive/pkg/workflowmodel/tekton"
)

// Import from GitHub Actions and Tekton (design "Import from Tekton and
// GitHub Actions", hivecommons/hive#20648).
//
// Import turns the shape of a CI pipeline into a TaskWorkflow DRAFT: each
// job or task becomes a step with a sanitised id, and needs / runAfter
// (plus Tekton's implicit $(tasks.<name>...) ordering) become depends_on.
// It only parses: nothing in the source is executed, no action, resolver,
// bundle or reusable workflow it names is fetched, and no file is read
// other than the bytes handed in.
//
// A draft is never ready to run. Every step's agent and prompt are left
// empty, so the draft does not validate until an owner assigns them, and
// the API stores an imported draft only disabled. A job's commands are not
// copied into its prompt: an imported file never becomes text an agent is
// told to follow.
//
// Anything that does not map is reported as an ImportFinding with a stable
// code, never dropped silently. Secret values are never carried: secret
// references are reported with an explicit <secret:NAME> placeholder, and a
// param default that looks like a credential is dropped and the param made
// required.

// Import limits. The API applies them to the request; Import applies them
// again so a caller cannot skip them.
const (
	MaxImportFiles      = 16
	MaxImportFileBytes  = 512 * 1024
	MaxImportTotalBytes = 2 * 1024 * 1024
	MaxImportDrafts     = 20
	// maxImportDocuments bounds the YAML documents read from one file.
	maxImportDocuments = 200
	// maxImportDetail caps the text a finding quotes from the source.
	maxImportDetail = 200
	// MaxImportPathLen caps a file path.
	MaxImportPathLen = 512
	// maxImportNameLen caps a pipeline name quoted in a draft's source.
	maxImportNameLen = 128
	// maxImportDefaultLen caps a param default carried from the source.
	maxImportDefaultLen = 1024
	// maxImportMinutes bounds timeout-minutes before it is multiplied.
	maxImportMinutes = 7 * 24 * 60
)

// Import source systems.
const (
	ImportSystemGitHubActions = "github-actions"
	ImportSystemTekton        = "tekton"
)

// Import finding severities.
const (
	// ImportUnsupported: the construct is not in the draft at all, and the
	// draft behaves differently from the source because of it.
	ImportUnsupported = "unsupported"
	// ImportLossy: the construct is mapped, but not exactly.
	ImportLossy = "lossy"
	// ImportInfo: noted for the reviewer; nothing about behaviour changes.
	ImportInfo = "info"
)

// Import finding codes. They are stable: the dashboard and the guides name
// them.
const (
	ImportCodeUnrecognised         = "unrecognised-file"
	ImportCodeParse                = "parse-error"
	ImportCodeNoPipeline           = "no-pipeline"
	ImportCodeTooManySteps         = "too-many-steps"
	ImportCodeTooManyDrafts        = "too-many-drafts"
	ImportCodeIDRenamed            = "id-renamed"
	ImportCodeDependencyDropped    = "dependency-dropped"
	ImportCodeStepCommands         = "step-commands-not-carried"
	ImportCodeMatrix               = "matrix"
	ImportCodeServices             = "services"
	ImportCodeContainer            = "container"
	ImportCodeIfCondition          = "if-condition"
	ImportCodeWhenExpression       = "when-expression"
	ImportCodeEnvironment          = "environment"
	ImportCodeContinueOnError      = "continue-on-error"
	ImportCodeOnError              = "on-error"
	ImportCodeResults              = "results"
	ImportCodeWorkspaces           = "workspaces"
	ImportCodeReusableWorkflow     = "reusable-workflow"
	ImportCodeRemoteTask           = "remote-task-ref"
	ImportCodeCustomTask           = "custom-task"
	ImportCodeSecretReference      = "secret-reference"
	ImportCodeSecretResource       = "secret-resource"
	ImportCodeSecretDefault        = "secret-default-dropped"
	ImportCodeParamType            = "param-type"
	ImportCodeParamRenamed         = "param-renamed"
	ImportCodeTooManyParams        = "too-many-params"
	ImportCodeTimeout              = "timeout"
	ImportCodeRetries              = "retries"
	ImportCodeFinallyNotGuaranteed = "finally-not-guaranteed"
	ImportCodeTriggers             = "triggers-not-carried"
	ImportCodeConcurrency          = "concurrency-not-carried"
	ImportCodeIncomplete           = "incomplete-source"
	ImportCodeParamDefault         = "param-default-clipped"
	ImportCodeRunParams            = "run-params-not-carried"
)

// ErrImportTooLarge is returned when the input is over an import limit.
var ErrImportTooLarge = errors.New("import input is over a limit")

// ImportOptions steer one Import call.
type ImportOptions struct {
	// System forces the source system ("github-actions" or "tekton").
	// Empty detects it per file.
	System string
	// Name is the draft's metadata.name. With several drafts it is a
	// prefix. Empty derives the name from the pipeline.
	Name string
	// Pipeline keeps only drafts whose source pipeline name or id is this.
	Pipeline string
}

// ImportFinding is one thing the reviewer must know about a draft.
type ImportFinding struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Path     string `json:"path,omitempty"`
	// Step is the draft step id the finding is about, if any.
	Step string `json:"step,omitempty"`
	// Source is the job or task name in the source file.
	Source string `json:"source,omitempty"`
	Detail string `json:"detail"`
	// Placeholder is the explicit stand-in for something not carried, such
	// as <secret:NPM_TOKEN>.
	Placeholder string `json:"placeholder,omitempty"`
}

// ImportSource names where a draft came from.
type ImportSource struct {
	System   string `json:"system"`
	Path     string `json:"path"`
	Pipeline string `json:"pipeline"`
	// PipelineID is the workflow model's id for the same pipeline.
	PipelineID string `json:"pipeline_id"`
}

// ImportedDraft is one TaskWorkflow draft and its report.
type ImportedDraft struct {
	Source   ImportSource  `json:"source"`
	Workflow *TaskWorkflow `json:"workflow"`
	// StepSources maps each draft step id to the job or task it came from.
	StepSources map[string]string `json:"step_sources"`
	Findings    []ImportFinding   `json:"findings"`
}

// ImportResult is everything one Import call produced.
type ImportResult struct {
	Drafts []ImportedDraft `json:"drafts"`
	// Findings are about files rather than one draft.
	Findings []ImportFinding `json:"findings"`
}

// ImportFileInput is one source file.
type ImportFileInput struct {
	Path string
	Data []byte
}

// Import converts the pipelines in files into TaskWorkflow drafts. It
// returns ErrImportTooLarge when the input is over a limit; every other
// problem is a finding.
func Import(files []ImportFileInput, opts ImportOptions) (*ImportResult, error) {
	if len(files) == 0 {
		return nil, errors.New("no files to import")
	}
	if len(files) > MaxImportFiles {
		return nil, fmt.Errorf("%w: more than %d files", ErrImportTooLarge, MaxImportFiles)
	}
	total := 0
	for _, f := range files {
		if len(f.Path) > MaxImportPathLen || strings.TrimSpace(f.Path) == "" {
			return nil, fmt.Errorf("%w: a file path is empty or longer than %d bytes", ErrImportTooLarge, MaxImportPathLen)
		}
		total += len(f.Path)
		if len(f.Data) > MaxImportFileBytes {
			return nil, fmt.Errorf("%w: %s is larger than %d bytes", ErrImportTooLarge, f.Path, MaxImportFileBytes)
		}
		total += len(f.Data)
	}
	if total > MaxImportTotalBytes {
		return nil, fmt.Errorf("%w: files total more than %d bytes", ErrImportTooLarge, MaxImportTotalBytes)
	}
	switch opts.System {
	case "", ImportSystemGitHubActions, ImportSystemTekton:
	default:
		return nil, fmt.Errorf("system must be %q or %q", ImportSystemGitHubActions, ImportSystemTekton)
	}

	sorted := append([]ImportFileInput(nil), files...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	res := &ImportResult{Drafts: []ImportedDraft{}, Findings: []ImportFinding{}}
	var tektonFiles []ImportFileInput
	for _, f := range sorted {
		switch detectSystem(opts.System, f) {
		case ImportSystemGitHubActions:
			d, findings := importGitHubActions(f)
			res.Findings = append(res.Findings, findings...)
			if d != nil {
				res.Drafts = append(res.Drafts, *d)
			}
		case ImportSystemTekton:
			tektonFiles = append(tektonFiles, f)
		default:
			res.Findings = append(res.Findings, ImportFinding{Code: ImportCodeUnrecognised, Severity: ImportUnsupported, Path: f.Path,
				Detail: "not a GitHub Actions workflow or a Tekton file; nothing imported from it"})
		}
	}
	if len(tektonFiles) > 0 {
		drafts, findings := importTekton(tektonFiles)
		res.Drafts = append(res.Drafts, drafts...)
		res.Findings = append(res.Findings, findings...)
	}

	if p := strings.TrimSpace(opts.Pipeline); p != "" {
		kept := res.Drafts[:0]
		for _, d := range res.Drafts {
			if d.Source.Pipeline == p || d.Source.PipelineID == p {
				kept = append(kept, d)
			}
		}
		res.Drafts = kept
	}
	if len(res.Drafts) > MaxImportDrafts {
		res.Findings = append(res.Findings, ImportFinding{Code: ImportCodeTooManyDrafts, Severity: ImportUnsupported,
			Detail: fmt.Sprintf("%d pipelines found; only the first %d are returned (import fewer files, or name one pipeline)", len(res.Drafts), MaxImportDrafts)})
		res.Drafts = res.Drafts[:MaxImportDrafts]
	}
	nameDrafts(res.Drafts, opts.Name)
	return res, nil
}

// detectSystem picks the parser for f.
func detectSystem(forced string, f ImportFileInput) string {
	if forced != "" {
		return forced
	}
	ext := path.Ext(f.Path)
	if ext != ".yml" && ext != ".yaml" && ext != "" {
		return ""
	}
	if githubactions.IsWorkflowPath(f.Path) {
		return ImportSystemGitHubActions
	}
	if tekton.LooksTekton(f.Data) {
		return ImportSystemTekton
	}
	var top map[string]any
	if yaml.Unmarshal(f.Data, &top) == nil && top != nil {
		_, hasJobs := top["jobs"]
		_, hasOn := top["on"]
		if hasJobs && hasOn {
			return ImportSystemGitHubActions
		}
	}
	return ""
}

// nameDrafts gives every draft a valid, unique metadata.name.
func nameDrafts(drafts []ImportedDraft, want string) {
	want = strings.TrimSpace(want)
	used := map[string]bool{}
	for i := range drafts {
		d := &drafts[i]
		var base string
		switch {
		case want != "" && len(drafts) == 1:
			base = want
		case want != "":
			base = want + "-" + workflowmodel.Slug(d.Source.Pipeline)
		default:
			base = workflowmodel.Slug(d.Source.Pipeline)
		}
		id := sanitizeID(base)
		if ReservedName(id) {
			// "hooks", "validate" and the like are route segments.
			id = sanitizeID(id + "-workflow")
		}
		d.Workflow.Metadata.Name = uniqueID(id, used)
	}
}

// importDescription is the draft's description: where it came from, and
// that it is a draft.
func importDescription(src ImportSource) string {
	return clip(fmt.Sprintf("Imported from %s %s (pipeline %s). Draft: assign an agent and write a prompt for every step, then review before enabling.",
		src.System, src.Path, src.Pipeline), MaxDescriptionLen)
}

// newDraft starts a draft for one pipeline.
func newDraft(src ImportSource) *ImportedDraft {
	src.Pipeline = clip(src.Pipeline, maxImportNameLen)
	return &ImportedDraft{
		Source: src,
		Workflow: &TaskWorkflow{
			APIVersion: APIVersion,
			Kind:       Kind,
			Metadata:   Metadata{Description: importDescription(src)},
			Spec:       Spec{Steps: []Step{}},
		},
		StepSources: map[string]string{},
		Findings:    []ImportFinding{},
	}
}

func (d *ImportedDraft) find(code, severity, step, source, detail string) {
	d.Findings = append(d.Findings, ImportFinding{Code: code, Severity: severity, Path: d.Source.Path, Step: step, Source: source, Detail: detail})
}

func (d *ImportedDraft) secretRef(step, source, name, where string) {
	d.Findings = append(d.Findings, ImportFinding{
		Code: ImportCodeSecretReference, Severity: ImportUnsupported, Path: d.Source.Path, Step: step, Source: source,
		Detail:      fmt.Sprintf("%s references secret %s; hive carries no secrets into a task workflow. Give the step's agent its own credential.", where, name),
		Placeholder: "<secret:" + name + ">",
	})
}

// addSteps maps the pipeline's nodes to steps, in order, with sanitised
// unique ids and depends_on rewritten to those ids. It refuses (returns
// false) a pipeline with more steps than a TaskWorkflow allows.
func (d *ImportedDraft) addSteps(nodes []workflowmodel.Node) (map[string]string, bool) {
	if len(nodes) == 0 {
		d.find(ImportCodeNoPipeline, ImportUnsupported, "", "", "the pipeline has no jobs or tasks")
		return nil, false
	}
	if len(nodes) > MaxSteps {
		d.find(ImportCodeTooManySteps, ImportUnsupported, "", "", fmt.Sprintf("%d jobs or tasks; a task workflow has at most %d steps", len(nodes), MaxSteps))
		return nil, false
	}
	ids := make(map[string]string, len(nodes))
	used := map[string]bool{}
	for _, n := range nodes {
		id := uniqueID(sanitizeID(n.ID), used)
		ids[n.ID] = id
		if id != n.ID {
			d.find(ImportCodeIDRenamed, ImportInfo, id, n.ID, fmt.Sprintf("step id %q is %q in the source (step ids are lower-case letters, digits and hyphens)", id, clip(n.ID, maxImportDetail)))
		}
	}
	for _, n := range nodes {
		id := ids[n.ID]
		st := Step{ID: id}
		seen := map[string]bool{}
		for _, need := range n.Needs {
			dep, ok := ids[need]
			if !ok {
				d.find(ImportCodeDependencyDropped, ImportLossy, id, n.ID, fmt.Sprintf("dependency %q names no job or task in the file and was dropped", clip(need, maxImportDetail)))
				continue
			}
			if dep == id || seen[dep] {
				continue
			}
			seen[dep] = true
			st.DependsOn = append(st.DependsOn, dep)
		}
		d.Workflow.Spec.Steps = append(d.Workflow.Spec.Steps, st)
		d.StepSources[id] = n.ID
	}
	return ids, true
}

func (d *ImportedDraft) step(id string) *Step { return d.Workflow.Step(id) }

// graphCodes are the ingest findings that change the DAG: an edge the
// ingester dropped (unknown target, cycle) or a duplicate job or task.
var graphCodes = map[string]bool{
	githubactions.CodeNeedsUnresolved: true,
	githubactions.CodeNeedsCycle:      true,
	tekton.CodeRunAfterUnresolved:     true,
	tekton.CodeRunAfterCycle:          true,
	tekton.CodeDuplicateTask:          true,
}

// graphFindings carries the ingester's graph findings for this draft's file
// into the draft's report, so a dropped edge is never silent.
func (d *ImportedDraft) graphFindings(fs []workflowmodel.Finding, ids map[string]string) {
	for _, f := range fs {
		if f.Path != d.Source.Path || !graphCodes[f.Code] {
			continue
		}
		if f.Node != "" {
			if _, ok := ids[f.Node]; !ok && f.Code != tekton.CodeDuplicateTask {
				continue
			}
		}
		d.find(ImportCodeDependencyDropped, ImportLossy, ids[f.Node], f.Node, f.Code+": "+clip(f.Detail, maxImportDetail))
	}
}

// ---- GitHub Actions ----

// ghaSecretRe finds secrets.NAME and secrets['NAME'] inside expressions.
var ghaSecretRe = regexp.MustCompile(`secrets\s*(?:\.\s*([A-Za-z_][A-Za-z0-9_-]*)|\[\s*['"]([^'"]+)['"]\s*\])`)

func importGitHubActions(f ImportFileInput) (*ImportedDraft, []ImportFinding) {
	pl, ingestFindings, err := githubactions.ParseWorkflow(f.Path, f.Data)
	if err != nil {
		return nil, []ImportFinding{{Code: ImportCodeParse, Severity: ImportUnsupported, Path: f.Path, Detail: clip(err.Error(), maxImportDetail)}}
	}
	// The ingester reads a yaml.Node tree, which accepts duplicate keys; a
	// map decode refuses them. If the map decode fails, the per-job checks
	// below could not see the file, so no draft is made rather than one
	// whose findings are silently missing.
	var raw map[string]any
	if err := yaml.Unmarshal(f.Data, &raw); err != nil {
		return nil, []ImportFinding{{Code: ImportCodeIncomplete, Severity: ImportUnsupported, Path: f.Path,
			Detail: "the file could not be read completely (" + clip(err.Error(), maxImportDetail) + "); fix it and import again"}}
	}
	jobs := mapOf(raw["jobs"])

	d := newDraft(ImportSource{System: ImportSystemGitHubActions, Path: f.Path, Pipeline: pl.Name, PipelineID: pl.ID})
	ids, ok := d.addSteps(pl.Nodes)
	if !ok {
		// No draft for a pipeline that cannot be one; say why at file level.
		return nil, d.Findings
	}
	d.graphFindings(ingestFindings, ids)
	ghaParams(d, mapOf(raw["on"]))
	reportTriggers(d, pl.Triggers)
	if _, ok := raw["concurrency"]; ok {
		d.find(ImportCodeConcurrency, ImportInfo, "", "", "the workflow's concurrency group is not carried; spec.concurrency caps steps within one run, and schedules never overlap runs")
	}
	if env := mapOf(raw["env"]); env != nil {
		for _, name := range secretNamesIn(env) {
			d.secretRef("", "", name, "workflow env")
		}
	}
	for _, n := range pl.Nodes {
		ghaJob(d, ids[n.ID], n, mapOf(jobs[n.ID]))
	}
	return d, nil
}

// ghaJob reports what one job carries beyond its place in the DAG, and maps
// timeout-minutes.
func ghaJob(d *ImportedDraft, id string, n workflowmodel.Node, job map[string]any) {
	src := n.ID
	if n.Kind == workflowmodel.NodeReusableWorkflow {
		d.find(ImportCodeReusableWorkflow, ImportUnsupported, id, src, fmt.Sprintf("the job calls reusable workflow %s, which is not fetched or imported", clip(n.Ref, maxImportDetail)))
	}
	if n.Matrix != nil {
		d.find(ImportCodeMatrix, ImportUnsupported, id, src, "strategy.matrix is not expanded: the step runs once, not once per combination")
	}
	if _, ok := job["services"]; ok {
		d.find(ImportCodeServices, ImportUnsupported, id, src, "service containers are not carried")
	}
	if _, ok := job["container"]; ok {
		d.find(ImportCodeContainer, ImportUnsupported, id, src, "the job container is not carried; the step runs on its agent")
	}
	if n.If != "" {
		for _, name := range secretNamesInExpr(n.If) {
			d.secretRef(id, src, name, "the job's if: condition")
		}
		d.find(ImportCodeIfCondition, ImportUnsupported, id, src, "the job's if: condition is not carried; the step runs whenever its dependencies succeed")
	}
	if n.Environment != "" {
		d.find(ImportCodeEnvironment, ImportUnsupported, id, src, fmt.Sprintf("environment %s and its protection rules are not carried; consider approval: required on the step", clip(n.Environment, maxImportDetail)))
	}
	if v, ok := job["continue-on-error"]; ok && v != false {
		d.find(ImportCodeContinueOnError, ImportUnsupported, id, src, "continue-on-error is not carried; on_failure: continue skips the step's dependants instead of treating the failure as success")
	}
	if _, ok := job["outputs"]; ok {
		d.find(ImportCodeResults, ImportUnsupported, id, src, "job outputs are not carried; a later step can read this step's reported result as {{steps."+id+".result}}")
	}
	if v, ok := job["timeout-minutes"]; ok {
		if st := d.step(id); st != nil {
			st.Timeout = importTimeout(d, id, src, minutesOf(v))
		}
	}
	switch s := job["secrets"].(type) {
	case string:
		if s == "inherit" {
			d.find(ImportCodeSecretReference, ImportUnsupported, id, src, "secrets: inherit is not carried; hive carries no secrets into a task workflow")
		}
	case map[string]any:
		for _, name := range sortedKeys(s) {
			d.secretRef(id, src, name, "the job's secrets")
		}
	}
	for _, name := range secretNamesIn(job) {
		d.secretRef(id, src, name, "the job")
	}
	if steps, ok := job["steps"].([]any); ok && len(steps) > 0 {
		d.find(ImportCodeStepCommands, ImportInfo, id, src, fmt.Sprintf("the job's %d steps are not copied into the prompt; write what the agent should do", len(steps)))
	}
}

// ghaParams maps workflow_dispatch and workflow_call inputs to params.
func ghaParams(d *ImportedDraft, on map[string]any) {
	seen := map[string]bool{}
	for _, event := range []string{"workflow_dispatch", "workflow_call"} {
		ev := mapOf(on[event])
		inputs := mapOf(ev["inputs"])
		for _, name := range sortedKeys(inputs) {
			in := mapOf(inputs[name])
			p := Param{Description: clip(stringOf(in["description"]), maxImportDetail)}
			p.Required, _ = in["required"].(bool)
			typ := stringOf(in["type"])
			if typ == "choice" {
				d.find(ImportCodeParamType, ImportLossy, "", name, "a choice input becomes a free-text param; its options are not enforced")
			}
			def, hasDefault := in["default"]
			if hasDefault && def != nil {
				p.Default = scalarString(def)
			}
			addParam(d, name, p, seen)
		}
		if event == "workflow_call" {
			for _, name := range sortedKeys(mapOf(ev["secrets"])) {
				d.secretRef("", "", name, "workflow_call")
			}
		}
	}
}

// reportTriggers reports the pipeline's triggers, which a draft never
// carries.
func reportTriggers(d *ImportedDraft, triggers []workflowmodel.Trigger) {
	if len(triggers) == 0 {
		return
	}
	var parts []string
	for _, t := range triggers {
		if len(t.Schedule) > 0 {
			parts = append(parts, fmt.Sprintf("%s (cron %s, UTC)", t.Event, strings.Join(t.Schedule, ", ")))
			continue
		}
		parts = append(parts, t.Event)
	}
	d.find(ImportCodeTriggers, ImportInfo, "", "", clip("triggers are not carried: "+strings.Join(parts, "; ")+". Add spec.schedule, or start runs from the API, after review.", 2*maxImportDetail))
}

// ---- Tekton ----

func importTekton(files []ImportFileInput) ([]ImportedDraft, []ImportFinding) {
	var findings []ImportFinding
	in := make([]tekton.File, 0, len(files))
	raw := map[string][]map[string]any{}
	for _, f := range files {
		// Bound the documents before decoding any of them.
		if bytes.Count(f.Data, []byte("\n---")) >= maxImportDocuments {
			findings = append(findings, ImportFinding{Code: ImportCodeParse, Severity: ImportUnsupported, Path: f.Path, Detail: fmt.Sprintf("more than %d YAML documents", maxImportDocuments)})
			continue
		}
		docs, err := tekton.SplitDocuments(f.Data)
		if err != nil {
			findings = append(findings, ImportFinding{Code: ImportCodeParse, Severity: ImportUnsupported, Path: f.Path, Detail: clip(err.Error(), maxImportDetail)})
			continue
		}
		if len(docs) > maxImportDocuments {
			findings = append(findings, ImportFinding{Code: ImportCodeParse, Severity: ImportUnsupported, Path: f.Path, Detail: fmt.Sprintf("more than %d YAML documents", maxImportDocuments)})
			continue
		}
		for _, doc := range docs {
			if strings.EqualFold(stringOf(doc["kind"]), "Secret") {
				findings = append(findings, ImportFinding{Code: ImportCodeSecretResource, Severity: ImportUnsupported, Path: f.Path,
					Detail: "a Secret document was skipped; its values were not read or carried"})
			}
		}
		raw[f.Path] = docs
		in = append(in, tekton.File{Path: f.Path, Data: f.Data})
	}
	res := tekton.Ingest(in)
	for _, f := range res.Coverage.Findings {
		if sev, ok := tektonFileCodes[f.Code]; ok {
			findings = append(findings, ImportFinding{Code: f.Code, Severity: sev, Path: f.Path, Detail: clip(stripUserinfo(f.Detail), maxImportDetail) + "; not carried into a task workflow"})
		}
	}
	drafts := []ImportedDraft{}
	used := map[*map[string]any]bool{}
	for _, pl := range res.Pipelines {
		spec := tektonSpec(raw[pl.Path], pl.Name, used)
		d := newDraft(ImportSource{System: ImportSystemTekton, Path: pl.Path, Pipeline: pl.Name, PipelineID: pl.ID})
		ids, ok := d.addSteps(pl.Nodes)
		if !ok {
			findings = append(findings, d.Findings...)
			continue
		}
		d.graphFindings(res.Coverage.Findings, ids)
		reportTriggers(d, pl.Triggers)
		tektonPipeline(d, ids, pl, spec)
		tektonOtherDocs(d, raw[pl.Path])
		drafts = append(drafts, *d)
	}
	if len(res.Pipelines) == 0 && len(in) > 0 {
		findings = append(findings, ImportFinding{Code: ImportCodeNoPipeline, Severity: ImportUnsupported,
			Detail: "no Tekton Pipeline, or PipelineRun with an embedded pipelineSpec, was found"})
	}
	return drafts, findings
}

// tektonSpec finds the pipeline spec named name among docs: a Pipeline's
// spec, or a PipelineRun's embedded pipelineSpec. A document is matched to
// one pipeline only, so two pipelines with one name each get their own.
func tektonSpec(docs []map[string]any, name string, used map[*map[string]any]bool) map[string]any {
	for i := range docs {
		doc := docs[i]
		if tektonName(doc) != name || used[&docs[i]] {
			continue
		}
		spec := mapOf(doc["spec"])
		switch stringOf(doc["kind"]) {
		case "Pipeline":
			used[&docs[i]] = true
			return spec
		case "PipelineRun":
			if ps := mapOf(spec["pipelineSpec"]); ps != nil {
				used[&docs[i]] = true
				return ps
			}
		}
	}
	return nil
}

// tektonFileCodes are the ingester findings about a file that a draft
// cannot carry, with the severity they are reported at.
var tektonFileCodes = map[string]string{
	tekton.CodeTektonTriggers:      ImportUnsupported,
	tekton.CodePipelineResources:   ImportUnsupported,
	tekton.CodeTaskDefinitions:     ImportInfo,
	tekton.CodePipelineRefExternal: ImportInfo,
}

// tektonOtherDocs reports what the file's PipelineRuns and Tasks carry that
// the draft does not: secrets (workspace bindings, secretKeyRef) and run
// params.
func tektonOtherDocs(d *ImportedDraft, docs []map[string]any) {
	for _, doc := range docs {
		kind := stringOf(doc["kind"])
		switch kind {
		case "PipelineRun", "Task", "ClusterTask", "TaskRun":
		default:
			continue
		}
		for _, name := range tektonSecretNames(doc) {
			d.secretRef("", tektonName(doc), name, kind+" "+clip(tektonName(doc), maxImportDetail))
		}
		if kind == "PipelineRun" && len(mapsOf(mapOf(doc["spec"])["params"])) > 0 {
			d.find(ImportCodeRunParams, ImportInfo, "", tektonName(doc), "the PipelineRun's param values are not carried; set them when starting a run")
		}
	}
}

func tektonName(doc map[string]any) string {
	md := mapOf(doc["metadata"])
	if n := stringOf(md["name"]); n != "" {
		return n
	}
	return strings.TrimSuffix(stringOf(md["generateName"]), "-")
}

func tektonPipeline(d *ImportedDraft, ids map[string]string, pl workflowmodel.Pipeline, spec map[string]any) {
	seen := map[string]bool{}
	for _, p := range mapsOf(spec["params"]) {
		name := stringOf(p["name"])
		if name == "" {
			continue
		}
		param := Param{Description: clip(stringOf(p["description"]), maxImportDetail)}
		def, hasDefault := p["default"]
		switch typ := stringOf(p["type"]); {
		case typ == "array" || typ == "object":
			d.find(ImportCodeParamType, ImportLossy, "", name, fmt.Sprintf("%s param becomes a text param; its default is not carried", typ))
		case hasDefault && def != nil:
			param.Default = scalarString(def)
		}
		param.Required = !hasDefault
		addParam(d, name, param, seen)
	}
	if _, ok := spec["results"]; ok {
		d.find(ImportCodeResults, ImportUnsupported, "", "", "pipeline results are not carried; a step's reported result is available to later steps as {{steps.<id>.result}}")
	}
	if _, ok := spec["workspaces"]; ok {
		d.find(ImportCodeWorkspaces, ImportUnsupported, "", "", "pipeline workspaces are not carried; steps share nothing but their reported results")
	}
	tasks := map[string]map[string]any{}
	for _, key := range []string{"tasks", "finally"} {
		for _, t := range mapsOf(spec[key]) {
			if n := stringOf(t["name"]); n != "" {
				if _, dup := tasks[n]; !dup {
					tasks[n] = t
				}
			}
		}
	}
	for _, n := range pl.Nodes {
		tektonTask(d, ids[n.ID], n, tasks[n.ID])
	}
}

// tektonResultRe finds $(tasks.<name>.results.<r>) references.
var tektonResultRe = regexp.MustCompile(`\$\(tasks\.[A-Za-z0-9_-]+\.results\.`)

func tektonTask(d *ImportedDraft, id string, n workflowmodel.Node, t map[string]any) {
	src := n.ID
	if n.Kind == workflowmodel.NodeFinally {
		d.find(ImportCodeFinallyNotGuaranteed, ImportLossy, id, src,
			"Tekton runs this finally task after the pipeline whatever its outcome; this draft runs it only if every other step succeeded")
	}
	if len(n.When) > 0 {
		d.find(ImportCodeWhenExpression, ImportUnsupported, id, src, "when expressions are not carried; the step runs whenever its dependencies succeed")
	}
	if n.Matrix != nil {
		d.find(ImportCodeMatrix, ImportUnsupported, id, src, "matrix is not expanded: the step runs once, not once per combination")
	}
	if t == nil {
		d.find(ImportCodeIncomplete, ImportUnsupported, id, src, "the task's definition could not be matched in the file; its retries, timeout, secrets and other settings were not checked")
		return
	}
	if _, ok := t["workspaces"]; ok {
		d.find(ImportCodeWorkspaces, ImportUnsupported, id, src, "the task's workspaces are not carried")
	}
	if _, ok := t["onError"]; ok {
		d.find(ImportCodeOnError, ImportUnsupported, id, src, "onError is not carried; set on_failure on the step")
	}
	usesResults := false
	walkStringsIn(t["params"], func(s string) {
		if tektonResultRe.MatchString(s) {
			usesResults = true
		}
	})
	if usesResults {
		d.find(ImportCodeResults, ImportUnsupported, id, src, "the task reads another task's results; the ordering is kept, the values are not (use {{steps.<id>.result}} in the prompt)")
	}
	if ref := mapOf(t["taskRef"]); ref != nil {
		switch {
		case stringOf(ref["resolver"]) != "" || stringOf(ref["bundle"]) != "":
			d.find(ImportCodeRemoteTask, ImportInfo, id, src, fmt.Sprintf("the task is resolved remotely (%s); it was not fetched", clip(stripUserinfo(n.Ref), maxImportDetail)))
		case stringOf(ref["apiVersion"]) != "" && !strings.HasPrefix(stringOf(ref["apiVersion"]), "tekton.dev/"):
			d.find(ImportCodeCustomTask, ImportUnsupported, id, src, "custom task "+clip(stringOf(ref["apiVersion"]), maxImportDetail)+" is not carried")
		}
	}
	if _, ok := t["taskSpec"]; ok {
		d.find(ImportCodeStepCommands, ImportInfo, id, src, "the inline taskSpec's steps are not copied into the prompt; write what the agent should do")
	} else {
		d.find(ImportCodeStepCommands, ImportInfo, id, src, fmt.Sprintf("task %s is not copied into the prompt; write what the agent should do", clip(stripUserinfo(n.Ref), maxImportDetail)))
	}
	for _, name := range tektonSecretNames(t) {
		d.secretRef(id, src, name, "the task")
	}
	if v, ok := t["retries"]; ok {
		if st := d.step(id); st != nil {
			retries, isInt := intOf(v)
			switch {
			case !isInt || retries < 0:
				d.find(ImportCodeRetries, ImportLossy, id, src, "retries is not a number and was not carried")
			case retries >= MaxAttemptsLimit:
				d.find(ImportCodeRetries, ImportLossy, id, src, fmt.Sprintf("retries %d is capped at %d attempts", retries, MaxAttemptsLimit))
				st.Retry = &Retry{MaxAttempts: MaxAttemptsLimit}
			case retries > 0:
				st.Retry = &Retry{MaxAttempts: retries + 1}
			}
		}
	}
	if v, ok := t["timeout"]; ok {
		if st := d.step(id); st != nil {
			dur, err := time.ParseDuration(strings.TrimSpace(stringOf(v)))
			if err != nil {
				d.find(ImportCodeTimeout, ImportLossy, id, src, "timeout is not a duration and was not carried")
			} else {
				st.Timeout = importTimeout(d, id, src, dur)
			}
		}
	}
}

// tektonSecretNames lists the Secrets a task names: secretKeyRef and
// secretRef env sources, and secret workspace bindings, in an inline
// taskSpec or anywhere in the task.
func tektonSecretNames(t map[string]any) []string {
	set := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				switch k {
				case "secretKeyRef", "secretRef":
					if n := stringOf(mapOf(val)["name"]); n != "" {
						set[n] = true
					}
				case "secret":
					if n := stringOf(mapOf(val)["secretName"]); n != "" {
						set[n] = true
					}
				}
				walk(val)
			}
		case []any:
			for _, val := range x {
				walk(val)
			}
		}
	}
	walk(t)
	return sortedSet(set)
}

// ---- shared helpers ----

// importTimeout maps a source timeout into the step timeout range, or
// reports why it was not carried.
func importTimeout(d *ImportedDraft, id, src string, dur time.Duration) string {
	switch {
	case dur <= 0:
		d.find(ImportCodeTimeout, ImportLossy, id, src, "the timeout is not a positive duration and was not carried; the hive default applies")
		return ""
	case dur < MinStepTimeout:
		d.find(ImportCodeTimeout, ImportLossy, id, src, fmt.Sprintf("timeout %s is raised to the minimum %s", dur, MinStepTimeout))
		dur = MinStepTimeout
	case dur > MaxStepTimeout:
		d.find(ImportCodeTimeout, ImportLossy, id, src, fmt.Sprintf("timeout %s is lowered to the maximum %s", dur, MaxStepTimeout))
		dur = MaxStepTimeout
	}
	return dur.String()
}

// addParam appends a param, renaming it to a valid identifier, dropping a
// credential-looking default, and refusing duplicates and overflow.
func addParam(d *ImportedDraft, name string, p Param, seen map[string]bool) {
	clean := name
	if !paramNameRe.MatchString(clean) {
		clean = sanitizeParamName(name)
		d.find(ImportCodeParamRenamed, ImportInfo, "", name, fmt.Sprintf("param %q is %q in the source", clean, clip(name, maxImportDetail)))
	}
	if seen[clean] {
		d.find(ImportCodeParamRenamed, ImportUnsupported, "", name, fmt.Sprintf("param %q has the same name as another after renaming; this one was not carried", clean))
		return
	}
	if len(d.Workflow.Spec.Params) >= MaxParams {
		d.find(ImportCodeTooManyParams, ImportUnsupported, "", name, fmt.Sprintf("a task workflow has at most %d params; this one was not carried", MaxParams))
		return
	}
	seen[clean] = true
	p.Name = clean
	if p.Default != "" && looksSecret(clean, p.Default) {
		d.Findings = append(d.Findings, ImportFinding{Code: ImportCodeSecretDefault, Severity: ImportUnsupported, Path: d.Source.Path, Source: name,
			Detail:      "the default looks like a credential and was not carried; the param is required instead. Do not pass credentials as params.",
			Placeholder: "<secret:" + clean + ">"})
		p.Default = ""
		p.Required = true
	}
	if len(p.Default) > maxImportDefaultLen {
		d.Findings = append(d.Findings, ImportFinding{Code: ImportCodeParamDefault, Severity: ImportLossy, Path: d.Source.Path, Source: name,
			Detail: fmt.Sprintf("the default is longer than %d bytes and was not carried; the param is required instead", maxImportDefaultLen)})
		p.Default = ""
		p.Required = true
	}
	if p.Default != "" {
		p.Required = false
	}
	d.Workflow.Spec.Params = append(d.Workflow.Spec.Params, p)
}

// secretNameRe marks a param name that names a credential.
var secretNameRe = regexp.MustCompile(`(?i)(secret|token|passw|pwd|key|credential|auth|cert)`)

// secretValueRes are value shapes that are credentials whatever the name.
var secretValueRes = []*regexp.Regexp{
	regexp.MustCompile(`^(ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}$`),
	regexp.MustCompile(`^github_pat_[A-Za-z0-9_]{20,}$`),
	regexp.MustCompile(`^(AKIA|ASIA)[A-Z0-9]{16}$`),
	regexp.MustCompile(`^xox[abprs]-[A-Za-z0-9-]{10,}$`),
	regexp.MustCompile(`^sk-[A-Za-z0-9_-]{20,}$`),
	regexp.MustCompile(`^glpat-[A-Za-z0-9_-]{20,}$`),
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`^eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.`),
}

// looksSecret reports whether a param default should not be carried: the
// param's name says credential, or the value has a credential's shape.
func looksSecret(name, value string) bool {
	if secretNameRe.MatchString(name) {
		return true
	}
	v := strings.TrimSpace(value)
	for _, re := range secretValueRes {
		if re.MatchString(v) {
			return true
		}
	}
	return false
}

// secretNamesIn lists secrets.NAME references in every string under v.
func secretNamesIn(v any) []string {
	set := map[string]bool{}
	walkStringsIn(v, func(s string) {
		if !strings.Contains(s, "${{") {
			return
		}
		for _, name := range secretNamesInExpr(s) {
			set[name] = true
		}
	})
	return sortedSet(set)
}

// ghaBareSecretRe finds a bare secrets context (toJSON(secrets)).
var ghaBareSecretRe = regexp.MustCompile(`\bsecrets\b`)

// secretNamesInExpr lists secret references in an expression, with or
// without ${{ }}; "*" stands for the whole secrets context.
func secretNamesInExpr(expr string) []string {
	set := map[string]bool{}
	for _, m := range ghaSecretRe.FindAllStringSubmatch(expr, -1) {
		name := m[1]
		if name == "" {
			name = m[2]
		}
		if name != "" {
			set[clip(name, maxImportDetail)] = true
		}
	}
	if len(set) == 0 && ghaBareSecretRe.MatchString(expr) {
		set["*"] = true
	}
	return sortedSet(set)
}

// userinfoRe matches the user:password@ part of a URL.
var userinfoRe = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/@\s]+@`)

// stripUserinfo removes credentials from any URL in s.
func stripUserinfo(s string) string { return userinfoRe.ReplaceAllString(s, "$1") }

func walkStringsIn(v any, fn func(string)) {
	switch x := v.(type) {
	case string:
		fn(x)
	case map[string]any:
		for _, val := range x {
			walkStringsIn(val, fn)
		}
	case []any:
		for _, val := range x {
			walkStringsIn(val, fn)
		}
	}
}

// sanitizeID makes s a valid step or workflow id.
func sanitizeID(s string) string {
	out := workflowmodel.Slug(s)
	if len(out) > MaxNameLen {
		out = strings.TrimRight(out[:MaxNameLen], "-")
	}
	if out == "" {
		out = "x"
	}
	return out
}

// uniqueID returns id, or id-2, id-3... when taken, within MaxNameLen.
func uniqueID(id string, used map[string]bool) string {
	candidate := id
	for n := 2; used[candidate]; n++ {
		suffix := "-" + strconv.Itoa(n)
		base := id
		if len(base)+len(suffix) > MaxNameLen {
			base = strings.TrimRight(base[:MaxNameLen-len(suffix)], "-")
		}
		candidate = base + suffix
	}
	used[candidate] = true
	return candidate
}

// paramInvalidRe matches characters a param name cannot hold.
var paramInvalidRe = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

func sanitizeParamName(s string) string {
	out := strings.Trim(paramInvalidRe.ReplaceAllString(s, "_"), "_-")
	if out == "" || !(out[0] == '_' || (out[0] >= 'A' && out[0] <= 'Z') || (out[0] >= 'a' && out[0] <= 'z')) {
		out = "p_" + out
	}
	if len(out) > MaxNameLen {
		out = out[:MaxNameLen]
	}
	return out
}

// clip shortens s to at most n bytes on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "..."
}

func mapOf(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func mapsOf(v any) []map[string]any {
	list, _ := v.([]any)
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func stringOf(v any) string {
	s, _ := v.(string)
	return s
}

// scalarString renders a YAML scalar default as text.
func scalarString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return ""
}

func intOf(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case float64:
		if x == float64(int(x)) {
			return int(x), true
		}
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(x))
		return n, err == nil
	}
	return 0, false
}

// minutesOf reads timeout-minutes; an expression or junk is zero, which
// importTimeout reports.
func minutesOf(v any) time.Duration {
	switch x := v.(type) {
	case int:
		if x > maxImportMinutes {
			x = maxImportMinutes
		}
		return time.Duration(x) * time.Minute
	case float64:
		if x > maxImportMinutes {
			x = maxImportMinutes
		}
		return time.Duration(x * float64(time.Minute))
	}
	return 0
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedSet(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
