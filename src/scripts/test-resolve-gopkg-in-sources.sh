#!/usr/bin/env bash
# Regression coverage for the gopkg.in source fallback (#22543).
#
# Each case asserts the INVARIANT, not just an exit code: the resolver may
# only ever replace the Source line of a gopkg.in entry whose derived GitHub
# repository provably serves the exact license text the entry carries, and
# must leave every other byte of the report untouched. curl is stubbed via
# PATH so the verification step is served from local fixtures instead of the
# network, which also lets the tests observe exactly which URLs were probed.
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
RESOLVER="${SCRIPT_DIR}/resolve-gopkg-in-sources.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT

# Stub curl: records every URL it is asked for, serves the fixture keyed by
# that URL, and exits 22 (curl's -f failure code) for URLs with no fixture.
STUB_BIN="${TMP}/bin"
FIXTURES="${TMP}/fixtures"
CURL_STUB_LOG="${TMP}/curl.log"
mkdir -p "${STUB_BIN}" "${FIXTURES}"
cat > "${STUB_BIN}/curl" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
url=""
out=""
prev=""
for arg in "$@"; do
  if [ "${prev}" = "-o" ]; then out="${arg}"; fi
  prev="${arg}"
  url="${arg}"
done
echo "${url}" >> "${CURL_STUB_LOG}"
key="$(printf '%s' "${url}" | tr '/:' '__')"
if [ -f "${CURL_STUB_FIXTURES}/${key}" ]; then
  if [ -n "${out}" ]; then
    cat "${CURL_STUB_FIXTURES}/${key}" > "${out}"
  else
    cat "${CURL_STUB_FIXTURES}/${key}"
  fi
  exit 0
fi
exit 22
STUB
chmod +x "${STUB_BIN}/curl"
export CURL_STUB_LOG
export CURL_STUB_FIXTURES="${FIXTURES}"
PATH="${STUB_BIN}:${PATH}"

# The report entry format generate-notice.sh's notice.tpl emits.
write_entry() {
  # $1 = file, $2 = package, $3 = version, $4 = source, $5 = license text
  printf 'Package:  %s\nVersion:  %s\nLicense:  MIT\nSource:   %s\n\n%s\n\n-----------------------------------------------------------------------------\n\n' \
    "$2" "$3" "$4" "$5" >> "$1"
}

fixture_for_url() {
  # $1 = URL; content on stdin becomes the fixture served for it.
  local key
  key="$(printf '%s' "$1" | tr '/:' '__')"
  cat > "${FIXTURES}/${key}"
}

REPORT="${TMP}/report"

# --- nothing unresolved: file untouched, curl never invoked -------------------
write_entry "${REPORT}" gopkg.in/yaml.v3 v3.0.1 'https://github.com/go-yaml/yaml/blob/v3.0.1/LICENSE' 'yaml license text'
write_entry "${REPORT}" github.com/example/one v1.0.0 'https://example.invalid/one/LICENSE' 'one license text'
cp "${REPORT}" "${REPORT}.before"
"${RESOLVER}" "${REPORT}" 2>"${TMP}/err"
cmp "${REPORT}.before" "${REPORT}"
[[ ! -s "${CURL_STUB_LOG}" ]]

# --- one-element gopkg.in path resolves via the go-<name> convention ----------
: > "${CURL_STUB_LOG}"
: > "${REPORT}"
write_entry "${REPORT}" gopkg.in/yaml.v3 v3.0.1 'Unknown' 'yaml license text'
fixture_for_url 'https://raw.githubusercontent.com/go-yaml/yaml/v3.0.1/LICENSE' <<'EOF'
yaml license text
EOF
"${RESOLVER}" "${REPORT}" 2>"${TMP}/err"
grep -qF 'Source:   https://github.com/go-yaml/yaml/blob/v3.0.1/LICENSE' -- "${REPORT}"
if grep -qE '^Source:   Unknown$' -- "${REPORT}"; then
  echo "FAIL: one-element gopkg.in entry left unresolved" >&2; exit 1
fi
grep -qF 'license text verified' "${TMP}/err"

# --- two-element gopkg.in path resolves via github.com/<user>/<pkg> -----------
: > "${CURL_STUB_LOG}"
: > "${REPORT}"
write_entry "${REPORT}" gopkg.in/natefinch/lumberjack.v2 v2.2.1 'Unknown' 'lumberjack license text'
fixture_for_url 'https://raw.githubusercontent.com/natefinch/lumberjack/v2.2.1/LICENSE' <<'EOF'
lumberjack license text
EOF
"${RESOLVER}" "${REPORT}" 2>"${TMP}/err"
grep -qF 'Source:   https://github.com/natefinch/lumberjack/blob/v2.2.1/LICENSE' -- "${REPORT}"

# --- candidate license filenames are tried in order ---------------------------
: > "${CURL_STUB_LOG}"
: > "${REPORT}"
write_entry "${REPORT}" gopkg.in/example/alt.v1 v1.0.0 'Unknown' 'alt license text'
fixture_for_url 'https://raw.githubusercontent.com/example/alt/v1.0.0/LICENSE.txt' <<'EOF'
alt license text
EOF
"${RESOLVER}" "${REPORT}" 2>"${TMP}/err"
grep -qF 'Source:   https://github.com/example/alt/blob/v1.0.0/LICENSE.txt' -- "${REPORT}"
# LICENSE must have been probed before LICENSE.txt.
awk 'NR == 1 && /\/LICENSE$/ { found = 1 } END { exit !found }' "${CURL_STUB_LOG}"

# --- non-gopkg.in packages are never touched ----------------------------------
: > "${CURL_STUB_LOG}"
: > "${REPORT}"
write_entry "${REPORT}" example.com/pkg/two v2.0.0 'Unknown' 'two license text'
cp "${REPORT}" "${REPORT}.before"
"${RESOLVER}" "${REPORT}" 2>"${TMP}/err"
cmp "${REPORT}.before" "${REPORT}"
grep -qF 'not a gopkg.in module path' "${TMP}/err"

# --- content mismatch refuses the substitution --------------------------------
: > "${CURL_STUB_LOG}"
: > "${REPORT}"
write_entry "${REPORT}" gopkg.in/example/mismatch.v1 v1.1.0 'Unknown' 'rendered license text'
fixture_for_url 'https://raw.githubusercontent.com/example/mismatch/v1.1.0/LICENSE' <<'EOF'
different license text
EOF
cp "${REPORT}" "${REPORT}.before"
"${RESOLVER}" "${REPORT}" 2>"${TMP}/err"
cmp "${REPORT}.before" "${REPORT}"
grep -qF 'no candidate license file' "${TMP}/err"

# --- fetch failure (no fixture) refuses the substitution ----------------------
: > "${CURL_STUB_LOG}"
: > "${REPORT}"
write_entry "${REPORT}" gopkg.in/example/absent.v1 v1.2.0 'Unknown' 'absent license text'
cp "${REPORT}" "${REPORT}.before"
"${RESOLVER}" "${REPORT}" 2>"${TMP}/err"
cmp "${REPORT}.before" "${REPORT}"

# --- pseudo-versions and empty versions are never substituted -----------------
: > "${CURL_STUB_LOG}"
: > "${REPORT}"
write_entry "${REPORT}" gopkg.in/example/pseudo.v1 'v0.0.0-20200101000000-abcdefabcdef' 'Unknown' 'pseudo license text'
write_entry "${REPORT}" gopkg.in/example/noversion.v1 'Unknown' 'Unknown' 'noversion license text'
cp "${REPORT}" "${REPORT}.before"
"${RESOLVER}" "${REPORT}" 2>"${TMP}/err"
cmp "${REPORT}.before" "${REPORT}"
grep -qF 'not a plain release tag' "${TMP}/err"
[[ ! -s "${CURL_STUB_LOG}" ]]

# --- mixed report: only the verifiable entry changes, other bytes survive -----
: > "${CURL_STUB_LOG}"
: > "${REPORT}"
write_entry "${REPORT}" gopkg.in/yaml.v3 v3.0.1 'Unknown' 'yaml license text'
write_entry "${REPORT}" gopkg.in/example/mismatch.v1 v1.1.0 'Unknown' 'rendered license text'
write_entry "${REPORT}" github.com/example/three v3.0.0 'https://example.invalid/three/LICENSE' 'three license text'
fixture_for_url 'https://raw.githubusercontent.com/go-yaml/yaml/v3.0.1/LICENSE' <<'EOF'
yaml license text
EOF
"${RESOLVER}" "${REPORT}" 2>"${TMP}/err"
grep -qF 'Source:   https://github.com/go-yaml/yaml/blob/v3.0.1/LICENSE' -- "${REPORT}"
awk '/^Package:  gopkg.in\/example\/mismatch.v1/ { inentry = 1 }
     inentry && /^Source:   / { print; inentry = 0 }' "${REPORT}" | grep -qF 'Source:   Unknown'
awk '/^Package:  github.com\/example\/three/ { inentry = 1 }
     inentry && /^Source:   / { print; inentry = 0 }' "${REPORT}" | grep -qF 'Source:   https://example.invalid/three/LICENSE'

# --- curl missing from PATH degrades to a no-op -------------------------------
NO_CURL_BIN="${TMP}/nocurl-bin"
mkdir -p "${NO_CURL_BIN}"
for tool in awk grep mktemp mv rm cmp cat; do
  ln -s "$(command -v "${tool}")" "${NO_CURL_BIN}/${tool}"
done
: > "${REPORT}"
write_entry "${REPORT}" gopkg.in/yaml.v3 v3.0.1 'Unknown' 'yaml license text'
cp "${REPORT}" "${REPORT}.before"
PATH="${NO_CURL_BIN}" "$(command -v bash)" "${RESOLVER}" "${REPORT}" 2>"${TMP}/err"
cmp "${REPORT}.before" "${REPORT}"
grep -qF 'curl not found' "${TMP}/err"

echo "resolve-gopkg-in-sources tests: PASS"
