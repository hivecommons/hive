**PR transition attributes** — the new transitions reuse the existing hook `Payload` and put PR facts in `Attrs`, so CEL reads them with `t.attr("...")`.

```
pr_stage_changed: repo, number, title, url, author, author_kind (person|clanker|hive),
                  from_stage, to_stage, entered_at (stage visit identity), observed_at
                  stalled flips use kind=health, to_stage/from_stage = "stalled"
pr_merged:        the same PR fields + merged_by, merge_path (sweep|queue|relay|forge|dashboard|external)
pr_closed:        the same PR fields + closed_by
```

**PR events settings (`notifications.pr_events`)** — hive-wide and owner-only; off by default.

```
PREventsConfig { enabled bool; settle_window duration; burst_threshold int;
                 burst_period duration; allowed_channels []ChannelRef }
ChannelRef     { kind: ntfy|slack|discord|push|email_digest; name string }
```

**Operator preferences** — stored per operator (keyed by hive user) in the PR notice store.

```
OperatorPRPrefs { user; email_digest bool;
                  events map[event_key]EventPref }
EventPref       { channels []ChannelRef;
                  filters { repos []; stages []; authors []; author_kinds [] } }
```

Here `event_key` is one of merged, closed, sent_back, stalled, needs_decision or ready_to_merge. An event absent from the map is off. Channels and filters are chosen per event, as the spec requires; the dashboard offers "copy to all events" so the common case stays one edit.

**PR watch** — one per operator and PR: `{ user, repo, number, since }`.

**PR notice store** — one versioned JSON document, written atomically:

```
NoticeStore { version; prefs map[user]OperatorPRPrefs; watches []PRWatch;
              pending []Pending{ occurrence, kind (stage|health), attrs, due_at };
              ledger map[occurrenceKey|channel]{ state: in_flight|sent|failed, at }
              // occurrenceKey = repo#number|transition|to_stage|entered_at (merge/close: repo#number|transition)
              bursts map[channel]window; digest []DigestItem }
```

**Notify action parameters (extended)** — `route: operators` and an optional `channels: [ChannelRef]`. When neither is set, notify keeps today's fan-out to every channel.

**Notifier interface (extended)** — `SendTo(ref ChannelRef, title, msg, priority) Outcome` sits beside `Send`, where `Outcome` is sent, rate_limited or failed (with error). Today's senders return nothing, so the targeted path surfaces each channel's result and its existing cooldown.

**Escalation PR notice** — an enqueue variant addressed to a named push sink, carrying the rendered notice and its ledger key, plus a completion callback reporting the sink's Outcome. The email digest is not an escalation enqueue: PR digest items stay in the notice store until the digest send reports success.

**Audit rows**:

```
notify_pr_sent       { pr, transition, to_stage, channel, operators[] }
notify_pr_suppressed { pr, transition, to_stage, channel?, operators[], reason }
```

`reason` is one of settle, dedupe, rate_limit, scope, channel_disabled or delivery_unknown.

**HTTP and MCP contracts** (each new route goes in openapi.json):

```
GET/PUT /api/notifications/pr-events        owner: hive-wide knobs
GET/PUT /api/notifications/pr-prefs         read-write+: caller's own prefs
GET     /api/pr-follow                      caller's watched PRs (per viewer)
POST    /api/pr-follow  {repo, number, on}  read-write+: toggle watch
MCP: settings_read section "pr_notifications";
     write ops pr_events_set, pr_prefs_set, pr_follow_set (preview → confirm)
```
