package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// Doctor severities. A warn does not change the exit code: doctor reports,
// `hive validate` gates.
const (
	doctorSeverityOK   = "ok"
	doctorSeverityInfo = "info"
	doctorSeverityWarn = "warn"

	doctorCheckReviewFixer = "review_fixer"
	doctorExitFailure      = 1
)

// doctorFixerEntry is one configured fixer and whether the hive would use it.
type doctorFixerEntry struct {
	Name    string `json:"name"`
	Mode    string `json:"mode,omitempty"`
	Usable  bool   `json:"usable"`
	Refused string `json:"refused_reason,omitempty"`
}

// doctorCheck is one `hive doctor` finding.
type doctorCheck struct {
	Name     string `json:"name"`
	Severity string `json:"severity"`
	Summary  string `json:"summary"`
	// FixerAgent is review.fixer_agent; nil when it is unset.
	FixerAgent *doctorFixerEntry  `json:"fixer_agent,omitempty"`
	Fallbacks  []doctorFixerEntry `json:"fixer_fallback_agents,omitempty"`
	// PushCapable lists every enabled, unpaused, kick-driven agent whose mode
	// can push, whether or not it is named in review.
	PushCapable []string           `json:"push_capable_agents"`
	Refused     []doctorFixerEntry `json:"refused,omitempty"`
	Warnings    []string           `json:"startup_warnings,omitempty"`
	FixYAML     string             `json:"fix_yaml,omitempty"`
}

func doctorFixerEntryFor(cfg *config.Config, name string) doctorFixerEntry {
	c := fixerCandidateStatus(cfg, name)
	usable := c.Reason == fixerCandidatePushCapableReason && cfg.AgentInteractionMode(name).CanPush()
	e := doctorFixerEntry{Name: name, Mode: c.Mode, Usable: usable}
	if !usable {
		e.Refused = c.Reason
		if c.Reason == fixerCandidatePushCapableReason {
			e.Refused = "its mode cannot push contents"
		}
	}
	return e
}

// reviewFixerDoctorCheck inspects the review fixer configuration with the same
// classifier (fixerCandidateStatus) and warning source (fixerConfigWarnings)
// the escalation comment and the startup `review fixer config` warning use.
func reviewFixerDoctorCheck(cfg *config.Config) doctorCheck {
	chk := doctorCheck{Name: doctorCheckReviewFixer, PushCapable: []string{}}
	if cfg == nil {
		chk.Severity, chk.Summary = doctorSeverityWarn, "no config loaded"
		return chk
	}
	chk.Warnings = fixerConfigWarnings(cfg)

	names := make([]string, 0, len(cfg.Agents))
	for name := range cfg.Agents {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if e := doctorFixerEntryFor(cfg, name); e.Usable {
			chk.PushCapable = append(chk.PushCapable, name)
		}
	}

	if name := strings.TrimSpace(cfg.Review.FixerAgent); name != "" {
		e := doctorFixerEntryFor(cfg, name)
		chk.FixerAgent = &e
		if !e.Usable {
			chk.Refused = append(chk.Refused, e)
		}
	}
	fallbackUsable := false
	for _, name := range cfg.Review.EffectiveFixerFallbackAgents() {
		e := doctorFixerEntryFor(cfg, name)
		chk.Fallbacks = append(chk.Fallbacks, e)
		if e.Usable {
			fallbackUsable = true
		} else {
			chk.Refused = append(chk.Refused, e)
		}
	}

	fixerUsable := chk.FixerAgent != nil && chk.FixerAgent.Usable
	switch {
	case len(chk.PushCapable) == 0 || len(chk.Warnings) > 0:
		chk.Severity = doctorSeverityWarn
		chk.Summary = "no push-capable review fixer resolves for every enabled agent; red PRs it cannot repair are escalated to a person"
	case fixerUsable:
		chk.Severity = doctorSeverityOK
		chk.Summary = fmt.Sprintf("review.fixer_agent %q is enabled, unpaused and push-capable", chk.FixerAgent.Name)
	case fallbackUsable:
		chk.Severity = doctorSeverityInfo
		chk.Summary = "review.fixer_agent does not resolve; only review.fixer_fallback_agents can take fixes"
	default:
		chk.Severity = doctorSeverityOK
		chk.Summary = fmt.Sprintf("no review.fixer_agent is set; the hive falls back to a push-capable agent (%s)", strings.Join(chk.PushCapable, ", "))
	}
	if chk.Severity == doctorSeverityWarn || !fixerUsable {
		chk.FixYAML = doctorFixerYAML(cfg)
	}
	return chk
}

// doctorFixerYAML renders the YAML to set, from the agent noPusherDetail
// suggests (a pusher already, or the first builder whose mode needs raising).
func doctorFixerYAML(cfg *config.Config) string {
	d := noPusherDetail(cfg, "")
	if d == nil || d.Suggested == "" {
		return "# no enabled, kick-driven agent exists to act as a fixer; enable one, then:\nreview:\n  fixer_agent: <agent>\nagents:\n  <agent>:\n    mode: ISSUES_AND_PRS\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "review:\n  fixer_agent: %s\n", d.Suggested)
	if d.SuggestedMode != "" {
		fmt.Fprintf(&b, "agents:\n  %s:\n    mode: %s\n", d.Suggested, d.SuggestedMode)
	}
	return b.String()
}

func runDoctorChecks(cfg *config.Config) []doctorCheck {
	return []doctorCheck{reviewFixerDoctorCheck(cfg)}
}

func writeDoctorText(w io.Writer, checks []doctorCheck) {
	for _, c := range checks {
		fmt.Fprintf(w, "[%s] %s: %s\n", c.Severity, c.Name, c.Summary)
		if c.FixerAgent != nil {
			fmt.Fprintf(w, "  review.fixer_agent: %s\n", doctorEntryText(*c.FixerAgent))
		} else {
			fmt.Fprintln(w, "  review.fixer_agent: not set")
		}
		for _, f := range c.Fallbacks {
			fmt.Fprintf(w, "  fixer_fallback_agents: %s\n", doctorEntryText(f))
		}
		fmt.Fprintf(w, "  push-capable agents: %s\n", strings.Join(c.PushCapable, ", "))
		for _, r := range c.Refused {
			fmt.Fprintf(w, "  refused: %s: %s\n", r.Name, r.Refused)
		}
		for _, warn := range c.Warnings {
			fmt.Fprintf(w, "  warning: %s\n", warn)
		}
		if c.FixYAML != "" {
			fmt.Fprintln(w, "  fix:")
			for _, line := range strings.Split(strings.TrimRight(c.FixYAML, "\n"), "\n") {
				fmt.Fprintf(w, "    %s\n", line)
			}
		}
	}
}

func doctorEntryText(e doctorFixerEntry) string {
	if e.Usable {
		return fmt.Sprintf("%s (usable, mode %s)", e.Name, e.Mode)
	}
	return fmt.Sprintf("%s (refused: %s)", e.Name, e.Refused)
}

// runDoctor implements `hive doctor [-config path] [-json]`. It loads the
// config as a boot does and reports findings; only a config that fails to load
// returns a non-zero code.
func runDoctor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	defaultConfig := "/etc/hive/hive.yaml"
	if envCfg := os.Getenv("HIVE_CONFIG"); envCfg != "" {
		defaultConfig = envCfg
	}
	configPath := fs.String("config", defaultConfig, "path to hive.yaml config file")
	asJSON := fs.Bool("json", false, "print the checks as JSON")
	if err := fs.Parse(args); err != nil {
		return doctorExitFailure
	}
	cfg, err := config.LoadWithDashboardOverlay(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "config INVALID: %s\n%v\n", *configPath, err)
		return doctorExitFailure
	}
	checks := runDoctorChecks(cfg)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(map[string]any{"checks": checks}); err != nil {
			fmt.Fprintf(stderr, "doctor: %v\n", err)
			return doctorExitFailure
		}
		return 0
	}
	writeDoctorText(stdout, checks)
	return 0
}
