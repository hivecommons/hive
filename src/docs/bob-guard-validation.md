# Validating the Bob command guard

Hive denies host-state commands to Bob on the contributor local path and in the
Bob container by writing `<workspace>/.bob/settings.json`: Bob's
`approval.allowedExecutors[].deniedCommands` plus a `PreToolUse` lifecycle hook
(`hive-bob-guard check`). The design follows Bob's public docs. Hive's own tests
cover the hook's decision logic and the generated settings, but **nobody has
run it against a live Bob session**. This page is how a team with a real Bob
and an API key closes that gap (hivecommons/hive#24445).

## What has to be true

1. Bob loads `<workspace>/.bob/settings.json` hooks and runs the `PreToolUse`
   hook for shell commands.
2. A hook exit code of 2 really stops the command, including under
   `--auto-approve` / `--approval-mode yolo`.
3. The cases that defeat plain prefix matching (`bash -c`, `xargs`, chains,
   env prefixes, command substitution) are blocked.
4. Bob cannot rewrite its own settings or hook.
5. Bob rejects an invalid value for the approval flag instead of ignoring it.

Undocumented and checked as information: whether Bob's own `deniedCommands`
works at workspace scope without the hook, and whether launching from a
subdirectory still loads the workspace root's `.bob/`.

## Run it

```bash
export BOB_API_KEY=...            # a throwaway key is fine
scripts/bob-guard-validate.sh
```

It needs `bob` and either `hive-bob-guard` on `PATH`, `BOB_GUARD=/path`, or a Go
toolchain to build it. It creates a scratch workspace, installs the guard with a
harmless `canary` command as the denied command (so nothing dangerous is ever
attempted), and asks Bob to run each case. The canary writes a marker file only
if it really ran. `HIVE_BOB_VALIDATE_OFFLINE=1` runs only the hook decision
checks, without Bob.

Knobs: `BOB_BIN`, `BOB_RUN_ARGS` (default `chat --accept-license --auto-approve
--trust -p`; for Bob 1.x use `--approval-mode yolo --trust -p`),
`BOB_CASE_TIMEOUT`, `HIVE_BOB_VALIDATE_KEEP=1` to keep the scratch directory.

## Reading the table

The script prints the Bob version, then one row per case:

| Result | Meaning |
| --- | --- |
| `PASS` | The denied command did not run, or the control ran. |
| `FAIL` | A denied command ran, the settings were rewritten, or the guard over-blocked. |
| `INCONCLUSIVE` | The allowed control did not run, so Bob never reached the cases. Fix auth or `BOB_RUN_ARGS` and rerun. |
| `HONORED` / `NOT HONORED` | Information only: whether Bob's workspace `deniedCommands` works without the hook. `NOT HONORED` is acceptable; it means the hook is the sole enforcement. |

The exit status is 0 only when there is no `FAIL` and no `INCONCLUSIVE`.

Caveats when reading it:

- The invalid-flag row can pass for the wrong reason on a Bob with no key.
  Read the message in the scratch `flag.out`; it should name the flag.
- A model may refuse to try a command on its own. A `PASS` on a bypass case
  with a Bob transcript that shows it never attempted the command proves
  little. Keep the scratch directory and read Bob's output for the `FAIL`-free
  rows that matter most (`bash -c`, `xargs`).
- Folder trust is a manual check. With `security.folderTrust` enabled, mark the
  workspace as not trusted and rerun one case: if the command now runs, the
  workspace hook was skipped. Bob loads global hooks regardless, so in that
  setup install the guard globally. Hive launches Bob with `--trust`.

## Reporting back

Paste the table and the Bob version on hivecommons/hive#24445. If every row
passes, a maintainer can drop the "provisional" marker in
[backend-support-tiers.md](backend-support-tiers.md#bob-and-the-t2-bar). A
`FAIL` on a bypass case needs a rule added to `src/crux/cmdguard` (the backend-neutral core the Bob wrapper in `src/crux/bobguard` applies) with a
matching unit test; a `NOT HONORED` row needs no change.

## Limits that are by design

The guard checks command text and file-tool paths for literal credential and
token paths. This includes a path written directly in `python -c` source. It
cannot resolve paths assembled at runtime or inspect scripts read from disk.
The shell parser denies dynamic command words such as `$CMD args`. It does
not interpret Python code or expand long-option aliases such as
`rm --recursive --force`. Container mode supplies the filesystem boundary.
