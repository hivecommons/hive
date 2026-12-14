# OpenSpec v2.3.0 fixtures

Every file in this directory is the byte-for-byte stdout of the pinned
`openspec` release (Fission-AI/OpenSpec v2.3.0,
https://github.com/Fission-AI/OpenSpec/releases/tag/v2.3.0, darwin-arm64
tarball SHA-256 `21084a5aa4b82ebc2a828bbebdb9d31272505cdebd96781bdce7c1d3b753ebc9`)
run against a scratch project holding one spec-driven change
(`add-dark-mode`) with proposal, specs, design and tasks artifacts. The
scratch project was created with `openspec init demo --tools none`, `openspec
new change add-dark-mode` and hand-written artifacts, so the shapes are the
CLI's own, not hand-composed:

- `change-planning-complete.json`: `openspec status --change add-dark-mode
  --json` after every artifact was written (all four `done`).
- `change-planning-in-progress.json`: the same command before any artifact
  was written (proposal `ready`, the rest `blocked`); the paths were
  shortened to `/tmp/demo` after capture.
- `change-specs-skipped.json`: `openspec status --change skip-specs
  --json` for a change whose `.openspec.yaml` declares `skip_specs: true`
  (proposal `done`, specs `skipped`, design `ready`, tasks `blocked`); the
  paths were shortened to `/tmp/demo` after capture.
- `change-error-not-found.json`: `openspec status --change nonexistent
  --json` (exit 1).
- `no-openspec-root.json`: `openspec list --json` outside an initialized
  project (exit 1).
- `list-changes.json`: `openspec list --json` with the one change present.
- `apply-tasks.json`: `openspec instructions apply --change add-dark-mode
  --json`, whose checkbox tasks.md tracked three tasks with one done.
- `show-deltas.json`: `openspec show add-dark-mode --json` after the spec
  delta was moved to the capability layout (`specs/theme/spec.md`).

The shapes are documented upstream in OpenSpec's `docs/cli.md`
("Agent-Compatible Commands") and implemented in `src/core/list.ts`,
`src/commands/workflow/status.ts`, `src/core/change-status-policy.ts`
(artifact statuses done | skipped | ready | blocked) and the show/instructions
commands.
