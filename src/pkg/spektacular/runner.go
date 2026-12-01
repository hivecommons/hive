// Package spektacular is the Hive side of the Spektacular stage runner
// (hivecommons/hive#8303). It shells out to the `spektacular` CLI, parses the
// top-level `spektacular status <name> --format json` report (the per-kind
// `spec status` / `plan status` verbs were removed upstream in 0.25.0,
// hivecommons/hive#20838), and advances a run's lease stage when the artifact
// reaches `document_status: final`.
//
// Contract boundary: Hive never opens a Spektacular file. Every fact about an
// artifact arrives through Exec, which is the only seam to the outside world,
// so tests drive the runner with a fake and production wires BinaryExec.
package spektacular

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// DocumentStatus is the #8301 `document_status` value.
type DocumentStatus string

const (
	// DocumentDraft: the artifact is still being authored.
	DocumentDraft DocumentStatus = "draft"
	// DocumentFinal: the artifact is complete and the stage may advance.
	DocumentFinal DocumentStatus = "final"
	// DocumentStale: the artifact was invalidated by a later upstream change
	// and must not advance until it is replanned or re-approved.
	DocumentStale DocumentStatus = "stale"
)

// PinnedVersion is the one spektacular release Hive is built against and the
// images install (ARG SPEKTACULAR_VERSION in src/Dockerfile and
// src/Dockerfile.contributor, documented in src/docs/cli-pins.md). It is the
// newest release that serves both runs (this package) and Inbox -> RFC
// (`publish`, added in 0.30.0). pin_test.go fails when a Dockerfile or the
// docs disagree with it, so a bump has to touch all of them together.
const PinnedVersion = "0.35.0"

// Artifact kinds the runner observes.
const (
	KindSpec = "spec"
	KindPlan = "plan"
)

// CLI words the runner invokes (spektacular PinnedVersion):
//
//	spektacular status <name> --format json   one report for a spec and its plan
//	spektacular plan file read <name> plan    the plan document, raw markdown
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

// ArtifactStatus is one spec or plan as the status report describes it.
//
// Progress is decided by DocumentStatus, CurrentStep and CompletedSteps
// only. CompletedSteps and UpdatedAt come from the report's `workflow` block
// and are set only while the workflow in progress is this kind working on
// this name. UpdatedAt is informational: nothing in this package reads it to
// decide progress or staleness; a stale lease is decided by Hive's own lease
// clock (Stage.ExpiresAt). The status report carries no per-document
// creation or close date, so CreatedAt and ClosedAt are zero and the receipt
// falls back to the advance instant. ArtifactID, Spec and Plan are kept for
// callers and diagnostics; the report does not carry them, so JoinKey is the
// bare name.
type ArtifactStatus struct {
	Kind           string
	Name           string
	ArtifactID     string
	DocumentStatus DocumentStatus
	CurrentStep    string
	CompletedSteps []string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	ClosedAt       time.Time
	Spec           string
	Plan           string
}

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
		Name string `json:"name"`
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

// Final reports whether the artifact has reached document_status final.
func (s ArtifactStatus) Final() bool { return s.DocumentStatus == DocumentFinal }

// JoinKey returns the durable Spektacular artifact key: artifact_id when a
// caller set one, the bare name otherwise.
func (s ArtifactStatus) JoinKey() string {
	if strings.TrimSpace(s.ArtifactID) != "" {
		return strings.TrimSpace(s.ArtifactID)
	}
	return s.Name
}

// PlanTask is one task of a final plan. Ref is the plan-local id (the task's
// **Id:**, a UUID in a task-format plan, or T1, T2, ... in Hive's markdown
// fallback), DependsOn references other refs, Execution is agent_suitable or
// human_required (empty means agent_suitable).
type PlanTask struct {
	ID        string   `json:"id,omitempty"`
	Ref       string   `json:"ref"`
	Repo      string   `json:"repo,omitempty"`
	Title     string   `json:"title"`
	DependsOn []string `json:"depends_on,omitempty"`
	Execution string   `json:"execution,omitempty"`
}

// Plan is the structured task list the runner hands to Hive's planner so no
// LLM redecomposition happens.
type Plan struct {
	Kind  string     `json:"kind"`
	Name  string     `json:"name"`
	Tasks []PlanTask `json:"tasks"`
}

// ExecFunc runs the spektacular CLI with args and returns its stdout. A
// non-zero exit must be returned as a non-nil error while stdout is still
// returned, so the caller can read the JSON error envelope the contract
// promises.
type ExecFunc func(ctx context.Context, args []string) ([]byte, error)

// BinaryExec returns an ExecFunc that runs binary with the given args.
func BinaryExec(binary string) ExecFunc {
	return func(ctx context.Context, args []string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, binary, args...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err != nil {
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

// NotFoundError is returned when `status` reports that the artifact does not
// exist (error code artifact_not_found), or that a spec has no plan yet. Callers distinguish it from
// transport failures because it is a signal about the document (it may have
// been replaced by a new one), not about the CLI.
type NotFoundError struct {
	Kind    string
	Name    string
	Message string
}

func (e *NotFoundError) Error() string {
	return fmt.Sprintf("spektacular %s %q not found: %s", e.Kind, e.Name, e.Message)
}

// VerbError is a JSON error envelope the CLI printed for a reason other than
// a missing artifact.
type VerbError struct {
	Kind    string
	Name    string
	Code    string
	Message string
}

func (e *VerbError) Error() string {
	return fmt.Sprintf("spektacular %s %q: %s (%s)", e.Kind, e.Name, e.Message, e.Code)
}

// ContractError means the CLI produced output that does not match the status
// report shape (unparseable JSON, unknown document_status, no entry for the
// requested name).
type ContractError struct {
	Kind   string
	Name   string
	Reason string
	Err    error
}

func (e *ContractError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("spektacular %s %q: contract violation: %s: %v", e.Kind, e.Name, e.Reason, e.Err)
	}
	return fmt.Sprintf("spektacular %s %q: contract violation: %s", e.Kind, e.Name, e.Reason)
}

func (e *ContractError) Unwrap() error { return e.Err }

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
	if err := validateKind(kind); err != nil {
		return ArtifactStatus{}, err
	}
	name = ArtifactKey(name)
	if name == "" {
		return ArtifactStatus{}, &ContractError{Kind: kind, Reason: "empty artifact name"}
	}
	report, err := r.statusReport(ctx, kind, name)
	if err != nil {
		return ArtifactStatus{}, err
	}
	return report.artifact(kind, name)
}

// statusReport runs `spektacular status <name> --format json` and decodes it.
func (r *Runner) statusReport(ctx context.Context, kind, name string) (statusReport, error) {
	out, execErr := r.exec(ctx, []string{verbStatus, name, flagFormat, formatJSON})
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
	case DocumentDraft, DocumentFinal, DocumentStale:
		st.DocumentStatus = DocumentStatus(docStatus)
	case "":
		// A document with no frontmatter yet reports no document_status; it
		// is still being written and can never be final.
		st.DocumentStatus = DocumentDraft
	default:
		return ArtifactStatus{}, &ContractError{Kind: kind, Name: name, Reason: fmt.Sprintf("unknown document_status %q", docStatus)}
	}
	if w := rep.Workflow; w != nil && w.Kind == kind && ArtifactKey(w.Name) == name {
		st.CompletedSteps = append([]string(nil), w.CompletedSteps...)
		st.UpdatedAt = w.UpdatedAt.Time
	}
	return st, nil
}

// errPlanWithoutTasks marks a plan the status report gives no task list for:
// one written before Spektacular's task format, whose work is phases.
var errPlanWithoutTasks = errors.New("plan has no task structure")

// ExportPlan returns the structured task list of a plan from
// `spektacular status <name> --format json` (specs[].plan.tasks, the same
// tasks the removed `plan export` printed). A plan without task structure is
// a ContractError wrapping errPlanWithoutTasks.
func (r *Runner) ExportPlan(ctx context.Context, name string) (Plan, error) {
	name = ArtifactKey(name)
	if name == "" {
		return Plan{}, &ContractError{Kind: KindPlan, Reason: "empty artifact name"}
	}
	report, err := r.statusReport(ctx, KindPlan, name)
	if err != nil {
		return Plan{}, err
	}
	p, err := report.plan(name)
	if err != nil {
		return Plan{}, err
	}
	if DocumentStatus(p.DocumentStatus) != DocumentFinal {
		// The task list is read after the poll saw final; a plan that moved
		// back to draft or stale in between is not imported.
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
			Repo:      t.Repo.Name,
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
// for a plan without task structure, falls back to Hive's documented plan.md
// convention read through `spektacular plan file read <name> plan`, so the
// CLI still owns store access.
func (r *Runner) ExportPlanWithFallback(ctx context.Context, name string) (Plan, error) {
	plan, err := r.ExportPlan(ctx, name)
	if err == nil || !errors.Is(err, errPlanWithoutTasks) {
		return plan, err
	}
	fallback, fallbackErr := r.ExportPlanFallback(ctx, name)
	if fallbackErr == nil {
		return fallback, nil
	}
	return Plan{}, fmt.Errorf("%w; fallback failed: %v", err, fallbackErr)
}

// ExportPlanFallback reads the plan document and parses Hive's task-list
// convention from it: lines like
// `- [T1] Title (repo: owner/repo) (depends: T0) [agent_suitable]`.
func (r *Runner) ExportPlanFallback(ctx context.Context, name string) (Plan, error) {
	name = ArtifactKey(name)
	if name == "" {
		return Plan{}, &ContractError{Kind: KindPlan, Reason: "empty artifact name"}
	}
	out, err := r.readPlanDocument(ctx, name)
	if err != nil {
		return Plan{}, err
	}
	return ParsePlanMarkdown(name, out)
}

// readPlanDocument runs `spektacular plan file read <name> plan`, which
// prints the document's raw markdown on success and a JSON error envelope on
// failure.
func (r *Runner) readPlanDocument(ctx context.Context, name string) ([]byte, error) {
	out, execErr := r.exec(ctx, []string{KindPlan, verbFile, verbRead, name, planDocument})
	if execErr != nil {
		return nil, classifyExecError(KindPlan, name, out, execErr)
	}
	trimmed := bytes.TrimSpace(out)
	if env, message, isErr := parseErrorEnvelope(trimmed); isErr {
		return nil, classifyEnvelope(KindPlan, name, env, message)
	}
	return out, nil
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

// RenderTaskList turns a plan into the ordered task-list text that
// planning.DecomposeFromOutput parses, so Spektacular's structure is admitted
// verbatim and no model is asked to redecompose it.
func RenderTaskList(plan Plan) string {
	var b strings.Builder
	for i, task := range plan.Tasks {
		ref := strings.TrimSpace(task.Ref)
		if ref == "" {
			ref = strings.TrimSpace(task.ID)
		}
		if ref == "" {
			ref = fmt.Sprintf("T%d", i+1)
		}
		fmt.Fprintf(&b, "%d. [%s] %s", i+1, ref, strings.TrimSpace(task.Title))
		if repo := strings.TrimSpace(task.Repo); repo != "" {
			fmt.Fprintf(&b, " [repo:%s]", repo)
		}
		if len(task.DependsOn) > 0 {
			fmt.Fprintf(&b, " (depends: %s)", strings.Join(task.DependsOn, ", "))
		}
		execution := strings.TrimSpace(task.Execution)
		if execution == "" {
			execution = executionAgentSuitable
		}
		fmt.Fprintf(&b, " [%s]\n", execution)
	}
	return b.String()
}

func (r *Runner) exec(ctx context.Context, args []string) ([]byte, error) {
	if r == nil || r.Exec == nil {
		return nil, errors.New("spektacular: runner has no Exec")
	}
	return r.Exec(ctx, args)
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
