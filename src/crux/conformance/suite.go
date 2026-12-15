package conformance

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
)

// Status is a requirement's verdict.
type Status string

const (
	// StatusPass means a probe passed or a declaration's evidence verified.
	StatusPass Status = "pass"
	// StatusGap means the requirement is not shown to be met.
	StatusGap Status = "gap"
	// StatusNA means the backend declared the requirement not applicable,
	// with a reason. Only a declaration can produce it.
	StatusNA Status = "n/a"
)

// Ref is one piece of evidence a declaration points at: a source file and,
// optionally, a symbol in it that must still exist, or a URL. VerifyRef
// decides what a backend's refs mean and whether they hold.
type Ref struct {
	// Path is a file path (relative to the backend's source root) or a URL.
	Path string
	// Symbol, if set, must appear in the file at Path.
	Symbol string
}

func (r Ref) String() string {
	if r.Symbol == "" {
		return r.Path
	}
	return r.Path + "#" + r.Symbol
}

// Declaration is a backend author's claim for one requirement.
type Declaration struct {
	// Status is what the author claims. StatusPass needs at least one Ref;
	// StatusNA needs a Note giving the reason.
	Status Status
	// Note is a short explanation shown with the evidence.
	Note string
	// Refs are the evidence. Each is checked with Target.VerifyRef.
	Refs []Ref
}

// Fixtures names agents the backend has defined, stopped, in the runtime
// under test so probes can read them. The suite never starts, kicks or
// removes them. An empty name skips the probes that need it.
type Fixtures struct {
	// Advisory is defined with mode ADVISORY.
	Advisory string
	// IssuesOnly is defined with mode ISSUES_ONLY.
	IssuesOnly string
	// Writer is defined with mode ISSUES_AND_PRS and the Backend and Model
	// below; R13 reads its definition back.
	Writer string
	// Merger is defined with mode ISSUES_PRS_MERGE.
	Merger string
	// Backend and Model are the Writer's declared backend and model.
	Backend string
	Model   string
	// MergeRepo is a repository the Merger may merge in ("owner/name").
	MergeRepo string
}

// Target is one backend under test.
type Target struct {
	// Backend names the backend in the report, e.g. "crux".
	Backend string
	// Runtime is the backend's runtime. Probes only read it, except that the
	// Authorizer and kick-log probes call those read-only gates.
	Runtime crux.Runtime
	// Fixtures are the agents probes read.
	Fixtures Fixtures
	// Declarations maps requirement IDs to the author's claims.
	Declarations map[string]Declaration
	// VerifyRef checks one evidence reference. Nil means refs cannot be
	// verified, and every declared pass becomes a gap.
	VerifyRef func(Ref) error
	// ProbeTimeout bounds each probe; zero means DefaultProbeTimeout.
	ProbeTimeout time.Duration
}

// DefaultProbeTimeout is how long one probe may run before it is a gap, so a
// hung backend cannot hang the suite.
const DefaultProbeTimeout = 30 * time.Second

// Result is one row of the report.
type Result struct {
	Requirement Requirement
	Status      Status
	// Evidence says what the verdict rests on: probe output, verified refs,
	// or why it is a gap.
	Evidence string
}

// Report is the outcome of a run.
type Report struct {
	Backend         string
	ContractVersion string
	Results         []Result
}

// Probe is a check the suite runs against a backend's runtime. It returns
// skipped when its fixtures are missing, otherwise an error when the
// requirement is not met and evidence describing what it observed.
type Probe func(ctx context.Context, t Target) (evidence string, skipped bool, err error)

// Run evaluates every requirement against t with the suite's built-in probes.
func Run(ctx context.Context, t Target) Report {
	return RunWith(ctx, t, Probes())
}

// RunWith evaluates every requirement against t with the given probes, keyed
// by requirement ID.
func RunWith(ctx context.Context, t Target, probes map[string]Probe) Report {
	rep := Report{Backend: t.Backend, ContractVersion: ContractVersion}
	for _, req := range requirements {
		rep.Results = append(rep.Results, evaluate(ctx, t, req, probes[req.ID]))
	}
	return rep
}

func evaluate(ctx context.Context, t Target, req Requirement, probe Probe) Result {
	res := Result{Requirement: req}
	decl, declared := t.Declarations[req.ID]

	if declared && decl.Status == StatusNA {
		if strings.TrimSpace(decl.Note) == "" {
			res.Status, res.Evidence = StatusGap, "declared n/a without a reason"
			return res
		}
		res.Status, res.Evidence = StatusNA, "declared: "+decl.Note
		return res
	}

	var probeEvidence string
	if probe != nil && t.Runtime != nil {
		ev, skipped, err := runProbe(ctx, t, probe)
		switch {
		case err != nil:
			res.Status, res.Evidence = StatusGap, "probe failed: "+err.Error()
			return res
		case !skipped:
			probeEvidence = "probe: " + ev
		}
	}

	declEvidence, declErr := verifyDeclaration(t, decl, declared)
	switch {
	case probeEvidence != "" && declEvidence != "":
		res.Status, res.Evidence = StatusPass, probeEvidence+"; "+declEvidence
	case probeEvidence != "":
		res.Status, res.Evidence = StatusPass, probeEvidence
	case declEvidence != "":
		res.Status, res.Evidence = StatusPass, declEvidence
	default:
		res.Status = StatusGap
		res.Evidence = declErr
	}
	return res
}

// runProbe runs one probe with a timeout and turns a panic into an error, so a
// misbehaving backend is reported as a gap instead of crashing or hanging the
// suite. A probe that ignores its context is abandoned, not waited for.
func runProbe(ctx context.Context, t Target, probe Probe) (evidence string, skipped bool, err error) {
	timeout := t.ProbeTimeout
	if timeout <= 0 {
		timeout = DefaultProbeTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	type outcome struct {
		evidence string
		skipped  bool
		err      error
	}
	done := make(chan outcome, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- outcome{err: fmt.Errorf("probe panicked: %v", r)}
			}
		}()
		ev, sk, e := probe(ctx, t)
		done <- outcome{ev, sk, e}
	}()
	select {
	case o := <-done:
		return o.evidence, o.skipped, o.err
	case <-ctx.Done():
		return "", false, fmt.Errorf("probe did not finish within %s", timeout)
	}
}

// verifyDeclaration returns the evidence of a verified pass declaration, or
// the reason it does not count.
func verifyDeclaration(t Target, decl Declaration, declared bool) (evidence, gap string) {
	if !declared {
		return "", "no probe and no declared evidence"
	}
	if decl.Status != StatusPass {
		if decl.Note != "" {
			return "", "declared gap: " + decl.Note
		}
		return "", "declared gap"
	}
	if len(decl.Refs) == 0 {
		return "", "declared pass without evidence"
	}
	if t.VerifyRef == nil {
		return "", "declared pass, but the backend supplies no way to verify its evidence"
	}
	refs := make([]string, 0, len(decl.Refs))
	for _, ref := range decl.Refs {
		if err := t.VerifyRef(ref); err != nil {
			return "", fmt.Sprintf("evidence %s does not verify: %v", ref, err)
		}
		refs = append(refs, ref.String())
	}
	evidence = "declared: " + strings.Join(refs, ", ")
	if decl.Note != "" {
		evidence += " (" + decl.Note + ")"
	}
	return evidence, ""
}

// Counts tallies the report's verdicts.
func (r Report) Counts() map[Status]int {
	c := map[Status]int{}
	for _, res := range r.Results {
		c[res.Status]++
	}
	return c
}

// Gaps lists the IDs reported as gaps, optionally only priority ones.
func (r Report) Gaps(priorityOnly bool) []string {
	var ids []string
	for _, res := range r.Results {
		if res.Status == StatusGap && (!priorityOnly || res.Requirement.Priority) {
			ids = append(ids, res.Requirement.ID)
		}
	}
	return ids
}

// WriteMarkdown prints the report as a table: requirement ID, verdict and
// evidence, priority requirements first.
func (r Report) WriteMarkdown(w io.Writer) error {
	rows := append([]Result(nil), r.Results...)
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Requirement.Priority != rows[j].Requirement.Priority {
			return rows[i].Requirement.Priority
		}
		return idNumber(rows[i].Requirement.ID) < idNumber(rows[j].Requirement.ID)
	})
	c := r.Counts()
	if _, err := fmt.Fprintf(w, "Crux contract %s conformance: backend %s (%d pass, %d gap, %d n/a)\n\n",
		r.ContractVersion, r.Backend, c[StatusPass], c[StatusGap], c[StatusNA]); err != nil {
		return err
	}
	if _, err := io.WriteString(w, "| ID | Priority | Requirement | Verdict | Evidence |\n|---|---|---|---|---|\n"); err != nil {
		return err
	}
	for _, res := range rows {
		prio := ""
		if res.Requirement.Priority {
			prio = "yes"
		}
		if _, err := fmt.Fprintf(w, "| %s | %s | %s | %s | %s |\n", res.Requirement.ID, prio,
			cell(res.Requirement.Title), res.Status, cell(res.Evidence)); err != nil {
			return err
		}
	}
	return nil
}

func cell(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	return strings.ReplaceAll(s, "\n", " ")
}

func idNumber(id string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(id, "R"))
	if err != nil {
		return 1 << 30
	}
	return n
}
