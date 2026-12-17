# ci-load

Real-work CI load harness for the self-hosted runner pool. It opens synthetic
same-repo draft PRs (one new Go file under `src/pkg/config`) at a fixed pace so
the normal PR workflows run, samples node and pending-pod counts, reports queue
and wall percentiles, then closes the PRs and deletes the branches.

    hack/ci-load/ci-load.py run --merges-per-hr 21 --heads-per-merge 3 --minutes 25 --out step1
    hack/ci-load/ci-load.py report --out step1
    hack/ci-load/ci-load.py cleanup --out step1

PRs carry `ci-load-test` and `do-not-merge` (not `hold`). The native-queue-policy
job fails closed on `do-not-merge` by design and is excluded from the metrics.
The run aborts if queue p90 or failure rate of other users' PRs exceeds
300 s or 10%. Costs real runner minutes: start at 25% of peak.
