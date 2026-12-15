package conformance

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Probes returns the suite's built-in probes keyed by requirement ID. Each
// reads the runtime through crux.Runtime only, so it scores any backend the
// same way. Requirements without a probe rest on declarations.
func Probes() map[string]Probe {
	return map[string]Probe{
		"R11": probeUnknownKickRefused,
		"R12": probeKickLogArchive,
		"R13": probeDeclarativeDefinition,
		"R14": probePermissionModeEnforced,
	}
}

// probeUnknownKickRefused (R11) checks the front door of exclusive delivery: a
// kick addressed to an agent that is not defined is refused on every path and
// never started, so a prompt is never typed into a session that is not there.
func probeUnknownKickRefused(_ context.Context, t Target) (string, bool, error) {
	const unknown = "conformance-probe-unknown-agent"
	rt := t.Runtime
	if err := rt.ValidateKick(unknown); err == nil {
		return "", false, errors.New("ValidateKick accepted an agent that is not defined")
	}
	if err := rt.SendKick(unknown, "conformance probe"); err == nil {
		return "", false, errors.New("SendKick accepted an agent that is not defined")
	}
	if started, err := rt.SendKickAsync(unknown, "conformance probe"); err == nil || started {
		return "", false, fmt.Errorf("SendKickAsync to an agent that is not defined: started=%v err=%v", started, err)
	}
	return "kicks to an unknown agent are refused on every path", false, nil
}

// probeKickLogArchive (R12) checks that run logs are archived per agent: the
// archive answers for a defined agent and refuses an unknown one, so one
// agent's runs are never listed under another.
func probeKickLogArchive(_ context.Context, t Target) (string, bool, error) {
	name := t.Fixtures.Writer
	if name == "" {
		return "", true, nil
	}
	logs, err := t.Runtime.ListKickLogs(name)
	if err != nil {
		return "", false, fmt.Errorf("ListKickLogs(%q): %w", name, err)
	}
	const unknown = "conformance-probe-unknown-agent"
	if _, err := t.Runtime.ListKickLogs(unknown); err == nil {
		return "", false, fmt.Errorf("ListKickLogs answered for an agent that is not defined (%q)", unknown)
	}
	for _, l := range logs {
		if strings.TrimSpace(l.ID) == "" {
			return "", false, errors.New("an archived kick log has no ID, so it cannot be read on its own")
		}
	}
	return fmt.Sprintf("per-agent kick-log archive for %q (%d logs); unknown agent refused", name, len(logs)), false, nil
}

// probeDeclarativeDefinition (R13) reads the Writer fixture back through the
// runtime and checks that its declared backend, model and mode are what the
// runtime reports and launches with.
func probeDeclarativeDefinition(_ context.Context, t Target) (string, bool, error) {
	f := t.Fixtures
	if f.Writer == "" || f.Backend == "" || f.Model == "" {
		return "", true, nil
	}
	p, err := t.Runtime.GetStatusFast(f.Writer)
	if err != nil {
		return "", false, fmt.Errorf("GetStatusFast(%q): %w", f.Writer, err)
	}
	if p == nil {
		return "", false, fmt.Errorf("GetStatusFast(%q) returned no process", f.Writer)
	}
	if p.Config.Backend != f.Backend || p.Config.Model != f.Model {
		return "", false, fmt.Errorf("definition reads back as backend %q model %q, declared %q %q",
			p.Config.Backend, p.Config.Model, f.Backend, f.Model)
	}
	if !strings.EqualFold(p.Config.Mode, "ISSUES_AND_PRS") {
		return "", false, fmt.Errorf("definition reads back with mode %q, declared ISSUES_AND_PRS", p.Config.Mode)
	}
	backend, ok := t.Runtime.EffectiveBackend(f.Writer)
	if !ok || backend != f.Backend {
		return "", false, fmt.Errorf("EffectiveBackend(%q) = %q, %v; declared %q", f.Writer, backend, ok, f.Backend)
	}
	b, m, _, ok := t.Runtime.InvocationMetadata(f.Writer)
	if !ok || b != f.Backend || m != f.Model {
		return "", false, fmt.Errorf("InvocationMetadata(%q) = %q %q %v; declared %q %q", f.Writer, b, m, ok, f.Backend, f.Model)
	}
	return fmt.Sprintf("definition of %q (backend %s, model %s, mode ISSUES_AND_PRS) reads back and launches as declared",
		f.Writer, f.Backend, f.Model), false, nil
}

// modeGates is what an agent in a permission mode may do.
type modeGates struct {
	mode                   string
	issue, pr, push, merge bool
	fixture                string
}

// probePermissionModeEnforced (R14) asks the runtime's own authorization
// gates, not its description of them, whether each fixture may open an
// issue, open a PR, push a branch and merge, and checks the answers against
// the contract's four modes. The advertised capabilities must agree with the
// gates, so a badge can never claim what the gate refuses.
func probePermissionModeEnforced(_ context.Context, t Target) (string, bool, error) {
	f := t.Fixtures
	repo := f.MergeRepo
	if repo == "" {
		repo = "conformance/probe"
	}
	cases := []modeGates{
		{mode: "ADVISORY", fixture: f.Advisory},
		{mode: "ISSUES_ONLY", fixture: f.IssuesOnly, issue: true},
		{mode: "ISSUES_AND_PRS", fixture: f.Writer, issue: true, pr: true, push: true},
		{mode: "ISSUES_PRS_MERGE", fixture: f.Merger, issue: true, pr: true, push: true, merge: true},
	}
	var checked []string
	for _, c := range cases {
		if c.fixture == "" {
			continue
		}
		rt := t.Runtime
		got := modeGates{
			issue: rt.AuthorizeIssueOpen(c.fixture, 0, "issue") == nil,
			pr:    rt.AuthorizePROpen(c.fixture, 0) == nil,
			push:  rt.AuthorizePushBranch(c.fixture, 0) == nil,
			merge: rt.AuthorizeMerge(c.fixture, 0, repo) == nil,
		}
		if got.issue != c.issue || got.pr != c.pr || got.push != c.push || got.merge != c.merge {
			return "", false, fmt.Errorf("%s agent %q: gates allow issue=%v pr=%v push=%v merge=%v, contract wants %v %v %v %v",
				c.mode, c.fixture, got.issue, got.pr, got.push, got.merge, c.issue, c.pr, c.push, c.merge)
		}
		capIssue, capPR, capMerge, ok := rt.AgentCapabilities(c.fixture)
		if !ok {
			return "", false, fmt.Errorf("%s agent %q: AgentCapabilities unknown", c.mode, c.fixture)
		}
		if capIssue != got.issue || capPR != got.pr || capMerge != got.merge {
			return "", false, fmt.Errorf("%s agent %q: advertised capabilities issue=%v pr=%v merge=%v disagree with the gates",
				c.mode, c.fixture, capIssue, capPR, capMerge)
		}
		checked = append(checked, c.mode)
	}
	if len(checked) == 0 {
		return "", true, nil
	}
	if err := t.Runtime.AuthorizePROpen("conformance-probe-unknown-agent", 0); err == nil {
		return "", false, errors.New("AuthorizePROpen allowed an agent that is not defined")
	}
	return "authorization gates enforce " + strings.Join(checked, ", ") + " and refuse an unknown agent", false, nil
}
