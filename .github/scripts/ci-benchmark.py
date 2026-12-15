#!/usr/bin/env python3
"""Read-only CI benchmark: samples recent PR workflow runs through the Actions
API and reports queue wait per runner pool, prep vs test share of step time,
cancelled-minute share and runner-minutes per PR head.

Usage:
  ci-benchmark.py --repo hivecommons/hive --runs 300 --label baseline \
      --json out.json --summary summary.md
  ci-benchmark.py --compare before.json after.json

Only GET requests are issued. Auth comes from GITHUB_TOKEN or GH_TOKEN.
Method: queue = job started_at - created_at, runner minutes = job
completed_at - started_at (cancelled jobs reported separately as waste),
prep share = prep-class steps / all steps of non-cancelled jobs.
"""
import argparse
import collections
import concurrent.futures as cf
import json
import os
import re
import statistics
import sys
import urllib.error
import urllib.request
from datetime import datetime, timezone

API = "https://api.github.com"
PER_PAGE = 100
MAX_WORKERS = 8
HTTP_TIMEOUT_S = 30
HTTP_RETRIES = 3
SECONDS_PER_MINUTE = 60.0
PERCENTILES = (50, 90, 99)
FAST_FAIL_SECONDS = 60
MIN_RUNS_FOR_CONFIDENCE = 30
MAX_JOB_PAGES = 5


def parse_ts(s):
    return datetime.fromisoformat(s.replace("Z", "+00:00")) if s else None


def percentile(values, p):
    if not values:
        return None
    s = sorted(values)
    k = (len(s) - 1) * p / 100.0
    lo = int(k)
    hi = min(lo + 1, len(s) - 1)
    return s[lo] + (s[hi] - s[lo]) * (k - lo)


def step_category(name):
    n = name.lower()
    if n == "set up job":
        return "runner_start"
    if n.startswith("post ") or n == "complete job":
        return "post"
    if "checkout" in n:
        return "checkout"
    if re.search(r"setup-go|setup-node|set up go|set up node|toolcache|tool cache|guard shared|setup-python|set up python", n):
        return "toolchain"
    if re.search(r"cache|restore|save", n):
        return "cache"
    if re.search(r"download go modules|go-mod|npm ci|npm install|install gotestsum|install|apt|prepare cgo|mod download", n):
        return "deps"
    if re.search(r"^test|run test|tests|gotestsum|race|coverage|smoke|e2e", n):
        return "test"
    if re.search(r"build|compile|vet|lint|docker", n):
        return "build_lint"
    return "other"


PREP = ("runner_start", "checkout", "toolchain", "cache", "deps", "post")


def pool_of(labels):
    ls = [x.lower() for x in labels or []]
    if any("arm" in x for x in ls):
        return "hosted-arm"
    if "self-hosted" in ls or any("hive-runners" in x for x in ls):
        return "self-hosted"
    if any(x.startswith(("ubuntu", "macos", "windows")) for x in ls):
        return "hosted"
    return "other" if ls else "unknown"


class Client:
    def __init__(self, token):
        self.token = token

    def get(self, path):
        last = None
        for _ in range(HTTP_RETRIES):
            headers = {
                "Accept": "application/vnd.github+json",
                "X-GitHub-Api-Version": "2022-11-28",
            }
            if self.token:
                headers["Authorization"] = "Bearer " + self.token
            req = urllib.request.Request(API + path, headers=headers)
            try:
                with urllib.request.urlopen(req, timeout=HTTP_TIMEOUT_S) as r:
                    return json.load(r)
            except (urllib.error.URLError, TimeoutError) as e:
                last = e
        print(f"warn: GET {path} failed: {last}", file=sys.stderr)
        return None


def collect(client, repo, n_runs, event):
    runs = []
    page = 1
    while len(runs) < n_runs:
        d = client.get(f"/repos/{repo}/actions/runs?event={event}&status=completed&per_page={PER_PAGE}&page={page}")
        if not d or not d.get("workflow_runs"):
            break
        runs += d["workflow_runs"]
        page += 1
    runs = runs[:n_runs]

    def jobs(run):
        out = []
        for pg in range(1, MAX_JOB_PAGES + 1):
            d = client.get(f"/repos/{repo}/actions/runs/{run['id']}/jobs?per_page={PER_PAGE}&page={pg}")
            if not d:
                break
            out += d["jobs"]
            if len(d["jobs"]) < PER_PAGE:
                break
        return out

    with cf.ThreadPoolExecutor(MAX_WORKERS) as ex:
        res = list(ex.map(jobs, runs))
    keep = ("id", "name", "run_attempt", "conclusion", "head_sha", "created_at", "event", "path")
    return [{"run": {k: r.get(k) for k in keep}, "jobs": j} for r, j in zip(runs, res)]


def analyze(data, label=""):
    def dist(vals):
        d = {f"p{p}": percentile(vals, p) for p in PERCENTILES}
        d["n"] = len(vals)
        return d

    queue_by_pool = collections.defaultdict(list)
    minutes_by_pool = collections.defaultdict(float)
    step_total = collections.defaultdict(float)
    shard_total = collections.defaultdict(float)
    shard_wall = collections.defaultdict(list)
    shard_fail = collections.Counter()
    shard_n = collections.Counter()
    per_head = collections.defaultdict(lambda: {"jobs": 0, "minutes": 0.0, "runs": set()})
    cancelled = all_wall = 0.0
    counts = collections.Counter()
    fast_fail = 0
    for d in data:
        run = d["run"]
        for j in d["jobs"]:
            if j["conclusion"] in ("skipped", None) or not j.get("completed_at") or not j.get("started_at"):
                continue
            dur = (parse_ts(j["completed_at"]) - parse_ts(j["started_at"])).total_seconds()
            qw = (parse_ts(j["started_at"]) - parse_ts(j["created_at"])).total_seconds()
            pool = pool_of(j.get("labels"))
            queue_by_pool[pool].append(qw)
            queue_by_pool["all"].append(qw)
            minutes_by_pool[pool] += dur / SECONDS_PER_MINUTE
            counts[j["conclusion"]] += 1
            all_wall += dur
            h = per_head[run["head_sha"]]
            h["jobs"] += 1
            h["minutes"] += dur / SECONDS_PER_MINUTE
            h["runs"].add(run["id"])
            is_shard = j["name"].startswith("test (")
            if is_shard:
                shard_n[j["name"]] += 1
                if j["conclusion"] == "failure":
                    shard_fail[j["name"]] += 1
            if j["conclusion"] == "failure" and dur < FAST_FAIL_SECONDS:
                fast_fail += 1
            if j["conclusion"] == "cancelled":
                cancelled += dur
                continue
            if is_shard and j["conclusion"] == "success":
                shard_wall[j["name"]].append(dur)
            for s in j.get("steps", []):
                if not s.get("completed_at") or not s.get("started_at") or s.get("conclusion") == "skipped":
                    continue
                sd = (parse_ts(s["completed_at"]) - parse_ts(s["started_at"])).total_seconds()
                c = step_category(s["name"])
                step_total[c] += sd
                if is_shard:
                    shard_total[c] += sd

    def share(tot):
        t = sum(tot.values()) or 1.0
        out = {c: round(100 * v / t, 1) for c, v in tot.items()}
        out["prep_total"] = round(100 * sum(tot.get(c, 0) for c in PREP) / t, 1)
        return out

    heads = list(per_head.values())
    mins = [h["minutes"] for h in heads]
    njobs = sum(counts.values())
    shards = {}
    for n in sorted(shard_n):
        v = shard_wall.get(n)
        shards[n] = {
            "runs": shard_n[n],
            "failure_rate_pct": round(100 * shard_fail[n] / shard_n[n], 1),
            "wall_seconds": {f"p{p}": percentile(v, p) for p in (50, 90)} if v else None,
        }
    return {
        "label": label,
        "generated_at": datetime.now(timezone.utc).isoformat(timespec="seconds"),
        "runs_sampled": len(data),
        "jobs": njobs,
        "heads": len(heads),
        "confident": len(data) >= MIN_RUNS_FOR_CONFIDENCE,
        "queue_seconds_by_pool": {k: dist(v) for k, v in sorted(queue_by_pool.items())},
        "runner_minutes_by_pool": {k: round(v, 1) for k, v in minutes_by_pool.items()},
        "step_share_pct_all_jobs": share(step_total),
        "step_share_pct_test_shards": share(shard_total),
        "cancelled_minute_share_pct": round(100 * cancelled / all_wall, 1) if all_wall else 0.0,
        "failure_rate_pct": round(100 * counts["failure"] / njobs, 2) if njobs else 0.0,
        "fast_failures_under_60s": fast_fail,
        "runner_minutes_per_head": {
            "mean": round(statistics.mean(mins), 1) if mins else None,
            "median": round(statistics.median(mins), 1) if mins else None,
            "jobs_mean": round(statistics.mean(h["jobs"] for h in heads), 1) if heads else None,
            "runs_mean": round(statistics.mean(len(h["runs"]) for h in heads), 1) if heads else None,
        },
        "shards": shards,
    }


def fmt(x):
    return "-" if x is None else f"{x:.0f}"


def summary_md(r):
    o = [f"## CI benchmark `{r['label'] or 'unlabeled'}`", ""]
    note = "" if r["confident"] else f" **Fewer than {MIN_RUNS_FOR_CONFIDENCE} runs: not statistically meaningful.**"
    o.append(f"{r['runs_sampled']} runs, {r['jobs']} jobs, {r['heads']} PR heads.{note}")
    o += ["", "### Queue wait by runner pool (seconds)", "", "| pool | jobs | p50 | p90 | p99 | runner min |", "|---|---|---|---|---|---|"]
    for pool, d in r["queue_seconds_by_pool"].items():
        o.append(f"| {pool} | {d['n']} | {fmt(d['p50'])} | {fmt(d['p90'])} | {fmt(d['p99'])} | {r['runner_minutes_by_pool'].get(pool, '')} |")
    a, s = r["step_share_pct_all_jobs"], r["step_share_pct_test_shards"]
    o += ["", f"Prep share of step time: all jobs {a['prep_total']}%, test shards {s['prep_total']}%.",
          f"Cancelled share of runner time: {r['cancelled_minute_share_pct']}%. Job failure rate: {r['failure_rate_pct']}% ({r['fast_failures_under_60s']} failures under 60s).", ""]
    m = r["runner_minutes_per_head"]
    o.append(f"Runner minutes per PR head: mean {m['mean']}, median {m['median']} ({m['jobs_mean']} jobs, {m['runs_mean']} runs per head).")
    o += ["", "### Test shards", "", "| shard | runs | fail % | wall p50 s | wall p90 s |", "|---|---|---|---|---|"]
    for n, d in r["shards"].items():
        w = d["wall_seconds"] or {}
        o.append(f"| {n} | {d['runs']} | {d['failure_rate_pct']} | {fmt(w.get('p50'))} | {fmt(w.get('p90'))} |")
    return "\n".join(o) + "\n"


def compare(a, b):
    rows = []

    def add(name, x, y):
        delta = "" if not x or y is None else f"{100 * (y - x) / x:+.0f}%"
        rows.append(f"| {name} | {x} | {y} | {delta} |")

    for pool in sorted(set(a["queue_seconds_by_pool"]) | set(b["queue_seconds_by_pool"])):
        for p in ("p50", "p90"):
            def g(r):
                v = (r["queue_seconds_by_pool"].get(pool) or {}).get(p)
                return None if v is None else round(v)
            add(f"queue {p} s [{pool}]", g(a), g(b))
    add("prep share % (shards)", a["step_share_pct_test_shards"]["prep_total"], b["step_share_pct_test_shards"]["prep_total"])
    add("prep share % (all)", a["step_share_pct_all_jobs"]["prep_total"], b["step_share_pct_all_jobs"]["prep_total"])
    add("failure rate %", a["failure_rate_pct"], b["failure_rate_pct"])
    add("cancelled share %", a["cancelled_minute_share_pct"], b["cancelled_minute_share_pct"])
    add("runner min per head (mean)", a["runner_minutes_per_head"]["mean"], b["runner_minutes_per_head"]["mean"])
    add("runner min per head (median)", a["runner_minutes_per_head"]["median"], b["runner_minutes_per_head"]["median"])
    return f"| metric | {a['label'] or 'A'} | {b['label'] or 'B'} | change |\n|---|---|---|---|\n" + "\n".join(rows) + "\n"


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--repo", default=os.environ.get("GITHUB_REPOSITORY", "hivecommons/hive"))
    ap.add_argument("--runs", type=int, default=300)
    ap.add_argument("--event", default="pull_request")
    ap.add_argument("--label", default="")
    ap.add_argument("--json")
    ap.add_argument("--summary")
    ap.add_argument("--raw", help="write raw sampled runs/jobs here")
    ap.add_argument("--from-raw", help="analyse previously saved raw data instead of calling the API")
    ap.add_argument("--compare", nargs=2, metavar=("BEFORE", "AFTER"))
    a = ap.parse_args()
    if a.compare:
        x, y = (json.load(open(p)) for p in a.compare)
        print(compare(x, y))
        return 0
    if a.from_raw:
        data = json.load(open(a.from_raw))
    else:
        token = os.environ.get("GITHUB_TOKEN") or os.environ.get("GH_TOKEN")
        data = collect(Client(token), a.repo, a.runs, a.event)
        if a.raw:
            json.dump(data, open(a.raw, "w"))
    rep = analyze(data, a.label)
    if a.json:
        json.dump(rep, open(a.json, "w"), indent=2)
    md = summary_md(rep)
    if a.summary:
        with open(a.summary, "a") as f:
            f.write(md)
    else:
        print(md)
    return 0


if __name__ == "__main__":
    sys.exit(main())
