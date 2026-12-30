# Session: fix/28678-askpolicy-acmm-level (hivecommons/hive#28678)

The rule that said "it is ready" (askpolicy) did not know the ACMM level or
the repository's auto-merge switch, so a ready pull request on a hive below
L6 read "In the merge queue" although no merge lane runs there.

What changed:

- `askpolicy.Facts.PersonMerges` (new): the hive may not merge on the pull
  request's repository — the level in force there is below the one where the
  hive merges, or the repository's auto-merge switch is off. Zero means the
  hive may merge here, so callers that state nothing keep today's answers.
- `askpolicy` decide: a ready pull request with that fact asks
  `pr-hive-may-not-merge` with kind `auto-merge-off` and the reason "Ready: a
  person merges it — auto-merge is off for this repository (its setting, or
  the hive is below ACMM L6)." A lane's own kind still wins where a lane
  ran; `OwnerApproved` still suppresses the ask, as for the other kinds.
- The tracker build states the fact per pull request
  (`stageTrackerHumanMerges`, i.e. `config.RepoAutoMergeEnabled`), and
  `stageTrackerHeldKinds` folds it into the row's facts.
- `src/docs/one-decision-rule.md` documents the new source of the
  `auto-merge-off` kind.

Deliberately out of scope: #28676 (per-repo ACMM overrides vs the hive
level inside `RepoAutoMergeEnabled`). The fact is read from that one
function, so when #28676 lands the row follows it without another change
here; until then row and lanes agree because they read the same switch.

Tests: askpolicy state-table rows and `TestAPersonMergesItBelowTheMergeLevel`;
dashboard `TestAskFactsStateTheHeldMergeKinds` cases,
`TestAskFactsSayWhoMergesOnARepoTheHiveDoesNotMerge` and
`TestBuildStatesWhoMergesOnTheRepository` (no config / L6 / below L6 /
switched off). Not run locally — CI is the sole verdict per AGENTS.md.
