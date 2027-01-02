#!/usr/bin/env python3
"""Watch scheduled workflow runs in fleet repositories and report failures.

Run daily by .github/workflows/fleet-schedule-watch.yml (#28561). A fleet
repository can have a scheduled workflow whose failures surface nowhere a
person looks: hivecommons/vexa's weekly image-cve-scan is the only run that
scans the images it ships (built images are deliberately not scanned on pull
requests, see that workflow's header), the repository has issues disabled
(the API returns 410 on create), and nothing else reads the run's conclusion —
so it failed four Mondays in a row before anyone noticed. This watch PULLS the
status of the watched scheduled workflows and keeps ONE tracking issue per
watched (repository, workflow) in THIS repository, where issues are accepted:

  - the latest scheduled run concluded "failure" or "timed_out" -> the
    tracking issue is created on the first failure and edited in place
    afterwards. A COMMENT is added only when the failing run id changes (one
    notification per new failing run, not one per daily watch run); the body
    always carries the full state.
  - the latest scheduled run concluded "success" -> an open tracking issue
    gets one closing comment and is closed; none is opened.
  - anything else (a run still in flight, cancelled, startup_failure) is not
    evidence either way: the tracking issue is left exactly as it was, so an
    infrastructure blip cannot close an unresolved failure.
  - a target with no scheduled runs at all is noted in the step summary only:
    a watch that never sees a run deserves a human look, but it is not a
    failed run.

The report lists the recent scheduled runs and, for the latest one, the jobs
that failed with links to their logs, so triage (which image, which findings)
is one click away. The watch never writes to the watched repository: it reads
public Actions data, which is why it runs here rather than as a report step in
the watched workflow (that variant would need a cross-repo token and a
destination choice, #28561).

Usage: fleet-schedule-watch.py
Env:   GH_TOKEN with issues:write on GITHUB_REPOSITORY (the tracking issue).
       No Actions scope is needed: the watched repositories are public.
       DRY_RUN=1 prints every action and writes nothing.
"""

import json
import os
import re
import subprocess
import sys

# One tracking issue per watched target, found by exact title among the open
# issues carrying TRACKING_LABEL. To watch another scheduled workflow, add a
# Watch here — nothing else needs to change.
TRACKING_LABEL = "fleet-schedule-watch"
LABEL_COLOR = "e99695"
LABEL_DESCRIPTION = (
    "Fleet scheduled-run watch: a watched scheduled workflow is failing"
)

# Scheduled runs listed in the report body. Enough for a weekly workflow to
# show a quarter of history; the decision only ever reads the newest one.
REPORT_RUNS = 10

# Run conclusions the watch reports as a failure. "timed_out" counts as one:
# a scan that times out week after week is exactly the silent case this watch
# exists for (#28561), so it must open and hold the tracking issue too.
FAILING_CONCLUSIONS = ("failure", "timed_out")

# Where the issue is filed: this repository, so the watch works from any
# checkout and never depends on the watched repository accepting issues.
HOME_REPO = os.environ.get("GITHUB_REPOSITORY") or "hivecommons/hive"

# Hidden marker in the issue body recording which failing run already has its
# comment, so an unchanged failure edits the body silently while a NEW failing
# run notifies exactly once.
MARKER_RE = re.compile(r"<!-- fleet-schedule-watch: commented-run=(\d+) -->")


class Watch:
    """One scheduled workflow to watch, in another hivecommons repository."""

    def __init__(self, repo, workflow, name, why):
        self.repo = repo          # owner/name of the watched repository
        self.workflow = workflow  # workflow file name under .github/workflows/
        self.name = name          # workflow name as GitHub shows it
        self.why = why            # one line: why this run must not go unseen

    @property
    def title(self):
        return f"Fleet scheduled-run watch: {self.repo} {self.name}"


WATCHES = [
    Watch(
        repo="hivecommons/vexa",
        workflow="quorum-image-cve-scan.yml",
        name="image-cve-scan",
        why=(
            "the weekly run is the only scan of the images vexa ships (built "
            "images are not scanned on pull requests), and the repository has "
            "issues disabled, so a failure surfaces nowhere else (#28561)"
        ),
    ),
]


def gh_api(method, path, payload=None):
    """One GitHub API call through the gh CLI (auth from GH_TOKEN).

    A payload is sent as a JSON body: --input passes it verbatim, so the
    content type must be named explicitly (GitHub answers anything else with
    415 on these endpoints).
    """
    args = ["gh", "api", "--method", method, path]
    if payload is not None:
        args += ["--input", "-", "-H", "Content-Type: application/json"]
    proc = subprocess.run(
        args,
        input=json.dumps(payload) if payload is not None else None,
        capture_output=True,
        text=True,
    )
    if proc.returncode != 0:
        raise RuntimeError(
            f"gh api {method} {path} failed ({proc.returncode}): "
            f"{proc.stderr.strip()}"
        )
    body = proc.stdout.strip()
    return json.loads(body) if body else {}


def fetch_runs(watch):
    """The watched workflow's scheduled runs, newest first."""
    path = (
        f"repos/{watch.repo}/actions/workflows/{watch.workflow}"
        f"/runs?event=schedule&per_page={REPORT_RUNS}"
    )
    return gh_api("GET", path).get("workflow_runs", [])


def fetch_failed_jobs(watch, run_id):
    """Names and log links of the run's failed jobs (empty when none)."""
    jobs = gh_api(
        "GET", f"repos/{watch.repo}/actions/runs/{run_id}/jobs?per_page=100"
    ).get("jobs", [])
    return [
        {"name": job["name"], "url": job["html_url"]}
        for job in jobs
        if job.get("conclusion") in FAILING_CONCLUSIONS
    ]


def find_open_issue(watch):
    """The target's open tracking issue, or None. Matched by exact title."""
    issues = gh_api(
        "GET", f"repos/{HOME_REPO}/issues?labels={TRACKING_LABEL}&state=open"
    )
    for issue in issues:
        if issue.get("title") == watch.title and "pull_request" not in issue:
            return issue
    return None


def marker_run(body):
    """The failing run id that already has its comment, or None."""
    match = MARKER_RE.search(body or "")
    return int(match.group(1)) if match else None


def render_report(watch, runs, failed_jobs, commented_run):
    """The tracking issue body: full state, safe to re-edit in place."""
    # The Fix repository declaration routes the per-task push credential to
    # the watched repository when a task session takes this issue
    # (hivecommons/hive#29468): the fix belongs there, while the issue lives
    # here because the watched repository may have issues disabled. Prose
    # naming the target is not read, so the line must be explicit.
    lines = [
        f"Scheduled runs of [`{watch.name}`]"
        f"(https://github.com/{watch.repo}/blob/main/.github/workflows/"
        f"{watch.workflow}) in {watch.repo} are failing.",
        "",
        f"Fix repository: {watch.repo}",
        "",
        f"Why this run must not go unseen: {watch.why}.",
        "",
        "## Recent scheduled runs",
        "",
        "| Run | Date (UTC) | Conclusion |",
        "| --- | --- | --- |",
    ]
    for run in runs:
        conclusion = run.get("conclusion") or run.get("status") or "unknown"
        lines.append(
            f"| [{run['run_number']}]({run['html_url']})"
            f" | {run['created_at'][:10]} | {conclusion} |"
        )
    latest = runs[0]
    lines += [
        "",
        f"## Failing jobs of run [{latest['run_number']}]"
        f"({latest['html_url']})",
        "",
    ]
    if failed_jobs:
        lines += [f"- [{job['name']}]({job['url']})" for job in failed_jobs]
    else:
        # Reachable when the run failed after these jobs (e.g. a cancelled
        # matrix): the run link above is the evidence.
        lines.append("- (no failed job was reported; see the run log)")
    lines += [
        "",
        "The watch re-checks daily and comments here once per new failing run;"
        " it closes this issue when a scheduled run succeeds again.",
        "",
        f"<!-- fleet-schedule-watch: commented-run={commented_run} -->",
    ]
    return "\n".join(lines) + "\n"


def decide(watch, runs, failed_jobs, issue):
    """Pure: what to do with the target's tracking issue.

    Returns a list of actions: ("create", title, body), ("comment", number,
    body), ("edit", number, body), ("close", number, comment). The marker in
    the rendered body records the failing run the comment (or the creation)
    already notified, so the next run comments only on a new failure.
    """
    if not runs:
        return []
    latest = runs[0]
    if latest.get("conclusion") not in FAILING_CONCLUSIONS:
        if latest.get("conclusion") == "success" and issue:
            return [
                (
                    "close",
                    issue["number"],
                    f"Scheduled run [{latest['run_number']}]"
                    f"({latest['html_url']}) succeeded again; closing. The"
                    f" watch will open a new tracking issue if a later"
                    f" scheduled run fails.",
                )
            ]
        return []

    previous = marker_run(issue.get("body")) if issue else None
    commented_run = latest["id"] if previous != latest["id"] else previous
    body = render_report(watch, runs, failed_jobs, commented_run)
    if issue:
        actions = []
        if commented_run != previous:
            actions.append(("comment", issue["number"], body))
        if issue.get("body") != body:
            actions.append(("edit", issue["number"], body))
        return actions
    return [("create", watch.title, body)]


def execute(actions):
    """Apply the actions the watch decided on."""
    for action in actions:
        kind = action[0]
        if kind == "create":
            issue = gh_api(
                "POST",
                f"repos/{HOME_REPO}/issues",
                {
                    "title": action[1],
                    "body": action[2],
                    "labels": [TRACKING_LABEL],
                },
            )
            print(f"opened #{issue['number']}: {action[1]}")
        elif kind == "comment":
            gh_api(
                "POST",
                f"repos/{HOME_REPO}/issues/{action[1]}/comments",
                {"body": action[2]},
            )
            print(f"commented on #{action[1]}")
        elif kind == "edit":
            gh_api(
                "PATCH",
                f"repos/{HOME_REPO}/issues/{action[1]}",
                {"body": action[2]},
            )
            print(f"edited #{action[1]}")
        elif kind == "close":
            gh_api(
                "POST",
                f"repos/{HOME_REPO}/issues/{action[1]}/comments",
                {"body": action[2]},
            )
            gh_api(
                "PATCH",
                f"repos/{HOME_REPO}/issues/{action[1]}",
                {"state": "closed"},
            )
            print(f"closed #{action[1]}")


def ensure_label():
    """Create the tracking label; an existing one (HTTP 422) is fine."""
    try:
        gh_api(
            "POST",
            f"repos/{HOME_REPO}/labels",
            {
                "name": TRACKING_LABEL,
                "color": LABEL_COLOR,
                "description": LABEL_DESCRIPTION,
            },
        )
    except RuntimeError as exc:
        if "422" not in str(exc):
            raise


def main():
    dry_run = os.environ.get("DRY_RUN") == "1"
    summary = ["## Fleet scheduled-run watch", ""]
    if not dry_run:
        ensure_label()
    for watch in WATCHES:
        runs = fetch_runs(watch)
        if not runs:
            summary.append(
                f"- {watch.repo} `{watch.name}`: no scheduled runs found —"
                f" the watch cannot see this workflow; needs a human look"
            )
            continue
        latest = runs[0]
        state = latest.get("conclusion") or latest.get("status")
        failed_jobs = (
            fetch_failed_jobs(watch, latest["id"])
            if latest.get("conclusion") in FAILING_CONCLUSIONS
            else []
        )
        actions = decide(watch, runs, failed_jobs, find_open_issue(watch))
        names = ", ".join(action[0] for action in actions) or "nothing"
        if dry_run:
            for action in actions:
                print(f"DRY-RUN {watch.repo} {watch.name}: {action[0]}")
        else:
            execute(actions)
        summary.append(
            f"- {watch.repo} `{watch.name}`: latest scheduled run"
            f" {latest['run_number']} is **{state}**; {names}"
        )
    summary_path = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary_path:
        with open(summary_path, "a", encoding="utf-8") as fh:
            fh.write("\n".join(summary) + "\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
