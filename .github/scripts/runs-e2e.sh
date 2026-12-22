#!/usr/bin/env bash
# Runs live acceptance lane (hivecommons/hive#26091): the layer-2 runs
# acceptance suite — src/test/runs_e2e_test.go and runs_e2e_v6_test.go — is
# the only check on the operator-visible runs surface end to end (/api/runs
# listing and detail, plan approval, dashboard-chat !runs approve, /api/status
# projection), and nothing in CI executed it: it only ran when a human with a
# live hive invoked `just runs-e2e` / `just runs-e2e-v6`.
#
# This lane boots a throwaway hive on the ephemeral runner (the #11870
# hive-chat-phone-sweep pattern) configured with the in-tree Spek fake and
# runs both acceptance tests against it, each against its own admitted run,
# matching the two separate Justfile invocations an operator makes.
#
# The throwaway hive needs no secrets and touches no live state:
#   - github.app_id is the placeholder dashboard-only boot (no GitHub
#     credentials, agents disabled), so the dashboard admits the loopback
#     caller as owner.
#   - runs.spektacular.binary points at a wrapper that execs the in-tree
#     fake (src/pkg/spektacular/testdata/spektacular-fake/spektacular) with
#     SPEK_FAKE_SCENARIO=final, so an authored document is final on the first
#     status poll — the deterministic transition the acceptance expects from
#     the fake fixture. The wrapper exists because the hub executor
#     allowlists the environment it launches the binary with, which would
#     otherwise strip the SPEK_FAKE_STATE every fake status call requires.
#   - the hub executor's backend CLI is a stand-in `claude` installed into
#     /usr/local/bin (the launch goes through a login shell whose PATH the
#     hive process cannot extend): it reads the stage prompt on stdin and
#     authors the spec/plan document the prompt asks for through the fake.
#   - the run repo (hive-runs-e2e/fixture) is a local git repository; a
#     url.insteadOf rewrite in ~/.gitconfig points the executor's
#     https://github.com/... clone at it, so the lane clones no network repo.
#   - the architect bead store is seeded under /data/beads so run plan
#     import has an epic store (bootStores picks it up as an orphan store;
#     no agent is enabled, so no store would exist otherwise).
#
# Needs go, git, curl and sudo (for /data and /usr/local/bin). Run by
# .github/workflows/runs-e2e.yml on GitHub-hosted runners only.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
SRC=$ROOT/src
OUT=${RUNS_E2E_OUT:-$ROOT/runs-e2e-out}
DIR=$(mktemp -d)
PORT=${RUNS_E2E_PORT:-3007}
URL=http://127.0.0.1:$PORT
ORG=hive-runs-e2e REPO=fixture
SPEK_FAKE=$SRC/pkg/spektacular/testdata/spektacular-fake/spektacular

mkdir -p "$OUT"

cleanup() {
	rc=$?
	if [ -f "$DIR/hive.pid" ]; then
		kill "$(cat "$DIR/hive.pid")" 2>/dev/null || true
	fi
	[ -f "$DIR/hive.log" ] && cp "$DIR/hive.log" "$OUT/hive.log" || true
	# The hub executor's stage logs (.hive/spek-stage-*.log) live in the run
	# worktrees under the executor workspace root; keep only those, not the
	# cloned repositories beside them.
	find /data/agents -type f -name 'spek-stage-*.log' -exec cp --parents {} "$OUT/" \; 2>/dev/null || true
	if [ "$rc" -ne 0 ] && [ -f "$OUT/hive.log" ]; then
		echo "--- hive log (last 200 lines)" >&2
		tail -n 200 "$OUT/hive.log" >&2 || true
	fi
}
trap cleanup EXIT

# The hive writes runtime state (run receipts, executor worktrees) under
# /data; give the runner user one.
if [ ! -w /data ]; then
	sudo -n mkdir -p /data
	sudo -n chown "$(id -u):$(id -g)" /data
fi
[ -w /data ] || { echo "::error::/data is not writable and sudo could not create it; this lane needs a GitHub-hosted runner"; exit 1; }

# The architect bead store: run plan import mints the run epic there, and
# planEpicStore prefers the architect's store. No agent is enabled on the
# throwaway hive, so seed the store as an orphan bootStores will load.
mkdir -p /data/beads/architect
printf '[]' >/data/beads/architect/beads.json

# The run repository: a local fixture the executor's clone is redirected to.
# The issue numbers never touch GitHub — admission is POST /api/runs/spec
# with an explicit target — so only the clone URL has to resolve.
git init -q "$DIR/fixture"
git -C "$DIR/fixture" config user.name runs-e2e
git -C "$DIR/fixture" config user.email runs-e2e@hive.invalid
git -C "$DIR/fixture" commit -q --allow-empty -m "runs e2e fixture"
git clone -q --bare "$DIR/fixture" "$DIR/fixture.git"
git config --global url."$DIR/fixture.git".insteadOf "https://github.com/$ORG/$REPO.git"

echo "building hive"
(cd "$SRC" && go build -o "$DIR/hive" ./cmd/hive)

# The in-tree Spek fake behind a wrapper that supplies its required
# environment: the hub executor allowlists the child env (PATH, locale,
# proxy), which strips SPEK_FAKE_STATE, so every status call the executor
# makes itself would fail without this. SPEK_FAKE_SCENARIO=final makes each
# authored document final on the first status poll.
cat >"$DIR/spektacular-fake" <<EOF
#!/bin/sh
export SPEK_FAKE_SCENARIO=final
export SPEK_FAKE_STATE="$DIR/spek-fake-state"
exec "$SPEK_FAKE" "\$@"
EOF
chmod 0755 "$DIR/spektacular-fake"
"$DIR/spektacular-fake" --version

# The hub executor's stage backend: a stand-in claude CLI. The executor
# launches the backend headless with the stage prompt on stdin in the run
# worktree; this script authors the document the prompt asks for through the
# Spek fake instead of running a real model.
cat >"$DIR/claude" <<EOF
#!/bin/sh
# Fake claude CLI for the runs e2e CI lane (hivecommons/hive#26091).
prompt="\$(cat)"
spek="$DIR/spektacular-fake"
case "\$prompt" in
*"authoring a Spektacular plan"*)
	# The plan must be keyed under the spec's ID-prefixed name (the prompt
	# says so; the fake's status resolves `plans/<spec-id>/plan.md`, while
	# its `plan new` would double-prefix a fresh timestamp) and carry Task:
	# headings, the only shape the fake's status report includes a task list
	# for — the list the runner imports as the run plan.
	spec_path=\$(ls .spektacular/specs/*.md 2>/dev/null | head -n1)
	case "\$spec_path" in
	*.md)
		spec_id=\${spec_path##*/}
		spec_id=\${spec_id%.md}
		;;
	*)
		echo "runs-e2e fake claude: no spec found in \$PWD" >&2
		exit 1
		;;
	esac
	plan_md=".spektacular/plans/\$spec_id/plan.md"
	mkdir -p ".spektacular/plans/\$spec_id"
	printf -- '---\ndocument_status: draft\n---\n\n# Plan\n\nTask: Add encoding helpers\nTask: Wire helpers into the parser\n' >"\$plan_md"
	;;
*"authoring a Spektacular spec"*)
	slug=\$(printf '%s\n' "\$prompt" | sed -n 's/.*spec new --data .{"name":"\([^"]*\)".*/\1/p' | head -n1)
	if [ -z "\$slug" ]; then
		echo "runs-e2e fake claude: no artifact slug in the stage prompt" >&2
		exit 1
	fi
	"\$spek" spec new --data "{\\"name\\":\"\$slug\"}" >/dev/null
	;;
*)
	echo "runs-e2e fake claude: unrecognized stage prompt" >&2
	exit 1
	;;
esac
exit 0
EOF
chmod 0755 "$DIR/claude"
sudo -n install -m 0755 "$DIR/claude" /usr/local/bin/claude

cat >"$DIR/hive.yaml" <<EOF
project:
  org: $ORG
  repos: [$REPO]
  primary_repo: $REPO
github:
  app_id: 999999999
agents:
  scanner:
    enabled: false
    backend: claude
    role: scanner
dashboard:
  port: $PORT
governor:
  # A fast eval cadence keeps the /api/status snapshot (the Runs card's
  # source) fresh within the one-SSE-tick window the v6 acceptance asserts;
  # with no GitHub credentials each cycle is a cheap no-op enumeration.
  eval_interval_s: 10
  eval_interval_webhook_s: 10
  work_source:
    run_stages: true
runs:
  # The v5 acceptance expects the spec checkpoint to release on its own
  # (spec -> plan advances without an approval); the plan checkpoint stays
  # blocking, which is the approval surface both acceptances exercise.
  checkpoints:
    spec: false
  spektacular:
    enabled: true
    binary: $DIR/spektacular-fake
    poll_interval_s: 2
    interview: auto
    hub_executor:
      backend: claude
      timeout_seconds: 120
EOF

echo "booting throwaway hive on $URL"
# Token-less on purpose: with a dashboard token set, GET / is the sign-in
# page; token-less, the dashboard admits the loopback caller as owner.
env -u HIVE_DASHBOARD_TOKEN -u DASHBOARD_AUTH_TOKEN HIVE_CONFIG="$DIR/hive.yaml" \
	nohup "$DIR/hive" --config "$DIR/hive.yaml" >"$DIR/hive.log" 2>&1 &
echo $! >"$DIR/hive.pid"

ready=false
for _ in $(seq 1 90); do
	code=$(curl -s -o /dev/null -w '%{http_code}' "$URL/api/version" || true)
	if [ "$code" = 200 ]; then
		ready=true
		break
	fi
	if ! kill -0 "$(cat "$DIR/hive.pid")" 2>/dev/null; then
		break
	fi
	sleep 2
done
if [ "$ready" != true ]; then
	echo "::error::throwaway hive did not answer on $URL/api/version within 3 minutes"
	exit 1
fi
echo "throwaway hive answering at $URL"

admit() { # number label
	curl -sS -f -X POST -H 'Content-Type: application/json' \
		-d "{\"target\":\"$ORG/$REPO#$1\",\"title\":\"runs e2e CI fixture: $2\"}" \
		"$URL/api/runs/spec" >/dev/null
	echo "admitted run $ORG/$REPO#$1 ($2)"
}

acceptance() { # name issue-number test-pattern
	admit "$2" "$1"
	echo "::group::go test $3"
	(cd "$SRC" && env -u HIVE_TOKEN HIVE_URL="$URL" HIVE_RUNS_E2E_KEY="$ORG/$REPO#$2" \
		HIVE_RUNS_E2E_TIMEOUT=10m \
		go test -tags integration ./test -run "$3" -count=1 -v -timeout 30m 2>&1 | tee "$OUT/$1.log")
	echo "::endgroup::"
}

# Each acceptance gets its own admitted run, the way an operator runs
# `just runs-e2e` and `just runs-e2e-v6` separately against a live hive.
acceptance v5 1 '^TestRunsE2EAcceptance$'
acceptance v6 2 '^TestRunsE2EV6Surfaces$'

echo "runs live acceptance passed"
