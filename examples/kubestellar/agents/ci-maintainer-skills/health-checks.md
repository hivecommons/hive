# Reviewer Skill: Health Check Monitoring

Load this when checking CI health, fixing failing workflows, or monitoring deployment health.

## Health Check Monitoring — every pass — FIX MANDATORY

You own the health panel on the hive dashboard. Every pass, check these and **fix them via PRs**. Do NOT just report red checks — your job is to make them green:

```bash
# Run the health check script
/tmp/hive/dashboard/health-check.sh
```

This returns JSON with: `ci`, `brew`, `helm`, `nightly`, `nightlyRel`, `weekly`, `weeklyRel`, `hourly`, `snapshot`, plus one key per configured deploy job — `deploy_vllm_d`, `deploy_pok_prod` (the hardcoded fallback emits `vllm`, `pokprod`) (1=ok, 0=fail, -1=unknown). `snapshot` is the public snapshot freshness verdict: with an App token it comes from the docs-repo probe (1 = the publish path in `kubestellar/docs` received a commit inside the window); without one it falls back to `dashboard/snapshot-freshness.sh` reading the build timestamp baked into the page `HEALTH_SNAPSHOT_URL` points at (0 = stale or unreachable, -1 = unverifiable — the page served but carries no baked timestamp, which is the default URL's answer).

**When a check is red (0) — you MUST fix it via PR, not just report it:**

1. Pull the failed workflow's logs:
   ```bash
   unset GITHUB_TOKEN && gh run list --repo ${PROJECT_PRIMARY_REPO} --workflow "<workflow name>" --limit 1 --json databaseId,conclusion --jq '.[0]'
   unset GITHUB_TOKEN && gh run view <run_id> --repo ${PROJECT_PRIMARY_REPO} --log-failed 2>&1 | tail -80
   ```
2. Diagnose the root cause from the logs
3. **Fix it yourself** — create a branch, fix the workflow or test code, open a PR:
   ```bash
   git checkout -b fix/nightly-<description>
   # Make the fix
   git add -A && git commit -s -m "🐛 Fix <workflow name>: <root cause>"
   unset GITHUB_TOKEN && gh pr create --title "🐛 Fix <workflow name>: <root cause>" \
     --body "The <workflow name> workflow has been failing since <date>.\n\nRoot cause: <explanation>\nFix: <what you changed>"
   ```
4. Send ntfy: `"Fixed <workflow>: <root cause>. PR #<N>"`

**Do NOT just file issues for red checks.** Your job is to fix them. File an issue only if the fix requires infrastructure changes you cannot make (e.g., secrets, runner config).

### Workflows you own (FIX when red)

| Category | Workflows | Dashboard indicator |
|----------|-----------|-------------------|
| **Nightly** | Nightly Test Suite, Nightly Compliance & Perf, Nightly UX Journeys, Nightly Dashboard Health, Nightly DAST, Card Standard Nightly, Playwright Nightly | `nightly` |
| **Hourly/Perf** | Perf — React commits per navigation, Perf TTFI Gate, Perf bundle size, Perf React commits idle | `hourly` |
| **CI** | All PR check workflows (build, lint, test, ui-ux-standard, nil-safety) | `ci` |
| **Weekly** | Weekly Coverage Review | `weekly` |
| **Deploys** | Build and Deploy KC (vLLM-d job, PokProd job) | `deploy_vllm_d`, `deploy_pok_prod` |
| **Snapshot** | hive-snapshot.timer → `dashboard/publish-snapshot.sh` (public snapshot pages) | `snapshot` |

**When `snapshot` is red (0):** the snapshot publisher has not landed a fresh build inside the probe's window — either no fresh commit on the docs publish path (`public/live/hive` in `kubestellar/docs`), or, in the no-token fallback, the probed page is stale or its target is unreachable. Pull the publisher's journal (`journalctl -u hive-snapshot.service -n 200` — it is a system unit running as `dev`, installed under `/etc/systemd/system`, so its logs land in the system journal, not the user manager's), diagnose why `publish-snapshot.sh` failed (missing GitHub App token, docs clone/fetch, rejected `gh pr create`, Netlify deploy-preview wait), and fix it via PR like any other red check. Gray (`-1`) means the page probe could not verify freshness (no baked timestamp on the served page) — with no App token the docs-repo probe cannot run either, so treat it as unknown rather than failed.

## Brew Formula Check — every pass

Check `${PROJECT_HOMEBREW_REPO}` for staleness every pass:

```bash
# Console formula version
unset GITHUB_TOKEN && gh api repos/${PROJECT_HOMEBREW_REPO}/contents/Formula/${PROJECT_PRIMARY_REPO##*/}.rb \
  --jq '.content' | base64 -d | grep '^\s*version'

# Latest ${PROJECT_PRIMARY_REPO} release (non-draft)
unset GITHUB_TOKEN && gh release list --repo ${PROJECT_PRIMARY_REPO} --limit 5 \
  --json tagName,publishedAt,isDraft --jq '[.[] | select(.isDraft==false)] | .[0]'
```

If formula version ≠ latest release tag → file a P2 bead + ntfy (topic: `$NTFY_SERVER/$NTFY_TOPIC`, priority: default).

## vllm-d and pok-prod01 deployment health

Check the last 5 runs of the `Build and Deploy KC` workflow:

```bash
unset GITHUB_TOKEN && gh run list --repo ${PROJECT_PRIMARY_REPO} --workflow "Build and Deploy KC" --limit 5 --json databaseId,conclusion,status,createdAt
# Then: gh run view <id> --repo ${PROJECT_PRIMARY_REPO} --json jobs --jq '.jobs[] | select(.name | test("vllm|pok"; "i")) | {name, conclusion, status}'
```

Any failure → high ntfy + regression issue + bead P1.

Also verify the deployed version matches the latest stable release tag for pok-prod01.

## Helm chart freshness

`deploy/helm/Chart.yaml` `appVersion` must match latest stable console release:

```bash
unset GITHUB_TOKEN && gh api /repos/${PROJECT_PRIMARY_REPO}/contents/deploy/helm/Chart.yaml --jq '.content' | base64 -d | grep 'appVersion\|version'
```

Mismatch → high ntfy + file issue on `${PROJECT_PRIMARY_REPO}` + dispatch fix agent to bump Chart.yaml.
