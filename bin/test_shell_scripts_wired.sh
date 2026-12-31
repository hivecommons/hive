#!/usr/bin/env bash
# Every production shell or Python script in the guarded trees must be run
# by something, or be a written-down exception (#26040, #27919).
#
# This is the production-script sibling of test_bin_suites_wired.sh (#4363).
# That guard closes the hole where a TEST SUITE exists and nothing runs it;
# this one closes the hole where a PRODUCTION SCRIPT ships and nothing runs,
# lints, or executes it anywhere. Each instance had to be found and filed one
# at a time: the dashboard snapshot builder (#26014), the root installers and
# systemd units (#26016), the snapshot publishers, the agent supervisor and
# the gh reaper that systemd units ExecStart — all shipped green because
# nothing FAILS when a script is simply never named by anything that runs.
#
# The rule: a production .sh or .py under bin/, dashboard/, scripts/,
# src/scripts/ or hack/, or the root install.sh/uninstall.sh, must be named by
# at least one workflow, the Justfile, a hook, or a test suite —
# or carry an entry in UNWIRED_ON_PURPOSE with a reason. The list is the
# point, not an apology: "not in CI" becomes a decision someone wrote down
# rather than something that happened, and every entry is a place a future
# suite can land. src/scripts/ joined in #28039: until then its production
# scripts were invisible to every census — test-scripts-suites-wired.sh
# (#26015) covers only test-* suites there, so a non-test script named by
# nothing that runs shipped green silently. hack/ joined in #28216: it holds
# operator tooling that acts on the live repository.
#
# What counts as "named" is deliberately stricter than the suite guard's
# grep, because a production script is mentioned everywhere without being
# run — in comments, in docs, in a contract test explaining what it does NOT
# execute (#5483), inside a longer filename, or in a curl URL. So the corpus
# is built by (1) stripping full-line comments, (2) dropping lines that carry
# a URL, and (3) reducing what is left to filename-shaped tokens, which a
# script matches only by exact token equality. src/deploy/ is outside the
# corpus for the same reason: its unit-contract tests name the ExecStart
# scripts they deliberately do not execute.
# A workflow's trigger filter (on.<event>.paths) is dropped as well: it names
# files that start a lane, not files the lane runs.
#
# This guard is itself a bin/ test suite and is wired like any other. Its own
# filename — and the ratchet's — are excluded from the corpus: both enumerate
# script names mechanically (the exception list below, the ratchet's scope),
# and a name they enumerate must not count as that script being wired by
# them.
#
# Run: bash bin/test_shell_scripts_wired.sh
# Exit codes: 0 every script is wired or declared, 1 at least one is orphaned.

set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
GUARD_NAME="test_shell_scripts_wired.sh"
RATCHET_NAME="test_shellcheck_ratchet.sh"
# One bare YAML list item holding a single path or glob, optionally quoted:
# the shape of a workflow trigger filter entry (on.<event>.paths).
TRIGGER_PATH_ITEM="^[[:space:]]*-[[:space:]]+[\"']?[!A-Za-z0-9_.*/-]+[\"']?[[:space:]]*\$"

# Production scripts deliberately not referenced by anything that runs. The
# healthy state is an empty list; every entry names why, specifically enough
# that a reviewer can judge whether it still holds. Format: path|reason.
#
# The entries below are the census (#26040 for the root trees, #28039 for
# src/scripts/, #28216 for hack/): scripts that run only on a deployed hive or an operator's
# host, where CI has nothing to drive them against, plus sourced libraries
# with no standalone behaviour. They are the backlog this guard now keeps
# visible.
UNWIRED_ON_PURPOSE=(
  "bin/agent-healthcheck.sh|runtime: watches a live agent log and kills/respawns its tmux session; needs a deployed supervisor stack"
  "bin/architecture-detector.sh|pre-kick pipeline stage on a live hive; reads /var/run/hive-metrics/actionable.json"
  "bin/conflict-sweeper.sh|pre-kick pipeline stage on a live hive; clones and force-pushes real PR branches"
  "bin/contributor-dispatcher.sh|pre-kick monitor; reads live /var/run/hive-metrics state written by the dashboard server"
  "bin/copilot-comment-checker.sh|pre-kick monitor; scans live PR review comments through the GitHub API on a deployed hive"
  "bin/cve-sweep.py|run in CI only by the Go test suite src/pkg/policies/cve_sweep_test.go, which runs it against a fixture checkout with a stub OSV server and an unreachable database; no workflow step, Justfile target, hook or shell suite names it"
  "bin/federation-heartbeat.sh|systemd-timer runtime; posts this hive's live stats to the federation registry"
  "bin/ga4-anomaly-detector.sh|needs a GA4 service-account key; its computation lib is unit-tested by test_ga4_anomaly_detector.sh"
  "bin/gh-app-token.sh|needs the hive's GitHub App credentials on the host"
  "bin/gh-zombie-reaper.sh|cron reaper on a live host; kills stuck gh processes (#26040)"
  "bin/hive-checkout-guard.sh|host-side systemd ExecStartPre guard; exercised by every deployed unit start (#5435)"
  "bin/hive-clone.sh|run in CI only by the Go test TestForgejoHiveLane (src/cmd/hive/forgejo_hive_e2e_test.go, runTool), which builds the file name; no workflow step, Justfile target, hook or shell suite names it"
  "bin/hive-dashboard-upgrade-helper.sh|closed host-side executor; invoked by a live dashboard upgrade request"
  "bin/hive-merge.sh|runtime relay; needs a live hive watcher to drain the merge-request queue"
  "bin/hive-prereq-check.sh|operator tool; probes the host LXC container's prerequisites"
  "bin/hive-push-branch.sh|run in CI only by the Go test TestForgejoHiveLane (src/cmd/hive/forgejo_hive_e2e_test.go, runTool), which builds the file name; no workflow step, Justfile target, hook or shell suite names it"
  "bin/hive-status.sh|runtime relay; needs the live hive's status-requests queue (#20372)"
  "bin/hive.sh|host CLI entry point, installed to /usr/local/bin by install.sh and exec'd by the deployed units"
  "bin/install-copilot-exec-shim.sh|host-specific operator fix; wraps the Copilot platform binary through the glibc loader (#17729)"
  "bin/kick-outcome-tracker.sh|governor end-of-tick runtime; reads live kick and outcome state"
  "bin/lib/contributor-commit-msg.sh|run in CI only by the Go test suite src/pkg/config/contributor_commit_hook_test.go, which installs and runs the hook in a scratch repository; installed at container launch by bin/contributor-agent.sh through configure_container_commit_hook (bin/lib/git-identity.sh); no workflow step, Justfile target, hook or shell suite names it"
  "bin/notify.sh|sourced notification library for the runtime scripts above; no standalone behaviour"
  "bin/nous-install.sh|operator supply-chain install into /opt/nous at a pinned commit (#8104)"
  "bin/nous-runner.sh|strategist runtime helper; invokes the real Nous framework at /opt/nous"
  "bin/outreach-tracker.sh|pre-kick monitor; queries outreach PRs on external repos through the live GitHub API"
  "bin/pr-cluster-detector.sh|pre-kick pipeline stage; reads live actionable.json"
  "bin/relay-paste-smoke.sh|opt-in manual smoke; needs tmux and a live relay (exits 77 without tmux)"
  "bin/run-pipeline.sh|pre-kick orchestrator invoked by bin/kick-agents.sh on a live hive"
  "bin/supervisor-kick.sh|operator tool; drives live Copilot tmux sessions"
  "bin/supervisor.sh|host runtime: ExecStart of hive.service; manages live agent tmux sessions (#26040)"
  "bin/token-collector.sh|runtime collector; reads live beads and token metrics into /var/run/hive-metrics"
  "bin/token-usage.py|operator report over personal Claude and Copilot CLI session JSONL under ~/.claude/projects and ~/.copilot/session-state"
  "dashboard/agent-activity.py|legacy dashboard/server.js collector; tails local Claude sessions and maintains offsets and caches in /var/run/hive-metrics"
  "dashboard/agent-metrics.sh|dashboard runtime collector on a live host; reads project config and live GitHub state"
  "dashboard/agent-summaries.sh|dashboard runtime collector; reads live bead and status files"
  "dashboard/api-collector.sh|dashboard runtime collector; one live GitHub API fetch into the shared cache"
  "dashboard/build-snapshot.sh|runtime; fetches the live dashboard API to bake a snapshot (the builder is #26014)"
  "dashboard/health-check.sh|dashboard runtime; probes live workflow state through the GitHub API"
  "dashboard/publish-snapshot-v2.sh|multi-instance snapshot publisher on deployed v2 hives; opens and merges a real docs PR (#26040)"
  "dashboard/publish-snapshot.sh|systemd-timer runtime; clones the docs repo with an App token and opens/merges a real PR (#26040)"
  "dashboard/token-collector.sh|runtime; scans live ~/.claude session JSONL on the host"
  "hack/dashboard-stillness/record.sh|manual only; records a live hive's data for the stillness harness, which needs browsers (hack/dashboard-stillness/README.md); the causes it found are covered by src/pkg/dashboard/dashboard_stays_put.test.js, which CI runs"
  "scripts/betty-live-smoke.sh|manual only; needs a real meetings model — CI runs the deterministic suite in pkg/meetings/betty against fakes"
  "scripts/bob-guard-validate.sh|validation kit that needs a real Bob client (#24445); manual only"
  "scripts/bump-litellm-catalog.sh|maintainer bump tool; rewrites the pinned catalog and fixture against the live GitHub API"
  "scripts/gocacheprog-bench.sh|benchmark; needs the remote Go build cache and runs minutes-long builds (#24164)"
  "src/scripts/betty-latency-report.sh|runtime: measures Betty's live-meeting answer latency against a deployed hive's dashboard API; needs a dashboard token (src/docs/meetings.md, #28039)"
  "src/scripts/lib-dco-identity.sh|sourced DCO identity library for check-dco-trailers.sh and check-squash-signoff-attribution.sh (both wired); no standalone behaviour, like bin/notify.sh"
  "src/scripts/outcome-benchmark.sh|operator regeneration tool; drives hivectl evidence benchmark over a stored evidence tree; pkg/outcomebench (TestCommittedReportAssets) guards the committed artifacts it regenerates"
  "src/scripts/render-compliance-tables.py|operator regeneration tool; rewrites the generated tables in src/docs/compliance.md from src/pkg/compliance/profiles; TestComplianceDocTablesMatchProfiles (pkg/compliance) fails CI when the doc drifts"
  "src/scripts/twitch-channel-cta.sh|runtime: sets a Twitch channel's title/category/tags through the Twitch API with per-broadcaster user tokens (src/docs/streaming-the-activity-monitor.md, #28039)"
)

failures=0
checked=0

is_exempt() {
  local path="$1" entry
  for entry in "${UNWIRED_ON_PURPOSE[@]}"; do
    [[ "${entry%%|*}" == "$path" ]] && return 0
  done
  return 1
}

exempt_reason() {
  local path="$1" entry
  for entry in "${UNWIRED_ON_PURPOSE[@]}"; do
    if [[ "${entry%%|*}" == "$path" ]]; then
      printf '%s' "${entry#*|}"
      return 0
    fi
  done
  printf 'no reason recorded'
}

printf '=== production shell and Python scripts are wired or declared (#26040, #27919) ===\n\n'

# ── The corpus: every place that can legitimately run a script. ────────────
# Full-line comments are stripped, URL-carrying lines are dropped, and the
# rest is reduced to filename-shaped tokens, so a script matches only by
# exact token equality (see the header for why a plain substring grep counts
# mentions that never run anything).
corpus="$(mktemp)"
tokens="$(mktemp)"
trap 'rm -f "$corpus" "$tokens"' EXIT

shopt -s nullglob
corpus_sources=(
  "${ROOT}/.github/workflows"/*
  "${ROOT}/.github/scripts"/*
  "${ROOT}/Justfile"
  "${ROOT}/githooks"/*
  "${ROOT}"/bin/test_*.sh
  "${ROOT}"/bin/*.test.sh
  "${ROOT}"/bin/*.test.js
  # bin/lib suites run in CI too (`node --test bin/lib/*.test.js`, #24949).
  "${ROOT}"/bin/lib/test_*.sh
  "${ROOT}"/bin/lib/*.test.sh
  "${ROOT}"/bin/lib/*.test.js
  "${ROOT}/dashboard/test"/*
  # src/scripts suites run in CI too, each wired by name into a workflow
  # (enforced by src/scripts/test-scripts-suites-wired.sh, #26015), and a
  # suite that runs in CI is a place a script is legitimately run from —
  # exactly as for bin/ above.
  "${ROOT}"/src/scripts/test-*.sh
  "${ROOT}"/src/scripts/test-*.py
)
# bin/lib/ suites are corpus sources for the same reason the production
# inventory recurses into bin/lib/: CI runs `node --test bin/lib/*.test.js`
# (#24949), and a suite that runs in CI is a place a script is legitimately
# run from — a flat glob here once orphaned every script only a bin/lib/
# suite exercises.
shopt -u nullglob

stripped=0
for src in "${corpus_sources[@]}"; do
  [[ -f "$src" ]] || continue
  case "$(basename "$src")" in
    "$GUARD_NAME"|"$RATCHET_NAME") continue ;;
  esac
  # Skip binaries (log fixtures and images live under .github/); a file grep
  # cannot read is not a place a script runs from.
  grep -Iq . "$src" 2>/dev/null || continue
  # grep returns 1 when every line is a comment; that is a valid outcome.
  case "$src" in
    "${ROOT}/.github/workflows/"*)
      # A trigger filter entry names a file that STARTS the lane, not one
      # the lane runs. A step that runs a script is never a bare list item.
      grep -v '^[[:space:]]*#' "$src" 2>/dev/null | grep -vE "$TRIGGER_PATH_ITEM" >>"$corpus" || true
      ;;
    *)
      grep -v '^[[:space:]]*#' "$src" >>"$corpus" 2>/dev/null || true
      ;;
  esac
  stripped=$((stripped + 1))
done

if [[ "$stripped" -eq 0 || ! -s "$corpus" ]]; then
  printf '::error::the search corpus is empty — passing here would assert nothing\n'
  exit 1
fi

# Lines that carry a URL name downloads, not repository scripts; a genuine
# reference sharing a line with one is rare enough that failing toward "write
# it down" is the right trade.
grep -v '://' "$corpus" | grep -ohE '[A-Za-z0-9_.-]+' | sort -u >"$tokens" || true
if [[ ! -s "$tokens" ]]; then
  printf '::error::the reference token set is empty — passing here would assert nothing\n'
  exit 1
fi
printf 'corpus: %d source(s), %d reference token(s)\n\n' "$stripped" "$(wc -l <"$tokens")"

# ── The inventory: every production script in the guarded trees. ───────────
# Recursive, because bin/lib/ holds sourced production libraries; testdata
# fixtures are not production. Skip bin's shell suites and Python test files,
# and src/scripts' test-* suites (their wiring is #26015's guard's job).
production=()
while IFS= read -r f; do
  case "$f" in
    bin/test_*.sh|bin/*/test_*.sh|bin/*.test.sh|*/test_*.py|*/*_test.py|src/scripts/test-*) continue ;;
  esac
  production+=("$f")
done < <(cd "${ROOT}" && find bin dashboard scripts src/scripts hack \( -name '*.sh' -o -name '*.py' \) \
  -not -path '*/testdata/*' -not -path '*/node_modules/*' -not -path 'dashboard/test/*' | sort)
shopt -s nullglob
for f in "${ROOT}"/*.sh; do
  production+=("$(basename "$f")")
done
shopt -u nullglob

for path in "${production[@]}"; do
  checked=$((checked + 1))
  name="$(basename "$path")"

  # Exact token equality: a workflow step, a `just` recipe, a hook, and a
  # test suite all name the file as one filename-shaped token.
  if grep -qxF -- "$name" "$tokens"; then
    printf '  PASS: %s\n' "$path"
    continue
  fi

  if is_exempt "$path"; then
    printf '  SKIP: %s — unwired on purpose: %s\n' "$path" "$(exempt_reason "$path")"
    continue
  fi

  printf '  FAIL: %s is not run by any workflow, Justfile target, hook, or test suite\n' "$path"
  printf '        Write a suite that exercises it (see bin/README.md for the house pattern),\n'
  printf '        wire an existing one into .github/workflows/, or add it to\n'
  printf '        UNWIRED_ON_PURPOSE in bin/%s with the reason.\n' "$GUARD_NAME"
  failures=$((failures + 1))
done

# Census integrity, two directions, so the list cannot rot silently:
#   - an entry whose script no longer exists FAILS: a deleted script takes
#     its line with it, or the next reader chases a reason for a ghost;
#   - an entry whose script has since been wired is a stale line, noticed
#     here so the census stays honest.
for entry in "${UNWIRED_ON_PURPOSE[@]}"; do
  path="${entry%%|*}"
  if [[ ! -f "${ROOT}/${path}" ]]; then
    printf '  FAIL: %s is exempt but no longer exists; remove its UNWIRED_ON_PURPOSE entry\n' "$path"
    failures=$((failures + 1))
    continue
  fi
  if grep -qxF -- "$(basename "$path")" "$tokens"; then
    printf '::notice::%s is wired now; remove its UNWIRED_ON_PURPOSE entry in bin/%s\n' "$path" "$GUARD_NAME"
  fi
done

printf '\nChecked %d production script(s), %d orphaned, %d declared unwired on purpose.\n' \
  "$checked" "$failures" "${#UNWIRED_ON_PURPOSE[@]}"
[[ "$failures" -eq 0 ]] || exit 1
exit 0
