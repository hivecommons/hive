# Lock helper NFS test plan

`pkg/filelock` is how hive code takes file locks on its state — the
integration journal and the stores listed in section 3 (see [integration
orchestration](integration-orchestration.md), "A lock left behind, and the
writer that was replaced"); two older stores, the stage-engine sticky labels
and the cross-process stage-label store, still lock through `atomicfile.Lock`
instead. Its journal cases (bounded wait,
stale-holder takeover, a replaced writer resuming, compaction across machines)
have been run on NFSv3 with the `locktest` harness. This plan covers the cases
that have not: a client machine that disappears while it holds a lock, clocks
that differ between machines, and the other state stores that use the helper
under contention. Each case says how to run it and what must hold for it to
pass; what to watch for is folded into the pass criteria.

## Setup

- Three Linux machines, A, B and C, mounting the same export at the same path
  (below, `/vol`), with default `actimeo` unless a case says otherwise. Run the
  `mount` role on each and keep its output with the results: the NFS version
  and mount options decide which lock protocol is in use (NLM with `statd` on
  NFSv3, leases on NFSv4).
- The harness binary, built as its header in
  `src/pkg/convergence/integration/multiprocess_locktest_test.go` says, copied
  to every machine. Every case uses a fresh directory under `/vol`.
- Time on all three machines synced (NTP or chrony) unless the case changes
  it. Record `chronyc tracking` (or the equivalent) before each case.
- A way to take a machine off the network without stopping it (a firewall rule
  dropping traffic to the NFS server) and a way to stop it outright (power off
  through the hypervisor, not a shutdown: a shutdown releases locks).

Results are the harness output of every process, timestamped, plus the server's
lock state where it can be read (`/proc/locks` on a Linux server).

## 1. A client disappears while it holds the lock

The holder is gone without releasing anything. Whether the server keeps the
lock, and for how long, depends on the protocol: on NFSv3 the lock lasts until
the holder's machine reboots and `statd` tells the server, or for good if it
never comes back; on NFSv4 until the client's lease expires.

### 1a. Holder powered off

1. On A: `LOCKTEST_ROLE=hold LOCKTEST_DIR=/vol/c1a LOCKTEST_ID=1 ./locktest -test.run '^TestLocktest$' -test.v`
   and wait for `HELD`.
2. On B: start the `probe` role on the same directory with
   `LOCKTEST_DURATION=10m` and `LOCKTEST_STALE` at its production value
   (`2m`).
3. Power A off.
4. Leave B running for the whole duration. Do not start A again until the
   case is over.

Watch: when B's writes start succeeding, and through which path (the server
releasing the lock, which leaves `takeovers=0`, or a takeover, which raises
`takeovers` and the generation).

Passes when: B's writes fail with the busy error, each within `lock_wait`,
until the lock is released or replaced; B never blocks past `lock_wait`; B
writes again no later than `lock_stale_after` plus one probe interval after A
went away; exactly one takeover happens, or none if the server released the
lock first; every write B printed with `err=<nil>` is in the key list a
`replay` run writes afterwards. The harness cannot check that by machine:
the probe role records no `acks-*.txt`, and `replay` with `LOCKTEST_VERIFY=1`
accounts only the `writer` role's acknowledgements, so put B's probe output
next to `replay-<id>.txt` and compare by hand.

### 1b. Holder partitioned, then back

As 1a, but run `frozen-append` on A instead of `hold`: it stops itself
inside a write, still holding the lock, and writes its pid to
`frozen-<id>.pid`. Give A and B different `LOCKTEST_ID`s (for example
`LOCKTEST_ID=1` on A and `LOCKTEST_ID=2` on B): `frozen-append` writes intents
too, and both roles build their intent keys from the ID, so with the same ID
the replay could not tell A's resumed write from B's records. Then drop A's
traffic to the server instead of powering A off, keep it dropped for
`lock_stale_after` plus 30 seconds (so B takes over), restore it, and resume A
with `kill -CONT` on that pid.

Passes when: B takes over once, A's resumed write is reported as not recorded
(or lands in the archive), a `replay` run shows `superseded_records` for it and
nothing B acknowledged is missing, and A's process does not hang once the
network is back (on NFSv3 a reclaim of A's old lock may fail; it must fail
the operation, not block it).

### 1c. Holder's machine reboots

As 1a, but start A again after B has taken over. On NFSv3 A's `statd` then
tells the server A rebooted, and the server drops whatever it still kept for
A.

Passes when: the reboot notice changes nothing that B holds: B keeps writing
without a busy period, and no second takeover happens.

## 2. Clocks that differ between machines

A takeover needs two things: this process saw the lock busy without a break
for `lock_stale_after`, measured on its own clock, and the holder's record
(written with the holder's clock) is that old. A clock that is ahead makes a
live holder's record look old; one that is behind makes a dead holder's look
young.

In every case in this section the two machines contend on the journal's lock
(`ledger.jsonl.lock`): B runs `probe`, which writes the journal, so A's role
must be one that holds that same lock. `contend` will not do — it locks only
`contend.lock`, which a `probe` never touches, so the two roles would not
contend at all and the case would pass vacuously. Where A's role writes
intents too (2a and 2b, as in 1b), give A and B different `LOCKTEST_ID`s: both roles
build their intent keys from it.

### 2a. Taker ahead of the holder

1. Stop time sync on B and set B's clock `lock_stale_after` plus one minute
   ahead of A's.
2. On A run `writer` with `LOCKTEST_DURATION=5m` and `LOCKTEST_PAUSE=100ms`,
   so A takes and releases the journal's lock all the time.
3. On B run `probe` on the same directory for the same five minutes.

Passes when: no takeover happens. B's own busy period never reaches the
threshold, because A lets go again within a fraction of a second, so the
skew alone must not be enough.

### 2b. Taker ahead, holder stopped

As 2a, but instead of the `writer` role run `frozen-append` on A: it stops
itself inside a write, still holding the journal's lock, and writes its pid
to `frozen-<id>.pid`. Keep it stopped for less than `lock_stale_after`, then
resume it with `kill -CONT` on that pid.

Passes when: no takeover happens before B has itself seen the lock busy for
`lock_stale_after`; the stop is shorter, so B's writes fail with the busy error
and resume once A continues. Repeat with a stop longer than the threshold:
then exactly one takeover happens and the case continues as 1b.

### 2c. Taker behind the holder

Set B's clock `lock_stale_after` behind A's, take the lock on A with `hold`,
and power A off as in 1a.

Passes when: the record's age, read on B's clock, starts negative and B
replaces the lock file only once it is older than the threshold on B's clock;
B never replaces it sooner. Record how much later than in 1a the takeover
came: a slow clock delays recovery by the skew, and the documentation should
state it if the measured delay is that large.

### 2d. Skewed marker

With B ahead as in 2a, take the journal's lock on A with `hold` and wait
for `HELD`: B's busy period has to be able to reach the threshold before the
probe path ever looks at the marker. Once B's probe output shows the lock
busy, create the marker from A — `<dir>/ledger.jsonl.lock.takeover`, an
empty file — young enough that it is still younger than `lock_stale_after`
on the server's clock when B's busy period reaches the threshold (creating
it about halfway through is enough). Keep `probe` on B running.

Passes when: B removes the marker only if it is older than the threshold by
the server's time, which sets the modification time; B's own clock must not
make a fresh marker look old. If it does, file an issue: the marker's age has
to be judged on the same clock that set it.

## 3. The other state stores under contention

These stores take their lock files through the same helper but are not
replaced automatically: the lane claim ledger, bead stores, merge lane
records, review evidence, the `base-preparation` store, the mutation claim
ledger, retro lessons, the doctor ledger and the hivectl profiles file. The
harness has no role for them yet; its `contend` role covers only the bare
lock. Adding a role per store, or one role that runs a store's own write
function in a loop, is the first step of this section.

For each store:

1. From A, B and C at once, write to the same store in a loop for five
   minutes, each write a record whose key names the machine and the
   iteration.
2. Midway, stop one writer with `SIGSTOP` for longer than the store's wait
   (10 seconds; 2 seconds for the lane claim ledger), then continue it.
3. After the run, read the store from a fourth process.

Passes when: every write either succeeded or failed with the busy error, none
blocked past the store's wait; no acknowledged record is missing or
duplicated in the final read; while a writer was stopped, `GET /api/health`
on one of the other writers (a process that itself timed out waiting for the
lock) listed the store's lock file as busy, and the entry left the list once
that writer took the lock again; and no takeover was attempted for any of
these lock files. `filelock.Health()` reports only the queried process's own
lock state, so a process that never waited on the lock, such as the reader in
step 3, lists nothing.

Record for each store the wait percentiles and the share of busy failures, so
a store whose writers routinely run into the wait under realistic contention
is visible.

## Reporting

Attach to the tracking issue,
[#26284](https://github.com/hivecommons/hive/issues/26284), per case: the
`mount` output, the clock offsets, every process's harness output, and pass or
fail against the criteria above. Redact lab hostnames and IP addresses from
the `mount` output first: the issue is public.
A failing case is filed as its own issue, with these attachments, before any
fix is written.
