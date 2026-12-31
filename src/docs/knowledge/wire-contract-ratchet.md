---
title: X-Hive-*, /data/..., /tmp/.hive-*, /var/run/hive* and claim-marker comment literals are pinned by a wire-contract ratchet — share a constant or carry a mirrors comment
type: gotcha
layer: project
state: approved
tags: [repo:hivecommons/hive, ci, testing, architecture]
source: hivecommons/hive#28450 (architect finding, pinned by hivecommons/hive#28474; runtime path classes added by hivecommons/hive#28606; claim-marker class added by hivecommons/hive#29271)
scope:
  paths: [src/**/*.go]
  labels: []
  lanes: []
---

Before declaring a string literal that is an `X-Hive-*` HTTP header name, a
`/data/...` file path, or a runtime path under `/tmp/.hive-*` (the per-agent
mode/caps enforcement files) or `/var/run/hive*` (the uid map, request
spools, token caches and work files), or a claim-marker comment literal
(an `<!-- <prefix>` opener whose name contains `claim`, such as
`<!-- hive:claim`, the legacy `<!-- hive-claim:`, `<!-- contributor-claim:`
or `<!-- hive:issue-claim-ledger -->`) in a non-test Go file, know that the wire-contract
ratchet in `src/internal/testutil` (`wire_contract_ratchet_test.go`) fails CI
when the same literal appears in more than one package without either a
shared constant or a "mirrors" comment. Two packages agreeing on a
hand-copied literal is a wire contract: each side's tests exercise only its
own copy, so a rename on one side is CI-green and the miss surfaces at
runtime as silent data loss or a fail-closed outage. Test files are out of
scope — they pin behaviour, not package coupling, and several suites
deliberately fake the far side of a contract.

The fix is to import (or introduce) the constant in the package that owns
the contract and delete the private copy — the existing patterns are
`SkinSigHeader` and the skin-bundle headers in `pkg/spoke`, the claim
markers and the contributor-claim parser in `pkg/issueclaim` (the stdlib-only
leaf every claim reader can import), the relay
signature scheme in `pkg/github`, and the shared constants in
`internal/wirecontract` and `crux/metricscache`. When the two sides
genuinely cannot share one declaration (a Go file mirroring a JS constant,
or two modules that must not import each other), carry a "mirrors `<pkg>`"
comment on the literal's own line or the line above, on every occurrence.

The checked-in baseline `wire_contract_allowlist.txt` beside the test holds
the pre-existing hand-copies and only tightens: converting a baseline entry
to a shared constant removes it from the list in the same PR, and a stale
entry — a literal that is no longer multi-package — fails the gate too.
Adding a new entry to land a fresh hand-copy must be justified in review;
never extend the baseline just to make the gate pass.

Shell scripts are outside the Go scan, but the same convention applies to
them: `bin/gh-wrapper.sh` and `bin/git-credential-hive.sh` hardcode
`/tmp/.hive-mode-<agent>` and carry a "mirrors crux/agent ModeFilePath"
comment beside it, so a rename of `agent.ModeFilePath` must change them too.
