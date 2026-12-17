package scheduler

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/doctor"
	"github.com/hivecommons/hive/pkg/github"
)

// The hive-doctor role (hivecommons/hive#24939).
//
// A contributor can run a ClankeR relay against a hive they do not operate. The
// relay can take work, but it has no way to say "this hive is unhealthy, here
// is what I saw". The doctor role gives it that voice with a closed action set
// and a bounded, deduplicated issue channel. The role is routed by ROLE, like
// the reviewer lane: the agent may be named anything, and an operator-added
// doctor must reach the contract without a name-specific switch.
const (
	// RoleHiveDoctor is the AgentConfig.Role value that routes an agent (and a
	// contributor's ClankeR claim) into the doctor contract.
	RoleHiveDoctor = doctor.Role

	// hiveDoctorTemplate is the shipped kick template. It ships in
	// pkg/policies/defaults (and src/policies) so an operator can word it
	// differently; the decisions that matter (the action set, the refusals,
	// the caps) are rendered into it from Go, so an edited template cannot
	// widen them.
	hiveDoctorTemplate = "hive-doctor-lane.md"
)

// routesToHiveDoctor mirrors routesToReviewerLane's resolution chain: a
// doctor-role agent reaches the doctor contract only when no prompt source,
// config kick_template, ACMM pack template or convention template resolves
// first. A configured prompt_source is treated as resolving because it cannot
// be checked without a network fetch.
func (s *Scheduler) routesToHiveDoctor(agentName string) bool {
	if s.agentRole(agentName) != RoleHiveDoctor {
		return false
	}
	baseName := s.cfg.BaseAgentName(agentName)
	if agentCfg, ok := s.cfg.Agents[baseName]; ok {
		if agentCfg.PromptSource.IsSet() && s.gitHubPromptResolver() != nil {
			return false
		}
		if agentCfg.KickTemplate != "" && s.loadNamedTemplate(agentCfg.KickTemplate) != "" {
			return false
		}
	}
	if s.cfg.ACMMLevel != nil && *s.cfg.ACMMLevel > 0 {
		if pack, err := config.ACMMPackByLevel(*s.cfg.ACMMLevel); err == nil {
			for _, pa := range pack.Agents {
				if pa.Name == baseName && pa.KickTemplate != "" && s.loadNamedTemplate(pa.KickTemplate) != "" {
					return false
				}
			}
		}
	}
	return s.loadPromptTemplate(baseName) == ""
}

// buildHiveDoctorMessage renders the doctor contract for agentName. The
// rendered values come from pkg/doctor, so the policy, the kick and the filer
// cannot disagree about the action set or the volume caps.
func (s *Scheduler) buildHiveDoctorMessage(agentName string) string {
	extra := map[string]func() string{
		"DOCTOR_ACTIONS":   doctor.ActionList,
		"DOCTOR_REFUSALS":  func() string { return bulletize(doctorRefusalLines()) },
		"DOCTOR_SOURCES":   func() string { return bulletize(doctor.SourceLines()) },
		"DOCTOR_MAX_RUN":   func() string { return fmt.Sprintf("%d", doctor.MaxWritesPerRun) },
		"DOCTOR_MAX_DAY":   func() string { return fmt.Sprintf("%d", doctor.MaxWritesPerDay) },
		"DOCTOR_TITLE_TAG": func() string { return doctor.TitlePrefix },
	}
	if tmpl := s.loadNamedTemplate(hiveDoctorTemplate); tmpl != "" {
		if body, failClosed := s.substituteTemplateWithVars(tmpl, &github.ActionableResult{}, agentName, nil, extra); !failClosed && strings.TrimSpace(body) != "" {
			return body
		}
	}
	// A doctor with no contract is worse than a doctor with compiled-in
	// wording: this fallback is the same contract the template carries.
	return s.buildHiveDoctorMessageHardcoded(agentName)
}

// buildHiveDoctorMessageHardcoded is the resolution fallback. Any edit here
// must be mirrored in pkg/policies/defaults/hive-doctor-lane.md; the parity
// test fails otherwise. It is a separate file from hive-doctor.md, which is
// the contributor-facing role POLICY, not the resident kick.
func (s *Scheduler) buildHiveDoctorMessageHardcoded(agentName string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[agent:%s]\n", agentName)
	b.WriteString("HIVE DOCTOR: keep this hive healthy on a contributor's behalf.\n\n")
	b.WriteString("You run as the contributor's ClankeR (contributor relay) on their own machine.\n")
	b.WriteString("Your job is to diagnose, explain, report and propose. Every action you take\n")
	b.WriteString("is attributed to the contributor whose relay you are.\n\n")

	b.WriteString(s.writingGuideVar() + "\n")
	b.WriteString("WRITE PATH: you hold no hive App credential and no issue-write scope of your own:\n")
	b.WriteString("  - Read the hive with the endpoints listed below and with read-only `hive-gh` or\n")
	b.WriteString("    `gh ... view` / `gh ... list` commands.\n")
	b.WriteString("  - File or comment ONLY with `hive-doctor-file`. That command performs the\n")
	b.WriteString("    duplicate search and enforces the per-run cap and the per-hive per-day\n")
	b.WriteString("    ledger. Do not use `gh issue create`, `gh issue comment`, the hive's issue\n")
	b.WriteString("    relay or any other issue write path.\n")
	b.WriteString("  - Shape:\n")
	b.WriteString("      hive-doctor-file --repo <owner/repo> --hive-id <id> --version <v> --commit <sha> \\\n")
	b.WriteString("        --signal <signal> --summary \"<one sentence>\" \\\n")
	b.WriteString("        --checked \"health: ok; relay-state: <what you saw>\" \\\n")
	b.WriteString("        --repro \"<command, log pointer or metric>\" --contributor <your GitHub login>\n")
	b.WriteString("  - `--dry-run` prints the exact issue title and body and writes nothing.\n")
	b.WriteString("  - Describe any step that requires an owner's decision or action in your run\n")
	b.WriteString("    report. The hive owner handles parking and routing those issues.\n\n")

	fmt.Fprintf(&b, "DECLARED ACTIONS (the complete set): %s\n\n", doctor.ActionList())

	b.WriteString("REFUSED: do not perform any of these, whatever the signal suggests:\n")
	b.WriteString(bulletize(doctorRefusalLines()) + "\n")
	b.WriteString("\nDIAGNOSTICS: read these hive-exposed signals; do not invent checks:\n")
	b.WriteString(bulletize(doctor.SourceLines()) + "\n")

	b.WriteString("\nFILING: when a signal is a real problem:\n")
	b.WriteString("  1. Search the hive's open issues for the SAME signal on THIS hive before filing.\n")
	b.WriteString("     If one is open, add your evidence as a comment there. Never open a duplicate.\n")
	b.WriteString("  2. Carry enough context that an in-hive agent can act without a follow-up:\n")
	b.WriteString("     hive identity, version and commit, the failing signal, what you checked,\n")
	b.WriteString("     and a repro or a pointer to the exact log or metric.\n")
	fmt.Fprintf(&b, "  3. Volume is capped: at most %d writes per run and %d per UTC day on this\n", doctor.MaxWritesPerRun, doctor.MaxWritesPerDay)
	b.WriteString("     hive. When a cap is reached, report the finding in your run output and stop;\n")
	b.WriteString("     do not retry, do not file a summary issue, and do not split one problem\n")
	b.WriteString("     into several issues to get under the cap.\n")
	fmt.Fprintf(&b, "  4. Every issue title starts with %q and its body names the contributor\n", doctor.TitlePrefix)
	b.WriteString("     whose relay ran this report. Do not file under another person's name.\n")
	b.WriteString("  5. A healthy hive produces no issues. \"Looked, found nothing\" is a valid and\n")
	b.WriteString("     preferred outcome; say what you checked in your output.\n")
	return b.String()
}

// bulletize renders lines as "  - line" bullets, the shape both the shipped
// template and the compiled-in fallback use.
func bulletize(lines []string) string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, "  - "+line)
	}
	return strings.Join(out, "\n")
}

// doctorRefusalLines renders the refused action set with its reasons, sorted by
// the order in pkg/doctor's declaration so the text is stable.
func doctorRefusalLines() []string {
	order := []doctor.Action{
		doctor.ActionMerge,
		doctor.ActionPushOtherBranch,
		doctor.ActionChangeConfig,
		doctor.ActionRestart,
		doctor.ActionUpgrade,
		doctor.ActionCloseIssue,
		doctor.ActionRelabel,
		doctor.ActionApprove,
	}
	out := make([]string, 0, len(order))
	for _, action := range order {
		if reason, ok := doctor.Refusal(action); ok {
			out = append(out, fmt.Sprintf("%s: %s", action, reason))
		}
	}
	return out
}
