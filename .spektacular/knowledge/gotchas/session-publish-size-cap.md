---
tags: [publish, rfc, outbound, size-limit, session]
---

# Session publish handoff: rfc.body plus plan must fit in 61,440 bytes

The hive's session publish action (Publish spec…, reading `.hive/outbound/publish-<name>.json`) refuses a handoff whose `rfc.body` plus the embedded `plan` JSON is larger than 61,440 bytes (60 KiB), with "rfc.body plus plan is larger than 61440 bytes". The session guide only states the per-body limit (48 KiB) and the 1 MiB file limit, so a file that passes those can still be refused.

Keep the full spec and plan on the session branch, and make the handoff a summary:
- `rfc.body`: a short summary of the spec, a pointer to the spec and plan paths on the session branch, and the `spek:publish` umbrella marker.
- Each `plan[].body`: the task summary, key file paths, and a pointer to its `context.md` section, with no repeated background and no per-line technical notes.

Measure the UTF-8 bytes of `rfc.body` plus `json.dumps(plan)` before handing off, and aim for about 50 KiB to leave headroom (an 18-task plan with summaries came to about 32 KiB).
