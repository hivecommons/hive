package taskworkflow

import (
	"fmt"
	"regexp"
	"strings"
)

// Template references. A prompt may contain {{params.<name>}},
// {{steps.<id>.result}}, {{steps.<id>.result.<field>}} (a field of a JSON
// result; dots descend into objects and array indexes), {{steps.<id>.status}}, {{steps.<id>.reason}},
// {{run.id}}, {{step.id}}, {{step.attempt}} and
// {{workflow.name}}. Substitution is plain text: no conditionals, loops or
// functions, and values are inserted verbatim.
var templateRefRe = regexp.MustCompile(`\{\{\s*([^{}]*?)\s*\}\}`)

// Reference kinds.
const (
	refParam   = "params"
	refStep    = "steps"
	refBuiltin = "builtin"
)

// builtinRefs are the identity references every prompt may use.
var builtinRefs = map[string]bool{
	"run.id":        true,
	"step.id":       true,
	"step.attempt":  true,
	"workflow.name": true,
}

// templateRef is one parsed {{...}} reference.
type templateRef struct {
	raw  string // the whole {{...}} text
	kind string // refParam, refStep or refBuiltin
	name string // param name, step id, or builtin key
	// field is the step field a refStep reads: result, status or reason.
	field string
	// path is the JSON path below result for {{steps.X.result.a.b}}.
	path []string
}

// stepFields are the step fields a template may read.
var stepFields = []string{"result", "status", "reason"}

// parseRef classifies the inside of a {{...}}. ok is false for a reference
// that names nothing a template may use.
func parseRef(inner string) (templateRef, bool) {
	r := templateRef{raw: inner}
	switch {
	case builtinRefs[inner]:
		r.kind, r.name = refBuiltin, inner
		return r, true
	case strings.HasPrefix(inner, "params."):
		name := strings.TrimPrefix(inner, "params.")
		if name == "" || strings.Contains(name, ".") {
			return r, false
		}
		r.kind, r.name = refParam, name
		return r, true
	case strings.HasPrefix(inner, "steps."):
		rest := strings.TrimPrefix(inner, "steps.")
		if parts := strings.Split(rest, "."); len(parts) >= 3 && parts[1] == "result" {
			for _, p := range append([]string{parts[0]}, parts[2:]...) {
				if p == "" {
					return r, false
				}
			}
			r.kind, r.name, r.field, r.path = refStep, parts[0], "result", parts[2:]
			return r, true
		}
		for _, f := range stepFields {
			id, found := strings.CutSuffix(rest, "."+f)
			if !found {
				continue
			}
			if id == "" || strings.Contains(id, ".") {
				return r, false
			}
			r.kind, r.name, r.field = refStep, id, f
			return r, true
		}
	}
	return r, false
}

// templateRefs lists every reference in text, in order, with a bad flag for
// those that name nothing.
func templateRefs(text string) (refs []templateRef, bad []string) {
	for _, m := range templateRefRe.FindAllStringSubmatch(text, -1) {
		r, ok := parseRef(strings.TrimSpace(m[1]))
		if !ok {
			bad = append(bad, m[0])
			continue
		}
		refs = append(refs, r)
	}
	return refs, bad
}

// RenderContext is everything a step prompt can reference.
type RenderContext struct {
	Workflow string
	RunID    string
	StepID   string
	Attempt  int
	Params   map[string]string
	// Results are the results of finished steps, by step id.
	Results map[string]string
	// Statuses and Reasons are the status and reason of every terminal
	// step, by step id.
	Statuses map[string]string
	Reasons  map[string]string
}

// Render substitutes every reference in a step prompt. A reference the
// context cannot fill is an error rather than an empty string: a prompt
// that silently lost its deployed URL is worse than a failed attempt.
func Render(prompt string, ctx RenderContext) (string, error) {
	var firstErr error
	out := templateRefRe.ReplaceAllStringFunc(prompt, func(m string) string {
		inner := strings.TrimSpace(m[2 : len(m)-2])
		r, ok := parseRef(inner)
		if !ok {
			if firstErr == nil {
				firstErr = fmt.Errorf("unknown template reference %s", m)
			}
			return m
		}
		switch r.kind {
		case refBuiltin:
			switch r.name {
			case "run.id":
				return ctx.RunID
			case "step.id":
				return ctx.StepID
			case "step.attempt":
				return fmt.Sprint(ctx.Attempt)
			case "workflow.name":
				return ctx.Workflow
			}
		case refParam:
			if v, ok := ctx.Params[r.name]; ok {
				return v
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("param %q has no value", r.name)
			}
		case refStep:
			src := ctx.Results
			switch r.field {
			case "status":
				src = ctx.Statuses
			case "reason":
				src = ctx.Reasons
			}
			if v, ok := src[r.name]; ok {
				if len(r.path) == 0 {
					return v
				}
				fv, err := resultField(v, r.path)
				if err != nil {
					if firstErr == nil {
						firstErr = fmt.Errorf("step %q: %w", r.name, err)
					}
					return m
				}
				return fv
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("step %q has no %s", r.name, r.field)
			}
		}
		return m
	})
	if firstErr != nil {
		return "", firstErr
	}
	return out, nil
}

// Framing is the fixed header hive prepends to every step prompt so the
// agent knows how to report. It names the run, step and attempt; none of
// them is a credential (see the design's "Reporting completion").
func Framing(workflow, runID, stepID string, attempt, maxAttempts int) string {
	base := fmt.Sprintf("hive-step-done --run %s --step %s --attempt %d", runID, stepID, attempt)
	return fmt.Sprintf("[hive task workflow] workflow %s, run %s, step %s, attempt %d of %d.\n"+
		"When the step is finished, report it with exactly one of:\n"+
		"  %s --status succeeded --result \"<short result>\"\n"+
		"  %s --status failed --result \"<why>\"\n"+
		"Use --result-file <path> instead of --result for a longer result.\n"+
		"For a long step, publish progress with: hive-step-progress --run %s --step %s --attempt %d --message \"<what is happening>\" [--percent <0-100>] [--log-url <url>]\n\n",
		workflow, runID, stepID, attempt, maxAttempts, base, base, runID, stepID, attempt)
}

// MaxKickPromptLen is the kick API's prompt limit (maxKickPromptLen in
// pkg/dashboard/api_agent_control.go). A framed, rendered step prompt
// longer than this fails its attempt instead of being truncated.
const MaxKickPromptLen = 10000

// StepPrompt renders a step's full kick text: framing plus the rendered
// prompt, refused when it does not fit MaxKickPromptLen.
func StepPrompt(w *TaskWorkflow, st *Step, ctx RenderContext) (string, error) {
	body, err := Render(st.Prompt, ctx)
	if err != nil {
		return "", err
	}
	text := Framing(w.Metadata.Name, ctx.RunID, st.ID, ctx.Attempt, st.MaxAttempts()) + body
	if len(text) > MaxKickPromptLen {
		return "", fmt.Errorf("rendered prompt is %d characters, over the kick limit of %d", len(text), MaxKickPromptLen)
	}
	return text, nil
}
