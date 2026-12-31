# scanner/flow-28744-upgrade-card (#28744)

Flow panel upgrade card on v6: `flow.control.upgrade` on /api/stage-tracker (state behind/up_to_date/unknown/paused/upgrading/failed from the marker, the roll in flight, the dashboard's own request and the hub's pause; commits behind via the existing compare cache; fixes behind counted in the background from the changelog gap between the running commit and its target — a fix is a fixed or security changelog fragment, built with the release-notes builder; last landed upgrade; a `request` flag for the one button: sentence on target, fixes known undeployed, last upgrade older than six hours). SayFlow gains the upgrade sentence, third in its order, and AdviseFlow holds while one runs. static/flow-panel.js draws the Details line (unknown said as unknown) and the Request upgrade button, which POSTs the existing /api/self-upgrade; only the owner can press it. Hub: an `interval` auto-upgrade mode beside instant/daily/weekly (minimum hours via HIVE_UPGRADE_INTERVAL_HOURS, default 12, gated on AutoUpgradeLastAt, no stagger, relayed on the heartbeat policy's cooldown fields; the hub's pause and quiet-branch debounce still apply) plus its select option on the hub dashboard. Shape baselines bumped 315/3259/1039; changelog.d/added-28744-flow-upgrade-card.md. Tests: autobalance sentence/advice, buildFlowUpgrade states, requestUpgrade table, fixes count via a stubbed release-notes fetcher, flowControl wiring, JS line + button (owner and not), hub interval timing/validation/persistence and heartbeat relay. Go and node tests were not run locally (AGENTS.md: CI is the verdict); `node --check` and `gofmt -l` only.

# rework 2026-12-31 (stage/070-fixing, CI red at 73638cb5)

362951e52c fixed the run's three real failures: the copy-inventory Flow row
grew past the 2200-char table budget when the last v6 merge carried #28908
(the form/loading copy moved to its own list), flowSource had no case for
the branch's FlowSayUpgrade subject (v6's TestSayFlowHasASource reads every
subject), and TestFlowControlCarriesTheUpgradeCard needed a Health line on
its board once v6's NoHealth sentence landed. v6 then moved again
(#28960's per-PR shape entries, #28970's one-label-per-line copy
inventory): this merge takes v6's frozen shape baselines (314/3,283/1,043)
with this PR's growth (+1 field, +4 methods, +1 root file) recorded as
testdata/shape_admission.d/28744-flow-upgrade-card.txt, ports the upgrade
copy into the restructured inventory section (the form/loading list is
inlined by v6's format and so is gone), and re-anchors 39 citations with
the fix scripts after server.go moved.
