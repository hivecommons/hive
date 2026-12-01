// Package spektacular is the Hive side of the Spektacular stage runner
// (hivecommons/hive#8303). It shells out to the `spektacular` CLI, parses the
// top-level `spektacular status <name> --format json` report (the per-kind
// `spec status` / `plan status` verbs were removed upstream in 0.25.0,
// hivecommons/hive#20838), and advances a run's lease stage when the artifact
// reaches `document_status: final`.
//
// Contract boundary: Hive never opens a Spektacular file. Every fact about an
// artifact arrives through Exec, which is the only seam to the outside world,
// so tests drive the engine with a fake and production wires BinaryExec. The
// Hive-owned stage observer that drives this engine lives in pkg/planengine
// (ADR-0021).
package spektacular

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/planengine"
	"github.com/hivecommons/hive/pkg/worksource"
)

// PinnedVersion is the one spektacular release Hive is built against and the
// images install (ARG SPEKTACULAR_VERSION in src/Dockerfile and
// src/Dockerfile.contributor, documented in src/docs/cli-pins.md). It is the
// newest release that serves both runs (this package) and Inbox -> RFC
// (`publish`, added in 0.30.0). pin_test.go fails when a Dockerfile or the
// docs disagree with it, so a bump has to touch all of them together.
const PinnedVersion = "0.35.0"

// Artifact kinds the runner observes. They are the neutral kinds the stage
// observer asks about (ADR-0021).
const (
	KindSpec = planengine.KindSpec
	KindPlan = planengine.KindPlan
)

// CLI words the runner invokes (spektacular PinnedVersion):
//
//	spektacular status <name> --format json   one report for a spec and its plan
//	spektacular plan file read <name> plan    the plan document, raw markdown
//	spektacular spec file read <name>         the spec document, raw markdown
//	spektacular <spec|plan> file list         artifact ids, for slug resolution
//
// `status` defaults to a human-readable tree, so `--format json` is always
// passed. The `file` verbs address a plan document as two arguments, the
// feature name and the document name; a joined `<name>/plan.md` is refused
// with unexpected_extension since 0.25.0.
const (
	verbStatus   = "status"
	verbFile     = "file"
	verbRead     = "read"
	flagFormat   = "--format"
	formatJSON   = "json"
	planDocument = "plan"
)

// Error codes the runner recognises in the JSON error envelope printed with
// a non-zero exit. `artifact_not_found` is what `status` emits for a name
// that is no epic, spec or plan; `not_found` is what the `file` verbs emit
// for the same condition. Anything else is surfaced as a VerbError.
const (
	errorCodeArtifactNotFound = "artifact_not_found"
	errorCodeNotFound         = "not_found"
	// The `file` verbs address documents without the extension and reject
	// `<name>.md` / `<name>/plan.md` with this code.
	errorCodeUnexpectedExtension = "unexpected_extension"
)

// Task execution types in the status report (spektacular
// internal/plantask.Execution) and the Hive task-list values they map to.
const (
	statusExecutionAgent   = "agent"
	statusExecutionHuman   = "human"
	executionAgentSuitable = "agent_suitable"
	executionHumanRequired = "human_required"
)

// Artifact name normalisation. Every Spektacular verb addresses a spec and
// its plan by the feature's bare name, the name the workflow records in
// `data.name`; a lease minted from an older file address (`<name>.md`,
// `<name>/plan.md`) is reduced to it before it reaches the CLI. The bare name
// is the join key across spec, plan and implement.
const (
	artifactPathSeparator   = "/"
	artifactExtMarkdown     = ".md"
	artifactExtMarkdownLong = ".markdown"
)

// ArtifactKey reduces any spelling of an artifact address to the bare name
// Spektacular's verbs accept and the workflow state records:
// `000057_git-commit.md`, `000057_git-commit/plan.md` and `000057_git-commit`
// all resolve to `000057_git-commit`. Only the markdown document extensions
// are stripped, so a name that legitimately carries a dot is left alone.
func ArtifactKey(name string) string {
	key := strings.TrimSpace(name)
	// `<name>/plan.md`: drop the document segment, but only when it is a
	// markdown document, so an issue-style key such as `org/repo#42` is
	// left alone.
	if i := strings.LastIndex(key, artifactPathSeparator); i >= 0 && hasMarkdownExt(key[i+1:]) {
		key = key[:i]
	}
	if ext := markdownExt(key); ext != "" {
		key = key[:len(key)-len(ext)]
	}
	return strings.TrimSpace(key)
}

// RunArtifactName turns a worksource run key (owner/repo#N or
// owner/repo!EXTERNAL) into a Spektacular-safe slug. Legacy file-address keys
// should continue through ArtifactKey instead.
func RunArtifactName(runKey string) string {
	ref, ok := worksource.ParseKey(runKey)
	if !ok || ref.Repo == "" {
		return ArtifactKey(runKey)
	}
	return ref.ArtifactSlug()
}

// markdownExt returns the markdown extension name carries, or "".
func markdownExt(name string) string {
	lower := strings.ToLower(name)
	for _, ext := range []string{artifactExtMarkdown, artifactExtMarkdownLong} {
		if strings.HasSuffix(lower, ext) {
			return ext
		}
	}
	return ""
}

func hasMarkdownExt(name string) bool { return markdownExt(name) != "" }

// statusReport is the subset of the `spektacular status --format json`
// report (spektacular internal/status.Report) the runner reads. Whatever
// name is asked for, the report carries a specs list (one entry for a
// standalone spec, every member for a spec in an epic), each with its plan
// (null until one is written) and, for a task-format plan, its tasks.
type statusReport struct {
	Workflow  *statusWorkflow `json:"workflow"`
	Requested string          `json:"requested"`
	Specs     []statusSpec    `json:"specs"`
}

// statusWorkflow is the workflow in progress, when it works on one of the
// reported specs or plans.
type statusWorkflow struct {
	Kind           string   `json:"kind"`
	Name           string   `json:"name"`
	CurrentStep    string   `json:"current_step"`
	CompletedSteps []string `json:"completed_steps"`
	UpdatedAt      flexTime `json:"updated_at"`
}

type statusSpec struct {
	Name           string      `json:"name"`
	DocumentStatus string      `json:"document_status"`
	CurrentStep    string      `json:"current_step"`
	Plan           *statusPlan `json:"plan"`
}

type statusPlan struct {
	Name           string       `json:"name"`
	DocumentStatus string       `json:"document_status"`
	CurrentStep    string       `json:"current_step"`
	Tasks          []statusTask `json:"tasks"`
}

// statusTask is spektacular internal/plantask.ExportTask.
type statusTask struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Repo  struct {
		Name     string `json:"name"`
		Location string `json:"location"`
	} `json:"repo"`
	DependsOn []string `json:"depends_on"`
	Execution struct {
		Type string `json:"type"`
	} `json:"execution"`
}

// flexTime decodes an RFC3339 timestamp that may also be absent, null or the
// empty string, all of which mean "unknown" (the zero time).
type flexTime struct{ time.Time }

func (t *flexTime) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		t.Time = time.Time{}
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return err
	}
	s = strings.TrimSpace(s)
	if s == "" {
		t.Time = time.Time{}
		return nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return err
	}
	t.Time = parsed
	return nil
}

// planTaskRepo picks the owner/repo spelling from a task's repo object: name
// when it already is owner/repo, otherwise a GitHub location, otherwise name.
func planTaskRepo(name, location string) string {
	name = strings.TrimSpace(name)
	if strings.Contains(name, "/") {
		return name
	}
	loc := strings.TrimSpace(location)
	for _, prefix := range []string{"https://github.com/", "http://github.com/", "git@github.com:", "github.com/"} {
		loc = strings.TrimPrefix(loc, prefix)
	}
	loc = strings.TrimSuffix(strings.TrimSuffix(loc, "/"), ".git")
	if parts := strings.Split(loc, "/"); len(parts) == 2 && parts[0] != "" && parts[1] != "" && !strings.Contains(loc, ":") {
		return loc
	}
	return name
}

// ExecFunc runs the spektacular CLI with args in dir and returns its stdout. A
// non-zero exit must be returned as a non-nil error while stdout is still
// returned, so the caller can read the JSON error envelope the contract
// promises. dir may be empty for direct unit tests and probes; the stage
// runner always supplies the repo checkout/worktree that owns the artifact.
type ExecFunc func(ctx context.Context, dir string, args []string) ([]byte, error)

// Runner is the CLI client behind the Spektacular Engine: it invokes the
// verbs, classifies the JSON error envelopes and normalises artifact names.
// It holds no lease state; the poll loop that does is the Hive-owned stage
// observer in pkg/planengine (ADR-0021).
type Runner struct {
	// Exec is the only path to the outside world.
	Exec ExecFunc
}

const binaryExecTimeout = 30 * time.Second
const binaryExecWaitDelay = time.Second

// BinaryExec returns an ExecFunc with a per-invocation deadline, including when
// its caller has no deadline. Earlier caller deadlines still take precedence.
func BinaryExec(binary string) ExecFunc {
	return binaryExec(binary, binaryExecTimeout, binaryExecWaitDelay)
}

func binaryExec(binary string, timeout, waitDelay time.Duration) ExecFunc {
	return func(ctx context.Context, dir string, args []string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, args...)
		// Descendants may inherit the output pipes after the CLI is killed.
		cmd.WaitDelay = waitDelay
		if strings.TrimSpace(dir) != "" {
			cmd.Dir = dir
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err != nil {
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			return stdout.Bytes(), fmt.Errorf("spektacular %s: %w (stderr: %s)",
				strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
		return stdout.Bytes(), nil
	}
}

// StreamExec returns a long-lived spektacular child supervisor for the
// line-oriented verbs (`spektacular meeting --from stdin --format jsonl`,
// hivecommons/hive#18291): stdin and stdout are pipes carrying one JSON
// object per line, stderr goes to the logger, a child that dies early is
// restarted with backoff, and Close ends it. See Stream.
func StreamExec(binary string, args []string, opts StreamOptions) *Stream {
	return newStream(binary, args, opts)
}

// errorEnvelope is the JSON error shape every Spektacular failure is
// expressed in (internal/output.ErrorResponse):
//
//	{"error":true,"code":"artifact_not_found","message":"...",
//	 "resource":"<name>","next_action":"..."}
//
// Successful results carry `"error":false` instead. Error may be a bool (the
// current CLI) or, defensively, a string message (the pre-#45 assumption).
type errorEnvelope struct {
	Error      json.RawMessage `json:"error"`
	Code       string          `json:"code"`
	Message    string          `json:"message"`
	Resource   string          `json:"resource"`
	NextAction string          `json:"next_action"`
}

// parseErrorEnvelope decodes data as an error envelope. ok is false when the
// bytes are not an envelope that says something went wrong: not JSON, no
// `error` member, or `error:false`. message is the human text, taken from
// `message` or, for a string-valued `error`, from that string.
func parseErrorEnvelope(data []byte) (env errorEnvelope, message string, ok bool) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || json.Unmarshal(trimmed, &env) != nil || len(env.Error) == 0 {
		return env, "", false
	}
	var isErr bool
	if json.Unmarshal(env.Error, &isErr) == nil {
		if !isErr {
			return env, "", false
		}
		message = env.Message
		if message == "" {
			message = env.Code
		}
		return env, message, message != "" || env.Code != ""
	}
	var text string
	if json.Unmarshal(env.Error, &text) == nil && text != "" {
		message = env.Message
		if message == "" {
			message = text
		}
		return env, message, true
	}
	return env, "", false
}

// Status invokes `spektacular status <name> --format json` and returns the
// spec, or its plan, named name. kind must be KindSpec or KindPlan; name is
// reduced to its bare artifact name with ArtifactKey before it reaches the
// CLI.
func (r *Runner) Status(ctx context.Context, kind, name string) (ArtifactStatus, error) {
	return r.statusInDir(ctx, "", kind, name)
}

func (r *Runner) statusInDir(ctx context.Context, dir, kind, name string) (ArtifactStatus, error) {
	if err := validateKind(kind); err != nil {
		return ArtifactStatus{}, err
	}
	name = ArtifactKey(name)
	if name == "" {
		return ArtifactStatus{}, &ContractError{Kind: kind, Reason: "empty artifact name"}
	}
	report, err := r.statusReportInDir(ctx, dir, kind, name)
	if err != nil {
		return ArtifactStatus{}, err
	}
	return report.artifact(kind, name)
}

// statusReportInDir runs `spektacular status <name> --format json` in dir
// and decodes it.
func (r *Runner) statusReportInDir(ctx context.Context, dir, kind, name string) (statusReport, error) {
	out, execErr := r.execInDir(ctx, dir, []string{verbStatus, name, flagFormat, formatJSON})
	if execErr != nil {
		return statusReport{}, classifyExecError(kind, name, out, execErr)
	}
	trimmed := bytes.TrimSpace(out)
	if env, message, isErr := parseErrorEnvelope(trimmed); isErr {
		// A zero exit that still carries error:true is an envelope, not a
		// report; classify it the same way a non-zero exit would be.
		return statusReport{}, classifyEnvelope(kind, name, env, message)
	}
	var report statusReport
	if err := json.Unmarshal(trimmed, &report); err != nil {
		return statusReport{}, &ContractError{Kind: kind, Name: name, Reason: "status is not valid JSON", Err: err}
	}
	return report, nil
}

// spec returns the report's entry for the spec named name. A report that
// does not list it (the name resolved to an epic, or a plan whose frontmatter
// names another spec) is a contract error: the lease is bound to the name it
// was minted with and must never silently rebind (#8227).
func (rep statusReport) spec(kind, name string) (statusSpec, error) {
	for _, s := range rep.Specs {
		if ArtifactKey(s.Name) == name {
			return s, nil
		}
	}
	return statusSpec{}, &ContractError{Kind: kind, Name: name, Reason: fmt.Sprintf("status report lists no spec named %q", name)}
}

// plan returns the plan of the spec named name. A spec with no plan yet is
// NotFoundError, as a missing artifact is.
func (rep statusReport) plan(name string) (statusPlan, error) {
	s, err := rep.spec(KindPlan, name)
	if err != nil {
		return statusPlan{}, err
	}
	if s.Plan == nil {
		return statusPlan{}, &NotFoundError{Kind: KindPlan, Name: name, Message: fmt.Sprintf("spec %q has no plan yet", name)}
	}
	if ArtifactKey(s.Plan.Name) != name {
		return statusPlan{}, &ContractError{Kind: KindPlan, Name: name, Reason: fmt.Sprintf("plan %q does not match requested %q", s.Plan.Name, name)}
	}
	return *s.Plan, nil
}

// artifact reduces the report to the one document the lease is bound to.
func (rep statusReport) artifact(kind, name string) (ArtifactStatus, error) {
	var docStatus, step string
	if kind == KindPlan {
		p, err := rep.plan(name)
		if err != nil {
			return ArtifactStatus{}, err
		}
		docStatus, step = p.DocumentStatus, p.CurrentStep
	} else {
		s, err := rep.spec(kind, name)
		if err != nil {
			return ArtifactStatus{}, err
		}
		docStatus, step = s.DocumentStatus, s.CurrentStep
	}
	st := ArtifactStatus{Kind: kind, Name: name, CurrentStep: step}
	switch DocumentStatus(docStatus) {
	case "":
		// A document with no frontmatter yet reports no document_status; it
		// is still being written and can never be final.
		st.DocumentStatus = DocumentDraft
	case DocumentDraft, DocumentFinal, DocumentStale, DocumentSuperseded, DocumentArchived:
		st.DocumentStatus = DocumentStatus(docStatus)
	default:
		return ArtifactStatus{}, &ContractError{Kind: kind, Name: name, Reason: fmt.Sprintf("unknown document_status %q", docStatus)}
	}
	if w := rep.Workflow; w != nil && w.Kind == kind && ArtifactKey(w.Name) == name {
		st.CompletedSteps = append([]string(nil), w.CompletedSteps...)
		st.UpdatedAt = w.UpdatedAt.Time
	}
	return st, nil
}

// ResolveArtifact returns the concrete Spektacular artifact id for a run slug.
// Spektacular v0.22 timestamps file-backed artifact ids
// (`20260925163042-<slug>`), while Hive admissions start from the stable slug.
// The runner accepts either an exact match or the newest id ending in "-<slug>".
func (r *Runner) ResolveArtifact(ctx context.Context, dir, kind, slug string) (string, error) {
	if err := validateKind(kind); err != nil {
		return "", err
	}
	slug = ArtifactKey(slug)
	if slug == "" {
		return "", &ContractError{Kind: kind, Reason: "empty artifact name"}
	}
	candidates := map[string]time.Time{}
	listed, listErr := r.artifactsFromFileList(ctx, dir, kind)
	for id, mt := range listed {
		if artifactMatchesSlug(id, slug) {
			candidates[id] = mt
		}
	}
	for id, mt := range artifactsFromProjectFiles(dir, kind) {
		if artifactMatchesSlug(id, slug) {
			if prev, ok := candidates[id]; !ok || mt.After(prev) {
				candidates[id] = mt
			}
		}
	}
	if len(candidates) == 0 {
		if listErr != nil {
			return "", fmt.Errorf("listing %s artifacts: %w", kind, listErr)
		}
		return "", &NotFoundError{Kind: kind, Name: slug, Message: "no matching artifact id found"}
	}
	type candidate struct {
		id string
		mt time.Time
	}
	list := make([]candidate, 0, len(candidates))
	for id, mt := range candidates {
		list = append(list, candidate{id: id, mt: mt})
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].mt.Equal(list[j].mt) {
			return list[i].mt.After(list[j].mt)
		}
		return list[i].id > list[j].id
	})
	return list[0].id, nil
}

// artifactMatchesSlug accepts the bare slug plus both Spektacular id
// schemes: timestamp (`<id>-<slug>`) and counter (`000001_<slug>`).
func artifactMatchesSlug(id, slug string) bool {
	id = ArtifactKey(id)
	slug = ArtifactKey(slug)
	return id == slug || strings.HasSuffix(id, "-"+slug) || strings.HasSuffix(id, "_"+slug)
}

func (r *Runner) artifactsFromFileList(ctx context.Context, dir, kind string) (map[string]time.Time, error) {
	out, err := r.execInDir(ctx, dir, []string{kind, verbFile, "list"})
	if err != nil {
		return nil, err
	}
	var raw any
	if err := json.Unmarshal(bytes.TrimSpace(out), &raw); err != nil {
		return nil, err
	}
	ids := map[string]time.Time{}
	collectArtifactStrings(raw, ids)
	return ids, nil
}

func collectArtifactStrings(v any, ids map[string]time.Time) {
	switch x := v.(type) {
	case string:
		if id := artifactIDFromPath(x); id != "" {
			ids[id] = time.Time{}
		}
	case []any:
		for _, elem := range x {
			collectArtifactStrings(elem, ids)
		}
	case map[string]any:
		for _, key := range []string{"artifact_id", "id", "name", "path", "file"} {
			if s, ok := x[key].(string); ok {
				if id := artifactIDFromPath(s); id != "" {
					ids[id] = time.Time{}
				}
			}
		}
		for _, elem := range x {
			collectArtifactStrings(elem, ids)
		}
	}
}

func artifactsFromProjectFiles(dir, kind string) map[string]time.Time {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	roots := []string{}
	switch kind {
	case KindSpec:
		roots = []string{filepath.Join(dir, ".spektacular", "specs"), filepath.Join(dir, ".spektacular", "spec")}
	case KindPlan:
		roots = []string{filepath.Join(dir, ".spektacular", "plans"), filepath.Join(dir, ".spektacular", "plan")}
	}
	out := map[string]time.Time{}
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d == nil || d.IsDir() {
				return nil
			}
			id := artifactIDFromPath(strings.TrimPrefix(path, root+string(filepath.Separator)))
			if id == "" {
				return nil
			}
			if info, statErr := d.Info(); statErr == nil {
				out[id] = info.ModTime()
			} else {
				out[id] = time.Time{}
			}
			return nil
		})
	}
	return out
}

func artifactIDFromPath(path string) string {
	path = filepath.ToSlash(strings.TrimSpace(path))
	if path == "" {
		return ""
	}
	if strings.HasSuffix(path, "/plan.md") || strings.HasSuffix(path, "/plan.markdown") {
		return ArtifactKey(path)
	}
	base := path
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	return ArtifactKey(base)
}

// errPlanWithoutTasks marks a plan the status report gives no task list for:
// one written before Spektacular's task format, whose work is phases.
var errPlanWithoutTasks = errors.New("plan has no task structure")

// ExportPlan returns the structured task list of a plan from
// `spektacular status <name> --format json` (specs[].plan.tasks, the same
// tasks the removed `plan export` printed). A plan that is no longer final
// when the list is read is a ContractError; a final plan without task
// structure is a ContractError wrapping errPlanWithoutTasks.
func (r *Runner) ExportPlan(ctx context.Context, name string) (Plan, error) {
	return r.exportPlanInDir(ctx, "", name)
}

func (r *Runner) exportPlanInDir(ctx context.Context, dir, name string) (Plan, error) {
	name = ArtifactKey(name)
	if name == "" {
		return Plan{}, &ContractError{Kind: KindPlan, Reason: "empty artifact name"}
	}
	report, err := r.statusReportInDir(ctx, dir, KindPlan, name)
	if err != nil {
		return Plan{}, err
	}
	p, err := report.plan(name)
	if err != nil {
		return Plan{}, err
	}
	if DocumentStatus(p.DocumentStatus) != DocumentFinal {
		// The task list is read after the poll saw final; a plan that moved
		// back to draft or stale in between is not imported, and is not
		// errPlanWithoutTasks, so the plan-document fallback never runs for
		// it either (hivecommons/hive#20858, as v5 #20845).
		return Plan{}, &ContractError{Kind: KindPlan, Name: name, Reason: fmt.Sprintf("plan is %q, not final, when its task list was read", p.DocumentStatus)}
	}
	if len(p.Tasks) == 0 {
		return Plan{}, &ContractError{Kind: KindPlan, Name: name, Reason: "status report carries no plan tasks", Err: errPlanWithoutTasks}
	}
	plan := Plan{Kind: KindPlan, Name: name, Tasks: make([]PlanTask, 0, len(p.Tasks))}
	for _, t := range p.Tasks {
		execution, err := taskExecution(t.Execution.Type)
		if err != nil {
			return Plan{}, &ContractError{Kind: KindPlan, Name: name, Reason: fmt.Sprintf("task %q", t.ID), Err: err}
		}
		plan.Tasks = append(plan.Tasks, PlanTask{
			ID:        t.ID,
			Ref:       t.ID,
			Repo:      planTaskRepo(t.Repo.Name, t.Repo.Location),
			Title:     t.Title,
			DependsOn: append([]string(nil), t.DependsOn...),
			Execution: execution,
		})
	}
	return plan, nil
}

// taskExecution maps a status task's execution type to Hive's task-list
// value. An unknown type is refused rather than defaulted, so a task meant
// for a person is never handed to an agent.
func taskExecution(kind string) (string, error) {
	switch strings.TrimSpace(kind) {
	case statusExecutionAgent:
		return executionAgentSuitable, nil
	case statusExecutionHuman:
		return executionHumanRequired, nil
	}
	return "", fmt.Errorf("unknown execution type %q", kind)
}

// ExportPlanWithFallback takes the task list from the status report and,
// for a plan without task structure, falls back to the plan document read
// through `spektacular plan file read <name> plan`, so the CLI still owns
// store access.
func (r *Runner) ExportPlanWithFallback(ctx context.Context, name string) (Plan, error) {
	return r.exportPlanWithFallbackInDir(ctx, "", name)
}

func (r *Runner) exportPlanWithFallbackInDir(ctx context.Context, dir, name string) (Plan, error) {
	plan, err := r.exportPlanInDir(ctx, dir, name)
	if err == nil || !errors.Is(err, errPlanWithoutTasks) {
		return plan, err
	}
	fallback, fallbackErr := r.exportPlanFallbackInDir(ctx, dir, name)
	if fallbackErr == nil {
		return fallback, nil
	}
	return Plan{}, fmt.Errorf("%w; fallback failed: %v", err, fallbackErr)
}

// ExportPlanFallback reads the plan document and parses its phases (a
// Spektacular-native plan) or Hive's task-list convention, lines like
// `- [T1] Title (repo: owner/repo) (depends: T0) [agent_suitable]`.
func (r *Runner) ExportPlanFallback(ctx context.Context, name string) (Plan, error) {
	return r.exportPlanFallbackInDir(ctx, "", name)
}

// ReadSpec reads the body of a spec through `spektacular spec file read`.
func (r *Runner) ReadSpec(ctx context.Context, name string) (string, error) {
	return r.readSpecInDir(ctx, "", name)
}

func (r *Runner) readSpecInDir(ctx context.Context, dir, name string) (string, error) {
	name = ArtifactKey(name)
	if name == "" {
		return "", &ContractError{Kind: KindSpec, Reason: "empty artifact name"}
	}
	out, err := r.readSpecFileInDir(ctx, dir, name, name+".md")
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func (r *Runner) exportPlanFallbackInDir(ctx context.Context, dir, name string) (Plan, error) {
	name = ArtifactKey(name)
	if name == "" {
		return Plan{}, &ContractError{Kind: KindPlan, Reason: "empty artifact name"}
	}
	out, err := r.execRead(ctx, dir, KindPlan, name, []string{KindPlan, verbFile, verbRead, name, planDocument})
	if err != nil {
		return Plan{}, err
	}
	return ParsePlanMarkdown(name, out)
}

func (r *Runner) readSpecFileInDir(ctx context.Context, dir, name, path string) ([]byte, error) {
	return r.readFileInDir(ctx, dir, KindSpec, name, path)
}

// readFileInDir reads path through `<kind> file read`. The pinned CLI
// addresses documents without the extension and rejects `<name>.md` with
// unexpected_extension, so a read spelled with one is retried once without it.
func (r *Runner) readFileInDir(ctx context.Context, dir, kind, name, path string) ([]byte, error) {
	out, err := r.readFileOnceInDir(ctx, dir, kind, name, path)
	if err == nil || !isUnexpectedExtension(err) {
		return out, err
	}
	bare := strings.TrimSuffix(path, filepath.Ext(path))
	if bare == path || bare == "" {
		return out, err
	}
	return r.readFileOnceInDir(ctx, dir, kind, name, bare)
}

func (r *Runner) readFileOnceInDir(ctx context.Context, dir, kind, name, path string) ([]byte, error) {
	return r.execRead(ctx, dir, kind, name, []string{kind, verbFile, verbRead, path})
}

// execRead runs a `file read` argv, which prints the document's raw bytes on
// success and a JSON error envelope on failure.
func (r *Runner) execRead(ctx context.Context, dir, kind, name string, args []string) ([]byte, error) {
	out, execErr := r.execInDir(ctx, dir, args)
	if execErr != nil {
		return nil, classifyExecError(kind, name, out, execErr)
	}
	trimmed := bytes.TrimSpace(out)
	if env, message, isErr := parseErrorEnvelope(trimmed); isErr {
		return nil, classifyEnvelope(kind, name, env, message)
	}
	return out, nil
}

func isUnexpectedExtension(err error) bool {
	var ve *VerbError
	return errors.As(err, &ve) && strings.EqualFold(ve.Code, errorCodeUnexpectedExtension)
}

var markdownTaskLine = regexp.MustCompile(`^\s*(?:[-*]|\d+\.)\s+(?:\[[ xX]\]\s+)?(?:\[([^\]]+)\]\s+)?(.+?)\s*$`)

// ParsePlanMarkdown parses Hive's plan.md fallback convention into the same
// structured plan shape as ExportPlan. It intentionally accepts only a
// small task-list subset so accidental prose does not become implement work.
func ParsePlanMarkdown(name string, data []byte) (Plan, error) {
	name = ArtifactKey(name)
	if name == "" {
		return Plan{}, &ContractError{Kind: KindPlan, Reason: "empty artifact name"}
	}
	body := stripFrontmatter(data)
	if tasks := parseSpektacularPhases(body); len(tasks) > 0 {
		return Plan{Kind: KindPlan, Name: name, Tasks: tasks}, nil
	}
	var tasks []PlanTask
	for _, line := range strings.Split(string(body), "\n") {
		m := markdownTaskLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		title := strings.TrimSpace(m[2])
		execution := trailingBracketValue(&title)
		depends := parenListValue(&title, "depends")
		repo := parenValue(&title, "repo")
		title = strings.TrimSpace(title)
		if title == "" {
			continue
		}
		ref := strings.TrimSpace(m[1])
		if ref == "" {
			ref = fmt.Sprintf("T%d", len(tasks)+1)
		}
		tasks = append(tasks, PlanTask{Ref: ref, ID: ref, Title: title, Repo: repo, DependsOn: depends, Execution: execution})
	}
	if len(tasks) == 0 {
		return Plan{}, &ContractError{Kind: KindPlan, Name: name, Reason: "plan.md carries no task-list entries"}
	}
	return Plan{Kind: KindPlan, Name: name, Tasks: tasks}, nil
}

// spekPhaseHeading matches the phase headings Spektacular's own plan template
// writes under "## Milestones & Phases":
//
//	#### - [ ] Phase 1.1: Port the dashboards domain to `handlers.Registrar`
//
// The checkbox is optional and the heading depth is not fixed.
var spekPhaseHeading = regexp.MustCompile(`^\s*#{2,6}\s*(?:[-*]\s*)?(?:\[[ xX]\]\s*)?Phase\s+(\d+(?:\.\d+)*)\s*[:.\-—]\s*(.+?)\s*$`)

var spekPhaseRepo = regexp.MustCompile(`^\s*\**Repo\**\s*:\**\s*(.+?)\s*$`)

// parseSpektacularPhases reads a Spektacular-native plan.md, where the unit
// of implement work is a Phase heading rather than a task bullet. Every other
// bullet in that document (component breakdowns, acceptance criteria) is
// prose and must not become implement work, so when phase headings exist
// they are the only source of tasks. Phases execute in document order, each
// depending on its predecessor, mirroring `spektacular implement`.
func parseSpektacularPhases(body []byte) []PlanTask {
	var tasks []PlanTask
	var cur *PlanTask
	for _, line := range strings.Split(string(body), "\n") {
		if m := spekPhaseHeading.FindStringSubmatch(line); m != nil {
			task := PlanTask{Ref: "P" + m[1], ID: "P" + m[1], Title: strings.TrimSpace(m[2]), Execution: "agent_suitable"}
			if n := len(tasks); n > 0 {
				task.DependsOn = []string{tasks[n-1].Ref}
			}
			tasks = append(tasks, task)
			cur = &tasks[len(tasks)-1]
			continue
		}
		if cur == nil || cur.Repo != "" {
			continue
		}
		if m := spekPhaseRepo.FindStringSubmatch(line); m != nil {
			repo := strings.Trim(strings.TrimSpace(m[1]), "`*")
			// Spek writes the bare project name ("console"); only a
			// fully-qualified owner/repo can override the run's repo.
			if strings.Count(repo, "/") == 1 && !strings.ContainsAny(repo, " \t") {
				cur.Repo = repo
			}
		}
	}
	return tasks
}

func stripFrontmatter(data []byte) []byte {
	text := string(data)
	if !strings.HasPrefix(text, "---\n") && !strings.HasPrefix(text, "---\r\n") {
		return data
	}
	lines := strings.SplitAfter(text, "\n")
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			return []byte(strings.Join(lines[i+1:], ""))
		}
	}
	return data
}

func trailingBracketValue(title *string) string {
	s := strings.TrimSpace(*title)
	if !strings.HasSuffix(s, "]") {
		return ""
	}
	start := strings.LastIndex(s, "[")
	if start < 0 {
		return ""
	}
	value := strings.TrimSpace(s[start+1 : len(s)-1])
	switch value {
	case executionAgentSuitable, executionHumanRequired:
		*title = strings.TrimSpace(s[:start])
		return value
	default:
		return ""
	}
}

func parenValue(title *string, key string) string {
	s := *title
	needle := "(" + key + ":"
	start := strings.LastIndex(strings.ToLower(s), needle)
	if start < 0 {
		return ""
	}
	end := strings.Index(s[start:], ")")
	if end < 0 {
		return ""
	}
	end += start
	value := strings.TrimSpace(s[start+len(needle) : end])
	*title = strings.TrimSpace(s[:start] + s[end+1:])
	return value
}

func parenListValue(title *string, key string) []string {
	value := parenValue(title, key)
	if value == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if item := strings.TrimSpace(part); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func (r *Runner) execInDir(ctx context.Context, dir string, args []string) ([]byte, error) {
	if r == nil || r.Exec == nil {
		return nil, errors.New("spektacular: runner has no Exec")
	}
	return r.Exec(ctx, dir, args)
}

func validateKind(kind string) error {
	switch kind {
	case KindSpec, KindPlan:
		return nil
	}
	return &ContractError{Kind: kind, Reason: "unsupported artifact kind"}
}

// classifyExecError turns a non-zero exit into the typed error the contract
// implies: a JSON error envelope with code artifact_not_found or not_found
// (or a message saying so) is a NotFoundError, any other envelope is a
// VerbError, and a non-JSON stdout is a ContractError wrapping the exec
// failure.
func classifyExecError(kind, name string, out []byte, execErr error) error {
	env, message, ok := parseErrorEnvelope(out)
	if !ok {
		return &ContractError{Kind: kind, Name: name, Reason: "non-zero exit without a JSON error envelope", Err: execErr}
	}
	return classifyEnvelope(kind, name, env, message)
}

func classifyEnvelope(kind, name string, env errorEnvelope, message string) error {
	switch {
	case env.Code == errorCodeArtifactNotFound, env.Code == errorCodeNotFound,
		strings.Contains(strings.ToLower(message), "not found"):
		return &NotFoundError{Kind: kind, Name: name, Message: message}
	}
	return &VerbError{Kind: kind, Name: name, Code: env.Code, Message: message}
}

func isNotFound(err error) bool {
	var nf *NotFoundError
	return errors.As(err, &nf)
}
