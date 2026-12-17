#!/usr/bin/env bash
# Set the share of CI runs that go to OKE (0 to 100, multiples of 10).
#   set-share.sh 50     half and half
#   set-share.sh 0      everything on LKE (OKE kill switch)
#   set-share.sh 100    everything on OKE (LKE kill switch)
# Needs a token that can write repo variables; run with `unset GITHUB_TOKEN &&`.
set -euo pipefail

share="${1:?usage: set-share.sh <0-100, multiples of 10>}"
repo="${HIVE_REPO:-hivecommons/hive}"

case "$share" in
  0|10|20|30|40|50|60|70|80|90|100) ;;
  *) echo "share must be 0..100 in steps of 10" >&2; exit 2 ;;
esac

gh variable set HIVE_RUNNER_LABELS_OKE --repo "$repo" --body '["hive-runners-oke"]'
gh variable set HIVE_RUNNER_OKE_SHARE --repo "$repo" --body "$share"
echo "OKE share set to ${share}% on ${repo}; new runs pick it up immediately."
