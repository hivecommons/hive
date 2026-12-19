# Review fix 1/6 for PR #25464 (rework call)

- Correctness: automatic upkeep (renewClaimForLease, HoldForPR re-hold) reached OnClaimed as a renewal and counted as acceptance, so online holders auto-accepted. Now wrapped in withoutReworkAcceptance; regression test added. Go tests are blocked in the pod, so CI is the check.
- Docs: hub.rework_accept_window_s (default 60, 15-600, 0 off) documented in src/docs/contributor-relay.md.
