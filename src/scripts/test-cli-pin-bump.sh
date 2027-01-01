#!/usr/bin/env bash
# Self-test for cli-pin-bump.sh (#8419). No network: exercises `current`,
# `apply` and `bump` against fixture Dockerfiles, with the resolver replaced by
# a stub, and proves the guards that keep a wrong value out of a Dockerfile:
# a digest of the wrong length, a floating version, a missing ARG line.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="$HERE/cli-pin-bump.sh"
PASS=0; FAIL=0
pass() { PASS=$((PASS+1)); echo "  ok: $1"; }
fail() { FAIL=$((FAIL+1)); echo "  FAIL: $1"; [ -n "${2:-}" ] && echo "        $2"; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

SHA256_A="$(printf 'a%.0s' $(seq 64))"; readonly SHA256_A
SHA256_B="$(printf 'b%.0s' $(seq 64))"; readonly SHA256_B
SHA512_C="$(printf 'c%.0s' $(seq 128))"; readonly SHA512_C
SHA512_D="$(printf 'd%.0s' $(seq 128))"; readonly SHA512_D

make_fixtures() {
  # A miniature of every ARG line the real Dockerfiles carry for the pinned
  # CLIs, plus an unrelated ARG that must survive untouched.
  cat > "$TMP/Dockerfile" <<'DF'
FROM scratch
ARG TMUX_VERSION=3.5a
ARG GH_VERSION=2.101.0
ARG GH_SHA256_AMD64=0000000000000000000000000000000000000000000000000000000000000000
ARG GH_SHA256_ARM64=1111111111111111111111111111111111111111111111111111111111111111
ARG COPILOT_VERSION=1.0.78
ARG CODEX_VERSION=0.153.4
ARG CLAUDE_CODE_VERSION=2.1.226
ARG GOOSE_VERSION=1.45.0
ARG GOOSE_SHA256_AMD64=2222222222222222222222222222222222222222222222222222222222222222
ARG GOOSE_SHA256_ARM64=3333333333333333333333333333333333333333333333333333333333333333
ARG AGY_VERSION=1.1.19
ARG AGY_BUILD=4894004681244672
ARG AGY_SHA512_AMD64=44444444444444444444444444444444444444444444444444444444444444444444444444444444444444444444444444444444444444444444444444444444
ARG AGY_SHA512_ARM64=55555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555
ARG OMP_VERSION=18.2.6
ARG OMP_SHA256_AMD64=6666666666666666666666666666666666666666666666666666666666666666
ARG OMP_SHA256_ARM64=7777777777777777777777777777777777777777777777777777777777777777
ARG MUSE_VERSION=1.0.3-R2198.1
ARG MUSE_SHA256_AMD64=8888888888888888888888888888888888888888888888888888888888888888
ARG MUSE_SHA256_ARM64=9999999999999999999999999999999999999999999999999999999999999999
ARG PI_VERSION=0.84.1
ARG BOBSHELL_VERSION=1.0.6
ARG BOBSHELL_SHA256_AMD64=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee
ARG BOBSHELL_SHA256_ARM64=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee
ARG PLUK_VERSION=0.8.0
RUN echo "${CLAUDE_CODE_VERSION}"
DF
  cat > "$TMP/Dockerfile.contributor" <<'DF'
FROM scratch
ARG CLAUDE_CODE_VERSION=2.1.226
ARG COPILOT_VERSION=1.0.59
ARG KILO_CLI_VERSION=7.5.6
ARG CODEX_VERSION=0.153.4
ARG MUSE_VERSION=1.0.3-R2198.1
ARG MUSE_SHA256_AMD64=8888888888888888888888888888888888888888888888888888888888888888
ARG MUSE_SHA256_ARM64=9999999999999999999999999999999999999999999999999999999999999999
ARG BOBSHELL_VERSION=1.0.6
ARG BOBSHELL_SHA256_AMD64=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee
ARG BOBSHELL_SHA256_ARM64=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee
ARG GOOSE_VERSION=1.45.0
ARG GOOSE_SHA256_AMD64=2222222222222222222222222222222222222222222222222222222222222222
ARG GOOSE_SHA256_ARM64=3333333333333333333333333333333333333333333333333333333333333333
ARG AGY_VERSION=1.1.22-5711547746615296
ARG AGY_SHA256_AMD64=ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff
ARG AGY_SHA256_ARM64=ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff
ARG OMP_VERSION=18.2.6
ARG OMP_SHA256_AMD64=6666666666666666666666666666666666666666666666666666666666666666
ARG OMP_SHA256_ARM64=7777777777777777777777777777777777777777777777777777777777777777
ARG PI_CODING_AGENT_VERSION=0.84.1
DF
  cat > "$TMP/runner.Dockerfile" <<'DF'
FROM scratch
ARG GITHUB_CLI_VERSION=2.101.0
ARG GITHUB_CLI_SHA256_AMD64=1111111111111111111111111111111111111111111111111111111111111111
ARG GITHUB_CLI_SHA256_ARM64=2222222222222222222222222222222222222222222222222222222222222222
DF
  cat > "$TMP/pi_test.go" <<'GO'
	for _, want := range []string{
		"ARG PI_CODING_AGENT_VERSION=0.84.1",
		"@earendil-works/pi-coding-agent@${PI_CODING_AGENT_VERSION}",
GO
  # The tree both images `npm ci` for pi (#27712): its pin moves with the ARG.
  mkdir -p "$TMP/pi-lock"
  printf '{"name":"hive-pi-lock","dependencies":{"@earendil-works/pi-coding-agent":"0.84.1"}}\n' > "$TMP/pi-lock/package.json"
  printf '{"packages":{"node_modules/@earendil-works/pi-coding-agent":{"version":"0.84.1"}}}\n' > "$TMP/pi-lock/package-lock.json"
  # Stands in for `npm install --package-lock-only`: records the arguments and
  # writes a lockfile for whatever single dependency package.json pins (or
  # STUB_NPM_LOCKS). Both relock_pi and relock_image_tool rebuild through it,
  # so it may not hardcode pi's package any more.
  cat > "$TMP/npm-stub.sh" <<'NPM'
#!/usr/bin/env bash
printf '%s\n' "$*" > npm-stub.args
[ -z "${STUB_NPM_FAIL:-}" ] || exit 1
pkg="$(jq -r '.dependencies | keys_unsorted[0]' package.json)"
v="${STUB_NPM_LOCKS:-$(jq -r --arg pkg "$pkg" '.dependencies[$pkg]' package.json)}"
printf '{"packages":{"node_modules/%s":{"version":"%s"}}}\n' "$pkg" "$v" > package-lock.json
NPM
  chmod +x "$TMP/npm-stub.sh"
  # A miniature of the pin lines bin/hive.sh's auto-install block carries
  # (#28542): copilot/claude track the image ARGs, gemini/litellm are
  # hand-kept and must survive an image-pin bump untouched.
  cat > "$TMP/hive.sh" <<'HS'
#!/bin/bash
COPILOT_VERSION="1.0.78"
CLAUDE_CODE_VERSION="2.1.226"
GEMINI_CLI_VERSION="0.70.0"
LITELLM_VERSION="1.102.1"
HS
  # Miniatures of the per-CLI image lock directories relock_image_tool
  # rewrites when bump moves an npm-installed CLI's pin (#29421): versions
  # mirror the fixture Dockerfiles above. HIVE_PIN_ROOT below points the
  # script at this tree so the self-test never rewrites the committed
  # src/deploy lockfiles.
  while read -r dir pkg version; do
    mkdir -p "$TMP/root/src/deploy/$dir"
    printf '{"name":"hive-image-%s","private":true,"dependencies":{"%s":"%s"}}\n' \
      "$dir" "$pkg" "$version" > "$TMP/root/src/deploy/$dir/package.json"
    printf '{"packages":{"node_modules/%s":{"version":"%s"}}}\n' \
      "$pkg" "$version" > "$TMP/root/src/deploy/$dir/package-lock.json"
  done <<'TOOLS'
claude-code @anthropic-ai/claude-code 2.1.226
codex @openai/codex 0.153.4
copilot @github/copilot 1.0.78
pluk @hivecommons/pluk 0.8.0
TOOLS
  mkdir -p "$TMP/root/src/deploy/bobshell"
  printf '{"name":"hive-image-bobshell","private":true,"dependencies":{"bobshell":"file:./bobshell.tgz"}}\n' \
    > "$TMP/root/src/deploy/bobshell/package.json"
  printf '{"packages":{"node_modules/bobshell":{"version":"1.0.6"}}}\n' \
    > "$TMP/root/src/deploy/bobshell/package-lock.json"
}

pi_pkg_pin() { jq -r '.dependencies["@earendil-works/pi-coding-agent"]' "$TMP/pi-lock/package.json"; }
pi_lock_pin() { jq -r '.packages["node_modules/@earendil-works/pi-coding-agent"].version' "$TMP/pi-lock/package-lock.json"; }
image_pkg_pin() { jq -r --arg pkg "$2" '.dependencies[$pkg]' "$TMP/root/src/deploy/$1/package.json"; }
image_lock_pin() { jq -r --arg pkg "$2" '.packages["node_modules/" + $pkg].version' "$TMP/root/src/deploy/$1/package-lock.json"; }

run() {
  # run <args...>: the script against the fixtures; stdout to $OUT, rc in $RC
  OUT="$(HIVE_PIN_ROOT="$TMP/root" HIVE_PIN_DOCKERFILE="$TMP/Dockerfile" HIVE_PIN_CONTRIB_DOCKERFILE="$TMP/Dockerfile.contributor" \
         HIVE_PIN_HIVE_SH="$TMP/hive.sh" \
         HIVE_PIN_PI_TEST="$TMP/pi_test.go" HIVE_PIN_PI_LOCK_DIR="$TMP/pi-lock" HIVE_PIN_NPM="$TMP/npm-stub.sh" \
         STUB_NPM_FAIL="${STUB_NPM_FAIL:-}" STUB_NPM_LOCKS="${STUB_NPM_LOCKS:-}" STUB_PI_VERSION="${STUB_PI_VERSION:-}" \
         HIVE_PIN_RUNNER_DOCKERFILE="$TMP/runner.Dockerfile" HIVE_PIN_WORKDIR="$TMP/work" \
         HIVE_PIN_INCLUDE_PATCH="${HIVE_PIN_INCLUDE_PATCH:-}" \
         STUB_CLAUDE_VERSION="${STUB_CLAUDE_VERSION:-}" \
         STUB_AGY_VERSION="${STUB_AGY_VERSION:-}" \
         bash "$SCRIPT" "$@" 2>"$TMP/stderr")" && RC=0 || RC=$?
  ERR="$(cat "$TMP/stderr")"
}

arg() { grep -E "^ARG $2=" "$TMP/$1" | cut -d= -f2-; }
hive_sh_pin() { grep -E "^$1=" "$TMP/hive.sh" | cut -d= -f2- | tr -d '"'; }

echo "-- list / current --"
make_fixtures
run list
[ "$OUT" = "$(printf 'claude\ncodex\ncopilot\npi\ngoose\nagy\nomp\nmuse\nbob\ngh\npluk')" ] && pass "list prints the eleven CLIs in matrix order" || fail "list" "$OUT"
run current claude; [ "$OUT" = "2.1.226" ] && pass "current claude reads the hub pin" || fail "current claude" "$OUT"
run current agy;    [ "$OUT" = "1.1.19" ]  && pass "current agy reads the hub version (not the build)" || fail "current agy" "$OUT"
run current nope;   [ $RC -ne 0 ] && pass "current rejects an unknown CLI" || fail "unknown cli accepted"

echo "-- apply: npm-style CLIs --"
printf 'VERSION=2.1.280\n' > "$TMP/claude.kv"
run apply claude "$TMP/claude.kv"
[ $RC -eq 0 ] && [ "$(arg Dockerfile CLAUDE_CODE_VERSION)" = "2.1.280" ] && [ "$(arg Dockerfile.contributor CLAUDE_CODE_VERSION)" = "2.1.280" ] \
  && pass "claude pin moves in both Dockerfiles" || fail "claude apply" "$ERR"
[ "$(hive_sh_pin CLAUDE_CODE_VERSION)" = "2.1.280" ] \
  && pass "claude pin also moves bin/hive.sh's host auto-install pin (#28542)" || fail "claude apply hive.sh" "$(hive_sh_pin CLAUDE_CODE_VERSION)"
[ "$(hive_sh_pin GEMINI_CLI_VERSION)" = "0.70.0" ] && [ "$(hive_sh_pin LITELLM_VERSION)" = "1.102.1" ] \
  && pass "claude apply leaves the hand-kept gemini/litellm hive.sh pins alone" || fail "claude apply collateral" "gemini=$(hive_sh_pin GEMINI_CLI_VERSION) litellm=$(hive_sh_pin LITELLM_VERSION)"
printf 'VERSION=1.0.129\n' > "$TMP/copilot.kv"
run apply copilot "$TMP/copilot.kv"
[ $RC -eq 0 ] && [ "$(arg Dockerfile COPILOT_VERSION)" = "1.0.129" ] && [ "$(arg Dockerfile.contributor COPILOT_VERSION)" = "1.0.129" ] \
  && [ "$(hive_sh_pin COPILOT_VERSION)" = "1.0.129" ] \
  && pass "copilot pin moves in both Dockerfiles and bin/hive.sh" || fail "copilot apply" "$ERR"
[ "$(arg Dockerfile TMUX_VERSION)" = "3.5a" ] && [ "$(arg Dockerfile.contributor KILO_CLI_VERSION)" = "7.5.6" ] \
  && pass "unrelated ARG lines are untouched" || fail "collateral edit"
printf 'VERSION=0.87.1\n' > "$TMP/pi.kv"
run apply pi "$TMP/pi.kv"
[ $RC -eq 0 ] && [ "$(arg Dockerfile PI_VERSION)" = "0.87.1" ] && [ "$(arg Dockerfile.contributor PI_CODING_AGENT_VERSION)" = "0.87.1" ] \
  && grep -q '"ARG PI_CODING_AGENT_VERSION=0.87.1"' "$TMP/pi_test.go" \
  && pass "pi moves PI_VERSION, PI_CODING_AGENT_VERSION and the Go test's ARG assertion" || fail "pi apply" "$ERR"
[ "$(pi_pkg_pin)" = "0.87.1" ] && [ "$(pi_lock_pin)" = "0.84.1" ] && [ ! -e "$TMP/pi-lock/npm-stub.args" ] \
  && pass "pi apply moves the pin in the lockfile directory's package.json without running npm" || fail "pi apply lock dir" "$(pi_pkg_pin) $(pi_lock_pin)"

echo "-- apply: download-verified CLIs --"
printf 'VERSION=1.51.0\nSHA256_AMD64=%s\nSHA256_ARM64=%s\n' "$SHA256_A" "$SHA256_B" > "$TMP/goose.kv"
run apply goose "$TMP/goose.kv"
[ $RC -eq 0 ] && [ "$(arg Dockerfile GOOSE_SHA256_AMD64)" = "$SHA256_A" ] && [ "$(arg Dockerfile.contributor GOOSE_SHA256_ARM64)" = "$SHA256_B" ] \
  && [ "$(arg Dockerfile.contributor GOOSE_VERSION)" = "1.51.0" ] \
  && pass "goose writes version + both per-arch digests to both files" || fail "goose apply" "$ERR"
printf 'VERSION=2.102.0\nSHA256_AMD64=%s\nSHA256_ARM64=%s\n' "$SHA256_A" "$SHA256_B" > "$TMP/gh.kv"
run apply gh "$TMP/gh.kv"
[ $RC -eq 0 ] && [ "$(arg Dockerfile GH_VERSION)" = "2.102.0" ] && [ "$(arg Dockerfile GH_SHA256_ARM64)" = "$SHA256_B" ] \
  && ! grep -q GH_VERSION "$TMP/Dockerfile.contributor" \
  && pass "gh is hub-only" || fail "gh apply" "$ERR"
[ "$(arg runner.Dockerfile GITHUB_CLI_VERSION)" = "2.102.0" ] \
  && [ "$(arg runner.Dockerfile GITHUB_CLI_SHA256_AMD64)" = "$SHA256_A" ] && [ "$(arg runner.Dockerfile GITHUB_CLI_SHA256_ARM64)" = "$SHA256_B" ] \
  && pass "gh also bumps the runner image GITHUB_CLI_VERSION and per-arch digests" || fail "gh runner apply" "$ERR"
printf 'VERSION=0.13.0\n' > "$TMP/pluk.kv"
run apply pluk "$TMP/pluk.kv"
[ $RC -eq 0 ] && [ "$(arg Dockerfile PLUK_VERSION)" = "0.13.0" ] \
  && ! grep -q PLUK_VERSION "$TMP/Dockerfile.contributor" \
  && pass "pluk moves the hub pin only (the contributor image installs no pluk)" || fail "pluk apply" "$ERR"
printf 'VERSION=1.2.9\nBUILD=5905287731871744\nSHA256_AMD64=%s\nSHA256_ARM64=%s\nSHA512_AMD64=%s\nSHA512_ARM64=%s\n' \
  "$SHA256_A" "$SHA256_B" "$SHA512_C" "$SHA512_D" > "$TMP/agy.kv"
run apply agy "$TMP/agy.kv"
[ $RC -eq 0 ] && [ "$(arg Dockerfile AGY_VERSION)" = "1.2.9" ] && [ "$(arg Dockerfile AGY_BUILD)" = "5905287731871744" ] \
  && [ "$(arg Dockerfile AGY_SHA512_ARM64)" = "$SHA512_D" ] \
  && [ "$(arg Dockerfile.contributor AGY_VERSION)" = "1.2.9-5905287731871744" ] \
  && [ "$(arg Dockerfile.contributor AGY_SHA256_AMD64)" = "$SHA256_A" ] \
  && pass "agy: hub gets version+build+SHA-512, contributor gets version-build+SHA-256" || fail "agy apply" "$ERR"
printf 'VERSION=2.0.4\nSHA256_AMD64=%s\nSHA256_ARM64=%s\n' "$SHA256_A" "$SHA256_A" > "$TMP/bob.kv"
run apply bob "$TMP/bob.kv"
[ $RC -eq 0 ] && [ "$(arg Dockerfile.contributor BOBSHELL_VERSION)" = "2.0.4" ] && [ "$(arg Dockerfile BOBSHELL_SHA256_ARM64)" = "$SHA256_A" ] \
  && pass "bob writes the shared tarball digest to both arches" || fail "bob apply" "$ERR"
printf 'VERSION=1.3.0-R3401.1\nSHA256_AMD64=%s\nSHA256_ARM64=%s\n' "$SHA256_A" "$SHA256_B" > "$TMP/muse.kv"
run apply muse "$TMP/muse.kv"
[ $RC -eq 0 ] && [ "$(arg Dockerfile MUSE_VERSION)" = "1.3.0-R3401.1" ] && pass "muse accepts the vendor's <semver>-R<build>.<n> version shape" || fail "muse apply" "$ERR"

echo "-- guards --"
make_fixtures
printf 'VERSION=1.51.0\nSHA256_AMD64=deadbeef\nSHA256_ARM64=%s\n' "$SHA256_B" > "$TMP/bad.kv"
run apply goose "$TMP/bad.kv"
[ $RC -ne 0 ] && [ "$(arg Dockerfile GOOSE_SHA256_ARM64)" = "3333333333333333333333333333333333333333333333333333333333333333" ] \
  && pass "a digest that is not 64 hex chars is refused (no partial write of the arm64 value either)" || fail "short digest accepted" "$ERR"
printf 'VERSION=1.51.0\nSHA256_AMD64=%s\nSHA256_ARM64=deadbeef\n' "$SHA256_A" > "$TMP/bad2.kv"
run apply goose "$TMP/bad2.kv"
[ $RC -ne 0 ] && [ "$(arg Dockerfile GOOSE_VERSION)" = "1.45.0" ] && [ "$(arg Dockerfile GOOSE_SHA256_AMD64)" = "2222222222222222222222222222222222222222222222222222222222222222" ] \
  && pass "a bad arm64 digest is refused before the version or amd64 digest is written (validate-then-write)" || fail "partial write on bad arm64 digest" "$ERR"
printf 'VERSION=1.51.0\nSHA256_AMD64=%s\n' "$SHA256_A" > "$TMP/missing.kv"
run apply goose "$TMP/missing.kv"
[ $RC -ne 0 ] && pass "a missing per-arch digest is refused" || fail "missing digest accepted"
printf 'VERSION=latest\n' > "$TMP/latest.kv"
run apply claude "$TMP/latest.kv"
[ $RC -ne 0 ] && [ "$(arg Dockerfile CLAUDE_CODE_VERSION)" = "2.1.226" ] && pass "a floating 'latest' version is refused (#3443)" || fail "latest accepted"
printf 'VERSION=1.2.9\nBUILD=notanumber\nSHA256_AMD64=%s\nSHA256_ARM64=%s\nSHA512_AMD64=%s\nSHA512_ARM64=%s\n' \
  "$SHA256_A" "$SHA256_B" "$SHA512_C" "$SHA512_D" > "$TMP/agybad.kv"
run apply agy "$TMP/agybad.kv"
[ $RC -ne 0 ] && pass "a non-numeric agy build id is refused" || fail "bad agy build accepted"
sed -i.bak '/^ARG OMP_SHA256_ARM64=/d' "$TMP/Dockerfile.contributor"
printf 'VERSION=18.2.11\nSHA256_AMD64=%s\nSHA256_ARM64=%s\n' "$SHA256_A" "$SHA256_B" > "$TMP/omp.kv"
run apply omp "$TMP/omp.kv"
[ $RC -ne 0 ] && printf '%s' "$ERR" | grep -q "no 'ARG OMP_SHA256_ARM64=' line" \
  && pass "a Dockerfile that lost an expected ARG line fails loudly instead of being half-edited" || fail "missing ARG tolerated" "$ERR"
sed -i.bak '/^CLAUDE_CODE_VERSION=/d' "$TMP/hive.sh"
printf 'VERSION=2.1.290\n' > "$TMP/claude-missing.kv"
run apply claude "$TMP/claude-missing.kv"
[ $RC -ne 0 ] && printf '%s' "$ERR" | grep -q "no longer pins CLAUDE_CODE_VERSION" \
  && pass "a bin/hive.sh that lost its pin line fails loudly instead of silently drifting from the images" || fail "missing hive.sh pin tolerated" "$ERR"

echo "-- bump (resolver stubbed through HIVE_PIN_HTTP) --"
make_fixtures
# The stub serves the npm registry's /latest document for claude.
cat > "$TMP/http-stub.sh" <<'STUB'
#!/usr/bin/env bash
url="$1"; out="$2"
case "$url" in
  *"/@anthropic-ai/claude-code/latest") printf '{"version":"%s"}' "${STUB_CLAUDE_VERSION:-2.1.280}" > "$out" ;;
  *"/@openai/codex/latest") printf '{"version":"0.153.4"}' > "$out" ;;
  *"/@github/copilot/latest") printf '{"version":"1.0.117"}' > "$out" ;;
  *"/@earendil-works/pi-coding-agent/latest") printf '{"version":"%s"}' "${STUB_PI_VERSION:-0.90.0}" > "$out" ;;
  *"/@hivecommons/pluk/latest") printf '{"version":"%s"}' "${STUB_PLUK_VERSION:-0.14.0}" > "$out" ;;
  "https://api.github.com/repos/aaif-goose/goose/releases/latest") printf '{"tag_name":"v1.53.0"}' > "$out" ;;
  "https://github.com/aaif-goose/goose/releases/download/v1.53.0/goose-x86_64-unknown-linux-gnu.tar.gz") printf 'goose-amd64' > "$out" ;;
  "https://github.com/aaif-goose/goose/releases/download/v1.53.0/goose-aarch64-unknown-linux-gnu.tar.gz") printf 'goose-arm64' > "$out" ;;
  "https://api.github.com/repos/cli/cli/releases/latest") printf '{"tag_name":"v%s"}' "${STUB_GH_VERSION:-2.101.1}" > "$out" ;;
  *"/github.com/cli/cli/releases/download/v"*"/gh_"*"_checksums.txt")
    v="${url##*/download/v}"; v="${v%%/*}"
    amd64="$(printf 'gh-amd64' | shasum -a 256 | cut -d' ' -f1)"
    arm64="$(printf 'gh-arm64' | shasum -a 256 | cut -d' ' -f1)"
    printf '%s  gh_%s_linux_amd64.tar.gz\n%s  gh_%s_linux_arm64.tar.gz\n' "$amd64" "$v" "$arm64" "$v" > "$out" ;;
  *"/github.com/cli/cli/releases/download/"*"/gh_"*"_linux_amd64.tar.gz") printf 'gh-amd64' > "$out" ;;
  *"/github.com/cli/cli/releases/download/"*"/gh_"*"_linux_arm64.tar.gz") printf 'gh-arm64' > "$out" ;;
  *"/api/cask/antigravity-cli.json")
    amd64="$(printf 'agy-amd64' | shasum -a 256 | cut -d' ' -f1)"
    arm64="$(printf 'agy-arm64' | shasum -a 256 | cut -d' ' -f1)"
    printf '{"version":"%s","variations":{"x86_64_linux":{"sha256":"%s"},"arm64_linux":{"sha256":"%s"}}}' "${STUB_AGY_VERSION:-1.1.20,5905287731871744}" "$amd64" "$arm64" > "$out" ;;
  *"/linux-x64/cli_linux_x64.tar.gz") printf 'agy-amd64' > "$out" ;;
  *"/linux-arm/cli_linux_arm64.tar.gz") printf 'agy-arm64' > "$out" ;;
  *) echo "stub: unexpected url $url" >&2; exit 1 ;;
esac
STUB
chmod +x "$TMP/http-stub.sh"
export HIVE_PIN_HTTP="$TMP/http-stub.sh"
run resolve goose
GOOSE_AMD64="$(printf 'goose-amd64' | shasum -a 256 | cut -d' ' -f1)"
GOOSE_ARM64="$(printf 'goose-arm64' | shasum -a 256 | cut -d' ' -f1)"
[ $RC -eq 0 ] && [ "$OUT" = "$(printf 'VERSION=1.53.0\nSHA256_AMD64=%s\nSHA256_ARM64=%s' "$GOOSE_AMD64" "$GOOSE_ARM64")" ] \
  && pass "goose resolves both architecture digests from canonical AAIF release URLs" || fail "goose canonical source" "$OUT $ERR"
for dockerfile in "$HERE/../Dockerfile" "$HERE/../Dockerfile.contributor"; do
  grep -Fq 'https://github.com/aaif-goose/goose/releases/download/v${GOOSE_VERSION}/goose-${GOOSE_ARCH}-unknown-linux-gnu.tar.gz' "$dockerfile" \
    && ! grep -Fq 'github.com/block/goose/releases/' "$dockerfile" \
    && pass "$(basename "$dockerfile") downloads Goose from the canonical AAIF source" || fail "Goose image source" "$dockerfile"
done
HIVE_PIN_PATCH_ELIGIBLE= run bump claude
[ $RC -eq 0 ] && [ "$OUT" = "$(printf 'OLD=2.1.226\nNEW=2.1.280\nMAJOR=false\nCHANGED=false\nSKIPPED=patch')" ] \
  && [ "$(arg Dockerfile CLAUDE_CODE_VERSION)" = "2.1.226" ] \
  && [ "$(arg Dockerfile.contributor CLAUDE_CODE_VERSION)" = "2.1.226" ] \
  && pass "patch-only bump reports skipped and leaves Dockerfiles untouched" || fail "patch-only bump" "$OUT $ERR"
run bump claude
[ $RC -eq 0 ] && [ "$OUT" = "$(printf 'OLD=2.1.226\nNEW=2.1.280\nMAJOR=false\nCHANGED=true')" ] \
  && [ "$(arg Dockerfile CLAUDE_CODE_VERSION)" = "2.1.280" ] \
  && [ "$(hive_sh_pin CLAUDE_CODE_VERSION)" = "2.1.280" ] \
  && pass "claude is patch-eligible: a patch-only bump applies by default (Dockerfiles and bin/hive.sh)" || fail "claude patch-eligible" "$OUT $ERR"
[ "$(image_pkg_pin claude-code @anthropic-ai/claude-code)" = "2.1.280" ] \
  && [ "$(image_lock_pin claude-code @anthropic-ai/claude-code)" = "2.1.280" ] \
  && pass "a claude bump rebuilds the claude-code image lockfile for the new pin (#29421)" || fail "claude relock" "$ERR"
make_fixtures
STUB_CLAUDE_VERSION=2.2.0 run bump claude
[ $RC -eq 0 ] && [ "$OUT" = "$(printf 'OLD=2.1.226\nNEW=2.2.0\nMAJOR=false\nCHANGED=true')" ] \
  && [ "$(arg Dockerfile.contributor CLAUDE_CODE_VERSION)" = "2.2.0" ] \
  && pass "minor-version bump still applies" || fail "minor bump" "$OUT $ERR"
run bump codex
[ $RC -eq 0 ] && [ "$OUT" = "$(printf 'OLD=0.153.4\nNEW=0.153.4\nMAJOR=false\nCHANGED=false')" ] \
  && pass "bump reports CHANGED=false when the pin is already current" || fail "bump codex" "$OUT $ERR"
make_fixtures
run bump pi
[ $RC -eq 0 ] && [ "$(arg Dockerfile PI_VERSION)" = "0.90.0" ] && [ "$(arg Dockerfile.contributor PI_CODING_AGENT_VERSION)" = "0.90.0" ] \
  && [ "$(pi_pkg_pin)" = "0.90.0" ] && [ "$(pi_lock_pin)" = "0.90.0" ] \
  && grep -q -- '--package-lock-only --ignore-scripts' "$TMP/pi-lock/npm-stub.args" \
  && pass "pi bump moves both ARGs and rebuilds the committed lockfile for the new pin" || fail "bump pi" "$OUT $ERR"
make_fixtures
STUB_NPM_FAIL=1 run bump pi
[ $RC -ne 0 ] && pass "pi bump fails when npm cannot rebuild the lockfile" || fail "pi bump ignored a failed lockfile rebuild" "$OUT"
make_fixtures
STUB_NPM_LOCKS=0.84.1 run bump pi
[ $RC -ne 0 ] && echo "$ERR" | grep -q "expected '0.90.0'" \
  && pass "pi bump fails when the rebuilt lockfile pins another pi version" || fail "pi bump accepted a lockfile for the wrong version" "$OUT $ERR"
make_fixtures
run bump pluk
[ $RC -eq 0 ] && [ "$OUT" = "$(printf 'OLD=0.8.0\nNEW=0.14.0\nMAJOR=false\nCHANGED=true')" ] \
  && [ "$(arg Dockerfile PLUK_VERSION)" = "0.14.0" ] \
  && ! grep -q PLUK_VERSION "$TMP/Dockerfile.contributor" \
  && pass "pluk minor bump applies to the hub Dockerfile only" || fail "bump pluk" "$OUT $ERR"
[ "$(image_pkg_pin pluk @hivecommons/pluk)" = "0.14.0" ] \
  && [ "$(image_lock_pin pluk @hivecommons/pluk)" = "0.14.0" ] \
  && pass "a pluk bump rebuilds the pluk image lockfile for the new pin (#29421)" || fail "pluk relock" "$ERR"
make_fixtures
HIVE_PIN_PATCH_ELIGIBLE= STUB_PLUK_VERSION=0.8.1 run bump pluk
[ $RC -eq 0 ] && [ "$OUT" = "$(printf 'OLD=0.8.0\nNEW=0.8.1\nMAJOR=false\nCHANGED=false\nSKIPPED=patch')" ] \
  && [ "$(arg Dockerfile PLUK_VERSION)" = "0.8.0" ] \
  && pass "pluk patch-only bump is skipped (not patch-eligible)" || fail "pluk patch skip" "$OUT $ERR"
make_fixtures
sed -i.bak 's/^ARG CLAUDE_CODE_VERSION=.*/ARG CLAUDE_CODE_VERSION=1.9.9/' "$TMP/Dockerfile"
STUB_CLAUDE_VERSION=2.1.280 run bump claude
[ $RC -eq 0 ] && printf '%s' "$OUT" | grep -q '^MAJOR=true$' && pass "a major-version change is flagged MAJOR=true" || fail "major flag" "$OUT"
make_fixtures
HIVE_PIN_INCLUDE_PATCH=1 STUB_CLAUDE_VERSION=2.1.280 run bump claude
[ $RC -eq 0 ] && [ "$OUT" = "$(printf 'OLD=2.1.226\nNEW=2.1.280\nMAJOR=false\nCHANGED=true')" ] \
  && [ "$(arg Dockerfile CLAUDE_CODE_VERSION)" = "2.1.280" ] \
  && pass "HIVE_PIN_INCLUDE_PATCH=1 applies a patch-only bump" || fail "patch override" "$OUT $ERR"
make_fixtures
run bump copilot
[ $RC -eq 0 ] && [ "$OUT" = "$(printf 'OLD=1.0.78\nNEW=1.0.117\nMAJOR=false\nCHANGED=true')" ] \
  && [ "$(arg Dockerfile COPILOT_VERSION)" = "1.0.117" ] \
  && [ "$(arg Dockerfile.contributor COPILOT_VERSION)" = "1.0.117" ] \
  && [ "$(hive_sh_pin COPILOT_VERSION)" = "1.0.117" ] \
  && pass "Copilot feature-bearing patch bump applies in both Dockerfiles and bin/hive.sh by default" || fail "copilot patch-eligible" "$OUT $ERR"
make_fixtures
HIVE_PIN_PATCH_ELIGIBLE= run bump copilot
[ $RC -eq 0 ] && [ "$OUT" = "$(printf 'OLD=1.0.78\nNEW=1.0.117\nMAJOR=false\nCHANGED=false\nSKIPPED=patch')" ] \
  && [ "$(arg Dockerfile COPILOT_VERSION)" = "1.0.78" ] \
  && [ "$(arg Dockerfile.contributor COPILOT_VERSION)" = "1.0.59" ] \
  && pass "Copilot patch bump can still be disabled explicitly" || fail "copilot patch opt-out" "$OUT $ERR"
make_fixtures
run bump agy
[ $RC -eq 0 ] && [ "$OUT" = "$(printf 'OLD=1.1.19,4894004681244672\nNEW=1.1.20,5905287731871744\nMAJOR=false\nCHANGED=false\nSKIPPED=patch')" ] \
  && [ "$(arg Dockerfile AGY_VERSION)" = "1.1.19" ] \
  && [ "$(arg Dockerfile AGY_BUILD)" = "4894004681244672" ] \
  && pass "agy-shaped version with build id is skipped as patch-only" || fail "agy patch-only" "$OUT $ERR"
make_fixtures
HIVE_PIN_INCLUDE_PATCH=1 STUB_AGY_VERSION=1.1.19,5905287731871744 run bump agy
[ $RC -eq 0 ] && [ "$OUT" = "$(printf 'OLD=1.1.19,4894004681244672\nNEW=1.1.19,5905287731871744\nMAJOR=false\nCHANGED=true')" ] \
  && [ "$(arg Dockerfile AGY_BUILD)" = "5905287731871744" ] \
  && pass "HIVE_PIN_INCLUDE_PATCH=1 applies an agy build-only bump" || fail "agy patch override" "$OUT $ERR"

echo "-- gh patch eligibility --"
make_fixtures
STUB_GH_VERSION=2.101.1 run bump gh
GH_AMD64="$(printf 'gh-amd64' | shasum -a 256 | cut -d' ' -f1)"
GH_ARM64="$(printf 'gh-arm64' | shasum -a 256 | cut -d' ' -f1)"
[ $RC -eq 0 ] && [ "$OUT" = "$(printf 'OLD=2.101.0\nNEW=2.101.1\nMAJOR=false\nCHANGED=true')" ] \
  && [ "$(arg Dockerfile GH_VERSION)" = "2.101.1" ] \
  && [ "$(arg Dockerfile GH_SHA256_AMD64)" = "$GH_AMD64" ] && [ "$(arg Dockerfile GH_SHA256_ARM64)" = "$GH_ARM64" ] \
  && [ "$(arg runner.Dockerfile GITHUB_CLI_VERSION)" = "2.101.1" ] \
  && [ "$(arg runner.Dockerfile GITHUB_CLI_SHA256_AMD64)" = "$GH_AMD64" ] \
  && pass "gh patch-only bump (2.101.0 -> 2.101.1) applies by default because gh is now patch-eligible" || fail "gh patch-eligible" "$OUT $ERR"

make_fixtures
HIVE_PIN_PATCH_ELIGIBLE= STUB_GH_VERSION=2.101.1 run bump gh
[ $RC -eq 0 ] && [ "$OUT" = "$(printf 'OLD=2.101.0\nNEW=2.101.1\nMAJOR=false\nCHANGED=false\nSKIPPED=patch')" ] \
  && [ "$(arg Dockerfile GH_VERSION)" = "2.101.0" ] \
  && pass "gh patch bump is skipped when patch eligibility is disabled (HIVE_PIN_PATCH_ELIGIBLE=empty)" || fail "gh patch skip" "$OUT $ERR"

unset HIVE_PIN_HTTP

echo
echo "passed: $PASS  failed: $FAIL"
[ "$FAIL" -eq 0 ]
