#!/usr/bin/env bash
# Asserts that supply-chain-sensitive versions stay PINNED.
#
# Why this exists: the PI_VERSION pin (#3443, commit 2011739b) was landed and
# then silently LOST. The commit is an ancestor of v4, but a sync/v2-into-v4-*
# merge resolved the conflict in favour of the older v2 side and restored
# `ARG PI_VERSION=latest`. Nothing failed, so nobody noticed. The same class of
# regression hit audit findings F14 and F18.
#
# So this does NOT test behaviour — it tests the INVARIANT. A floating tag means
# any malicious npm publish or image push lands automatically in the next build,
# and for watchtower (which mounts /var/run/docker.sock) that is full host
# control. Re-introducing `=latest`, or dropping the watchtower digest, must
# fail the PR rather than quietly ship.
#
# Run: bash src/deploy/test_supply_chain_pins.sh
set -euo pipefail

PASS=0
FAIL=0

V2_DIR="$(cd "$(dirname "$0")/.." && pwd)"
DOCKERFILE="$V2_DIR/Dockerfile"
DOCKERFILE_CONTRIB="$V2_DIR/Dockerfile.contributor"
COMPOSE="$V2_DIR/docker-compose.yaml"

pass() {
  echo "  PASS: $1"
  PASS=$((PASS + 1))
}

fail() {
  echo "  FAIL: $1"
  [ $# -gt 1 ] && echo "        $2"
  FAIL=$((FAIL + 1))
}

echo "=== supply-chain pin tests ==="

# --- 1. No ARG *_VERSION=latest in any v2 Dockerfile -------------------------
# Matches optional whitespace and quoting so `ARG X_VERSION = "latest"` and
# `ARG X_VERSION=LATEST` cannot slip through the guard.
for df in "$DOCKERFILE" "$DOCKERFILE_CONTRIB"; do
  rel="${df#"$(dirname "$V2_DIR")"/}"
  if [ ! -f "$df" ]; then
    fail "$rel exists" "file not found — guard cannot verify pins"
    continue
  fi

  floating="$(grep -inE '^[[:space:]]*ARG[[:space:]]+[A-Z0-9_]*VERSION[[:space:]]*=[[:space:]]*"?'"'"'?latest' "$df" || true)"
  if [ -n "$floating" ]; then
    fail "$rel has no floating ARG *_VERSION=latest" \
         "found: $(echo "$floating" | tr '\n' ' ')"
  else
    pass "$rel has no floating ARG *_VERSION=latest"
  fi

  # Every ARG *_VERSION must carry a non-empty value; `ARG FOO_VERSION` with no
  # default lets the builder inject anything via --build-arg at build time.
  valueless="$(grep -inE '^[[:space:]]*ARG[[:space:]]+[A-Z0-9_]*VERSION[[:space:]]*$' "$df" || true)"
  if [ -n "$valueless" ]; then
    fail "$rel has no valueless ARG *_VERSION" \
         "found: $(echo "$valueless" | tr '\n' ' ')"
  else
    pass "$rel has no valueless ARG *_VERSION"
  fi
done

# --- 2. Specific pins that have regressed before ------------------------------
# Named explicitly so that deleting the line (rather than setting it to
# `latest`) also trips the guard.
check_pinned_arg() {
  local name="$1" file="$2"
  local line
  line="$(grep -E "^[[:space:]]*ARG[[:space:]]+${name}[[:space:]]*=" "$file" | head -1 || true)"
  if [ -z "$line" ]; then
    fail "$name is present and pinned" "no ARG $name found in $file"
    return
  fi
  local value="${line#*=}"
  value="$(echo "$value" | tr -d ' "'"'"'')"
  if [ -z "$value" ] || [ "$value" = "latest" ]; then
    fail "$name is pinned to a concrete version" "got: '$value'"
  else
    pass "$name is pinned ($value)"
  fi
}

check_pinned_arg CLAUDE_CODE_VERSION "$DOCKERFILE"
check_pinned_arg PI_VERSION "$DOCKERFILE"
check_pinned_arg COPILOT_VERSION "$DOCKERFILE"
check_pinned_arg CODEX_VERSION "$DOCKERFILE"

# --- 3. watchtower must be pinned BY DIGEST ----------------------------------
# A tag alone is mutable: containrrr could re-push 1.7.1. Since this container
# mounts the Docker socket, the digest is the only thing that actually binds
# the running code to what was reviewed.
if [ ! -f "$COMPOSE" ]; then
  fail "docker-compose.yaml exists" "file not found at $COMPOSE"
else
  wt_line="$(grep -E '^[[:space:]]*image:[[:space:]]*containrrr/watchtower' "$COMPOSE" | head -1 || true)"
  if [ -z "$wt_line" ]; then
    fail "watchtower image line found" "no containrrr/watchtower image: line in docker-compose.yaml"
  elif echo "$wt_line" | grep -qE '@sha256:[0-9a-f]{64}'; then
    pass "watchtower is pinned by @sha256 digest"
  else
    fail "watchtower is pinned by @sha256 digest" "got: $(echo "$wt_line" | xargs)"
  fi
fi

# --- 4. No floating :latest image tags anywhere in compose -------------------
latest_images="$(grep -inE '^[[:space:]]*image:[[:space:]]*[^#]*:latest[[:space:]]*$' "$COMPOSE" || true)"
if [ -n "$latest_images" ]; then
  fail "no compose service uses a :latest image tag" \
       "found: $(echo "$latest_images" | tr '\n' ' ')"
else
  pass "no compose service uses a :latest image tag"
fi

# --- 5. NodeSource GPG key must be pinned by SHA-256 before use --------------
# issue #3821: the key used to be curl | gpg --dearmor with no verification, so
# a compromised deb.nodesource.com or a build-network MITM could swap in a
# trusted signing key silently. Guard both that the ARG is a real 64-hex-char
# digest (not blank/placeholder) and that the RUN step actually verifies it
# with sha256sum -c before dearmoring -- pinning the ARG alone without wiring
# the check into the RUN would regress silently back to "trust on first use".
nodesource_arg="$(grep -E '^[[:space:]]*ARG[[:space:]]+NODESOURCE_KEY_SHA256[[:space:]]*=' "$DOCKERFILE_CONTRIB" | head -1 || true)"
if [ -z "$nodesource_arg" ]; then
  fail "NODESOURCE_KEY_SHA256 is present and pinned" "no ARG NODESOURCE_KEY_SHA256 found in $DOCKERFILE_CONTRIB"
else
  nodesource_value="$(echo "${nodesource_arg#*=}" | tr -d ' "'"'"'')"
  if echo "$nodesource_value" | grep -qE '^[0-9a-f]{64}$'; then
    pass "NODESOURCE_KEY_SHA256 is pinned to a 64-hex-char digest"
  else
    fail "NODESOURCE_KEY_SHA256 is pinned to a 64-hex-char digest" "got: '$nodesource_value'"
  fi
fi

if grep -A2 'NODESOURCE_KEY_SHA256}  /tmp/nodesource.key' "$DOCKERFILE_CONTRIB" | grep -q 'sha256sum -c'; then
  pass "nodesource key fetch is verified with sha256sum -c before dearmoring"
else
  fail "nodesource key fetch is verified with sha256sum -c before dearmoring" \
       "expected an 'echo \"\$NODESOURCE_KEY_SHA256  /tmp/nodesource.key\" | sha256sum -c -' step in $DOCKERFILE_CONTRIB"
fi

# --- 6. Every FROM must be digest-pinned (#3843) ------------------------------
# A tag is mutable. `alpine:3.24` was the last tag-only base here, and Alpine
# re-pushes patch tags on every CVE respin — so the hub image's whole trusted
# computing base could change with no diff in this repo.
#
# This is written as a SWEEP over every FROM in every v2 Dockerfile rather than
# a named check for alpine, deliberately: a named check would pass forever while
# a NEW tag-pinned base was added next to it. The failure mode being guarded is
# "someone adds an unpinned FROM", which only a sweep catches.
#
# `FROM x AS y` and `COPY --from=<stage>` refer to build STAGES, not registry
# images, and have no digest — so stage names defined earlier in the same file
# are excluded from the requirement.
for df in "$DOCKERFILE" "$DOCKERFILE_CONTRIB" "$V2_DIR/Dockerfile.hub"; do
  rel="${df#"$(dirname "$V2_DIR")"/}"
  if [ ! -f "$df" ]; then
    fail "$rel exists for FROM digest sweep" "file not found"
    continue
  fi

  # Collect stage aliases (the `AS <name>` on each FROM) so intra-file stage
  # references are not mistaken for unpinned registry images.
  stages="$(grep -iE '^[[:space:]]*FROM[[:space:]]' "$df" \
            | sed -nE 's/.*[[:space:]][aA][sS][[:space:]]+([A-Za-z0-9_.-]+).*/\1/p')"

  unpinned=""
  while IFS= read -r line; do
    [ -z "$line" ] && continue
    # Image reference is the first token after FROM, skipping --platform=... flags.
    img="$(printf '%s\n' "$line" | sed -E 's/^[[:space:]]*[fF][rR][oO][mA-Za-z]*[[:space:]]+//; s/^(--[a-z-]+(=[^ ]+)?[[:space:]]+)*//' | awk '{print $1}')"
    [ -z "$img" ] && continue
    # Skip references to a stage declared in this same file.
    if printf '%s\n' "$stages" | grep -qxF "$img"; then continue; fi
    # Skip scratch, which has no digest by definition.
    [ "$img" = "scratch" ] && continue
    if ! printf '%s\n' "$img" | grep -qE '@sha256:[0-9a-f]{64}$'; then
      unpinned="${unpinned}${img} "
    fi
  done <<EOF
$(grep -iE '^[[:space:]]*FROM[[:space:]]' "$df")
EOF

  if [ -n "$unpinned" ]; then
    fail "$rel: every FROM is digest-pinned" "tag-pinned (mutable): $unpinned"
  else
    pass "$rel: every FROM is digest-pinned"
  fi
done

# --- 7. Nous must install from a pinned COMMIT, not a branch (#3843) ---------
# The Nous framework is `git clone`d and pip-installed with `-e`. Cloning
# without a checkout would track the default branch, so the content behind a
# fixed Dockerfile line could change on any upstream push — a supply-chain
# injection with no diff here. Guard BOTH halves: the ARG must be a full 40-hex
# commit SHA (a branch name or short SHA is not good enough — a short SHA is
# ambiguous and a branch moves), AND the RUN must actually `git checkout` it.
# Pinning the ARG without wiring the checkout would regress silently to
# "whatever the default branch says", which is exactly the shape of the
# PI_VERSION regression this file was written for.
nous_arg="$(grep -E '^[[:space:]]*ARG[[:space:]]+NOUS_COMMIT[[:space:]]*=' "$DOCKERFILE" | head -1 || true)"
if [ -z "$nous_arg" ]; then
  fail "NOUS_COMMIT is present and pinned" "no ARG NOUS_COMMIT found in $DOCKERFILE"
else
  nous_value="$(echo "${nous_arg#*=}" | tr -d ' "'"'"'')"
  if echo "$nous_value" | grep -qE '^[0-9a-f]{40}$'; then
    pass "NOUS_COMMIT is pinned to a full 40-hex commit SHA"
  else
    fail "NOUS_COMMIT is pinned to a full 40-hex commit SHA" "got: '$nous_value'"
  fi
fi

if grep -qE 'git -C /opt/nous checkout "\$\{NOUS_COMMIT\}"' "$DOCKERFILE"; then
  pass "nous clone is checked out at the pinned NOUS_COMMIT"
else
  fail "nous clone is checked out at the pinned NOUS_COMMIT" \
       "expected a 'git -C /opt/nous checkout \"\${NOUS_COMMIT}\"' step in $DOCKERFILE"
fi

# --- 8. Nous runtime fetches go through `hive nous-setup` only (#11700) -------
# RFC #11585 part 7: a campaign's dependencies are declared with full pins and
# fetched by `hive nous-setup` from allowlisted hosts, with the resolved
# versions recorded under /data/nous. bin/nous-runner.sh must therefore run
# the setup step BEFORE run_campaign.py and must not fetch anything itself —
# a bare curl/wget/pip/git-clone there would bypass the allowlist and leave
# no record. bin/nous-install.sh must keep its own full-SHA pin and refuse to
# pip-install when the checkout does not match it.
REPO_ROOT="$(cd "$V2_DIR/.." && pwd)"
NOUS_RUNNER="$REPO_ROOT/bin/nous-runner.sh"
NOUS_INSTALL="$REPO_ROOT/bin/nous-install.sh"

if [ ! -f "$NOUS_RUNNER" ]; then
  fail "bin/nous-runner.sh exists" "file not found — guard cannot verify the setup step"
else
  runner_fetch="$(grep -nE '^[[:space:]]*(curl|wget|pip3?[[:space:]]+install|uv[[:space:]]+pip|git[[:space:]]+(clone|fetch|pull))\b' "$NOUS_RUNNER" || true)"
  if [ -n "$runner_fetch" ]; then
    fail "bin/nous-runner.sh performs no fetch of its own" "found: $(echo "$runner_fetch" | tr '\n' ' ')"
  else
    pass "bin/nous-runner.sh performs no fetch of its own"
  fi

  setup_line="$(grep -nE '"\$HIVE_BIN" nous-setup ' "$NOUS_RUNNER" | head -1 | cut -d: -f1 || true)"
  run_line="$(grep -n 'run_campaign.py' "$NOUS_RUNNER" | head -1 | cut -d: -f1 || true)"
  if [ -n "$setup_line" ] && [ -n "$run_line" ] && [ "$setup_line" -lt "$run_line" ]; then
    pass "bin/nous-runner.sh runs 'hive nous-setup' before run_campaign.py"
  else
    fail "bin/nous-runner.sh runs 'hive nous-setup' before run_campaign.py" \
         "setup at line '${setup_line:-none}', run_campaign.py at line '${run_line:-none}'"
  fi
fi

if [ ! -f "$NOUS_INSTALL" ]; then
  fail "bin/nous-install.sh exists" "file not found — guard cannot verify the install pin"
else
  install_pin="$(grep -E '^NOUS_PIN_SHA="\$\{HIVE_NOUS_PIN:-[^}]+\}"' "$NOUS_INSTALL" | sed -E 's/.*:-([^}]+)\}.*/\1/' | head -1 || true)"
  if echo "$install_pin" | grep -qE '^[0-9a-f]{40}$'; then
    pass "bin/nous-install.sh NOUS_PIN_SHA default is a full 40-hex commit SHA"
  else
    fail "bin/nous-install.sh NOUS_PIN_SHA default is a full 40-hex commit SHA" "got: '$install_pin'"
  fi
  if grep -q 'refusing to install Nous' "$NOUS_INSTALL" && grep -q 'git checkout --detach FETCH_HEAD' "$NOUS_INSTALL"; then
    pass "bin/nous-install.sh verifies the checkout matches the pin before pip install"
  else
    fail "bin/nous-install.sh verifies the checkout matches the pin before pip install"
  fi
fi

# --- 9. Cline must install from the committed lockfile (#24912) ---------------
# `npm install cline@X` re-resolves cline's whole dependency tree on every
# build, so a dependency publish (ai@7.1.12/7.1.13 on 2026-12-17) that npm
# advertises before every registry replica serves its tarball failed image
# builds for unrelated PRs — twice, outlasting the #16667 retry window. Both
# Dockerfiles must `npm ci` from src/deploy/cline/package-lock.json instead
# (which resolves nothing), and must not resolve cline fresh. The lockfile
# contents, its CLINE_VERSION drift guard and the retry behaviour are checked
# in detail by test_cline_install_retry.py below.
for df in "$DOCKERFILE" "$DOCKERFILE_CONTRIB"; do
  rel="${df#"$(dirname "$V2_DIR")"/}"
  floating_cline="$(grep -nE '^[[:space:]]*RUN .*npm install [^#]*cline@' "$df" || true)"
  if [ -n "$floating_cline" ]; then
    fail "$rel installs cline via fresh npm install resolution" \
         "found: $floating_cline"
  else
    pass "$rel installs cline without fresh npm install resolution"
  fi

  if grep -q 'COPY src/deploy/cline/package.json src/deploy/cline/package-lock.json /opt/hive/cline/' "$df" \
     && grep -q 'npm ci --ignore-scripts --no-fund --no-audit --prefix /opt/hive/cline' "$df"; then
    pass "$rel installs cline from the committed lockfile"
  else
    fail "$rel installs cline from the committed lockfile" \
         "expected the COPY of src/deploy/cline/* and 'npm ci --prefix /opt/hive/cline'"
  fi
done

# pi is installed the same way (#27712): on 2026-12-28 a package in pi's tree
# (@aws-sdk/credential-provider-ini) was published minutes before the version
# of credential-provider-login it requires, and every image build that
# resolved the tree in between failed with ETARGET.
for df in "$DOCKERFILE" "$DOCKERFILE_CONTRIB"; do
  rel="${df#"$(dirname "$V2_DIR")"/}"
  floating_pi="$(grep -nE '^[^#]*npm install [^#]*pi-coding-agent@' "$df" || true)"
  if [ -n "$floating_pi" ]; then
    fail "$rel installs pi via fresh npm install resolution" \
         "found: $floating_pi"
  else
    pass "$rel installs pi without fresh npm install resolution"
  fi

  if grep -q 'COPY src/deploy/pi/package.json src/deploy/pi/package-lock.json /opt/hive/pi/' "$df" \
     && grep -q 'npm ci --ignore-scripts --no-fund --no-audit --prefix /opt/hive/pi' "$df"; then
    pass "$rel installs pi from the committed lockfile"
  else
    fail "$rel installs pi from the committed lockfile" \
         "expected the COPY of src/deploy/pi/* and 'npm ci --prefix /opt/hive/pi'"
  fi
done

# The pin in the lockfile and both ARGs must name one pi version; the image
# builds check this too, this reports it without a build.
pi_lock="$V2_DIR/deploy/pi/package-lock.json"
pi_locked="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["packages"]["node_modules/@earendil-works/pi-coding-agent"]["version"])' "$pi_lock" 2>/dev/null || true)"
pi_hub="$(grep -E '^ARG PI_VERSION=' "$DOCKERFILE" | head -1 | cut -d= -f2-)"
pi_contrib="$(grep -E '^ARG PI_CODING_AGENT_VERSION=' "$DOCKERFILE_CONTRIB" | head -1 | cut -d= -f2-)"
if [ -n "$pi_locked" ] && [ "$pi_locked" = "$pi_hub" ] && [ "$pi_locked" = "$pi_contrib" ]; then
  pass "pi lockfile, PI_VERSION and PI_CODING_AGENT_VERSION agree ($pi_locked)"
else
  fail "pi lockfile, PI_VERSION and PI_CODING_AGENT_VERSION agree" \
       "lockfile: '$pi_locked', PI_VERSION: '$pi_hub', PI_CODING_AGENT_VERSION: '$pi_contrib'"
fi

# The lockfile must not carry a cross-spawn with the command injection
# advisories fixed in 7.1.1 (#26925).
cline_lock="$V2_DIR/deploy/cline/package-lock.json"
if python3 - "$cline_lock" <<'PY'
import json, sys
packages = json.load(open(sys.argv[1]))["packages"]
bad = [f"{name}@{meta['version']}" for name, meta in packages.items()
       if name.endswith("node_modules/cross-spawn")
       and tuple(int(p) for p in meta["version"].split(".")[:3]) < (7, 1, 1)]
if bad:
    print("vulnerable: " + ", ".join(bad))
sys.exit(1 if bad else 0)
PY
then
  pass "cline lockfile carries no cross-spawn older than 7.1.1"
else
  fail "cline lockfile carries no cross-spawn older than 7.1.1" \
       "add or raise the cross-spawn override in src/deploy/cline/package.json"
fi

# The lockfile must not carry a simple-git with the unsafe-operations guard
# bypasses fixed in 4.0.1 (GHSA-g4wm-2vf7-vfgr, GHSA-x6jw-m9v5-85vh,
# GHSA-858h-whjf-mvg5) or an @simple-git/argv-parser older than the VISUAL
# editor fix in 2.0.1 (GHSA-v5rq-49vh-5v5c) (#28570). simple-git is pinned to
# 4.0.x, not ^4, because 4.1+ depends on argv-parser 3.x, which the
# argv-parser override here caps below.
if python3 - "$cline_lock" <<'PY'
import json, sys
packages = json.load(open(sys.argv[1]))["packages"]
floor = {"node_modules/simple-git": (4, 0, 1),
         "node_modules/@simple-git/argv-parser": (2, 0, 1)}
bad = [f"{name}@{meta['version']}" for name, meta in packages.items()
       if name in floor
       and tuple(int(p) for p in meta["version"].split(".")[:3]) < floor[name]]
if bad:
    print("vulnerable: " + ", ".join(bad))
sys.exit(1 if bad else 0)
PY
then
  pass "cline lockfile carries no simple-git older than 4.0.1 or argv-parser older than 2.0.1"
else
  fail "cline lockfile carries no simple-git older than 4.0.1 or argv-parser older than 2.0.1" \
       "add or raise the simple-git/@simple-git/argv-parser overrides in src/deploy/cline/package.json"
fi

# --- 10. The dashboard proxy must install from the committed lockfile (#28472) ----
# The proxy terminates the dashboard's API traffic, so it is not an optional
# backend whose absence can be reported at launch: `npm install`
# re-resolution shipped whatever the registry served that day, and the old
# `2>/dev/null || true` shipped a green image whose proxy could not start.
# Guard all three halves: no fresh resolution into /opt/hive/proxy, the
# lockfile COPY must name package-lock.json without a glob (a glob makes the
# lockfile an optional build input), and the install must not swallow
# failures. The proxy layer exists only in src/Dockerfile.
floating_proxy="$(grep -nE '(cd[[:space:]]+|prefix[ =])/opt/hive/proxy' "$DOCKERFILE" | grep 'npm install' || true)"
if [ -n "$floating_proxy" ]; then
  fail "src/Dockerfile installs the proxy via fresh npm install resolution" \
       "found: $floating_proxy"
else
  pass "src/Dockerfile installs the proxy without fresh npm install resolution"
fi

if grep -q 'COPY src/proxy/package.json src/proxy/package-lock.json /opt/hive/proxy/' "$DOCKERFILE" \
   && grep -q 'npm ci --omit=dev --ignore-scripts --no-fund --no-audit --prefix /opt/hive/proxy' "$DOCKERFILE"; then
  pass "src/Dockerfile installs the proxy from the committed lockfile"
else
  fail "src/Dockerfile installs the proxy from the committed lockfile" \
       "expected the COPY of src/proxy/package.json and src/proxy/package-lock.json (no glob) and 'npm ci --omit=dev ... --prefix /opt/hive/proxy'"
fi

swallowed_proxy="$(grep -nE '^[[:space:]]*RUN .*/opt/hive/proxy' "$DOCKERFILE" | grep -E '2>/dev/null|\|[[:space:]]*true' || true)"
if [ -n "$swallowed_proxy" ]; then
  fail "src/Dockerfile does not swallow proxy install failures" \
       "found: $swallowed_proxy"
else
  pass "src/Dockerfile does not swallow proxy install failures"
fi

# Execute the real Cline install RUN bodies with mocked npm/links/sleep. This
# keeps the bounded retry covered by the existing supply-chain CI step, and
# (#24912) proves the locked install survives a registry propagation window
# that fails every fresh `npm install` resolution.
if python3 "$V2_DIR/deploy/test_cline_install_retry.py"; then
  pass "Cline installs tolerate transient registry failures and fail closed"
else
  fail "Cline install retry behavior"
fi

# --- 11. The host CLI must not pipe a fetched script into a root shell (#28310)
# bin/hive.sh's own SETUP text used to bootstrap with
# `curl .../hive/main/install.sh | sudo bash`: mutable main-branch content
# straight into a root shell — no pin, no checksum, no review — the exact
# shape #3945 removed from the NodeSource install, aimed at the project's own
# bootstrap path. install.sh also needs a repo checkout (it installs bin/ and
# systemd/ files from its own directory), so the documented SETUP path is
# clone, checkout an immutable ref (#26007), review, then run. Sweep the whole
# host CLI rather than naming the old line, so a NEW pipe-to-root cannot land
# next to the fix.
HIVE_SH="$REPO_ROOT/bin/hive.sh"
if [ ! -f "$HIVE_SH" ]; then
  fail "bin/hive.sh exists" "file not found — guard cannot verify the SETUP step"
else
  # Strip full-line comments first: the file documents the curl|bash patterns
  # it removed (#3945) in comments, and those must not trip the sweep.
  hive_sh_body="$(grep -vE '^[[:space:]]*#' "$HIVE_SH")"
  piped="$(echo "$hive_sh_body" | grep -nE 'curl[^|]*\|[[:space:]]*(sudo[[:space:]]+)?(ba|z)?sh\b' || true)"
  if [ -n "$piped" ]; then
    fail "bin/hive.sh pipes no curl download into a shell" "found: $piped"
  else
    pass "bin/hive.sh pipes no curl download into a shell"
  fi

  # Fetching for review is still trust-on-first-use when the ref itself
  # moves: nothing the SETUP step downloads to execute may come from a
  # moving branch ref (#26007).
  moving="$(echo "$hive_sh_body" | grep -nE 'raw\.githubusercontent\.com[^ "]*/(main|master|HEAD)/' || true)"
  if [ -n "$moving" ]; then
    fail "bin/hive.sh fetches nothing from a moving branch ref" "found: $moving"
  else
    pass "bin/hive.sh fetches nothing from a moving branch ref"
  fi
fi

# Scope note (#29616): this section stops at bin/hive.sh on purpose. The other
# scripts under bin/ and src/deploy/ carry deliberate, documented `curl | bash`
# lines (the Docker bootstrap scripts are themselves fetched that way, see
# section 12, and pin what they fetch), so a blanket sweep here would need the
# same per-line allowlist the Go sweep keeps. The commands the Go code EMITS are
# swept offline by src/pkg/config/go_string_pipe_to_shell_redteam_test.go.

# --- 12. Docker's APT signing key must be pinned before apt trusts it (#28541) ---
# The three Docker bootstrap scripts used to curl the key straight into
# /etc/apt/keyrings and then install Docker Engine from that repo as root.
# Each script runs standalone (two are fetched with `curl | bash`), so the pin
# and fetch_verified are repeated in each: check that they agree, that the key
# only arrives through fetch_verified, and that fetch_verified fails closed.
DOCKER_KEY_URL="https://download.docker.com/linux/ubuntu/gpg"
docker_key_tmp="$(mktemp -d)"
mkdir -p "$docker_key_tmp/bin"
# Mock curl: writes $MOCK_BODY to the -o file, or fails when it is empty.
cat > "$docker_key_tmp/bin/curl" <<'EOF'
#!/usr/bin/env bash
[ -n "${MOCK_BODY:-}" ] || exit 22
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then printf '%s' "$MOCK_BODY" > "$2"; exit 0; fi
  shift
done
exit 2
EOF
chmod +x "$docker_key_tmp/bin/curl"
good_sha="$(printf 'good key' | sha256sum | awk '{print $1}')"

# run_fetch <function-source> <body> <dest>: runs a script's own
# fetch_verified against the mock curl, pinned to the digest of 'good key'.
run_fetch() {
  (
    eval "$1"
    export MOCK_BODY="$2" PATH="$docker_key_tmp/bin:$PATH"
    fetch_verified "$DOCKER_KEY_URL" "$good_sha" "$3"
  ) 2>/dev/null
}

docker_pin=""
for rel in bin/hive-setup.sh bin/hive-prereq-check.sh src/deploy/bootstrap-lxc.sh; do
  script="$REPO_ROOT/$rel"
  if [ ! -f "$script" ]; then
    fail "$rel exists" "file not found — guard cannot verify the Docker key pin"
    continue
  fi

  pin="$(sed -nE 's/^DOCKER_APT_KEY_SHA256="([0-9a-f]{64})"$/\1/p' "$script")"
  [ -n "$docker_pin" ] || docker_pin="$pin"
  if [ -n "$pin" ] && [ "$pin" = "$docker_pin" ]; then
    pass "$rel pins DOCKER_APT_KEY_SHA256 in lockstep"
  else
    fail "$rel pins DOCKER_APT_KEY_SHA256 in lockstep" \
         "got: '$pin', want: '${docker_pin:-a 64-hex-char digest}'"
  fi

  # Every non-comment use of the key URL must be a fetch_verified call.
  key_uses="$(grep -vE '^[[:space:]]*#' "$script" | grep -F "$DOCKER_KEY_URL" || true)"
  unverified="$(printf '%s\n' "$key_uses" \
    | grep -vE 'fetch_verified https://download\.docker\.com/linux/ubuntu/gpg "?[$][{]?DOCKER_APT_KEY_SHA256[}]?"? ' || true)"
  if [ -n "$key_uses" ] && [ -z "$unverified" ]; then
    pass "$rel fetches the Docker key only through fetch_verified"
  else
    fail "$rel fetches the Docker key only through fetch_verified" "found: '${unverified:-no fetch}'"
  fi

  fn="$(sed -n '/^fetch_verified() {/,/^}/p' "$script")"
  dest="$docker_key_tmp/$(basename "$rel")"
  if [ -n "$fn" ] && run_fetch "$fn" 'good key' "$dest.good" \
     && [ "$(cat "$dest.good")" = "good key" ]; then
    pass "$rel fetch_verified installs a key that matches the pin"
  else
    fail "$rel fetch_verified installs a key that matches the pin"
  fi
  if [ -n "$fn" ] \
     && ! run_fetch "$fn" 'evil key' "$dest.evil" && [ ! -e "$dest.evil" ] \
     && ! run_fetch "$fn" '' "$dest.down" && [ ! -e "$dest.down" ]; then
    pass "$rel fetch_verified refuses a mismatched or failed download"
  else
    fail "$rel fetch_verified refuses a mismatched or failed download"
  fi
done

# Sweep every Dockerfile for fresh npm resolution, including tools outside
# the named cline, pi and proxy checks above.
if python3 "$V2_DIR/deploy/test_dockerfile_npm_pins.py" "$REPO_ROOT"; then
  pass "Dockerfile npm installs use reviewed lockfiles"
else
  fail "Dockerfile npm installs use reviewed lockfiles"
fi

echo
echo "=== $PASS passed, $FAIL failed ==="
[ "$FAIL" -eq 0 ] || exit 1
