package agent

import (
	"strconv"
	"strings"
)

// Repeat-failure coverage table (hivecommons/hive#14550, C4, C5, C12, C13).
//
// Every backend Hive supports (config.CLIBackends and
// config.InferenceBackends) has exactly one row. A backend is covered only
// when a committed, re-runnable harness made its real CLI produce a correct
// command record, with the CLI's own `--version` output in the evidence
// (C4). Hand-written test data does not count. Every other backend is not
// covered: its agent rows say "repeat-failure check not available for this
// backend", and the row names the reason and the follow-up issue (C5).
//
// The docs table in docs/backend-support-tiers.md ("Repeated-failure check")
// is rendered from this table; TestRepeatFailureCoverageDocsMatchCode fails
// when the two differ or a backend is missing (C13).

// repeatFailureBackendRoutesIssue tracks the backend-specific routes and the
// real-run evidence still missing for every backend below (#14559).
const repeatFailureBackendRoutesIssue = 14559

// repeatFailureSafeguardUnavailable is the shell-activity signal of a covered
// backend that has none, so the not-receiving-data safeguard cannot run (C12).
const repeatFailureSafeguardUnavailable = "safeguard unavailable"

// RepeatFailureCoverage is one backend's row of the coverage table.
type RepeatFailureCoverage struct {
	Backend string
	// Covered is true only with committed real-run evidence (C4).
	Covered bool
	// Route is the producer of the backend's records, or, for a backend that
	// is not covered, what exists today and what is planned.
	Route string
	// Evidence names the committed harness and the CLI `--version` it
	// recorded. Empty when not covered.
	Evidence string
	// EvidencePath is the committed harness evidence, relative to src/.
	// Required when Covered.
	EvidencePath string
	// ShellActivity is the signal the not-receiving-data safeguard watches
	// for this backend, or repeatFailureSafeguardUnavailable. Empty when not
	// covered.
	ShellActivity string
	// Reason says why the backend is not covered. Empty when covered.
	Reason string
	// FollowUp is the issue that tracks covering the backend.
	FollowUp int
}

const (
	rfNeutralRouteNoEvidence = "BASH_ENV route installed while the check is on, but no committed real-run harness evidence yet (C4)"
	rfOwnRouteNotBuilt       = "commands never reach the BASH_ENV route and the backend-specific route is not built yet"
)

// repeatFailureCoverageTable lists every backend in config.CLIBackends order,
// then config.InferenceBackends.
var repeatFailureCoverageTable = []RepeatFailureCoverage{
	{Backend: "claude", Route: "BASH_ENV (neutral), unwraps `eval '…'`", FollowUp: repeatFailureBackendRoutesIssue, Reason: rfNeutralRouteNoEvidence},
	{Backend: "copilot", Covered: true, Route: "Hive reads `events.jsonl`: shell `tool.execution_complete` (`shellExecution.exitCode`)", Evidence: "real-run `events.jsonl` (`record.sh`), `copilot --version`: GitHub Copilot CLI 1.0.91", EvidencePath: "crux/agent/testdata/repeat_failure/copilot/events.jsonl", ShellActivity: "shell `tool.execution_start` / `tool.execution_complete`"},
	{Backend: "goose", Route: "BASH_ENV (neutral)", FollowUp: repeatFailureBackendRoutesIssue, Reason: rfNeutralRouteNoEvidence},
	{Backend: "codex", Route: "BASH_ENV (neutral), one record across `exec /bin/bash -c`", FollowUp: repeatFailureBackendRoutesIssue, Reason: rfNeutralRouteNoEvidence},
	{Backend: "pi", Route: "BASH_ENV (neutral)", FollowUp: repeatFailureBackendRoutesIssue, Reason: rfNeutralRouteNoEvidence},
	{Backend: "bob", Route: "BASH_ENV (neutral) with `SHELL=/bin/bash` (documented shell change: dash → bash)", FollowUp: repeatFailureBackendRoutesIssue, Reason: rfNeutralRouteNoEvidence},
	{Backend: "aider", Route: "guarded `~/.bashrc` line (`aider_bashrc`) sourcing the BASH_ENV script, Hive-managed homes only, with `SHELL=/bin/bash`; the no-tty `/bin/sh -c` path reads no rc file and is not covered", FollowUp: repeatFailureBackendRoutesIssue, Reason: "interactive `$SHELL -i -c` ignores BASH_ENV; `aider_bashrc` route installed while the check is on, but no committed real-run harness evidence yet (C4)"},
	{Backend: "gemini", Route: "BASH_ENV (neutral), unwraps the `{ …; }; __code=$?` wrapper", FollowUp: repeatFailureBackendRoutesIssue, Reason: rfNeutralRouteNoEvidence},
	{Backend: "agy", Route: "`agy-turn` `run_command` steps (headless launch only; the TUI launch has none)", FollowUp: repeatFailureBackendRoutesIssue, Reason: "route built, but no committed real-run harness evidence yet (C4): agy 1.4.0 needs a Google login no harness can provide (tried 2026-10-27: `authentication required`) and takes no stub model provider"},
	{Backend: "cline", Route: "none yet; planned: `cline-turn` command-result records", FollowUp: repeatFailureBackendRoutesIssue, Reason: "`cline-turn` is not wired to the repeat-failure recorder and has no committed real-run harness evidence (C4)"},
	{Backend: "opencode", Route: "BASH_ENV (neutral) with `SHELL=/bin/bash`", FollowUp: repeatFailureBackendRoutesIssue, Reason: rfNeutralRouteNoEvidence},
	{Backend: "kilo", Route: "BASH_ENV (neutral) with `SHELL=/bin/bash`", FollowUp: repeatFailureBackendRoutesIssue, Reason: rfNeutralRouteNoEvidence},
	{Backend: "muse", Covered: true, Route: "Hive reads the session logs (`$XDG_DATA_HOME/muse/sessions/*/*/*/*/session.jsonl`): `bash` call in `assistant_tool_calls_committed`, `exit_code` in its `tool_result_batch_committed` result", Evidence: "real-run `session.jsonl` (`run.sh`, stub provider), `muse --version`: Muse Code 1.4.1 (1.4.1-R4503.1)", EvidencePath: "crux/agent/testdata/repeat_failure/muse/session.jsonl", ShellActivity: "`bash` `assistant_tool_calls_committed` / `tool_result_batch_committed`"},
	{Backend: "omp", Covered: true, Route: "Hive-owned `tool_result` extension (`--extension`), `details.exitCode`", Evidence: "stub-provider harness `run.sh`, `omp --version`: omp/18.13.1", EvidencePath: "crux/agent/testdata/repeat_failure/omp/evidence.txt", ShellActivity: repeatFailureSafeguardUnavailable},
	{Backend: "openhands", Covered: true, Route: "Hive reads the saved conversation events (`~/.openhands/conversations/*/events`): `terminal` `ObservationEvent` (`observation.exit_code`)", Evidence: "real-run saved events (`run.sh`, stub provider), `openhands --version`: OpenHands CLI 1.16.0", EvidencePath: "crux/agent/testdata/repeat_failure/openhands/events", ShellActivity: "`terminal` `ActionEvent` / `ObservationEvent`"},
	{Backend: "omnigent", Route: "none yet; planned: tool-call policy checkpoint (`ALLOW`/`DENY` verdicts) or saved session events", FollowUp: repeatFailureBackendRoutesIssue, Reason: "meta-harness driving Claude Code, Codex or Pi through its own policy engine; " + rfOwnRouteNotBuilt},
	{Backend: "qwen", Route: "none yet; planned: headless turn records", FollowUp: repeatFailureBackendRoutesIssue, Reason: "headless-only backend with no committed real-run harness evidence yet (C4)"},
	{Backend: "crush", Route: "none yet; planned: headless turn records", FollowUp: repeatFailureBackendRoutesIssue, Reason: "headless-only backend with no committed real-run harness evidence yet (C4)"},
	{Backend: "droid", Route: "none yet; planned: headless turn records", FollowUp: repeatFailureBackendRoutesIssue, Reason: "headless-only backend with no committed real-run harness evidence yet (C4)"},
	{Backend: "codewhale", Route: "none yet; planned: headless turn records", FollowUp: repeatFailureBackendRoutesIssue, Reason: "headless-only backend with no committed real-run harness evidence yet (C4)"},
	{Backend: "kiro", Route: "none yet; planned: headless turn records", FollowUp: repeatFailureBackendRoutesIssue, Reason: "headless-only backend with no committed real-run harness evidence yet (C4)"},
	{Backend: "grok", Route: "none yet; planned: headless turn records", FollowUp: repeatFailureBackendRoutesIssue, Reason: "headless-only backend with no committed real-run harness evidence yet (C4)"},
	{Backend: "hermes", Route: "none yet; planned: headless turn records", FollowUp: repeatFailureBackendRoutesIssue, Reason: "headless-only backend with no committed real-run harness evidence yet (C4)"},
	{Backend: "openclaw", Route: "none yet; planned: headless turn records", FollowUp: repeatFailureBackendRoutesIssue, Reason: "headless-only backend with no committed real-run harness evidence yet (C4)"},
	{Backend: "vllm", Route: "follows `claude` (drives Claude Code)", FollowUp: repeatFailureBackendRoutesIssue, Reason: "follows `claude`, which is not covered"},
	{Backend: "llm-d", Route: "follows `claude` (drives Claude Code)", FollowUp: repeatFailureBackendRoutesIssue, Reason: "follows `claude`, which is not covered"},
	{Backend: "litellm", Route: "follows `claude` (drives Claude Code)", FollowUp: repeatFailureBackendRoutesIssue, Reason: "follows `claude`, which is not covered"},
	{Backend: "watsonx", Route: "follows `claude` (drives Claude Code)", FollowUp: repeatFailureBackendRoutesIssue, Reason: "follows `claude`, which is not covered"},
}

// RepeatFailureCoverageTable returns a copy of the coverage table.
func RepeatFailureCoverageTable() []RepeatFailureCoverage {
	return append([]RepeatFailureCoverage(nil), repeatFailureCoverageTable...)
}

// RepeatFailureBackendCovered reports whether the check covers backend. An
// unknown backend is not covered.
func RepeatFailureBackendCovered(backend string) bool {
	backend = strings.ToLower(strings.TrimSpace(backend))
	for _, row := range repeatFailureCoverageTable {
		if row.Backend == backend {
			return row.Covered
		}
	}
	return false
}

// RepeatFailureCoverageMarkdownRows renders the docs table rows, one per
// backend, in table order. The docs carry exactly these lines.
func RepeatFailureCoverageMarkdownRows() []string {
	rows := make([]string, 0, len(repeatFailureCoverageTable))
	for _, row := range repeatFailureCoverageTable {
		status := "Not covered: " + row.Reason
		evidence := "None"
		signal := "n/a"
		if row.Covered {
			status = "Covered"
			evidence = row.Evidence
			signal = row.ShellActivity
		}
		followUp := "—"
		if row.FollowUp > 0 {
			n := strconv.Itoa(row.FollowUp)
			followUp = "[#" + n + "](https://github.com/hivecommons/hive/issues/" + n + ")"
		}
		rows = append(rows, "| `"+row.Backend+"` | "+row.Route+" | "+status+" | "+evidence+" | "+signal+" | "+followUp+" |")
	}
	return rows
}
