#!/usr/bin/env bash
# Clanker autoscaler rules (#26122): single owner per Deployment, board-relative
# lane sanity bound, hold on a bad read, bounded scale-up steps, utilisation
# gate, shipped defaults, and "every decision line names its input".
#
# The autoscaler (src/deploy/clanker-autoscaler/autoscaler.py) only ever ran as
# a ConfigMap on a cluster, so none of its rules had a test. This runs the
# script's unit tests against fakes of the hive and the Kubernetes API: no
# cluster, no network, stdlib plus PyYAML.
#
# Run: bash src/deploy/test_clanker_autoscaler.sh
# Exit codes: 0 all pass, 1 a rule regressed.

set -euo pipefail

DEPLOY_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

python3 -m py_compile "$DEPLOY_DIR/clanker-autoscaler/autoscaler.py"
python3 "$DEPLOY_DIR/test_clanker_autoscaler.py" "$@"
