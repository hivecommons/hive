# Crux development: `hivecommons/crux` is the source of truth, and v6's `src/crux` is frozen

[hivecommons/crux](https://github.com/hivecommons/crux) is the source of
truth for the Crux agent runtime (module `github.com/hivecommons/crux`,
RFC [#13536](https://github.com/hivecommons/hive/issues/13536), tracker
[#14138](https://github.com/hivecommons/hive/issues/14138)). To change
Crux, open the change there against `main`; its own CI builds, tests and
releases it, so

```sh
go install github.com/hivecommons/crux/cmd/crux@latest
brew install hivecommons/hive/crux
docker run --rm ghcr.io/hivecommons/crux --help
```

work without a consumer pulling hive.

hive `v7` consumes the external module directly (the
`github.com/hivecommons/crux` pin in `src/go.mod`). hive `v6` still carries
the former development tree at `src/crux` (module
`github.com/hivecommons/hive/crux`), but that tree is **frozen** as of
2026-12-23 ([hivecommons/crux#255](https://github.com/hivecommons/crux/issues/255),
option B):

- a v6 pull request that touches `src/crux/**` is redirected to
  hivecommons/crux rather than merged and ported — the advisory crux port
  reminder (`.github/workflows/crux-port-reminder.yml`) says so on the PR;
- back-ports into v6's `src/crux` happen only by recorded exception, logged
  in hivecommons/crux's CONTRIBUTING.md, and a back-port PR names its
  exception entry;
- the frozen copy is not deleted: v6 still builds, tests and ships
  `./crux/...` from this tree, so v6 keeps working until its release line
  moves to the external module (the option A follow-up #255 names).

The mechanical rewrite a redirected change needs is the one the retired
mirror applied (`src/scripts/crux-publish.sh`): path `src/crux/<path>` maps
to the crux repository root, and the import
`github.com/hivecommons/hive/crux` becomes
`github.com/hivecommons/crux` in `go.mod` and every import.

## History

Until 2026-12-14 hive was the source of truth and `hivecommons/crux` was a
**published, module-path-rewritten copy** of `src/crux`, synced by
`.github/workflows/crux-sync.yml` (its header keeps the retired mechanism,
the credentials it used and the manual emergency recipe; see also
[#23890](https://github.com/hivecommons/hive/pull/23890) and
[crux#192](https://github.com/hivecommons/crux/pull/192)). `v0.4.0` was the
last release cut from that copy; `v0.5.0` and later are cut in
hivecommons/crux.

Until 2026-12-23 v6 kept developing `src/crux` in-tree, and every v6 change
that touched it became a hand-run mechanical port into hivecommons/crux
plus a v7 pin bump — the "port treadmill" (#23980, #24024, #24032, #24037)
that [crux#255](https://github.com/hivecommons/crux/issues/255) ended by
freezing the tree.
