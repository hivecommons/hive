# OSV lockfile scan gate

A reusable workflow, `.github/workflows/osv-lockfile-scan.yml`, that scans every lockfile in the calling repository against the [OSV](https://osv.dev) database and fails on a known-vulnerable dependency ([#29540](https://github.com/hivecommons/hive/issues/29540)).

## Why

The CVE sweep reported that seven hivecommons repositories ran no vulnerability scanner at all (hivecommons.github.io, homebrew-hive, hotshot, pluk, promptargs, rationguard, benchmarks). None had a known vulnerable version on the day of the sweep, so the gap was not about today: it was that the next advisory against a pinned dependency would catch nothing between agent sweeps. Dependabot opens update PRs but does not alert on advisories against what is pinned now, and this repository's own govulncheck lane only reaches the Go module under `src/`. Seven instances is over the three-of-a-class bar, so the fix is one shared gate rather than seven one-off scripts — the same shape as the [Contributing drift gate](contributing-drift-gate.md).

## What it scans

The gate installs a pinned `osv-scanner` release (version tag plus sha256, both committed in the workflow) and runs `osv-scanner scan source --recursive ./` on the caller's checkout. Auto-detected lockfiles include `package-lock.json`, `go.mod`, `yarn.lock`, `pnpm-lock.yaml`, `Cargo.lock`, `poetry.lock`, `Gemfile.lock`, `Pipfile.lock`, `uv.lock` and `requirements.txt`. Recursive scanning respects the caller's `.gitignore`, so vendored and generated trees stay out unless they are checked in on purpose. Go call analysis is on by default, so a Go finding means the vulnerable symbol is reachable, not merely pinned.

The gate fails on any known vulnerability in a scanned lockfile, not only on fixed ones. osv-scanner has no ignore-unfixed switch, and a finding the caller cannot act on yet should be waived deliberately — with a reason and an expiry — rather than silently invisible.

## Verdicts

osv-scanner's exit code is the gate's verdict:

| Scanner exit | Meaning | Gate |
| :----------: | :------ | :--- |
| `0` | Packages scanned, no known vulnerabilities | pass |
| `1` | Vulnerabilities found | fail |
| `128` | No supported lockfile found — nothing to scan | pass, with a notice |
| anything else | Scanner failure | fail, exit code propagated |

The `128` case is the documented no-op from #29540 for repositories whose packaging pins no lockfile (homebrew-hive ships Homebrew formulae, hotshot a Swift `Package.swift` with no resolved pins). The gate picks such a repository up automatically once it gains a supported lockfile.

## Waivers

A caller waives findings in its own `osv-scanner.toml`, which the scanner reads automatically from the scanned tree: `IgnoredVulns` entries suppress an advisory by ID with a reason and an optional `effectiveUntil` expiry, and `PackageOverrides` entries ignore a package or dependency group (for example npm dev dependencies). See the [osv-scanner configuration documentation](https://google.github.io/osv-scanner/configuration/).

## Extra scan arguments

The `scan-args` input passes further osv-scanner arguments, one per line, after the recursive scan. Use it for a lockfile osv-scanner does not auto-detect by name, such as benchmarks' `requirements-ci.txt`:

```yaml
    with:
      scan-args: '--lockfile=requirements.txt:requirements-ci.txt'
```

## Adopting it

The caller pins the workflow by commit SHA, never by branch, and wires both a weekly schedule and the lockfile-change triggers the issue asks for:

```yaml
name: OSV lockfile scan
on:
  schedule:
    - cron: '23 4 * * 1'
  pull_request:
    paths:
      - '**/package-lock.json'
      - '**/go.sum'
      - '**/yarn.lock'
      - '**/pnpm-lock.yaml'
      - '**/Cargo.lock'
      - '**/poetry.lock'
      - '**/Gemfile.lock'
      - '**/requirements*.txt'
permissions:
  contents: read
jobs:
  osv-lockfile-scan:
    uses: hivecommons/hive/.github/workflows/osv-lockfile-scan.yml@<sha> # v6
```

The runner script is written inline in the workflow file, between `BEGIN`/`END` markers, and the job needs no checkout of this repository, so the pinned SHA pins the runner too.

Roll it out as a non-required job first. Make it required in a repo only once it is green there. Caller workflow edits need a human or merge-lane push, so each sibling repository has its own rollout issue — the same rollout shape the Contributing drift gate used.

## Testing

`.github/scripts/test-osv-lockfile-scan.sh` pulls the runner out of the workflow (between its `BEGIN`/`END` markers) and runs it against a fake `osv-scanner` that exits with each mapped code, asserting the verdict table above, the arguments the scanner receives, and that the workflow ships its pin (version tag, 64-hex sha256, checksum-verified download, SHA-pinned checkout). `osv-lockfile-scan-test.yml` runs that test on PRs that touch the gate, then re-downloads the pinned release and verifies the checksum and the binary's own version, so a broken pin fails the PR that made it instead of failing every caller's gate at once.

The gate is deliberately never run against this repository itself: `src/deploy/` vendors third-party package trees whose lockfiles describe other products' dependencies, so this repository's own lockfile verdict would be noise.
