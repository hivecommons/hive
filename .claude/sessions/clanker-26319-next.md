# clanker-26319-next

- Issue #26319, last role with work but no lane: `dedupe` now resolves to the cadence lane (its table row in clanker_role_lanes.go).
- `cadenceLaneRoleCadence` holds a non-producer role to its own governor cadence on this lane even when its class is off `governor.clanker_cadence_classes`; otherwise the lane's one-hour minimum would run a daily turn hourly. Producers keep the shared decision, and `producer-allowed` is unchanged for every role.
- Role relays keep the websocket selector on purpose: the issue's target clause 2 allows it while both paths share one holder per item (issue_worker_exclusivity.go), and refusing them would strand relay fleets that cannot confine a lane-worker turn.
