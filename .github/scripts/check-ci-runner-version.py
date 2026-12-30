#!/usr/bin/env python3
"""Warn before GitHub deprecates the self-hosted runner version we pin (#27017).

Run daily by .github/workflows/ci-runner-version.yml. On 2026-12-25 GitHub
began rejecting actions/runner v2.337.0, the version baked into
ghcr.io/hivecommons/hive-ci-runner. The runner scale set controller marked
every runner set Outdated and tore it down, and no self-hosted job started for
about three hours. Three newer releases had been out for weeks; nothing here
compared the pin with upstream.

What this does:
  1. reads the runner version pinned in the checked-in files under
     src/deploy/ci-runners/ (every `image: .../hive-ci-runner:vX.Y.Z-...` line
     in the YAML there, and the Dockerfile's `ARG RUNNER_BASE_IMAGE` default).
     When they disagree the OLDEST one is the pin: it is the one that breaks;
  2. lists the actions/runner releases (public API, the job's own token) and
     keeps the published, non-prerelease ones;
  3. alerts when the pin is behind by more than the threshold:
       - more than CI_RUNNER_MAX_MINOR_LAG minor versions behind the newest
         release (default 1), or a major version behind, or
       - a newer release has been out for more than
         CI_RUNNER_MAX_BEHIND_DAYS days (default 21). GitHub gives runners
         about 30 days to move after a release, so 21 leaves time to act;
  4. opens ONE issue (found by its exact title, opened by the workflow's own
     token) with the upgrade steps, edits it in place on later runs, and
     closes it once the pin is inside the threshold again.

A failed lookup changes nothing: the script exits non-zero and the issue is
left as it was, so an API outage can neither open nor close the alert.

    python3 .github/scripts/check-ci-runner-version.py [--dry-run] [--root DIR]

Env: GITHUB_REPOSITORY, GH_TOKEN (for `gh api`), DEFAULT_BRANCH (optional, for
the dispatch command in the issue), CI_RUNNER_MAX_MINOR_LAG,
CI_RUNNER_MAX_BEHIND_DAYS, CI_RUNNER_ALERT_LABELS (comma-separated).
"""

import argparse
import datetime
import json
import os
import pathlib
import re
import subprocess
import sys
import urllib.parse

# Defaults; each can be overridden by the env var named beside it.
DEFAULT_MAX_MINOR_LAG = 1  # CI_RUNNER_MAX_MINOR_LAG
DEFAULT_MAX_BEHIND_DAYS = 21  # CI_RUNNER_MAX_BEHIND_DAYS
DEFAULT_ALERT_LABELS = "ci,needs-human"  # CI_RUNNER_ALERT_LABELS

UPSTREAM_REPO = "actions/runner"
RELEASES_PER_PAGE = 100
ISSUES_PER_PAGE = 100
MAX_ISSUE_PAGES = 5
SECONDS_PER_DAY = 86400

TRACKING_TITLE = "CI runner image pins an actions/runner version that is falling behind"
# The issue is opened with the workflow's GITHUB_TOKEN; only issues by this
# author are candidates, so an issue a person files under the same title is
# never edited or closed by this script.
TRACKING_ISSUE_CREATOR = "github-actions[bot]"

RUNNER_DIR = pathlib.PurePosixPath("src/deploy/ci-runners")
DOCKERFILE = RUNNER_DIR / "Dockerfile"
RUNBOOK = RUNNER_DIR / "README.md"
RUNBOOK_SECTION = "CI queue grows and no self-hosted job starts"
IMAGE_WORKFLOW = "ci-runner-image.yml"

# The helm releases that run the image. KEEP IN SYNC with the runbook in
# src/deploy/ci-runners/README.md (the test suite enforces it).
RUNNER_RELEASES = (
    "hive-runners-lke",
    "hive-runners-lke-canary",
    "hive-runners-oke",
    "testbed-runners-oke",
)
RUNNER_CHART = "oci://ghcr.io/actions/actions-runner-controller-charts/gha-runner-scale-set"

# An uncommented `image:` line naming the runner image at a versioned tag.
_IMAGE_LINE = re.compile(
    r"^\s*(?:-\s*)?image:\s*[\"']?(?P<image>\S*/hive-ci-runner):(?P<tag>v(?P<version>\d+\.\d+\.\d+)[^\s\"']*)"
)
_BASE_ARG = re.compile(
    r"^ARG RUNNER_BASE_IMAGE=(?P<image>\S+):(?P<tag>v(?P<version>\d+\.\d+\.\d+)\S*)\s*$"
)
_RELEASE_TAG = re.compile(r"^v(\d+)\.(\d+)\.(\d+)$")


class GuardError(RuntimeError):
    """The pin or the upstream releases could not be read; change nothing."""


def parse_version(text):
    """'2.339.1' or 'v2.339.1' -> (2, 339, 1)."""
    match = re.fullmatch(r"v?(\d+)\.(\d+)\.(\d+)", text.strip())
    if not match:
        raise GuardError("not a runner version: %r" % text)
    return tuple(int(part) for part in match.groups())


def format_version(version):
    return "%d.%d.%d" % version


class Pin:
    """One place a runner version is written down."""

    def __init__(self, path, version, image, tag):
        self.path = path
        self.version = version
        self.image = image
        self.tag = tag


def read_pins(root):
    """Every checked-in runner version under src/deploy/ci-runners/."""
    root = pathlib.Path(root)
    pins = []
    base = root / RUNNER_DIR
    for path in sorted(base.rglob("*.yaml")) + sorted(base.rglob("*.yml")):
        rel = path.relative_to(root).as_posix()
        for line in path.read_text(encoding="utf-8").splitlines():
            match = _IMAGE_LINE.match(line)
            if match:
                pins.append(Pin(rel, parse_version(match["version"]), match["image"], match["tag"]))
    dockerfile = root / DOCKERFILE
    if dockerfile.is_file():
        for line in dockerfile.read_text(encoding="utf-8").splitlines():
            match = _BASE_ARG.match(line)
            if match:
                pins.append(Pin(DOCKERFILE.as_posix(), parse_version(match["version"]),
                                match["image"], match["tag"]))
    if not pins:
        raise GuardError(
            "no runner version found under %s: the guard would be checking nothing" % RUNNER_DIR)
    return pins


def stable_releases(releases):
    """[(version, published datetime)] for published, non-prerelease releases."""
    out = []
    for release in releases or []:
        if release.get("draft") or release.get("prerelease"):
            continue
        match = _RELEASE_TAG.match(release.get("tag_name") or "")
        published = release.get("published_at")
        if not match or not published:
            continue
        when = datetime.datetime.fromisoformat(published.replace("Z", "+00:00"))
        out.append((tuple(int(part) for part in match.groups()), when))
    if not out:
        raise GuardError("no published %s release found" % UPSTREAM_REPO)
    return sorted(out)


class Verdict:
    """How far behind the pin is, and whether that is past the threshold."""

    def __init__(self, pinned, latest, minor_lag, behind_days, reasons):
        self.pinned = pinned
        self.latest = latest
        self.minor_lag = minor_lag
        self.behind_days = behind_days
        self.reasons = reasons

    @property
    def behind(self):
        return self.latest > self.pinned

    @property
    def alert(self):
        return bool(self.reasons)


def decide(pinned, releases, now, max_minor_lag, max_behind_days):
    """Pure decision. releases is stable_releases() output; now is aware UTC."""
    latest = releases[-1][0]
    newer = [(version, when) for version, when in releases if version > pinned]
    if not newer:
        return Verdict(pinned, latest, 0, 0, [])
    behind_since = min(when for _, when in newer)
    behind_days = max(0, int((now - behind_since).total_seconds() // SECONDS_PER_DAY))
    reasons = []
    minor_lag = latest[1] - pinned[1] if latest[0] == pinned[0] else None
    if minor_lag is None:
        reasons.append("the newest release is a different major version (%s)" % format_version(latest))
    elif minor_lag > max_minor_lag:
        reasons.append("%d minor versions behind the newest release (limit %d)"
                       % (minor_lag, max_minor_lag))
    if behind_days > max_behind_days:
        reasons.append("a newer release has been out for %d days (limit %d)"
                       % (behind_days, max_behind_days))
    return Verdict(pinned, latest, minor_lag, behind_days, reasons)


def _retag(tag, old, new):
    return tag.replace("v" + format_version(old), "v" + format_version(new), 1)


def _strip_digest(tag):
    """Drop a `@sha256:` suffix: a digest belongs to one tag only, so it never
    survives a version bump (#28477)."""
    return tag.split("@", 1)[0]


def render_body(verdict, pins, repo, default_branch, run_url=""):
    """The issue text: what is behind, why it matters, and the exact steps."""
    oldest = [pin for pin in pins if pin.version == verdict.pinned]
    runner_pin = next((pin for pin in oldest if pin.path != DOCKERFILE.as_posix()), None)
    base_pin = next((pin for pin in pins if pin.path == DOCKERFILE.as_posix()), None)
    pinned, latest = format_version(verdict.pinned), format_version(verdict.latest)

    base_image = "summerwind/actions-runner:v%s-ubuntu-24.04" % latest
    base_digest_pinned = False
    if base_pin:
        base_digest_pinned = "@" in base_pin.tag
        # Retag the digest-free tag: the checked-in digest belongs to the OLD
        # base tag and never matches the new one. The steps below tell the
        # operator to resolve and pin the NEW tag's digest instead.
        base_image = "%s:%s" % (base_pin.image,
                                _retag(_strip_digest(base_pin.tag), base_pin.version, verdict.latest))
    base_tag = base_image.rsplit(":", 1)[1]
    image = runner_pin.image if runner_pin else "ghcr.io/%s/hive-ci-runner" % repo.split("/")[0]
    suffix = "toolchain-bake-1"
    if runner_pin and base_pin:
        base_tag_plain = _strip_digest(base_pin.tag)
        if runner_pin.tag.startswith(base_tag_plain + "-"):
            suffix = runner_pin.tag[len(base_tag_plain) + 1:]
    new_ref = "%s:%s-%s" % (image, base_tag, suffix)
    ref_flag = " --ref %s" % default_branch if default_branch else ""

    lines = [
        "The self-hosted CI runner image pins actions/runner **v%s**. The newest release is **v%s**."
        % (pinned, latest),
        "",
        "Why this is open:",
        "",
    ]
    lines += ["- %s" % reason for reason in verdict.reasons]
    lines += [
        "",
        "GitHub rejects runner versions it has deprecated. When that happens the runner scale set",
        "controller marks every runner set `Outdated`, removes the listener and the runners, and stays",
        "down until the runner set spec changes: the queue grows and no self-hosted job starts.",
        "That took CI down for about three hours on 2026-12-25 (#27017). Upgrade before it recurs.",
        "",
        "## Where the version is pinned",
        "",
        "| File | Runner version |",
        "| --- | --- |",
    ]
    seen = set()
    for pin in pins:
        key = (pin.path, pin.version)
        if key not in seen:
            seen.add(key)
            lines.append("| `%s` | v%s |" % (pin.path, format_version(pin.version)))
    lines += [
        "",
        "## Steps",
        "",
        "1. Check that the base image for the new runner version exists (it is published shortly",
        "   after the runner release):",
        "",
        "   ```console",
        "   docker manifest inspect %s" % base_image,
        "   ```",
        "",
    ]
    if base_digest_pinned:
        lines += [
            "   The current pin carries a `sha256:` digest suffix (#28477). A digest belongs to",
            "   one tag only: resolve the NEW tag's digest with `docker buildx imagetools",
            "   inspect <tag> --format '{{.Manifest.Digest}}'` (plain `docker manifest inspect`",
            "   does not print it) and append it to the base image in the dispatch below and in",
            "   every checked-in pin in step 5 — update the tag and the digest together.",
            "",
        ]
    lines += [
        "2. Build and push the runner image by dispatching `%s` with the new base. The workflow"
        % IMAGE_WORKFLOW,
        "   refuses to overwrite an existing tag, so bump `tag_suffix` if the tag is taken:",
        "",
        "   ```console",
        "   gh workflow run %s --repo %s%s \\" % (IMAGE_WORKFLOW, repo, ref_flag),
        "     -f runner_base_image=%s \\" % base_image,
        "     -f tag_suffix=%s" % suffix,
        "   ```",
        "",
        "3. Confirm the tag on GHCR (the job summary prints the tag and its digest):",
        "",
        "   ```console",
        "   docker manifest inspect %s" % new_ref,
        "   ```",
        "",
        "4. On the runner cluster, upgrade each runner set release to the new tag. `helm list -A` shows",
        "   each release's namespace and chart version; do the canary and testbed releases first and",
        "   confirm a job runs on them before the production ones:",
        "",
    ]
    lines += ["   - `%s`" % release for release in RUNNER_RELEASES]
    lines += [
        "",
        "   ```console",
        "   helm get values <release> -n <namespace> -o yaml > <release>-values.yaml",
        "   # set every `image: %s:...` line in that file to the new tag" % image,
        "   helm upgrade <release> -n <namespace> \\",
        "     %s --version <chart version> \\" % RUNNER_CHART,
        "     -f <release>-values.yaml",
        "   ```",
        "",
        "5. Update the checked-in pins in one pull request: every file in the table above, plus the",
        "   `runner_base_image` default in `.github/workflows/%s` and the examples in" % IMAGE_WORKFLOW,
        "   `%s`. Applying stale checked-in values would put the runners back on the old version."
        % RUNBOOK,
        "",
        "Runbook: `%s`, section \"%s\"." % (RUNBOOK, RUNBOOK_SECTION),
        "",
        "This issue is edited in place by each daily run and closed automatically once the checked-in",
        "pin is inside the threshold again.",
    ]
    if run_url:
        lines += ["", "_Updated by %s._" % run_url]
    return "\n".join(lines) + "\n"


class Plan:
    """What to do with the tracking issue today."""

    NOOP = "noop"
    OPEN = "open"
    UPDATE = "update"
    CLOSE = "close"

    def __init__(self, action, reason, number=None, body=None, comment=None):
        self.action = action
        self.reason = reason
        self.number = number
        self.body = body
        self.comment = comment


def plan_tracking(verdict, existing, body):
    """Pure decision: open / update / close the ONE tracking issue, or nothing.

    existing is the open tracking issue (dict with "number") or None.
    """
    if verdict.alert:
        if existing:
            return Plan(Plan.UPDATE, "pin still behind", number=existing["number"], body=body)
        return Plan(Plan.OPEN, "pin fell behind the threshold", body=body)
    if existing:
        comment = (
            "The checked-in runner version is v%s and the newest actions/runner release is v%s:"
            " inside the threshold again. Closing."
            % (format_version(verdict.pinned), format_version(verdict.latest))
        )
        return Plan(Plan.CLOSE, "pin is current", number=existing["number"], comment=comment)
    return Plan(Plan.NOOP, "pin is inside the threshold and no tracking issue is open")


class GhApi:
    """Thin `gh api` wrapper. Paths are relative to https://api.github.com/."""

    def __init__(self, runner=subprocess.run):
        self._runner = runner

    def _call(self, args, body=None):
        cmd = ["gh", "api"] + args
        kwargs = {"capture_output": True}
        if body is not None:
            cmd += ["--input", "-"]
            kwargs["input"] = json.dumps(body).encode()
        proc = self._runner(cmd, **kwargs)
        if proc.returncode != 0:
            err = proc.stderr.decode(errors="replace").strip() if proc.stderr else ""
            raise GuardError("gh api %s failed: %s" % (" ".join(args), err))
        return json.loads(proc.stdout.decode() or "null")

    def get(self, path, params=None):
        if params:
            path = path + "?" + urllib.parse.urlencode(params)
        return self._call([path])

    def post(self, path, body):
        return self._call(["-X", "POST", path], body)

    def patch(self, path, body):
        return self._call(["-X", "PATCH", path], body)


def find_tracking_issue(api, repo):
    """The open tracking issue (lowest number if somehow several), or None."""
    found = []
    for page in range(1, MAX_ISSUE_PAGES + 1):
        batch = api.get(
            "repos/%s/issues" % repo,
            {"state": "open", "creator": TRACKING_ISSUE_CREATOR,
             "per_page": ISSUES_PER_PAGE, "page": page},
        ) or []
        for issue in batch:
            if "pull_request" in issue:
                continue
            if issue.get("title") == TRACKING_TITLE:
                found.append(issue)
        if len(batch) < ISSUES_PER_PAGE:
            break
    return min(found, key=lambda issue: issue["number"]) if found else None


def apply_plan(api, repo, plan, labels):
    if plan.action == Plan.OPEN:
        body = {"title": TRACKING_TITLE, "body": plan.body}
        if labels:
            body["labels"] = labels
        created = api.post("repos/%s/issues" % repo, body)
        return created.get("number") if created else None
    if plan.action == Plan.UPDATE:
        api.patch("repos/%s/issues/%d" % (repo, plan.number), {"body": plan.body})
        return plan.number
    if plan.action == Plan.CLOSE:
        api.post("repos/%s/issues/%d/comments" % (repo, plan.number), {"body": plan.comment})
        api.patch("repos/%s/issues/%d" % (repo, plan.number),
                  {"state": "closed", "state_reason": "completed"})
        return plan.number
    return None


def _env_int(name, default):
    raw = (os.environ.get(name) or "").strip()
    if not raw:
        return default
    try:
        value = int(raw)
    except ValueError:
        raise GuardError("%s must be a whole number, got %r" % (name, raw)) from None
    if value < 0:
        raise GuardError("%s must not be negative, got %r" % (name, raw))
    return value


def _env_list(name, default):
    raw = os.environ.get(name)
    if raw is None or not raw.strip():
        raw = default
    return [item.strip() for item in raw.split(",") if item.strip()]


def _run_url():
    server, repo, run_id = (os.environ.get(name, "") for name in
                            ("GITHUB_SERVER_URL", "GITHUB_REPOSITORY", "GITHUB_RUN_ID"))
    if server and repo and run_id:
        return "%s/%s/actions/runs/%s" % (server, repo, run_id)
    return ""


def main(argv=None, api=None, now=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n", 1)[0])
    parser.add_argument("--root", default=str(pathlib.Path(__file__).resolve().parents[2]),
                        help="repository checkout to read the pins from")
    parser.add_argument("--dry-run", action="store_true",
                        help="print the verdict and the issue text; do not touch any issue")
    args = parser.parse_args(argv)
    api = api or GhApi()
    now = now or datetime.datetime.now(datetime.timezone.utc)
    try:
        repo = os.environ.get("GITHUB_REPOSITORY") or ""
        if not repo:
            raise GuardError("GITHUB_REPOSITORY is not set")
        max_minor_lag = _env_int("CI_RUNNER_MAX_MINOR_LAG", DEFAULT_MAX_MINOR_LAG)
        max_behind_days = _env_int("CI_RUNNER_MAX_BEHIND_DAYS", DEFAULT_MAX_BEHIND_DAYS)
        labels = _env_list("CI_RUNNER_ALERT_LABELS", DEFAULT_ALERT_LABELS)

        pins = read_pins(args.root)
        pinned = min(pin.version for pin in pins)
        releases = stable_releases(
            api.get("repos/%s/releases" % UPSTREAM_REPO, {"per_page": RELEASES_PER_PAGE}))
        verdict = decide(pinned, releases, now, max_minor_lag, max_behind_days)
        body = render_body(verdict, pins, repo, os.environ.get("DEFAULT_BRANCH", ""), _run_url())

        print("pinned v%s, newest release v%s, behind for %d day(s): %s" % (
            format_version(verdict.pinned), format_version(verdict.latest), verdict.behind_days,
            "; ".join(verdict.reasons) if verdict.alert else "inside the threshold"))
        if args.dry_run:
            if verdict.alert:
                print("\n--- issue text (dry run, nothing posted) ---\n" + body)
            return 0
        plan = plan_tracking(verdict, find_tracking_issue(api, repo), body)
        number = apply_plan(api, repo, plan, labels)
        print("tracking issue: %s (%s)%s" % (plan.action, plan.reason,
                                             " #%d" % number if number else ""))
        return 0
    except GuardError as err:
        print("::error::%s" % err, file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
