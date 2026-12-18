# Launch skins

First-party skin documents embedded in the `hive` binary (RFC #22969,
S-47 and S-48). Each file is one complete `Skin` document: its own palette,
typography, feel, per-device layouts and chart choices. They are loaded by
`launch.go`, validated with the same `Validate` every imported skin passes,
and registered as built-ins under the reserved `hive/` owner.

Rules:

- Original art only. No logos, characters, screenshots, franchise names,
  fonts or sounds from anything else (the rule in `theme/themes/README.md`).
- Every token, feel choice, layout key and chart value must pass `Validate`
  in `pkg/dashboard/skin`; `launch_test.go` fails the build otherwise.
- `spec.charts` and per-layout `widgets` follow the look-layer format
  (skin API chart kinds, slots, ranges and widget keys); they activate when
  the look layer compiles them.
- `metadata.version` is `1.0.0` and `metadata.license` is `CC-BY-4.0`, like
  every built-in; a launch skin ships with a hive release, so the release
  tells two copies apart, not this number.
- Run `make skin-shots-css` from `src/` after editing any document so the
  committed screenshot-matrix sidecars stay current.
