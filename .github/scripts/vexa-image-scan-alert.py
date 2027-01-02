#!/usr/bin/env python3
"""Keep one issue here while hivecommons/vexa's weekly image scan fails (#28567).

Run daily by .github/workflows/vexa-image-scan-alert.yml, which says why the
check lives in this repository. It reads vexa's public workflow runs and:

  - opens ONE issue (found by its exact title, opened by the workflow's own
    token) when the newest scheduled scan on main did not succeed;
  - edits that issue in place while the scan stays red;
  - closes it when the newest scheduled scan passed, or a later scan dispatched
    by hand on main did (a dispatch scans the same images as the schedule).

A failed lookup, no scheduled run at all, or a scan still running changes
nothing; the first two also fail the run.

    python3 .github/scripts/vexa-image-scan-alert.py [--dry-run]

Env: GITHUB_REPOSITORY, GH_TOKEN (for `gh api`).
"""

import argparse
import json
import os
import subprocess
import sys
import urllib.parse

SCAN_REPO = "hivecommons/vexa"
SCAN_WORKFLOW = "quorum-image-cve-scan.yml"
SCAN_BRANCH = "main"

TRACKING_TITLE = "vexa: the weekly container image scan is failing"
TRACKING_LABELS = ["ci", "ci-failure"]
# Only issues opened with the workflow's GITHUB_TOKEN are candidates, so an
# issue a person files under the same title is never edited or closed.
TRACKING_ISSUE_CREATOR = "github-actions[bot]"

PER_PAGE = 100
MAX_PAGES = 5


class AlertError(Exception):
    """The scan result could not be read; nothing may be opened or closed."""


class GhApi:
    """Thin `gh api` wrapper. Paths are relative to https://api.github.com/."""

    def _call(self, args, body=None):
        cmd = ["gh", "api"] + args
        kwargs = {"capture_output": True}
        if body is not None:
            cmd += ["--input", "-"]
            kwargs["input"] = json.dumps(body).encode()
        proc = subprocess.run(cmd, **kwargs)
        if proc.returncode != 0:
            err = proc.stderr.decode(errors="replace").strip()
            raise AlertError("gh api %s failed: %s" % (" ".join(args), err))
        return json.loads(proc.stdout.decode() or "null")

    def get(self, path, params):
        return self._call([path + "?" + urllib.parse.urlencode(params)])

    def post(self, path, body):
        return self._call(["-X", "POST", path], body)

    def patch(self, path, body):
        return self._call(["-X", "PATCH", path], body)


def scan_runs(api, event):
    """Runs of the scan on main for one trigger, newest first."""
    path = "repos/%s/actions/workflows/%s/runs" % (SCAN_REPO, SCAN_WORKFLOW)
    page = api.get(path, {"branch": SCAN_BRANCH, "event": event, "per_page": 20}) or {}
    return sorted(page.get("workflow_runs") or [], key=lambda run: run["created_at"], reverse=True)


def deciding_run(scheduled, dispatched):
    """The run that says whether the scan is red, or None while one is running.

    That is the newest scheduled run, unless it did not succeed and a scan
    dispatched after it did.
    """
    if not scheduled:
        raise AlertError("%s has no scheduled run of %s on %s"
                         % (SCAN_REPO, SCAN_WORKFLOW, SCAN_BRANCH))
    newest = scheduled[0]
    if newest["status"] != "completed":
        return None
    if newest["conclusion"] != "success":
        for run in dispatched:
            if run["created_at"] > newest["created_at"] and run["conclusion"] == "success":
                return run
    return newest


def failed_jobs(api, run):
    """Names of the jobs that did not pass, one per scanned image."""
    names = []
    for page in range(1, MAX_PAGES + 1):
        jobs = (api.get("repos/%s/actions/runs/%d/jobs" % (SCAN_REPO, run["id"]),
                        {"per_page": PER_PAGE, "page": page}) or {}).get("jobs") or []
        names += [job["name"] for job in jobs if job["conclusion"] not in ("success", "skipped")]
        if len(jobs) < PER_PAGE:
            break
    return sorted(names)


def render_body(run, jobs, run_url):
    # The Fix repository declaration routes the per-task push credential to
    # the scanned repository when a task session takes this issue
    # (hivecommons/hive#29468): the fix (a base-image or package bump)
    # belongs there, while the issue lives here because vexa has issues off.
    # Prose naming the target is not read, so the line must be explicit.
    lines = [
        "The weekly container image scan in %s did not pass: [%s run of %s](%s)."
        % (SCAN_REPO, run["conclusion"], run["created_at"][:10], run["html_url"]),
        "",
        "Fix repository: %s" % SCAN_REPO,
        "",
        "It fails when an image has a HIGH or CRITICAL vulnerability that already has a fix."
        " Jobs that did not pass:",
        "",
    ]
    lines += ["- `%s`" % name for name in jobs] or ["- none recorded; see the run"]
    lines += [
        "",
        "Open a job's log for its findings, then bump the affected base image or package in %s."
        " Do not add an ignore entry for a finding that has a fix." % SCAN_REPO,
        "",
        "Issues are disabled on %s, so this is tracked here. This text is updated daily, and the"
        " issue closes by itself once a scheduled scan, or a later one dispatched on `%s`, passes."
        % (SCAN_REPO, SCAN_BRANCH),
    ]
    if run_url:
        lines += ["", "_Updated by %s._" % run_url]
    return "\n".join(lines) + "\n"


def find_tracking_issue(api, repo):
    """The open tracking issue (lowest number if somehow several), or None."""
    found = []
    for page in range(1, MAX_PAGES + 1):
        batch = api.get("repos/%s/issues" % repo,
                        {"state": "open", "creator": TRACKING_ISSUE_CREATOR,
                         "per_page": PER_PAGE, "page": page}) or []
        found += [issue["number"] for issue in batch
                  if "pull_request" not in issue and issue["title"] == TRACKING_TITLE]
        if len(batch) < PER_PAGE:
            break
    return min(found) if found else None


def sync_issue(api, repo, run, body):
    """Open, update or close the ONE issue; returns what was done."""
    number = find_tracking_issue(api, repo)
    if run["conclusion"] != "success":
        if number:
            api.patch("repos/%s/issues/%d" % (repo, number), {"body": body})
            return "updated #%d" % number
        created = api.post("repos/%s/issues" % repo,
                           {"title": TRACKING_TITLE, "body": body, "labels": TRACKING_LABELS})
        return "opened #%d" % created["number"]
    if not number:
        return "none open, nothing to do"
    api.post("repos/%s/issues/%d/comments" % (repo, number),
             {"body": "The image scan passed: %s. Closing." % run["html_url"]})
    api.patch("repos/%s/issues/%d" % (repo, number),
              {"state": "closed", "state_reason": "completed"})
    return "closed #%d" % number


def _run_url():
    server, repo, run_id = (os.environ.get(name, "") for name in
                            ("GITHUB_SERVER_URL", "GITHUB_REPOSITORY", "GITHUB_RUN_ID"))
    return "%s/%s/actions/runs/%s" % (server, repo, run_id) if server and repo and run_id else ""


def main(argv=None, api=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n", 1)[0])
    parser.add_argument("--dry-run", action="store_true",
                        help="print the verdict and the issue text; do not touch any issue")
    args = parser.parse_args(argv)
    api = api or GhApi()
    try:
        repo = os.environ.get("GITHUB_REPOSITORY") or ""
        if not repo and not args.dry_run:
            raise AlertError("GITHUB_REPOSITORY is not set")
        run = deciding_run(scan_runs(api, "schedule"), scan_runs(api, "workflow_dispatch"))
        if run is None:
            print("the newest scheduled scan is still running; nothing changed")
            return 0
        print("scan of %s: %s (%s)" % (run["created_at"][:10], run["conclusion"], run["html_url"]))
        body = ""
        if run["conclusion"] != "success":
            body = render_body(run, failed_jobs(api, run), _run_url())
        if args.dry_run:
            if body:
                print("\n--- issue text (dry run, nothing posted) ---\n" + body)
            return 0
        print("tracking issue: %s" % sync_issue(api, repo, run, body))
        return 0
    except AlertError as err:
        print("::error::%s" % err, file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
