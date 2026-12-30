#!/usr/bin/env bash
# Regression coverage for the buzzsaw pin drift gate (#28857).
#
# Pins check-buzzsaw-pin.sh against a fixture buzzsaw repository and a
# fixture hive tree, with no network: --upstream accepts the fixture git
# repository, so both verdicts of the gate are exercised hermetically.
#
#   verify  a faithful copy passes; a locally edited file, a missing mapped
#           file, an unmapped extra file, an unfaithful re-copy (upstream
#           content without a pin bump) and an unreadable pin all fail.
#   watch   upstream moving past the pin and publishing a newer tag are
#           reported (drift file non-empty, exit 0), never fatal.
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
CHECKER="${SCRIPT_DIR}/check-buzzsaw-pin.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT

# ── Fixture buzzsaw repository ──────────────────────────────────────────────
# PIN_COMMIT holds the original contract; MAIN_COMMIT (its child) is where
# buzzsaw main moves to, carrying the RefusedLanding-shaped refinement the
# real drift is made of.
UP="${TMP}/buzzsaw"
git init --quiet --initial-branch=main "${UP}"
git -C "${UP}" config user.email fixture@example.com
git -C "${UP}" config user.name "Fixture"

cat > "${UP}/go.mod" <<'EOF'
module github.com/hivecommons/buzzsaw

go 1.24
EOF

mkdir -p "${UP}/internal/mergeq/forge" "${UP}/internal/mergeq/fake" "${UP}/internal/mergeq/forgetest"
cat > "${UP}/internal/mergeq/forge/forge.go" <<'EOF'
package forge

// ErrBaseMoved is returned when the queue base has moved.
var ErrBaseMoved = sentinel("base moved")
EOF
cat > "${UP}/internal/mergeq/fake/fake.go" <<'EOF'
package fake

import (
	"github.com/hivecommons/buzzsaw/internal/mergeq/forge"
)

var _ = forge.ErrBaseMoved
EOF
cat > "${UP}/internal/mergeq/fake/support.go" <<'EOF'
package fake

// support.go at the pin.
const Pinned = 1
EOF
cat > "${UP}/internal/mergeq/forgetest/forgetest.go" <<'EOF'
package forgetest

import (
	"github.com/hivecommons/buzzsaw/internal/mergeq/fake"
	"github.com/hivecommons/buzzsaw/internal/mergeq/forge"
)

var _ = fake.Pinned
var _ = forge.ErrBaseMoved
EOF
git -C "${UP}" add -A
git -C "${UP}" commit --quiet -m "contract at the pin"
PIN_COMMIT="$(git -C "${UP}" rev-parse HEAD)"

# buzzsaw main moves past the pin, refining the contract the way the real
# upstream did (a new distinguished refusal).
cat > "${UP}/internal/mergeq/forge/forge.go" <<'EOF'
package forge

// ErrBaseMoved is returned when the queue base has moved.
var ErrBaseMoved = sentinel("base moved")

// RefusedLanding distinguishes a moved base from any other refusal.
var RefusedLanding = sentinel("refused landing")
EOF
git -C "${UP}" add -A
git -C "${UP}" commit --quiet -m "refine: RefusedLanding"
MAIN_COMMIT="$(git -C "${UP}" rev-parse HEAD)"
git -C "${UP}" tag v0.5.0 "${MAIN_COMMIT}"

# ── Fixture hive tree ───────────────────────────────────────────────────────

HIVE="${TMP}/hive"
COPY="${HIVE}/pkg/forge/testdata/buzzsaw"
mkdir -p "${COPY}/forge" "${COPY}/fake" "${COPY}/forgetest"
cat > "${HIVE}/go.mod" <<'EOF'
module github.com/hivecommons/hive

go 1.27.5
EOF

cat > "${COPY}/PIN.md" <<EOF
# Pinned copy of the buzzsaw merge queue contract and conformance suite

Source: https://github.com/hivecommons/buzzsaw
Commit: ${PIN_COMMIT} (fixture pin)

| Here | Upstream |
| --- | --- |
| \`forge/forge.go\` | \`internal/mergeq/forge/forge.go\` |
| \`fake/fake.go\`, \`fake/support.go\` | \`internal/mergeq/fake/\` |
| \`forgetest/forgetest.go\` | \`internal/mergeq/forgetest/forgetest.go\` |

The files are verbatim except the import paths, which point at this directory.
Do not edit them here: change buzzsaw, then re-copy and bump the commit above.
EOF

# The faithful copy: the pinned files with the import-path rewrite applied,
# exactly what a re-copy from ${PIN_COMMIT} produces.
rewrite_copy() {
  sed 's#github.com/hivecommons/buzzsaw/internal/mergeq#github.com/hivecommons/hive/pkg/forge/testdata/buzzsaw#g'
}
git -C "${UP}" show "${PIN_COMMIT}:internal/mergeq/forge/forge.go" | rewrite_copy > "${COPY}/forge/forge.go"
git -C "${UP}" show "${PIN_COMMIT}:internal/mergeq/fake/fake.go" | rewrite_copy > "${COPY}/fake/fake.go"
git -C "${UP}" show "${PIN_COMMIT}:internal/mergeq/fake/support.go" | rewrite_copy > "${COPY}/fake/support.go"
git -C "${UP}" show "${PIN_COMMIT}:internal/mergeq/forgetest/forgetest.go" | rewrite_copy > "${COPY}/forgetest/forgetest.go"

run_check() {
  bash "${CHECKER}" --upstream "${UP}" --pin-file "${COPY}/PIN.md" --copy-root "${COPY}" \
    --go-mod "${HIVE}/go.mod" --default-branch main "$@"
}

# ── verify: a faithful copy passes, and upstream drift is reported, not fatal ─

drift_file="${TMP}/drift.md"
output="$(run_check --drift-file "${drift_file}")"
grep -qF "matches buzzsaw ${PIN_COMMIT} exactly" <<< "${output}"
grep -qF "buzzsaw main has moved past the pinned commit" <<< "${output}"
grep -qF "the newest buzzsaw tag is \`v0.5.0\`" <<< "${output}"
grep -qF "${MAIN_COMMIT}" "${drift_file}"
grep -qF 'v0.5.0' "${drift_file}"

# ── verify: a local edit to the copy fails and names the file ───────────────

printf '\n// local edit\n' >> "${COPY}/fake/support.go"
if output="$(run_check 2>&1)"; then
  echo "a locally edited pinned file passed unexpectedly" >&2
  exit 1
fi
grep -qF 'fake/support.go::does not match buzzsaw internal/mergeq/fake/support.go' <<< "${output}"
grep -qF 'change buzzsaw, then re-copy and bump the commit' <<< "${output}"
# Restore the faithful copy.
git -C "${UP}" show "${PIN_COMMIT}:internal/mergeq/fake/support.go" | rewrite_copy > "${COPY}/fake/support.go"

# ── verify: an unfaithful re-copy (new upstream content, old pin) fails ─────
# This is the headline scenario: buzzsaw refined the contract, someone
# re-copied the new files but forgot to bump PIN.md, and every adapter's
# conformance run would silently test the wrong contract.
git -C "${UP}" show "${MAIN_COMMIT}:internal/mergeq/forge/forge.go" | rewrite_copy > "${COPY}/forge/forge.go"
if output="$(run_check 2>&1)"; then
  echo "an unfaithful re-copy passed unexpectedly" >&2
  exit 1
fi
grep -qF 'does not match buzzsaw internal/mergeq/forge/forge.go' <<< "${output}"
git -C "${UP}" show "${PIN_COMMIT}:internal/mergeq/forge/forge.go" | rewrite_copy > "${COPY}/forge/forge.go"

# ── verify: a mapped file missing from the copy fails ──────────────────────

rm "${COPY}/fake/fake.go"
if output="$(run_check 2>&1)"; then
  echo "a missing mapped file passed unexpectedly" >&2
  exit 1
fi
grep -qF 'mapped to buzzsaw internal/mergeq/fake/fake.go but missing from the copy' <<< "${output}"
git -C "${UP}" show "${PIN_COMMIT}:internal/mergeq/fake/fake.go" | rewrite_copy > "${COPY}/fake/fake.go"

# ── verify: an unmapped file in the copy fails ──────────────────────────────

printf 'package fake\n' > "${COPY}/fake/stray.go"
if output="$(run_check 2>&1)"; then
  echo "an unmapped file in the copy passed unexpectedly" >&2
  exit 1
fi
grep -qF 'fake/stray.go::sits in the pinned copy but no PIN.md mapping row lists it' <<< "${output}"
rm "${COPY}/fake/stray.go"

# ── verify: a mapping row naming an upstream file the pin lacks fails ───────

sed -i 's#| `forge/forge.go` | `internal/mergeq/forge/forge.go` |#| `forge/forge.go`, `forge/extra.go` | `internal/mergeq/forge/forge.go` |#' "${COPY}/PIN.md"
if output="$(run_check 2>&1)"; then
  echo "a two-locals-one-upstream-file row passed unexpectedly" >&2
  exit 1
fi
grep -qF 'a file row maps exactly one' <<< "${output}"
sed -i 's#| `forge/forge.go`, `forge/extra.go` | `internal/mergeq/forge/forge.go` |#| `forge/forge.go` | `internal/mergeq/forge/forge.go` |#' "${COPY}/PIN.md"

# ── verify: an unreadable pin fails ─────────────────────────────────────────

sed -i 's/^Commit: .*/Commit: latest/' "${COPY}/PIN.md"
if output="$(run_check 2>&1)"; then
  echo "a pin with no 40-hex commit passed unexpectedly" >&2
  exit 1
fi
grep -qF "no 'Commit: <40-hex sha>' line" <<< "${output}"
sed -i "s/^Commit: .*/Commit: ${PIN_COMMIT} (fixture pin)/" "${COPY}/PIN.md"

# ── verify: upstream at the pin, no newer tag -> no drift at all ────────────
# Rewind the fixture's main to the pin: nothing to report, drift file empty.
git -C "${UP}" reset --quiet --hard "${PIN_COMMIT}"
git -C "${UP}" tag -d v0.5.0 >/dev/null
output="$(run_check --drift-file "${drift_file}")"
grep -qF "buzzsaw is at the pinned commit ${PIN_COMMIT}; nothing to re-copy." <<< "${output}"
if [ -s "${drift_file}" ]; then
  echo "drift file not empty with upstream at the pin:" >&2
  cat "${drift_file}" >&2
  exit 1
fi

echo "buzzsaw pin drift gate: all checks passed."
