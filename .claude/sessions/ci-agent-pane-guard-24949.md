# Session: ci/agent-pane-guard-24949

Branch: `ci/agent-pane-guard-24949` (base `v6`) — hivecommons/hive#24949.

## What this PR does

1. **CI wiring (the issue's headline):** `node --test bin/lib/*.test.js` added
   to the "Contributor Relay Syntax + Tests" step in `.github/workflows/v2-ci.yml`,
   so the agent-pane guard's node test from #24886 finally runs. Glob, not a
   literal filename, so the next `bin/lib` test cannot be missed the same way.
2. **Wiring guard:** new `bin/test_bin_js_suites_wired.sh`, the node-test
   sibling of `bin/test_bin_suites_wired.sh` (#4363) — every `bin/**/*.test.js`
   must be run by a `node` invocation in a workflow (exact path, plain `node
   <file>` for the self-executing suites, or a matching glob), else fail with
   instructions; exemptions go in `UNWIRED_ON_PURPOSE`. Wired into v2-ci.yml
   next to its shell sibling (which also covers it, since it matches
   `bin/test_*.sh`). Verified it fails on the pre-change tree and passes after.
3. **IsolateTmux temp-dir cleanup + probe wiring:** #24954 (merged mid-task)
   added `FinishTmuxProbe` (probe + private-dir removal) to
   `internal/testutil`, wired only into `pkg/dashboard`. This PR wires it into
   every remaining guarded package: new minimal `TestMain`
   (`os.Exit(testutil.FinishTmuxProbe(m.Run()))`) in the seven guard files
   that had none (cmd/hive, hivectl, scheduler, fleetreport, policies,
   rotation, nousdeps), and the exit wrapped in the five that had one
   (hubbackup, config, tui, github, hub).
4. **Crux copy:** ported #24954's probe additions (VerifyTmuxIsolation,
   FinishTmuxProbe + tests) to `src/crux/internal/testutil/agentpane.go`, and
   reworked `crux/agent`'s TestMain to reuse the guard's private `TMUX_TMPDIR`
   as its socket dir (instead of creating and abandoning a second one) and to
   finish with the probe. The TMUX/TMUX_TMPDIR restore-at-exit was dead code
   before `os.Exit` and would have tripped the probe; removed.
5. **Ratchet:** `src/internal/testutil/agentpane_cleanup_ratchet_test.go`
   fails when a package has the GuardAgentPane init but no FinishTmuxProbe
   call — the 14th guarded package cannot forget the cleanup again.
6. AGENTS.md probe sentence updated (all guarded binaries, not just
   dashboard); changelog fragment `fixed-24949-…`.

## Notes for rework/review

- Rebased off v6 tip `361ac02f3` after #24954 landed mid-task; the original
  CleanupAgentPane design was dropped in favor of #24954's FinishTmuxProbe.
- TRUSTED_SCRIPTS_TREE only pins `src/scripts`; the new `bin/` script needs
  no re-pin.
- The issue also asks to port the guard to the standalone `hivecommons/crux`
  repo (its `internal/testutil` has no agentpane guard at all); that is a
  separate PR in that repo.
