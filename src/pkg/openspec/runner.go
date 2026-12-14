// Package openspec is the Hive side of the OpenSpec planning engine
// (Fission-AI/OpenSpec), selected with runs.engine: openspec. It shells out
// to the `openspec` CLI, reads the `openspec status --change <id> --json`
// artifact report and the `openspec instructions apply --change <id> --json`
// task list, and answers the stage observer's questions (ADR-0021) through
// them.
//
// Contract boundary: Hive never opens an OpenSpec file. Every fact about a
// change arrives through Exec, the only seam to the outside world, so tests
// drive the engine with a fake and production wires BinaryExec. The
// Hive-owned stage observer that drives this engine lives in pkg/planengine.
//
// Contract sources (OpenSpec v2.3.0, verified against the release binary):
//   - docs/cli.md "Agent-Compatible Commands" documents `list`, `status`,
//     `show`, `validate` and `instructions` with `--json` output.
//   - `status --change <id> --json` prints {changeName, schemaName,
//     isPlanningComplete, artifacts[].{id, outputPath, status, requires}}.
//     Artifact statuses are done | skipped | ready | blocked
//     (src/core/change-status-policy.ts).
//   - `list --json` prints {changes[].{name, completedTasks, totalTasks,
//     lastModified, status}} (src/core/list.ts).
//   - `instructions apply --change <id> --json` prints {tasks[].{id,
//     description, done, sourcePath, line}, progress}.
//   - `show <change> --json` prints {id, title, deltas[].{spec, operation,
//     requirements[].{name, text, scenarios[].{name, rawText}}}}.
//   - Failures print {"status":[{severity, code, message}]} with a non-zero
//     exit; a missing change is code change_error.
package openspec

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/planengine"
)

// PinnedVersion is the one OpenSpec release Hive's engine is built against
// (Fission-AI/OpenSpec v2.3.0, published 2026-12-02). The release ships
// per-platform tarballs with a SHA256SUMS file; the digests the pin was
// verified against are recorded in src/docs/cli-pins.md, and pin_test.go
// keeps that row in step with this constant. Unlike spektacular, the pin is
// not installed into the images: OpenSpec is an optional engine, so an
// operator installs the pinned release themselves.
const PinnedVersion = "2.3.0"

// Artifact kinds the engine observes, mapped to the OpenSpec artifacts of the
// spec-driven schema (ADR-0021's neutral kinds on the left).
const (
	KindSpec = planengine.KindSpec
	KindPlan = planengine.KindPlan
)

// OpenSpec artifact ids the two lease stages observe. The spec-driven schema
// orders proposal -> specs -> design -> tasks; Hive's spec stage observes the
// requirements artifact and Hive's plan stage observes the implementation
// checklist, because that is the document implement work executes. The
// proposal and design artifacts are OpenSpec-internal planning steps with no
// Hive stage analogue and are not observed separately.
const (
	artifactSpecs = "specs"
	artifactTasks = "tasks"
)

// Artifact statuses the pinned CLI reports (src/core/change-status-policy.ts
// ChangeStatusPolicyArtifact.status). done and skipped both satisfy the
// schema ("skipped artifacts count as satisfied without being created",
// docs/cli.md `status`); ready and blocked mean the artifact is still being
// authored. OpenSpec has no stale, superseded or archived document status:
// those refusal rows of ADR-0021's failure-mapping table can never fire for
// this engine.
const (
	statusDone    = "done"
	statusSkipped = "skipped"
	statusReady   = "ready"
	statusBlocked = "blocked"
)

// CLI words the runner invokes (openspec PinnedVersion):
//
//	openspec status --change <id> --json          artifact status of a change
//	openspec list --json                          change names, for slug resolution
//	openspec instructions apply --change <id> --json   the change's task list
//	openspec show <change> --json                 the change's spec deltas
const (
	verbStatus       = "status"
	verbList         = "list"
	verbInstructions = "instructions"
	verbShow         = "show"
	verbApply        = "apply"
	flagChange       = "--change"
	flagJSON         = "--json"
)

// Error codes the runner recognises in the JSON status envelope printed with
// a non-zero exit. change_error is what `status --change` emits for a name
// that is no change; no_openspec_root is what every verb emits outside an
// initialized project; show_error is what `show` emits for a change it cannot
// render. Anything else is surfaced as a VerbError.
const (
	errorCodeChangeError    = "change_error"
	errorCodeNoOpenSpecRoot = "no_openspec_root"
	errorCodeNotFoundError  = "not_found"
	errorCodeShowError      = "show_error"
	notFoundMessageFragment = "not found"
	noRootMessageFragment   = "no openspec root"
)

// Task execution value Hive's task list uses for every OpenSpec task: the
// apply instructions carry no executor split, and the apply workflow hands
// every task to the coding agent.
const executionAgentSuitable = "agent_suitable"

// statusReport is the subset of the `openspec status --change <id> --json`
// report (OpenSpec src/commands/workflow/status.ts) the runner reads.
type statusReport struct {
	ChangeName         string           `json:"changeName"`
	SchemaName         string           `json:"schemaName"`
	IsPlanningComplete bool             `json:"isPlanningComplete"`
	Artifacts          []statusArtifact `json:"artifacts"`
}

// statusArtifact is one entry of the report's artifacts list, in dependency
// order (OpenSpec src/core/change-status-policy.ts
// ChangeStatusPolicyArtifact).
type statusArtifact struct {
	ID          string   `json:"id"`
	OutputPath  string   `json:"outputPath"`
	Status      string   `json:"status"`
	Requires    []string `json:"requires"`
	MissingDeps []string `json:"missingDeps"`
}

// listReport is the `openspec list --json` output (OpenSpec src/core/list.ts):
// one entry per change with its task progress.
type listReport struct {
	Changes []listChange `json:"changes"`
}

type listChange struct {
	Name           string `json:"name"`
	CompletedTasks int    `json:"completedTasks"`
	TotalTasks     int    `json:"totalTasks"`
	LastModified   string `json:"lastModified"`
	Status         string `json:"status"`
}

// applyReport is the `openspec instructions apply --change <id> --json`
// output: the change's tracked tasks in document order, with the checkbox
// state of each.
type applyReport struct {
	ChangeName string      `json:"changeName"`
	Tasks      []applyTask `json:"tasks"`
}

type applyTask struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	Done        bool   `json:"done"`
}

// showReport is the `openspec show <change> --json` output: the change's
// spec deltas as structured requirements.
type showReport struct {
	ID         string      `json:"id"`
	Title      string      `json:"title"`
	DeltaCount int         `json:"deltaCount"`
	Deltas     []showDelta `json:"deltas"`
}

type showDelta struct {
	Spec         string            `json:"spec"`
	Operation    string            `json:"operation"`
	Description  string            `json:"description"`
	Requirements []showRequirement `json:"requirements"`
}

type showRequirement struct {
	Name      string         `json:"name"`
	Text      string         `json:"text"`
	Scenarios []showScenario `json:"scenarios"`
}

type showScenario struct {
	Name    string `json:"name"`
	RawText string `json:"rawText"`
}

// statusEnvelope is the JSON error shape every OpenSpec failure is expressed
// in (a non-zero exit plus, for `show`, a zero exit can both carry it):
//
//	{"status":[{"severity":"error","code":"change_error","message":"..."}]}
//
// Successful `list` and `status` output carry no status member at all.
type statusEnvelope struct {
	Status []struct {
		Severity string `json:"severity"`
		Code     string `json:"code"`
		Message  string `json:"message"`
	} `json:"status"`
}

// ExecFunc runs the openspec CLI with args in dir and returns its stdout. A
// non-zero exit must be returned as a non-nil error while stdout is still
// returned, so the caller can read the JSON status envelope the contract
// promises. dir may be empty for direct unit tests and probes; the stage
// observer always supplies the repo checkout/worktree that owns the change.
type ExecFunc func(ctx context.Context, dir string, args []string) ([]byte, error)

// Runner is the CLI client behind the OpenSpec Engine: it invokes the verbs,
// classifies the JSON status envelopes and resolves run slugs to change ids.
// It holds no lease state; the poll loop that does is the Hive-owned stage
// observer in pkg/planengine (ADR-0021).
type Runner struct {
	// Exec is the only path to the outside world.
	Exec ExecFunc
}

const (
	binaryExecTimeout   = 30 * time.Second
	binaryExecWaitDelay = time.Second
)

// BinaryExec returns an ExecFunc with a per-invocation deadline, including
// when its caller has no deadline. Earlier caller deadlines still take
// precedence.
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
			return stdout.Bytes(), fmt.Errorf("openspec %s: %w (stderr: %s)",
				strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
		return stdout.Bytes(), nil
	}
}

// parseStatusEnvelope decodes data as a failure envelope. ok is false when
// the bytes are not an envelope that says something went wrong: not JSON, no
// status member, or no error-severity entry. code and message come from the
// first error entry.
func parseStatusEnvelope(data []byte) (code, message string, ok bool) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return "", "", false
	}
	var env statusEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil || len(env.Status) == 0 {
		return "", "", false
	}
	for _, entry := range env.Status {
		if entry.Severity == "error" {
			return entry.Code, entry.Message, true
		}
	}
	return "", "", false
}

// classifyEnvelope turns a parsed failure envelope into the typed error the
// contract implies: a missing change (change_error / not_found, or a message
// saying so, or no initialized project at all) is a NotFoundError, anything
// else is a VerbError.
func classifyEnvelope(kind, name string, code, message string) error {
	lower := strings.ToLower(message)
	switch {
	case code == errorCodeChangeError, code == errorCodeNotFoundError,
		code == errorCodeNoOpenSpecRoot,
		strings.Contains(lower, notFoundMessageFragment),
		strings.Contains(lower, noRootMessageFragment):
		return &planengine.NotFoundError{Kind: kind, Name: name, Message: message}
	}
	return &planengine.VerbError{Kind: kind, Name: name, Code: code, Message: message}
}

// classifyExecError turns a non-zero exit into the typed error the contract
// implies, mirroring the zero-exit envelope classification so both paths
// answer identically.
func classifyExecError(kind, name string, out []byte, execErr error) error {
	code, message, ok := parseStatusEnvelope(out)
	if !ok {
		return &planengine.ContractError{Kind: kind, Name: name, Reason: "non-zero exit without a JSON status envelope", Err: execErr}
	}
	return classifyEnvelope(kind, name, code, message)
}

// Status invokes `openspec status --change <name> --json` in dir and returns
// the artifact the lease's kind maps to: the spec stage observes the specs
// artifact, the plan stage the tasks artifact. kind must be KindSpec or
// KindPlan.
func (r *Runner) Status(ctx context.Context, dir, kind, name string) (planengine.ArtifactStatus, error) {
	if err := validateKind(kind); err != nil {
		return planengine.ArtifactStatus{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return planengine.ArtifactStatus{}, &planengine.ContractError{Kind: kind, Reason: "empty artifact name"}
	}
	report, err := r.statusReportInDir(ctx, dir, kind, name)
	if err != nil {
		return planengine.ArtifactStatus{}, err
	}
	return report.artifact(kind, name)
}

// statusReportInDir runs `openspec status --change <name> --json` in dir and
// decodes it.
func (r *Runner) statusReportInDir(ctx context.Context, dir, kind, name string) (statusReport, error) {
	out, execErr := r.execInDir(ctx, dir, []string{verbStatus, flagChange, name, flagJSON})
	if execErr != nil {
		return statusReport{}, classifyExecError(kind, name, out, execErr)
	}
	trimmed := bytes.TrimSpace(out)
	if code, message, isErr := parseStatusEnvelope(trimmed); isErr {
		return statusReport{}, classifyEnvelope(kind, name, code, message)
	}
	var report statusReport
	if err := json.Unmarshal(trimmed, &report); err != nil {
		return statusReport{}, &planengine.ContractError{Kind: kind, Name: name, Reason: "status is not valid JSON", Err: err}
	}
	return report, nil
}

// artifact reduces the report to the one artifact the lease's kind maps to.
// A change that does not list the mapped artifact id runs a custom schema the
// engine does not know; that is a contract error, not a missing change, so
// the lease is never silently rebound.
func (rep statusReport) artifact(kind, name string) (planengine.ArtifactStatus, error) {
	want := artifactSpecs
	if kind == KindPlan {
		want = artifactTasks
	}
	var found *statusArtifact
	for i := range rep.Artifacts {
		if rep.Artifacts[i].ID == want {
			found = &rep.Artifacts[i]
			break
		}
	}
	if found == nil {
		return planengine.ArtifactStatus{}, &planengine.ContractError{
			Kind: kind, Name: name,
			Reason: fmt.Sprintf("status report for schema %q lists no %q artifact", rep.SchemaName, want),
		}
	}
	st := planengine.ArtifactStatus{Kind: kind, Name: rep.ChangeName, ArtifactID: rep.ChangeName}
	switch found.Status {
	case statusDone, statusSkipped:
		st.DocumentStatus = planengine.DocumentFinal
	case statusReady, statusBlocked:
		st.DocumentStatus = planengine.DocumentDraft
		st.CurrentStep = found.ID
	default:
		return planengine.ArtifactStatus{}, &planengine.ContractError{
			Kind: kind, Name: name, Reason: fmt.Sprintf("unknown artifact status %q", found.Status),
		}
	}
	for _, a := range rep.Artifacts {
		if a.Status == statusDone || a.Status == statusSkipped {
			st.CompletedSteps = append(st.CompletedSteps, a.ID)
		}
	}
	return st, nil
}

// ResolveArtifact returns the OpenSpec change id for a run slug. OpenSpec
// change ids are bare kebab names an author picks, so the runner accepts an
// exact match or the newest change ending in "-<slug>", mirroring how the
// Spektacular runner accepts timestamp-prefixed ids.
func (r *Runner) ResolveArtifact(ctx context.Context, dir, kind, slug string) (string, error) {
	if err := validateKind(kind); err != nil {
		return "", err
	}
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return "", &planengine.ContractError{Kind: kind, Reason: "empty artifact name"}
	}
	out, execErr := r.execInDir(ctx, dir, []string{verbList, flagJSON})
	if execErr != nil {
		return "", classifyExecError(kind, slug, out, execErr)
	}
	trimmed := bytes.TrimSpace(out)
	if code, message, isErr := parseStatusEnvelope(trimmed); isErr {
		// Outside an initialized OpenSpec project there are no changes at
		// all, which for a fresh run is a missing artifact, not a transport
		// failure: the observer retries rather than parking the lease.
		return "", classifyEnvelope(kind, slug, code, message)
	}
	var report listReport
	if err := json.Unmarshal(trimmed, &report); err != nil {
		return "", &planengine.ContractError{Kind: kind, Name: slug, Reason: "list is not valid JSON", Err: err}
	}
	type candidate struct {
		id   string
		when time.Time
	}
	var matches []candidate
	for _, c := range report.Changes {
		if c.Name == slug || strings.HasSuffix(c.Name, "-"+slug) {
			when, err := time.Parse(time.RFC3339Nano, c.LastModified)
			if err != nil {
				when = time.Time{}
			}
			matches = append(matches, candidate{id: c.Name, when: when})
		}
	}
	if len(matches) == 0 {
		return "", &planengine.NotFoundError{Kind: kind, Name: slug, Message: "no matching change id found"}
	}
	sort.Slice(matches, func(i, j int) bool {
		if !matches[i].when.Equal(matches[j].when) {
			return matches[i].when.After(matches[j].when)
		}
		return matches[i].id > matches[j].id
	})
	return matches[0].id, nil
}

// ExportPlan returns the structured task list of a final change from
// `openspec instructions apply --change <name> --json`. The apply contract
// lists the tracked tasks in document order and carries no dependency edges;
// OpenSpec's apply phase executes them in that order, so each task is chained
// to its predecessor to preserve the ordering. A change whose tasks artifact
// is not final when the list is read is a ContractError.
func (r *Runner) ExportPlan(ctx context.Context, dir, name string) (planengine.Plan, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return planengine.Plan{}, &planengine.ContractError{Kind: KindPlan, Reason: "empty artifact name"}
	}
	report, err := r.statusReportInDir(ctx, dir, KindPlan, name)
	if err != nil {
		return planengine.Plan{}, err
	}
	st, err := report.artifact(KindPlan, name)
	if err != nil {
		return planengine.Plan{}, err
	}
	if !st.Final() {
		return planengine.Plan{}, &planengine.ContractError{
			Kind: KindPlan, Name: name,
			Reason: fmt.Sprintf("tasks artifact is %q, not done, when its task list was read", st.DocumentStatus),
		}
	}
	out, execErr := r.execInDir(ctx, dir, []string{verbInstructions, verbApply, flagChange, name, flagJSON})
	if execErr != nil {
		return planengine.Plan{}, classifyExecError(KindPlan, name, out, execErr)
	}
	trimmed := bytes.TrimSpace(out)
	if code, message, isErr := parseStatusEnvelope(trimmed); isErr {
		return planengine.Plan{}, classifyEnvelope(KindPlan, name, code, message)
	}
	var apply applyReport
	if err := json.Unmarshal(trimmed, &apply); err != nil {
		return planengine.Plan{}, &planengine.ContractError{Kind: KindPlan, Name: name, Reason: "apply instructions are not valid JSON", Err: err}
	}
	if len(apply.Tasks) == 0 {
		return planengine.Plan{}, &planengine.ContractError{Kind: KindPlan, Name: name, Reason: "apply instructions carry no tasks"}
	}
	plan := planengine.Plan{Kind: KindPlan, Name: name, Tasks: make([]planengine.PlanTask, 0, len(apply.Tasks))}
	for i, t := range apply.Tasks {
		task := planengine.PlanTask{
			ID:        t.ID,
			Ref:       t.ID,
			Title:     t.Description,
			Execution: executionAgentSuitable,
		}
		if i > 0 {
			task.DependsOn = []string{apply.Tasks[i-1].ID}
		}
		plan.Tasks = append(plan.Tasks, task)
	}
	return plan, nil
}

// ReadSpec returns the spec body of a final change, rendered from the
// structured deltas `openspec show <change> --json` reports: the CLI offers
// no raw-file read verb, so the deltas are the spec content it serves.
func (r *Runner) ReadSpec(ctx context.Context, dir, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", &planengine.ContractError{Kind: KindSpec, Reason: "empty artifact name"}
	}
	out, execErr := r.execInDir(ctx, dir, []string{verbShow, name, flagJSON})
	if execErr != nil {
		return "", classifyExecError(KindSpec, name, out, execErr)
	}
	trimmed := bytes.TrimSpace(out)
	if code, message, isErr := parseStatusEnvelope(trimmed); isErr {
		return "", classifyEnvelope(KindSpec, name, code, message)
	}
	var show showReport
	if err := json.Unmarshal(trimmed, &show); err != nil {
		return "", &planengine.ContractError{Kind: KindSpec, Name: name, Reason: "show is not valid JSON", Err: err}
	}
	return renderSpecDeltas(show), nil
}

// renderSpecDeltas turns a show report's structured deltas into the markdown
// body the checkpoint summary shows. The rendering is Hive-owned (ADR-0021);
// every fact in it comes from the CLI's deltas.
func renderSpecDeltas(show showReport) string {
	var b strings.Builder
	if t := strings.TrimSpace(show.Title); t != "" {
		b.WriteString("# ")
		b.WriteString(t)
		b.WriteString("\n\n")
	}
	for _, d := range show.Deltas {
		fmt.Fprintf(&b, "## %s %s\n\n", strings.ToUpper(d.Operation), d.Spec)
		for _, req := range d.Requirements {
			if req.Name != "" {
				fmt.Fprintf(&b, "### Requirement: %s\n\n", req.Name)
			}
			if req.Text != "" {
				b.WriteString(req.Text)
				b.WriteString("\n\n")
			}
			for _, sc := range req.Scenarios {
				fmt.Fprintf(&b, "#### Scenario: %s\n\n", sc.Name)
				if sc.RawText != "" {
					b.WriteString(sc.RawText)
					b.WriteString("\n\n")
				}
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func (r *Runner) execInDir(ctx context.Context, dir string, args []string) ([]byte, error) {
	if r == nil || r.Exec == nil {
		return nil, fmt.Errorf("openspec: runner has no Exec")
	}
	return r.Exec(ctx, dir, args)
}

func validateKind(kind string) error {
	switch kind {
	case KindSpec, KindPlan:
		return nil
	}
	return &planengine.ContractError{Kind: kind, Reason: "unsupported artifact kind"}
}
