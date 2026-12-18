// Package gate composes independent checks over an operation into one
// decision.
//
// A Hook is one check. A Pipeline runs hooks in the order it was given and
// composes their verdicts: any Deny wins, otherwise any Hold wins, and Allow
// requires every hook to allow. A hook that errors produces a Deny unless the
// pipeline is explicitly configured to allow on error, so the zero value
// fails closed.
//
// The package is domain-neutral: Kind, Target and Meta are opaque values
// chosen by the caller, and the pipeline has no named steps or state.
package gate

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Decision is a pipeline verdict.
type Decision string

// Decisions. The set is closed.
const (
	Allow Decision = "Allow"
	Deny  Decision = "Deny"
	Hold  Decision = "Hold"
)

// Valid reports whether d is one of the three decisions.
func (d Decision) Valid() bool {
	return d == Allow || d == Deny || d == Hold
}

// Operation is what a hook inspects. Meta is caller-owned and must be treated
// as read-only by a hook.
type Operation struct {
	Kind   string
	Target string
	Meta   map[string]string
}

// Verdict is one hook's answer.
type Verdict struct {
	Decision Decision
	Reason   string
}

// Hook is one check in a pipeline.
type Hook interface {
	Name() string
	Check(ctx context.Context, op Operation) (Verdict, error)
}

// Observation reports one executed hook to the pipeline's observer.
type Observation struct {
	Hook      string
	Operation Operation
	Verdict   Verdict
	Err       error
}

// ErrInvalidPipeline is a pipeline that cannot run: a nil hook or a hook
// without a name.
var ErrInvalidPipeline = errors.New("gate: pipeline contains an invalid hook")

// Pipeline runs hooks in order and composes their verdicts.
type Pipeline struct {
	Hooks []Hook
	// OnVerdict, when set, observes every executed hook, including a verdict
	// synthesized from an error.
	OnVerdict func(Observation)
	// AllowOnHookError makes a hook error count as Allow. The zero value is
	// false, so a hook error denies.
	AllowOnHookError bool
}

// New returns a Pipeline over hooks.
func New(hooks ...Hook) *Pipeline {
	return &Pipeline{Hooks: hooks}
}

// Evaluate runs every hook until one denies, composing the rest into one
// verdict. The error is non-nil only for an invalid pipeline; a hook failure
// is part of the verdict.
func (p *Pipeline) Evaluate(ctx context.Context, op Operation) (Verdict, error) {
	if p == nil {
		return Verdict{Decision: Deny, Reason: "no pipeline"}, ErrInvalidPipeline
	}
	final := Verdict{Decision: Allow, Reason: "allowed by all hooks"}
	if len(p.Hooks) == 0 {
		final.Reason = "allowed: no hooks"
		return final, nil
	}
	for _, hook := range p.Hooks {
		if err := ctx.Err(); err != nil {
			final = Verdict{Decision: Deny, Reason: "context ended: " + err.Error()}
			p.observe(Observation{Operation: op, Verdict: final, Err: err})
			return final, nil
		}
		name, ok := hookName(hook)
		if !ok {
			final = Verdict{Decision: Deny, Reason: "invalid hook in pipeline"}
			p.observe(Observation{Operation: op, Verdict: final, Err: ErrInvalidPipeline})
			return final, ErrInvalidPipeline
		}
		verdict, err := hook.Check(ctx, op)
		if err != nil {
			verdict = p.errorVerdict(name, err)
		} else if !verdict.Decision.Valid() {
			verdict = Verdict{Decision: Deny, Reason: fmt.Sprintf("hook %q returned an invalid decision %q", name, verdict.Decision)}
		}
		if verdict.Reason == "" {
			verdict.Reason = strings.ToLower(string(verdict.Decision))
		}
		verdict.Reason = name + ": " + verdict.Reason
		p.observe(Observation{Hook: name, Operation: op, Verdict: verdict, Err: err})
		switch verdict.Decision {
		case Deny:
			return verdict, nil
		case Hold:
			if final.Decision == Allow {
				final = verdict
			}
		}
	}
	return final, nil
}

func (p *Pipeline) errorVerdict(name string, err error) Verdict {
	if p.AllowOnHookError {
		return Verdict{Decision: Allow, Reason: "hook error allowed: " + err.Error()}
	}
	return Verdict{Decision: Deny, Reason: "hook error: " + err.Error()}
}

func (p *Pipeline) observe(o Observation) {
	if p.OnVerdict != nil {
		p.OnVerdict(o)
	}
}

func hookName(h Hook) (string, bool) {
	if h == nil {
		return "", false
	}
	name := strings.TrimSpace(h.Name())
	if name == "" {
		return "", false
	}
	return name, true
}
