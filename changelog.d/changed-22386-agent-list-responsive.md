# Dashboard: Agent-list health indicators update responsively to observed activity

Agent-list indicators in the left menu now flip healthy immediately when the hub
observes an agent action (comment, label, claim, close, review request, PR edit,
issue create, or push), rather than waiting for the next periodic status cycle.
The activity monitor's event stream drives this via a new debounced
`BroadcastAgentStatusNow` SSE broadcast (200 ms debounce). Faster red on error
events is also supported. Quiet-but-healthy lanes within their normal cadence
remain green; the list does not flicker on sub-second event bursts.

Fixes #22386.