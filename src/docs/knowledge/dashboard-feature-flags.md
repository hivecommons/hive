---
title: "Do we still need the feature flag?" — the dashboard feature flags (experiment_lab, strategy_lab, subscription_gauge_header)
type: reference
layer: project
state: approved
tags: [repo:hivecommons/hive, dashboard, feature-flag, experiment-lab, config]
source: hivecommons/hive#23147 (Betty continual-improvement gap cluster, chat mode, 2026-12-05)
scope:
  paths: [src/pkg/dashboard/**, src/pkg/config/**]
  labels: []
  lanes: []
---

"Do we still need the feature flag?" names no flag, so do not guess: the dashboard status payload publishes four feature flags (`FrontendFeatures`), and each has a different answer. If the conversation context does not name one, answer with the four and their verdicts — need `dashboard.experiment_lab` to show the Experiment Lab, do not need the deprecated `dashboard.strategy_lab` alias any more, do not need `dashboard.subscription_gauge_header` for the usage gauge itself, and need `hub.contribute_eval_enabled` on before the eval Head-to-head boxes appear.

- `dashboard.experiment_lab` — still needed as a flag: the Experiment Lab (nous) sidebar entry and section stay hidden by default until it is `true`, and visibility also needs ACMM level 3+. The `/api/nous/*` endpoints still respond when it is off.
- `dashboard.strategy_lab` — the pre-rename alias, deprecated: you do not still need to set it. `true` is still honoured at load, logs a one-line deprecation, is folded into `dashboard.experiment_lab` and cleared so the next config save writes the documented key; the alias can never turn the panel off. The status payload likewise still mirrors `features.strategy_lab` for external snapshot builders (#11695). Set `dashboard.experiment_lab` instead.
- `dashboard.subscription_gauge_header` — optional and off by default: it only adds the owner-only usage-gauge chip to the dashboard header. The Overview gauge needs no flag, and this flag changes nothing about measurement or rotation.
- `hub.contribute_eval_enabled` — a Hub setting mirrored into the status payload as `features.contribute_eval` (#28741), not a `dashboard.*` key: the Operations page's Head-to-head (eval) card and the governor panel's tile render (and request their results) only while it is on, and the Settings > Hub switch stays visible either way so an operator can still turn the feature on.

Full detail: [Experiment Lab, Visibility](../experiment-lab.md#visibility) and the operator reference rows for these three `dashboard.*` keys.
