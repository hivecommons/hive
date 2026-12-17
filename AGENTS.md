# Agent instructions for hivecommons/hive

These rules apply to every AI agent (hive agents, Copilot CLI, Claude Code, Codex, …) working in this repository. Human contributor guidance lives in [CONTRIBUTING.md](CONTRIBUTING.md); where the two differ for agents, this file wins.

## Testing: CI runs the tests, you do not

- **Do not run `go test`, `go build ./...`, `go vet`, `golangci-lint`, or the docs/citation guards locally.** Commit, push, open the PR and read `gh pr checks <n>` plus the failing job log. If CI fails, fix from the log and push again; do not "reproduce locally first". CI is the sole verdict.
- The only local check worth running is `gofmt -l` on files you changed.
- **Never run this repository's test suite from inside an agent pane.** Parts of it manage real processes and can kill your own session. Test binaries that run scripts or tmux (`pkg/dashboard`, `pkg/config`, `pkg/tui`, `pkg/hivectl`, `pkg/github`, `pkg/hub`, `cmd/hive`, `crux/agent` and others) and the node tests that spawn processes enforce this: they exit at once with a message when `HIVE_AGENT_SESSION`, `HIVE_AGENT_ID`, `HIVE_AGENT` or `HIVE_CONTRIBUTOR_MODE=true` is set, and they point tmux at a private `TMUX_TMPDIR`; the `pkg/dashboard` binary also probes after the run and exits 3 if the caller's tmux server was reachable or its server socket vanished. Humans can override with `HIVE_ALLOW_LOCAL_GO_TEST=1`; CI sets none of these.

## Working style

- Keep changes surgical and PR-sized; one concern per PR.
- Sign commits (`git commit -s`); PR titles start with an emoji (`✨` feature, `🐛` fix, `📖` docs or proposal, `🌱` chore, `⚠️` breaking, `🔒` security); `📝` fails the PR Type gate.
- **Every PR that changes behaviour under `src/` carries a changelog fragment, written before you open the PR.** The required `changelog-fragment-guard` check fails without one, and that red verdict also fails `native-queue-policy`, so a forgotten one-line file costs two red checks and a rework round (#24596).
  - **Name:** `changelog.d/<category>-<pr-or-issue>-<short-slug>.md` at the repository root, e.g. `changelog.d/fixed-24527-webhook-blocked-by.md`. `<category>` is exactly one of `added`, `changed`, `deprecated`, `fixed`, `security` (it picks the CHANGELOG subsection and the semver bump); `fix-`, `feat-` or `chore-` fail the guard. From inside `src/` (the Go module) the path is `../changelog.d/`; anything written to `src/changelog.d/` is never compiled into `CHANGELOG.md`, fails the guard, and fails the release (#18264).
  - **Content:** a single `- ` bullet of one or two sentences in the voice of the existing `CHANGELOG.md` entries: what changed for an operator or contributor, why it matters, and the issue link. No headings, no `<!-- release: none -->`. One fragment per PR; if the guard's autofix already pushed one, reword that file rather than adding a second.
  - **No fragment needed:** docs-, test- and CI-only changes are exempt automatically (exact set: [src/docs/knowledge/changelog-fragment-exemptions.md](src/docs/knowledge/changelog-fragment-exemptions.md)). Any other change that is genuinely not user-visible (refactor, dependency churn, test plumbing) takes the `no-changelog` label instead of a fragment: `gh pr edit <pr> --add-label no-changelog`, or ask a maintainer to add it.
  - When the guard does fail, its log and PR comment name the exact file to create; create that file (adjusting the category if it guessed wrong) instead of inventing a new name.
- Do not hand-edit `src/docs` file:line citations; when CI's citation guard reports drift, run `python3 src/scripts/check-docs-citations.py --fix`.

## Project knowledge is scoped, not global

This file is tone and working style only. Repository facts (module layout, CI guards, exact changelog exemptions, gotchas) each live in one entry under [src/docs/knowledge/](src/docs/knowledge/) with a `scope:` block naming the paths, labels and lanes it applies to. Hive injects matching entries into a kick; from a plain checkout, read the entries whose `scope.paths` match the files you are about to touch. Format: [src/docs/knowledge-entries.md](src/docs/knowledge-entries.md); injection: `src/docs/agent-knowledge-and-memory.md`.
