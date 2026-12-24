# Sharing one credential directory across spokes

Slice 4 of the constellation follow-ups ([#26148](https://github.com/hivecommons/hive/issues/26148), design in [RFC #5691](rfc-5691-constellation.md)).

Several spokes may intentionally consume **one provider account** by mounting the same credential directory. This extends the existing one-directory-many-agents pattern inside a single hive to a pattern across spokes. Spokes that share a credential also share its quota, so they are one quota pool.

## When to use it

- Use it when the spokes really are meant to draw on one provider account.
- If you want strict quota isolation, give each spoke its own credential directory (and, for GitHub, its own App installation). Nothing needs to be coordinated in that case.

## Rules

- **The directory is sensitive credential material and stays spoke-side.** The hub never stores, reads or proxies it. Do not copy it into hub config, the registry, or a heartbeat.
- **Set `pool_id` explicitly when identity cannot be derived safely.** By default the hub derives pool identity from the credential source (mount path or secret reference), because spokes sharing a credential share a pool. When that derivation is unsafe, set `pool_id` explicitly: if two spokes mount the same account through paths or secret references that look different, set the same `pool_id` on every spoke in that pool; if sources that look the same actually serve different accounts, give each account its own `pool_id` so distinct accounts are not merged into one pool (operator-supplied `pool_id` always wins). Provider-only aggregation is the last resort and is marked low-confidence.

The `pool_id` rules above are specified by [RFC #5691](rfc-5691-constellation.md) and are implemented (slice 2 of [#26148](https://github.com/hivecommons/hive/issues/26148)): the setting is `governor.rotation.providers.<name>.pool_id` — a single token of at most 100 characters, validated at config load. The Kubernetes constraints, the spoke-side-only rule and the concurrent-refresh guidance are valid now.

## Kubernetes constraints

| Constraint | Consequence |
| --- | --- |
| `ReadWriteOnce` volumes bind to **one node**. | Spokes sharing one RWO volume must be co-scheduled on that node (pod affinity), or use a storage class that supports `ReadWriteMany` access for your layout. `ReadWriteOncePod` is stricter still — one pod — and cannot serve a shared directory. |
| PVCs are **namespaced**. | Spokes in different namespaces cannot mount the same PVC. Cross-namespace sharing needs an explicit storage design (for example an RWX volume exposed through a PV bound per namespace, or an external secret store that materialises the directory per spoke). |
| `hostPath` copies. | Do not copy the directory to a node `hostPath` to work around the above. It escapes the access control of the volume and leaves credential material on the node. |

## Concurrent refresh

Some providers use single-use refresh tokens. Two spokes refreshing the same OAuth token can sign each other out (see the `agy` note in [backend-setup.md](backend-setup.md)). Only share a directory for a provider whose credential tolerates concurrent use, or share it read-only with a single refresher.

## Checklist

1. Decide that the spokes should share one account.
2. Pick a storage design that fits the constraints above.
3. Mount the directory in each spoke; never in the hub.
4. Set the same `pool_id` on each spoke if the mount source differs or is ambiguous (`governor.rotation.providers.<name>.pool_id`; see the status note under Rules).
