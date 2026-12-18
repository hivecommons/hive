# Remote Go build cache (GOCACHEPROG) for the CI runners

Optional, off by default. With it off nothing changes: every job keeps its
per-job `GOCACHE` (`GO_CACHE_GUARD_BUILD_CACHE=job`) and the hosted lanes keep
the `actions/cache` restore plus the `warm-build-cache` job.

## What it does and does not buy

* It removes the cold `-race` recompile (about 2 minutes per job per the
  workflow comments) and the cold plain build by serving compiler objects from
  an in-cluster S3 store.
* Tests run with `-count=1`, so the test result cache is off. A warm cache
  saves **compile and link time only**, never test execution. Test execution is
  about 95% of a shard, so expect a small win on the longest shards and a
  bigger one on short shards and on build lanes. Measured numbers are in the
  PR that introduced this directory.
* `golangci-lint` uses the local Go build cache even when `HIVE_GOCACHEPROG`
  is enabled. Its Go package loader needs to write and immediately read
  compiled-source metadata on a cache miss; cacheprog's read-only mode
  disables local writes too ([#24223](https://github.com/hivecommons/hive/issues/24223)).
* It does not help the module cache (still shared cephfs) or hosted
  runners (they cannot reach an in-cluster service; they probe, time out in 3
  seconds and use the existing `actions/cache` path).

## Client choice

`platacard/cacheprog` v1.3.2 (commit `bc11fa2b7920`, Apache-2.0, 60 stars,
released binaries with checksums). Chosen over `vearutop/gocacheprog` (MIT, 2
stars, wants its own HTTP server and DSN scheme, GitHub-specific session
logic) because it talks plain S3 to MinIO, has `--disable-put` for read-only
jobs, a circuit breaker (`CACHEPROG_REMOTE_STORAGE_MAX_CONSECUTIVE_ERRORS`)
and per-request timeouts, and zstd-compresses objects. The runner downloads the
release tarball and verifies its sha256 (pinned in
`.github/scripts/gocacheprog-setup.sh`); it never compiles it in a job.

## Operator steps (nothing here is applied by CI)

1. Create the namespace and credentials, then apply the manifest. Pick fresh
   random keys; never paste them into logs or the repo.

   ```sh
   kubectl --context hive-ci create namespace hive-gocache
   kubectl -n hive-gocache create secret generic minio-root --from-literal=user=hive-root --from-literal=password="$(openssl rand -hex 24)"
   kubectl -n hive-gocache create secret generic minio-ro --from-literal=key=hive-ro --from-literal=secret="$(openssl rand -hex 24)"
   kubectl -n hive-gocache create secret generic minio-rw --from-literal=key=hive-rw --from-literal=secret="$(openssl rand -hex 24)"
   kubectl apply -f src/deploy/ci-runners/gocache-minio/minio.yaml
   kubectl -n hive-gocache wait --for=condition=complete job/minio-init --timeout=300s
   ```

2. In GitHub, create the environment `gocache-write` restricted to the default
   branch (deployment branches: `v6` only) and store the RW key and secret
   there as `HIVE_GOCACHEPROG_RW_KEY` / `HIVE_GOCACHEPROG_RW_SECRET`. Store the
   read-only pair as repository secrets `HIVE_GOCACHEPROG_RO_KEY` /
   `HIVE_GOCACHEPROG_RO_SECRET`. The RW pair must NOT be a repository secret:
   same-repo PR workflows can read repository secrets.
3. Set repository variables, in this order (the writer fills the cache before
   readers look at it):

   ```sh
   unset GITHUB_TOKEN && gh variable set HIVE_GOCACHEPROG_ENDPOINT -R hivecommons/hive --body 'minio+http://minio.hive-gocache.svc.cluster.local:9000'
   unset GITHUB_TOKEN && gh variable set HIVE_GOCACHEPROG -R hivecommons/hive --body 1
   ```

   After the next push to `v6` the `warm-gocacheprog` job populates the store;
   PR jobs after that read from it.

## Rollback (instant, no code change)

```sh
unset GITHUB_TOKEN && gh variable set HIVE_GOCACHEPROG -R hivecommons/hive --body 0   # or: gh variable delete HIVE_GOCACHEPROG
```

Jobs started after that run exactly as before. To remove the store:
`kubectl delete namespace hive-gocache` (it holds only a disposable cache).
The PVC uses `linode-block-storage` (reclaim `Delete`), so the volume goes with it.

## Safety properties

* Never fails a job: unreachable backend (3 s probe), missing credentials,
  download or checksum failure all print a warning and the job compiles from
  its local cache. At run time the client has a 2 s get timeout and trips a
  circuit breaker after 3 consecutive errors.
* Cache poisoning: only `warm-gocacheprog` writes, only on a push, schedule or
  dispatch on the default branch, using credentials that only the
  `gocache-write` environment can read. PR jobs hold a read-only MinIO user and
  also run the client with `--disable-put`. Fork PRs get no secrets and skip
  the remote cache. The object prefix is
  `hive/e<epoch>/<go version>/<GOOS>-<GOARCH>/<race|plain>/<go.sum hash>`, so a
  different toolchain, flag set or dependency graph never shares objects. To
  invalidate everything, set `GOCACHEPROG_EPOCH` or delete the bucket.
* Credentials are passed as masked action inputs and never echoed.
* Objects expire after 14 days (lifecycle rule in the init job).

## Local proof of concept

`scripts/gocacheprog-bench.sh` starts MinIO in docker and measures cold vs
warm-from-remote compile time for `src/` (5 runs each by default).
