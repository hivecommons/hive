#!/usr/bin/env bash
# Self-tests for check-squash-signoff-attribution.sh (#6798).
#
# Builds a throwaway repository containing the exact shapes that matter:
# a human commit signed off by that human, a human commit signed off by a bot,
# and a bot commit signed off by that bot. The third is the subtle one - it is
# internally consistent and every existing check passes it, yet squashing it
# under a human pull request is what produced d8f376e8.

set -u -o pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
CHECKER="$HERE/check-squash-signoff-attribution.sh"
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

fail=0
pass() { echo "  ok: $1"; }
bad() { echo "  FAIL: $1"; fail=1; }

repo="$TMP/repo"
mkdir -p "$repo"
cd "$repo" || exit 1
git init -q -b main .
git config user.name "Base"
git config user.email "base@example.com"
git config commit.gpgsign false

echo base > base.txt
git add base.txt
git commit -q -m "base" -m "Signed-off-by: Base <base@example.com>"
base_sha=$(git rev-parse HEAD)

# A human contributor signing off as themselves, crediting an agent the
# correct way. This must stay green or the check is unusable.
git checkout -q -b good "$base_sha"
echo a > a.txt
git add a.txt
git commit -q -m "human change" \
  -m "Signed-off-by: Real Human <human@example.com>" \
  -m "Co-authored-by: Copilot <223556219+Copilot@users.noreply.github.com>"

# The #6798 shape: the trailer certifies origin as a bot.
git checkout -q -b botsignoff "$base_sha"
echo b > b.txt
git add b.txt
git commit -q -m "agent change" \
  -m "Signed-off-by: Copilot <223556219+Copilot@users.noreply.github.com>"

# The same, but authored by the bot too - consistent, bot-author-skipped by the
# post-merge monitor, and still a mismatch once squashed under a human PR.
git checkout -q -b botauthored "$base_sha"
echo c > c.txt
git add c.txt
GIT_AUTHOR_NAME=Copilot GIT_AUTHOR_EMAIL=223556219+Copilot@users.noreply.github.com \
  git commit -q -m "agent authored change" \
  -m "Signed-off-by: Copilot <223556219+Copilot@users.noreply.github.com>"

# The automated release commit (tagged-release.yml): authored and signed off
# by hive-release-bot, touching only CHANGELOG.md and changelog.d/, on a PR a
# human login opens with RELEASE_PR_TOKEN and merges with a merge commit.
git checkout -q -b releasecommit "$base_sha"
mkdir -p changelog.d
echo "- fragment" > changelog.d/added-1.md
git add changelog.d/added-1.md
git commit -q -m "fragment" -m "Signed-off-by: Base <base@example.com>"
release_base_sha=$(git rev-parse HEAD)
echo "## v9.9.9" > CHANGELOG.md
git rm -q changelog.d/added-1.md
git add CHANGELOG.md
GIT_AUTHOR_NAME=hive-release-bot GIT_AUTHOR_EMAIL=actions@github.com \
  git commit -q -m "🔖 release: v9.9.9" \
  -m "Signed-off-by: hive-release-bot <actions@github.com>"

# Same identity and sign-off, but the diff carries a code file: no longer the
# release shape, so the bot sign-off must still be rejected on a human PR.
git checkout -q -b releaseforged "$base_sha"
echo "## v9.9.9" > CHANGELOG.md
echo code > code.go
git add CHANGELOG.md code.go
GIT_AUTHOR_NAME=hive-release-bot GIT_AUTHOR_EMAIL=actions@github.com \
  git commit -q -m "🔖 release: v9.9.9" \
  -m "Signed-off-by: hive-release-bot <actions@github.com>"

run() { # run <head> <pr-author>
  set +e
  output=$(bash "$CHECKER" "$base_sha" "$1" "$2" 2>&1)
  rc=$?
  set -e
}

run good alice
if [ "$rc" -eq 0 ]; then
  pass "a human sign-off with a Co-authored-by agent trailer passes"
else
  bad "legitimate human commit rejected (rc=${rc})"
  echo "$output" | sed 's/^/      | /'
fi

run botsignoff alice
if [ "$rc" -eq 1 ] && printf '%s\n' "$output" | grep -q 'bot-signoff'; then
  pass "a bot Signed-off-by on a human PR is rejected"
else
  bad "bot sign-off was not rejected (rc=${rc})"
  echo "$output" | sed 's/^/      | /'
fi

run botauthored alice
if [ "$rc" -eq 1 ]; then
  pass "a bot-authored, bot-signed commit is still rejected on a human PR"
else
  bad "the d8f376e8 shape was not caught (rc=${rc})"
  echo "$output" | sed 's/^/      | /'
fi

# A genuinely bot-authored PR squashes to a bot-authored commit, which the
# post-merge monitor skips - no mismatch is created, so do not block it.
run botauthored "dependabot[bot]"
if [ "$rc" -eq 0 ]; then
  pass "a bot-authored pull request is skipped"
else
  bad "bot-authored PR should be skipped (rc=${rc})"
  echo "$output" | sed 's/^/      | /'
fi

# The remediation has to be actionable, so the message must name it.
run botsignoff alice
if printf '%s\n' "$output" | grep -q 'commit --amend -s'; then
  pass "the failure explains how to fix it"
else
  bad "failure output does not give the remediation command"
  echo "$output" | sed 's/^/      | /'
fi

# The release commit's PR is opened by the RELEASE_PR_TOKEN owner (a human
# login) and merged with a merge commit, so no squash rewrite ever happens.
# Both with and without a login map: the exemption must not depend on the
# commits API answering (#10795: a rate-limited lookup made the verdict flap).
set +e
output=$(bash "$CHECKER" "$release_base_sha" releasecommit clubanderson 2>&1); rc=$?
set -e
if [ "$rc" -eq 0 ] && printf '%s\n' "$output" | grep -q 'release commit authored and signed by hive-release-bot'; then
  pass "the automated release commit is exempt on a human-opened release PR"
else
  bad "release commit was rejected (rc=${rc})"
  echo "$output" | sed 's/^/      | /'
fi
set +e
output=$(DCO_AUTHOR_LOGIN_MAP="$(git rev-parse releasecommit)=actions-user" \
  bash "$CHECKER" "$release_base_sha" releasecommit clubanderson 2>&1); rc=$?
set -e
if [ "$rc" -eq 0 ]; then
  pass "the release commit stays exempt when the API resolves its author to actions-user"
else
  bad "release commit rejected once author login resolved (rc=${rc})"
  echo "$output" | sed 's/^/      | /'
fi

# The exemption is bounded by the diff, not the identity: the same bot
# author and sign-off carrying a code file is still a mismatched squash.
run releaseforged clubanderson
if [ "$rc" -eq 1 ]; then
  pass "a release-bot-signed commit that touches code is still rejected"
else
  bad "release-bot identity exempted a commit with a code change (rc=${rc})"
  echo "$output" | sed 's/^/      | /'
fi

set +e
bash "$CHECKER" "$base_sha" nosuchref alice >/dev/null 2>&1
rc=$?
set -e
if [ "$rc" -eq 2 ]; then
  pass "an unresolvable ref is a config error rather than an empty pass"
else
  bad "bad ref should exit 2, got ${rc}"
fi

set +e
bash "$CHECKER" >/dev/null 2>&1
rc=$?
set -e
if [ "$rc" -eq 2 ]; then
  pass "missing arguments are a config error"
else
  bad "missing args should exit 2, got ${rc}"
fi

# The sync-pull-request shape (#6919). A release line (v5line) is topped up
# from the default branch (landed), which already carries a bot-signed commit.
# That commit is permanent history and passed this gate on its own PR, so the
# sync must not demand an amend that is no longer possible.
git checkout -q -b landed "$base_sha"
echo d > d.txt
git add d.txt
GIT_AUTHOR_NAME=Copilot GIT_AUTHOR_EMAIL=223556219+Copilot@users.noreply.github.com \
  git commit -q -m "agent change that already merged to the default branch" \
  -m "Signed-off-by: Copilot <223556219+Copilot@users.noreply.github.com>"
landed_sha=$(git rev-parse HEAD)

git checkout -q -b v5line "$base_sha"
echo e > e.txt
git add e.txt
git commit -q -m "release line change" \
  -m "Signed-off-by: Real Human <human@example.com>"
v5_sha=$(git rev-parse HEAD)

git checkout -q -b syncbranch "$v5_sha"
git merge -q --no-ff -m "sync: merge landed into v5line" "$landed_sha"

# Without the exclusion this is exactly the false positive: the carried commit
# is not reachable from the base, so it gets re-flagged.
set +e
output=$(bash "$CHECKER" "$v5_sha" syncbranch alice 2>&1)
rc=$?
set -e
if [ "$rc" -ne 0 ]; then
  pass "a carried commit is still flagged when no landed ref is configured"
else
  bad "expected the uncontrolled case to fail, so the fix is load-bearing"
fi

set +e
output=$(LANDED_REFS=landed bash "$CHECKER" "$v5_sha" syncbranch alice 2>&1)
rc=$?
set -e
if [ "$rc" -eq 0 ]; then
  pass "a sync pull request does not re-flag commits already on the default branch"
else
  bad "sync PR should pass once landed commits are excluded (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi
if printf '%s\n' "$output" | grep -q 'Skipped 1 commit'; then
  pass "the skip is reported rather than silent"
else
  bad "excluded commits must be reported for auditability"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

# The exclusion must not become a bypass: a commit original to the PR is still
# checked even when a landed ref is configured.
git checkout -q -b syncplusnew syncbranch
echo f > f.txt
git add f.txt
git commit -q -m "new bot-signed commit original to the PR" \
  -m "Signed-off-by: Copilot <223556219+Copilot@users.noreply.github.com>"
set +e
output=$(LANDED_REFS=landed bash "$CHECKER" "$v5_sha" syncplusnew alice 2>&1)
rc=$?
set -e
if [ "$rc" -ne 0 ] && printf '%s\n' "$output" | grep -q 'original to the PR'; then
  pass "excluding landed commits does not hide a new bot-signed commit"
else
  bad "a commit original to the PR must still fail (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

# An unresolvable landed ref must not silently disable the check.
set +e
output=$(LANDED_REFS=nosuchbranch bash "$CHECKER" "$base_sha" botsignoff alice 2>&1)
rc=$?
set -e
if [ "$rc" -ne 0 ]; then
  pass "an unresolvable landed ref leaves the check enforcing"
else
  bad "a bad LANDED_REFS value must not turn the gate off"
fi

# --- #6971: a Signed-off-by that names a DIFFERENT PERSON than the PR author -
#
# 01bd2469 landed on v5 as a human-authored commit (Andy Anderson
# <andy@clubanderson.com>) signed off as ANOTHER human's GitHub noreply
# (danathar@users.noreply.github.com). It is NOT a bot, so the old bot-only
# rule let it through; the squash then produced a permanent mismatched-signoff.
# Resolving the commit author's login (map here, GitHub API in CI) is what lets
# this gate reason about noreply addresses the way the post-merge monitor does.

run_map() { # run_map <head> <pr-author> <SHA=login map>
  set +e
  output=$(DCO_AUTHOR_LOGIN_MAP="$3" bash "$CHECKER" "$base_sha" "$1" "$2" 2>&1)
  rc=$?
  set -e
}

# The exact 01bd2469 shape: a different human's GitHub noreply.
git checkout -q -b foreignnoreply "$base_sha"
echo fn > fn.txt
git add fn.txt
GIT_AUTHOR_NAME='Andy Anderson' GIT_AUTHOR_EMAIL='andy@clubanderson.com' \
  git commit -q -m "human change signed off as a different human" \
  -m "Signed-off-by: Danathar <danathar@users.noreply.github.com>"
foreignnoreply_sha=$(git rev-parse HEAD)

run_map foreignnoreply clubanderson "${foreignnoreply_sha}=clubanderson"
if [ "$rc" -eq 1 ] && printf '%s\n' "$output" | grep -q "^FAIL ${foreignnoreply_sha} foreign-signoff"; then
  pass "a different human's GitHub noreply sign-off is rejected (the 01bd2469 case)"
else
  bad "different-human noreply sign-off was not rejected (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

# --- #21119: the lookup failing must not erase a provable mismatch --------
#
# The squash of #21104 landed author=clubanderson while its branch commit
# 3aa361df was authored and signed off as Karibhou's GitHub noreply. The gate
# above would have rejected it, but in CI the commits API answered nothing
# (tokenless, rate-limited) and the degraded path passed it. A noreply author
# address names its account structurally, so with the API unreachable the gate
# must still see the different person.
git checkout -q -b noreplyforeign "$base_sha"
echo nf > nf.txt
git add nf.txt
GIT_AUTHOR_NAME='Karibhou' GIT_AUTHOR_EMAIL='157208370+Karibhou@users.noreply.github.com' \
  git commit -q -m "contributor change on an owner-authored PR" \
  -m "Signed-off-by: Karibhou <157208370+Karibhou@users.noreply.github.com>"
noreplyforeign_sha=$(git rev-parse HEAD)

set +e
output=$(DCO_GITHUB_API_URL='http://127.0.0.1:1' bash "$CHECKER" "$base_sha" noreplyforeign clubanderson 2>&1)
rc=$?
set -e
if [ "$rc" -eq 1 ] && printf '%s\n' "$output" | grep -q "^FAIL ${noreplyforeign_sha} foreign-signoff"; then
  pass "a noreply author's foreign sign-off is caught even when the lookup API is down (the #21104 shape)"
else
  bad "an unreachable API silently passed a different person's noreply sign-off (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

# The same fallback must not block the legitimate case: the author's own
# noreply on their own PR, with the API down.
git checkout -q -b noreplyown "$base_sha"
echo no > no.txt
git add no.txt
GIT_AUTHOR_NAME='Alice' GIT_AUTHOR_EMAIL='12345+alice@users.noreply.github.com' \
  git commit -q -m "contributor change on their own PR" \
  -m "Signed-off-by: Alice <12345+alice@users.noreply.github.com>"
noreplyown_sha=$(git rev-parse HEAD)

set +e
output=$(DCO_GITHUB_API_URL='http://127.0.0.1:1' bash "$CHECKER" "$base_sha" noreplyown alice 2>&1)
rc=$?
set -e
if [ "$rc" -eq 0 ]; then
  pass "the author's own noreply still passes when the lookup API is down"
else
  bad "the fallback wrongly blocked an author's own noreply (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

# The same generalisation for a plain address, not just a noreply.
git checkout -q -b foreignplain "$base_sha"
echo fp > fp.txt
git add fp.txt
GIT_AUTHOR_NAME='Andy Anderson' GIT_AUTHOR_EMAIL='andy@clubanderson.com' \
  git commit -q -m "human change signed off as a different plain address" \
  -m "Signed-off-by: Someone Else <someone@example.com>"
foreignplain_sha=$(git rev-parse HEAD)

run_map foreignplain clubanderson "${foreignplain_sha}=clubanderson"
if [ "$rc" -eq 1 ] && printf '%s\n' "$output" | grep -q "^FAIL ${foreignplain_sha} foreign-signoff"; then
  pass "a different human's plain-email sign-off is rejected too"
else
  bad "different-human plain-email sign-off was not rejected (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

# The authoring account's OWN GitHub noreply must still pass — the case the
# post-merge monitor calls "noreply for the authoring account is accepted".
git checkout -q -b ownnoreply "$base_sha"
echo on > on.txt
git add on.txt
GIT_AUTHOR_NAME='Alice' GIT_AUTHOR_EMAIL='personal@example.com' \
  git commit -q -m "human change signed off as their own noreply" \
  -m "Signed-off-by: Alice <12345+alice@users.noreply.github.com>"
ownnoreply_sha=$(git rev-parse HEAD)

run_map ownnoreply alice "${ownnoreply_sha}=alice"
if [ "$rc" -eq 0 ]; then
  pass "the authoring account's own GitHub noreply sign-off is accepted"
else
  bad "the author's own noreply sign-off was wrongly rejected (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

# A Co-authored-by trailer must NEVER be read as a sign-off: the author's own
# Signed-off-by is present, and crediting an agent alongside it is correct.
git checkout -q -b coauthored-ok "$base_sha"
echo co > co.txt
git add co.txt
GIT_AUTHOR_NAME='Alice' GIT_AUTHOR_EMAIL='alice@example.com' \
  git commit -q -m "human change crediting an agent as co-author" \
  -m "Signed-off-by: Alice <alice@example.com>" \
  -m "Co-authored-by: Copilot <223556219+Copilot@users.noreply.github.com>"
coauthored_ok_sha=$(git rev-parse HEAD)

run_map coauthored-ok alice "${coauthored_ok_sha}=alice"
if [ "$rc" -eq 0 ]; then
  pass "a Co-authored-by agent trailer is not misread as a bot sign-off"
else
  bad "self-signed commit with a Co-authored-by agent was rejected (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

# A commit whose ONLY agent trailer is Co-authored-by, with no Signed-off-by at
# all, must pass this gate (missing sign-off is the DCO app's job). If the
# scanner ever misread Co-authored-by as a sign-off, the bot would be treated
# as the signer and this would fail — so this is the load-bearing guard.
git checkout -q -b coauthor-only "$base_sha"
echo cono > cono.txt
git add cono.txt
GIT_AUTHOR_NAME='Alice' GIT_AUTHOR_EMAIL='alice@example.com' \
  git commit -q -m "human change with only a Co-authored-by agent trailer" \
  -m "Co-authored-by: Copilot <223556219+Copilot@users.noreply.github.com>"
coauthor_only_sha=$(git rev-parse HEAD)

run_map coauthor-only alice "${coauthor_only_sha}=alice"
if [ "$rc" -eq 0 ]; then
  pass "a lone Co-authored-by trailer is never read as a sign-off"
else
  bad "a Co-authored-by-only commit was flagged as a bot sign-off (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

# Genuine co-signing: the author's own sign-off plus a second person's. The
# author's certification is present, so the commit passes.
git checkout -q -b cosigned "$base_sha"
echo cs > cs.txt
git add cs.txt
GIT_AUTHOR_NAME='Alice' GIT_AUTHOR_EMAIL='alice@example.com' \
  git commit -q -m "human change co-signed by a collaborator" \
  -m "Signed-off-by: Alice <alice@example.com>" \
  -m "Signed-off-by: Bob <bob@example.com>"
cosigned_sha=$(git rev-parse HEAD)

run_map cosigned alice "${cosigned_sha}=alice"
if [ "$rc" -eq 0 ]; then
  pass "a second co-signer does not break a commit that carries the author's own sign-off"
else
  bad "co-signed commit with the author's own sign-off was rejected (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

# --- #11412: the cli-pin-bump shape ----------------------------------------
#
# cli-pin-bump.yml committed as hive-release[bot] <hive-release@hive.kubestellar.io>
# with `git commit -s`, then opened the PR with TOPUP_PUSH_TOKEN — a human's
# PAT. The squashes of #11407 (a0de3f92) and #11408 (c6c78c3a) landed as
# author=Andy Anderson, signed-off-by=hive-release@hive.kubestellar.io. That
# address is not a GitHub account, so the commits API gives no author login
# and there is no map entry here: this exercises the degraded path, which used
# to pass it because the address was not recognised as a bot.
git checkout -q -b pinbump "$base_sha"
echo pb > pb.txt
git add pb.txt
GIT_AUTHOR_NAME='hive-release[bot]' GIT_AUTHOR_EMAIL='hive-release@hive.kubestellar.io' \
  git commit -q -m "🌱 images: bump goose 1.53.0 -> 1.54.0" \
  -m "Signed-off-by: hive-release[bot] <hive-release@hive.kubestellar.io>"
pinbump_sha=$(git rev-parse HEAD)

run pinbump clubanderson
if [ "$rc" -eq 1 ] && printf '%s\n' "$output" | grep -q "^FAIL ${pinbump_sha} bot-signoff"; then
  pass "a hive-release[bot] self-signed commit on a human PR is rejected (the #11407 case)"
else
  bad "the #11407 pin-bump shape was not caught (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

# An unfamiliar bot address is still caught by its [bot] author name when the
# bot signs off as itself.
git checkout -q -b otherbot "$base_sha"
echo ob > ob.txt
git add ob.txt
GIT_AUTHOR_NAME='some-app[bot]' GIT_AUTHOR_EMAIL='bot@automation.example.com' \
  git commit -q -m "change from an unfamiliar bot" \
  -m "Signed-off-by: some-app[bot] <bot@automation.example.com>"
otherbot_sha=$(git rev-parse HEAD)

run otherbot clubanderson
if [ "$rc" -eq 1 ] && printf '%s\n' "$output" | grep -q "^FAIL ${otherbot_sha} bot-signoff"; then
  pass "a [bot]-named author signing off as itself is rejected on a human PR"
else
  bad "a [bot]-named self-sign-off was not caught (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

# The fix cli-pin-bump.yml now applies (the d00254b shape): keep the bot's
# sign-off and add one naming the PAT owner, i.e. the PR author. The squash
# will be attributed to that person and their noreply certifies it, so this
# must pass even without an author login.
git checkout -q -b pinbumpfixed "$base_sha"
echo pf > pf.txt
git add pf.txt
GIT_AUTHOR_NAME='hive-release[bot]' GIT_AUTHOR_EMAIL='hive-release@hive.kubestellar.io' \
  git commit -q -m "🌱 images: bump claude 2.1.295 -> 2.1.296" \
  -m "Signed-off-by: hive-release[bot] <hive-release@hive.kubestellar.io>
Signed-off-by: clubanderson <407614+clubanderson@users.noreply.github.com>"

run pinbumpfixed clubanderson
if [ "$rc" -eq 0 ]; then
  pass "a pin bump that also signs off as the PAT owner passes on that owner's PR"
else
  bad "the fixed pin-bump shape was rejected (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

# --- merge-method/merge: the hive's merge-commit election -------------------
#
# A role/trusted PR the hive adopted in place: the contributor's commit signed
# off as the contributor, plus the hive's fix commit authored AND signed off as
# the App. The hive labels it merge-method/merge and merges with a merge
# commit, so the App's self-signed commit lands as it is. The workflow passes
# PR_MERGE_METHOD=merge for that label.
git checkout -q -b mixedauthorship "$base_sha"
echo m1 > m1.txt
git add m1.txt
GIT_AUTHOR_NAME='Real Human' GIT_AUTHOR_EMAIL='human@example.com' \
  git commit -q -m "contributor change" -m "Signed-off-by: Real Human <human@example.com>"
mixed_human_sha=$(git rev-parse HEAD)
echo m2 > m2.txt
git add m2.txt
GIT_AUTHOR_NAME='hivecommons-hive[bot]' GIT_AUTHOR_EMAIL='123+hivecommons-hive[bot]@users.noreply.github.com' \
  git commit -q -m "test: cover the fix" \
  -m "Signed-off-by: hivecommons-hive[bot] <123+hivecommons-hive[bot]@users.noreply.github.com>"
mixed_bot_sha=$(git rev-parse HEAD)
mixed_map="${mixed_human_sha}=alice,${mixed_bot_sha}=hivecommons-hive[bot]"

set +e
output=$(DCO_AUTHOR_LOGIN_MAP="$mixed_map" bash "$CHECKER" "$base_sha" mixedauthorship alice 2>&1)
rc=$?
set -e
if [ "$rc" -eq 1 ] && printf '%s\n' "$output" | grep -q "^FAIL ${mixed_bot_sha} bot-signoff"; then
  pass "without the label a self-signed App commit on a human PR is rejected"
else
  bad "the unlabelled mixed-authorship head was not caught (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

set +e
output=$(DCO_AUTHOR_LOGIN_MAP="$mixed_map" PR_MERGE_METHOD=merge bash "$CHECKER" "$base_sha" mixedauthorship alice 2>&1)
rc=$?
set -e
if [ "$rc" -eq 0 ] && printf '%s\n' "$output" | grep -q "^Skipping ${mixed_bot_sha}: bot-authored and self-signed"; then
  pass "with merge-method/merge a self-signed App commit beside the contributor's passes"
else
  bad "the labelled mixed-authorship head was rejected (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

# The label never excuses the #6798 shape itself: a HUMAN-authored commit
# signed off by a bot is a mismatch however the PR merges.
set +e
output=$(PR_MERGE_METHOD=merge bash "$CHECKER" "$base_sha" botsignoff alice 2>&1)
rc=$?
set -e
if [ "$rc" -eq 1 ]; then
  pass "merge-method/merge does not excuse a human commit signed off by a bot"
else
  bad "the label excused a bot sign-off on a human commit (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

# Nor a different person's sign-off on the contributor's commit.
set +e
output=$(PR_MERGE_METHOD=merge DCO_AUTHOR_LOGIN_MAP="${foreignnoreply_sha}=clubanderson" bash "$CHECKER" "$base_sha" foreignnoreply clubanderson 2>&1)
rc=$?
set -e
if [ "$rc" -eq 1 ]; then
  pass "merge-method/merge does not excuse a different person's sign-off"
else
  bad "the label excused a foreign human sign-off (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

# Any other method value keeps the squash rule.
set +e
output=$(DCO_AUTHOR_LOGIN_MAP="$mixed_map" PR_MERGE_METHOD=squash bash "$CHECKER" "$base_sha" mixedauthorship alice 2>&1)
rc=$?
set -e
if [ "$rc" -eq 1 ]; then
  pass "PR_MERGE_METHOD=squash keeps the squash rule"
else
  bad "a non-merge method value relaxed the gate (rc=${rc})"
  printf '%s\n' "$output" | sed 's/^/      | /'
fi

if [ "$fail" -ne 0 ]; then
  echo "test-check-squash-signoff-attribution FAILED"
  exit 1
fi

echo "test-check-squash-signoff-attribution OK"
