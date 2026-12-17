#!/usr/bin/env python3
"""CI load harness: opens synthetic same-repo draft PRs on a schedule so the
normal PR workflows run on the runner pool, samples the cluster, then reports
and cleans up. Every PR carries the ci-load-test and do-not-merge labels.

  ci-load.py run --merges-per-hr 21 --heads-per-merge 3 --minutes 20 --out step1
  ci-load.py report --out step1
  ci-load.py cleanup --out step1

Uses gh (GITHUB_TOKEN unset) and kubectl (context hive-ci). Branch prefix
ci-load/ so cleanup is safe. Payload is one new Go file in a widely imported
package, so reverse-dependency test selection fans out like a real PR.
"""
import concurrent.futures as cf
import argparse, base64, json, os, statistics as st, subprocess, sys, threading, time
from datetime import datetime, timezone

REPO = os.environ.get("CI_LOAD_REPO", "hivecommons/hive")
BASE = os.environ.get("CI_LOAD_BASE", "v6")
PREFIX = "ci-load/"
LABELS = ["ci-load-test", "do-not-merge"]
PAYLOAD_DIR = os.environ.get("CI_LOAD_PAYLOAD_DIR", "src/pkg/config")
CTX = os.environ.get("CI_LOAD_KUBE_CONTEXT", "hive-ci")
SAMPLE_SECS = int(os.environ.get("CI_LOAD_SAMPLE_SECS", "30"))
SECS_PER_HR = 3600
# Abort thresholds from the test plan.
ABORT_QUEUE_P90_S = 300
ABORT_FAIL_RATE = 0.10
RETRIES = 6
RATE_BACKOFF_S = 60
SYNTHETIC_FAILS = {"native-queue-policy", "changelog-fragment-guard"}
ENV = {k: v for k, v in os.environ.items() if k != "GITHUB_TOKEN"}


def sh(args, inp=None):
    return subprocess.run(args, capture_output=True, text=True, env=ENV, input=inp)


def gh(*args, inp=None):
    for _ in range(RETRIES):
        p = sh(["gh", "api", *args], inp)
        if p.returncode == 0 or "rate limit" not in p.stderr:
            break
        time.sleep(RATE_BACKOFF_S)
    if p.returncode:
        raise RuntimeError(p.stderr.strip()[:300])
    return json.loads(p.stdout) if p.stdout.strip() else None


def ts(s):
    return datetime.fromisoformat(s.replace("Z", "+00:00")).timestamp() if s else None


def pct(xs, p):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(len(xs) * p))] if xs else 0


def open_pr(tag, i, base_sha):
    br = f"{PREFIX}{tag}-{i}"
    gh(f"repos/{REPO}/git/refs", "-f", f"ref=refs/heads/{br}", "-f", f"sha={base_sha}")
    src = f"package config\n\n// ci-load {tag} {i}: synthetic load-test marker, no behavior.\n"
    gh(f"repos/{REPO}/contents/{PAYLOAD_DIR}/zz_ciload_{tag}_{i}.go", "-X", "PUT", "-f", f"branch={br}",
       "-f", f"message=ci-load {tag} {i}\n\nSigned-off-by: clubanderson <clubanderson@users.noreply.github.com>",
       "-f", f"content={base64.b64encode(src.encode()).decode()}")
    pr = gh(f"repos/{REPO}/pulls", "-f", f"title=🌱 ci-load {tag} {i} (do not merge)", "-f", f"head={br}",
            "-f", f"base={BASE}", "-F", "draft=true", "-f", "body=Synthetic CI load test PR. Never merge. Closed automatically.")
    gh(f"repos/{REPO}/issues/{pr['number']}/labels", "-X", "POST", *sum([["-f", f"labels[]={l}"] for l in LABELS], []))
    gh(f"repos/{REPO}/issues/{pr['number']}/assignees", "-X", "POST", "-f", "assignees[]=clubanderson")
    return pr["number"], br


def sampler(out, stop):
    with open(out + ".samples.jsonl", "a") as f:
        while not stop.is_set():
            row = {"t": time.time()}
            n = sh(["kubectl", "--context", CTX, "get", "nodes", "--no-headers"])
            row["nodes"] = len([l for l in n.stdout.splitlines() if " Ready" in l])
            row["nodes_all"] = len(n.stdout.splitlines())
            o = sh(["kubectl", "--context", "hive-oke", "get", "nodes", "-l", "hive-ci-pool=oke", "--no-headers"])
            row["oke_nodes"] = len([l for l in o.stdout.splitlines() if " Ready" in l])
            po = sh(["kubectl", "--context", "hive-oke", "-n", "arc-hive", "get", "pods", "--field-selector=status.phase=Pending", "--no-headers"])
            row["oke_pending"] = len(po.stdout.splitlines())
            p = sh(["kubectl", "--context", CTX, "get", "pods", "-A", "--field-selector=status.phase=Pending", "--no-headers"])
            row["pending"] = len(p.stdout.splitlines())
            f.write(json.dumps(row) + "\n")
            f.flush()
            stop.wait(SAMPLE_SECS)


OTHER_RUN_CAP = 120
_JOBS = {}


def run_jobs(r):
    if r["id"] in _JOBS:
        return _JOBS[r["id"]]
    o = []
    for pg in (1, 2, 3):
        d = gh(f"repos/{REPO}/actions/runs/{r['id']}/jobs?per_page=100&page={pg}")
        o += d["jobs"]
        if len(d["jobs"]) < 100:
            break
    if r["status"] == "completed":
        _JOBS[r["id"]] = o
    return o


def stats(out, since=None, only_load=True):
    """Job metrics for load PRs (per-branch run lookup) or a recent sample of everyone else."""
    st_ = json.load(open(out + ".state.json"))
    load = set(st_["prs"])
    t0 = since or st_["start"]
    if only_load:
        with cf.ThreadPoolExecutor(4) as ex:
            lists = list(ex.map(lambda b: gh(f"repos/{REPO}/actions/runs?branch={b}&event=pull_request&per_page=100")["workflow_runs"], st_["branches"]))
        sel = [r for l in lists for r in l]
    else:
        d = gh(f"repos/{REPO}/actions/runs?event=pull_request&per_page=100&created=>={datetime.fromtimestamp(t0, timezone.utc):%Y-%m-%dT%H:%M:%SZ}")
        sel = [r for r in d["workflow_runs"] if not any(p["number"] in load for p in r.get("pull_requests") or [])][:OTHER_RUN_CAP]
    q, fails, jobs_n, mins = [], 0, 0, 0.0
    pq = {}
    heads = {}
    with cf.ThreadPoolExecutor(4) as ex:
        fetched = list(ex.map(run_jobs, sel))
    for r, jl in zip(sel, fetched):
        for j in jl:
            if j["conclusion"] == "skipped" or not j["started_at"] or not j["completed_at"]:
                continue
            if j["name"] in SYNTHETIC_FAILS:  # fail by design on a synthetic do-not-merge PR without a changelog fragment
                continue
            a, b = ts(j["started_at"]), ts(j["completed_at"])
            qv = max(0, a - ts(j["created_at"]))
            q.append(qv)
            labels = j.get("labels") or []
            pool = "oke" if any("oke" in l for l in labels) else "lke" if any("lke" in l for l in labels) else "other"
            pq.setdefault(pool, []).append((qv, j["conclusion"] == "failure"))
            jobs_n += 1
            mins += (b - a) / 60
            fails += j["conclusion"] == "failure"
            h = heads.setdefault(r["head_sha"], [a, b])
            h[0], h[1] = min(h[0], a), max(h[1], b)
    w = [(b - a) / 60 for a, b in heads.values()]
    pools = {k: dict(jobs=len(v), q_p50=pct([x for x, _ in v], .5), q_p90=pct([x for x, _ in v], .9), fail_rate=sum(f for _, f in v) / len(v)) for k, v in pq.items()}
    return dict(pools=pools, heads=len(heads), jobs=jobs_n, q_p50=pct(q, .5), q_p90=pct(q, .9), q_max=max(q, default=0),
                wall_p50=pct(w, .5), wall_p90=pct(w, .9), min_per_head=mins / len(heads) if heads else 0,
                fail_rate=fails / jobs_n if jobs_n else 0)


def monitor(a, i, n, abort):
    try:
        s = stats(a.out)
        o = stats(a.out, only_load=False)
    except Exception as e:
        print("monitor error", e, flush=True)
        return
    print(f"[{i}/{n}] load q90={s['q_p90']:.0f}s fail={s['fail_rate']:.3f} | other q90={o['q_p90']:.0f}s fail={o['fail_rate']:.3f} pools={o['pools']}", flush=True)
    if o["q_p90"] > ABORT_QUEUE_P90_S or (o["jobs"] > 30 and o["fail_rate"] > ABORT_FAIL_RATE):
        print("ABORT: other users impacted", flush=True)
        abort.set()


def cmd_run(a):
    base_sha = gh(f"repos/{REPO}/git/ref/heads/{BASE}")["object"]["sha"]
    n = int(a.minutes * 60 * a.merges_per_hr * a.heads_per_merge / SECS_PER_HR)
    gap = SECS_PER_HR / (a.merges_per_hr * a.heads_per_merge)
    tag = time.strftime("%m%d%H%M")
    state = dict(start=time.time(), tag=tag, prs=[], branches=[], planned=n, gap=gap)
    json.dump(state, open(a.out + ".state.json", "w"))
    stop = threading.Event()
    threading.Thread(target=sampler, args=(a.out, stop), daemon=True).start()
    print(f"opening {n} PRs, one every {gap:.0f}s", flush=True)
    t_next = time.time()
    abort = threading.Event()
    mon = threading.Thread()
    for i in range(n):
        time.sleep(max(0, t_next - time.time()))
        t_next += gap
        try:
            num, br = open_pr(tag, i, base_sha)
            state["prs"].append(num)
            state["branches"].append(br)
            json.dump(state, open(a.out + ".state.json", "w"))
        except Exception as e:  # keep pacing, record the error (e.g. rate limits)
            print("open failed", i, e, flush=True)
        if i and i % 5 == 0 and not mon.is_alive():
            mon = threading.Thread(target=monitor, args=(a, i, n, abort), daemon=True)
            mon.start()
        if abort.is_set():
            break
    if not a.no_drain:
        time.sleep(a.drain_minutes * 60)
    stop.set()


def cmd_report(a):
    s = stats(a.out)
    o = stats(a.out, only_load=False)
    rows = [json.loads(l) for l in open(a.out + ".samples.jsonl")]
    print(json.dumps(dict(load=s, other=o, max_nodes=max(r["nodes"] for r in rows),
                          max_pending=max(r["pending"] for r in rows), final_pending=rows[-1]["pending"],
                          samples=len(rows)), indent=1))


def cmd_cleanup(a):
    st_ = json.load(open(a.out + ".state.json"))
    for n in st_["prs"]:
        sh(["gh", "pr", "close", str(n), "-R", REPO])
    for b in st_["branches"]:
        sh(["gh", "api", "-X", "DELETE", f"repos/{REPO}/git/refs/heads/{b}"])
    print("closed", len(st_["prs"]), "PRs and deleted branches")


if __name__ == "__main__":
    ap = argparse.ArgumentParser()
    sp = ap.add_subparsers(dest="c", required=True)
    for name in ("run", "report", "cleanup"):
        p = sp.add_parser(name)
        p.add_argument("--out", required=True)
        if name == "run":
            p.add_argument("--merges-per-hr", type=float, required=True)
            p.add_argument("--heads-per-merge", type=float, default=3)
            p.add_argument("--minutes", type=float, default=20)
            p.add_argument("--drain-minutes", type=float, default=15)
            p.add_argument("--no-drain", action="store_true")
    a = ap.parse_args()
    {"run": cmd_run, "report": cmd_report, "cleanup": cmd_cleanup}[a.c](a)
