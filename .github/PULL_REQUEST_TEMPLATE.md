## Summary

- 

## Related issues

Fixes #

## Testing

- [ ] Not run locally: CI runs validation for agent-authored PRs (AGENTS.md forbids local builds/tests in agent panes).
- [ ] Other / manual verification (explain):


<details>
<summary>Adding or changing a CLI backend? (delete if not applicable)</summary>

See the [backend support tiers and acceptance bar](../src/docs/backend-support-tiers.md).

- [ ] PR body states the claimed tier per launch path (`pod` / `local`).
- [ ] List parity: `config/backends.conf` (`KNOWN_BACKENDS`, binary, `backend_perm_flag`) and Go backend lists/tests agree.
- [ ] Local posture is declared and tested (`backend_perm_flag` plus sandbox / deny-list / refusal-gated posture).
- [ ] Safety flags are honored: include the exact flag string and invalid-value transcript.
- [ ] Credential detection is honest (no `--version`-only success unless it proves auth).
- [ ] Docs rows updated in `docs/backend-setup.md` and `src/docs/sandbox-isolation.md`.
- [ ] Installs are pinned by version and checksum when added to images.
- [ ] Metering posture is stated (metered, explicitly unmetered, or blocked for budget-gated hives).

</details>

<details>
<summary>Changing forge behavior? (delete if not applicable)</summary>

Forge adapters, forge relays (`src/cmd/hive/forge_*`), the push broker, or the dashboard / contributor / scheduler paths on a Forgejo hive. The real-Forgejo lanes are the `.github/workflows/forgejo-*.yml` workflows (tests in `src/pkg/forge/forgejo_smoke_test.go`, `src/pkg/forge/forgee2e/`; the minted-JWT live lane and [`forgejwt`](https://github.com/hivecommons/crux/tree/v0.5.0/forgejwt) live in hivecommons/crux); see #20414 for the scenario list.

- [ ] Forgejo e2e scenario that covers this change (for example `kick-tools-live`): 
- [ ] Or: no scenario covers it, because: 

</details>

## Contributor checklist

- [ ] **Changelog** (required when `src/` code changes, or CI fails): added `changelog.d/<added|changed|deprecated|fixed|security>-<pr-or-slug>.md` (at the repository root — **not** `src/changelog.d/`, which is never compiled) containing one `- ` bullet — e.g. `echo '- Fix X when Y' > changelog.d/fixed-1234.md` — **or** the change is not user-visible and a maintainer added the `no-changelog` label. Never edit `CHANGELOG.md` directly (#5675).
- [ ] PR targets the correct release line (`v5` by default; `v6` only for dashboard-optional work; `v4` only for critical/security maintenance) unless a maintainer requested another branch.
- [ ] Title uses the repo emoji convention, for example `📖 docs: ...`, `🐛 fix: ...`, or `✨ feature: ...`.
- [ ] Commits include DCO sign-off (`git commit -s`).
- [ ] Docs, examples, and policies are updated when behavior changes.
- [ ] No secrets, credentials, or local runtime state are committed.
