    // The last payload this tab saw, kept across a reload so the monitor can
    // paint rows (and an honest "updated … from cache" age) while the first
    // poll is still in flight. sessionStorage, not localStorage: a new tab
    // starts cold. The server payload and API are untouched.
    const STAGE_TRACKER_CACHE_KEY = 'hive.tracker.payload';
    function stageTrackerCacheSave(text) {
      try { if (text) sessionStorage.setItem(STAGE_TRACKER_CACHE_KEY, text); } catch (e) {
        // Too large to keep: the older payload goes too, or a reload would
        // draw rows the hive dropped since.
        try { sessionStorage.removeItem(STAGE_TRACKER_CACHE_KEY); } catch (err) { /* private mode */ }
      }
    }
    // Older than this, what the tab kept is not drawn after a reload.
    const STAGE_TRACKER_CACHE_MAX_AGE_MS = 300000;
    function stageTrackerCacheLoad() {
      try {
        const text = sessionStorage.getItem(STAGE_TRACKER_CACHE_KEY);
        if (!text) return null;
        const d = JSON.parse(text);
        if (!d || !Array.isArray(d.items)) return null;
        return Date.now() - Date.parse(d.generated_at) > STAGE_TRACKER_CACHE_MAX_AGE_MS ? null : d;
      } catch (e) { return null; }
    }
    // True once this tab has loaded its saved filter. A forced re-read (a row
    // action, a stale gate verb) clears the etag and the signature to get a
    // fresh payload; it is not a first load, so it must not reload the filter:
    // stageTrackerLoadFilter starts at page 1 and would take the viewer off
    // the page they were on (hivecommons/hive#27000).
    var _stageTrackerFilterLoaded = false;
    // A hive that has just restarted answers 'initializing', then with the
    // part of its list it has read so far. Below this share of the rows on
    // screen, an answer given while the hive is still starting is not drawn.
    const STAGE_TRACKER_WARMING_KEEP_RATIO = 0.5;
    // Pure: true when `next` must not replace `prev` on screen. prev is the
    // payload drawn now, next the one just read, warming whether the hive
    // says it is still starting (refresh.js hiveWarmingUp). With no rows on
    // screen there is nothing to keep. Outside the starting window a short or
    // empty list is the truth and is drawn.
    function stageTrackerKeepLastGood(prev, next, warming) {
      const have = prev && Array.isArray(prev.items) ? prev.items.length : 0;
      if (!have) return false;
      if (!next || next.status === 'initializing' || !Array.isArray(next.items)) return true;
      return !!warming && next.items.length < have * STAGE_TRACKER_WARMING_KEEP_RATIO;
    }
    // A read that has no answer by now is given up, so a request a restart left
    // hanging frees its place and the next one is asked (hivecommons/hive#28040).
    const STAGE_TRACKER_READ_TIMEOUT_MS = 45000;
    // Reads can overlap (the poll, an event, a retry). Only an answer to the
    // newest one answered so far counts: a late older one is dropped.
    var _stageTrackerReadSeq = 0;
    var _stageTrackerReadDone = 0;
    // A short list from a starting hive is held back this long, then drawn: a
    // row the hive stopped listing must not stay for a whole warm-up.
    const STAGE_TRACKER_WARMING_HOLD_MS = 60000;
    var _stageTrackerHeldSince = 0;
    // During a rollout two pods answer behind one address. An answer built
    // before the one on screen is not drawn, unless it keeps coming (a server
    // clock that was set back).
    const STAGE_TRACKER_OLDER_MAX = 3;
    var _stageTrackerOlder = 0;
    function stageTrackerOlderAnswer(next) {
      const older = !!_stageTracker && Date.parse(next.generated_at) < Date.parse(_stageTracker.generated_at);
      _stageTrackerOlder = older ? _stageTrackerOlder + 1 : 0;
      return older && _stageTrackerOlder <= STAGE_TRACKER_OLDER_MAX;
    }
    async function fetchStageTracker() {
      const read = ++_stageTrackerReadSeq;
      const late = () => { if (read < _stageTrackerReadDone) return true; _stageTrackerReadDone = read; return false; };
      const abort = new AbortController();
      const timer = setTimeout(() => abort.abort(), STAGE_TRACKER_READ_TIMEOUT_MS);
      try {
        const firstLoad = !_stageTrackerFilterLoaded;
        _stageTrackerFilterLoaded = true;
        if (!_stageTrackerSig && !_stageTrackerEtag) stageTrackerLoadGrouping();
        if (firstLoad) { stageTrackerLoadFilter(); stageTrackerSoundInit(); }
        if (firstLoad) stageTrackerApplyUrlFilter();
        if (firstLoad && typeof hamReloadPlacePage === 'function') hamReloadPlacePage();
        if (firstLoad && typeof dashboardPlacePage === 'function') dashboardPlacePage();
        if (firstLoad) dashboardSetInterval('stage-tracker-clock', stageTrackerTickClock, STAGE_TRACKER_CLOCK_MS);
        if (typeof hamStarsLoad === 'function' && !_hamStarsLoaded && window._hiveUser) hamStarsLoad();
        const r = await fetch('/api/stage-tracker', Object.assign({ signal: abort.signal }, _stageTrackerEtag ? { headers: { 'If-None-Match': _stageTrackerEtag } } : null));
        if (r.status === 304) {
          if (late()) return;
          // A 304 carries no body, so take generated_at/source from the headers or the "updated" chip goes amber on a quiet hive.
          const at = r.headers.get('X-Hive-Stage-Tracker-Generated-At');
          const src = r.headers.get('X-Hive-Stage-Tracker-Source');
          if (_stageTracker) {
            if (at) _stageTracker.generated_at = at;
            if (src) _stageTracker.source = src;
          }
          stageTrackerDrawn();
          return;
        }
        if (!r.ok && late()) return;
        if (!r.ok) { stageTrackerPollFailed('HTTP ' + r.status); return; }
        const etag = r.headers.get('ETag') || '';
        const text = await r.text();
        if (late()) return;
        if (text === _stageTrackerSig) { _stageTrackerEtag = etag; stageTrackerDrawn(); return; }
        const next = JSON.parse(text);
        // The hive restarted and has not caught up: keep the rows on screen
        // (and the cached payload a reload draws from) and ask again, without
        // the etag, so the full list is read as soon as it is there.
        // Right after a reload nothing is drawn yet: what the tab cached counts.
        const shown = _stageTracker && Array.isArray(_stageTracker.items) ? _stageTracker : (typeof stageTrackerCacheLoad === 'function' ? stageTrackerCacheLoad() : null);
        const listed = Array.isArray(next.items);
        const held = typeof stageTrackerKeepLastGood === 'function' && stageTrackerKeepLastGood(shown, next, typeof hiveWarmingUp === 'function' && hiveWarmingUp());
        if (!held || !listed) _stageTrackerHeldSince = 0;
        else if (!_stageTrackerHeldSince) _stageTrackerHeldSince = Date.now();
        if (held && (!listed || Date.now() - _stageTrackerHeldSince < STAGE_TRACKER_WARMING_HOLD_MS)) {
          _stageTrackerEtag = '';
          if (shown !== _stageTracker) stageTrackerDraw(shown);
          stageTrackerPollFailed('starting');
          return;
        }
        if (next.status === 'initializing') { renderStageTracker(next); stageTrackerPollFailed('starting'); return; }
        if (stageTrackerOlderAnswer(next)) { _stageTrackerEtag = ''; stageTrackerRetrySoon(); return; }
        _stageTrackerEtag = etag;
        _stageTrackerSig = text;
        stageTrackerCacheSave(text);
        stageTrackerDraw(next);
        if (!_hamNotesLoaded && typeof hamNotesLoad === 'function') hamNotesLoad();
      } catch (e) {
        // Network failure or an aborted body: keep the previous render but
        // say so in the "updated" chip instead of letting it read "fresh".
        if (!late()) stageTrackerPollFailed('unreachable');
      } finally {
        clearTimeout(timer);
      }
    }

    /* ---- Row actions: context menu + multi-select -------------------------
       A right-click (or the ⋯ kebab, Shift+F10, the context-menu key) on a
       row opens an in-app menu of the actions that apply to that row's
       state. The checkbox in the left gutter selects rows (Shift+click for
       a range, Cmd/Ctrl+click to toggle); the selection bar above the list
       carries the actions valid for every selected row and greys out the
       rest with the reason. Selection is keyed on the row's item key, so
       the ~1 s reconcile keeps it; rows that leave the list drop out of it.
       Every action goes through an existing dashboard endpoint (hold,
       send-to-human, rescan) or the decision endpoint, which records the
       same /hive approve|decision a maintainer would — nothing merges. */
    const STAGE_TRACKER_DECISION_STAGES = [45, 85];
    const STAGE_TRACKER_SEL_ACTIONS = ['hold', 'release', 'retry', 'needs-human', 'copy'];
    const STAGE_TRACKER_MENU_MARGIN = 4;
    const STAGE_TRACKER_MENU_FAIL_LINES = 3;
    // One source of plain words for every decision rule / action / reason
    // (mirrors pkg/delegatedecision.GlossaryJSON(); stage_tracker_glossary_test.go
    // fails when they drift). Rule slugs are never shown bare: use
    // stageTrackerPlainWords(slug). hivecommons/hive#14822.
    const STAGE_TRACKER_DECISION_GLOSSARY = {
      "blocker-resolved": {"kind": "rule", "plain": "what the issue was blocked on is done", "detail": "Every issue it waited on is closed and every pull request it waited on is merged, so the hive took the blocked label off."},
      "open-proposal-accepted": {"kind": "rule", "plain": "the proposal says what done means, so it was accepted as written", "detail": "An open proposal with acceptance criteria, or with evidence of the problem it prevents, is accepted as written and offered to workers."},
      "stale-claim-released": {"kind": "rule", "plain": "the worker's claim showed no progress", "detail": "A worker held the issue past the claimed stage's expected time with no open pull request — none was opened, or the one the claim waited on closed or merged — and no recent comment, so the hive released the claim and other workers may take it."},
      "claim-already-done": {"kind": "rule", "plain": "the hive had already verified the work as done", "detail": "The issue carried the hive's own verified-done label, so the hive closed it."},
      "abandoned-stale": {"kind": "rule", "plain": "the PR went quiet past the abandon threshold; close it as stale or take it over", "detail": "A contributor PR parked waiting on its author (071) or on an adoption the hive could not push (085) has had no push, comment or review from anyone but the hive for longer than governor.labels.stage.abandon_after. Nothing the hive can do moves it. The hive recommends closing it as stale, with a note on how to reopen, or a person taking it over; it never closes or takes it over on its own."},
      "accept-proposal": {"kind": "action", "plain": "accepted the proposal as written", "detail": "The proposal is accepted as written with its stated defaults."},
      "accept-ratchet": {"kind": "action", "plain": "accepted as a ratchet", "detail": "Accepted as a ratchet: baseline recorded now, failures only on increases."},
      "adopt": {"kind": "action", "plain": "hive takes over finishing this PR", "detail": "Adopt means the hive takes over finishing this PR: it rebases, fixes CI and merges it, keeping the author's commits and sign-off."},
      "adopt-supersede": {"kind": "action", "plain": "close this PR and open a fresh hive-authored PR with the same commits", "detail": "Supersede means the hive closes this PR and opens a fresh hive-authored PR carrying the same commits and sign-off, then finishes it itself."},
      "adopted": {"kind": "action", "plain": "close this PR and open a fresh hive-authored PR with the same commits", "detail": "Supersede means the hive closes this PR and opens a fresh hive-authored PR carrying the same commits and sign-off, then finishes it itself."},
      "adopted-fixer": {"kind": "rule", "plain": "the hive adopted this PR; its own fixer addresses the finding", "detail": "The hive adopted this PR in place and owns its branch, so the reviewer's finding and any blocker go to the hive's own fixer — not back to the contributor and not to a person. No action is needed."},
      "adopted-security-finding": {"kind": "rule", "plain": "the hive adopted this PR, but the security finding is a person's call", "detail": "The hive adopted this PR in place, but the reviewer's finding is the security review's. That policy call is a person's: read the finding and reply /hive decision with the instruction for the hive's fixer, or close the PR."},
      "adopted-push-refused": {"kind": "rule", "plain": "the hive adopted this PR but cannot push its branch", "detail": "The hive adopted this PR, but it cannot push the branch: it recorded fork-rehome-refused, the fork allows no maintainer edits or the PR changes a fenced file (CI workflow / action files, the workflow boundary guard's rule files, or pinned workflow golden files — the workflow-file fence's list), or its fixer reported the push was refused. Where the hive can move the head itself (an editable fork whose diff leaves fenced files alone, with no sentinel alert, hold or pause, reviewer hand-off or fork-guarded check; a test-deleting diff keeps its merge a person's) it now takes the work over on its own branch instead of asking anyone; where a guard holds (a locked fork, a workflow-path change, a hold or hive-pause/<id> pause, an open sentinel alert, a reviewer hand-off, a step the App cannot take), the author is offline, so a person pushes the fix or closes the PR."},
      "adoption-disabled": {"kind": "reason", "plain": "adoption is switched off on this hive", "detail": "Stage adoption is disabled on this hive (governor.labels.stage.adoption), so a request to take a PR over is never carried out."},
      "adoption-executing": {"kind": "reason", "plain": "the adoption engine is carrying it out", "detail": "The decision is recorded and the adoption engine picks it up on its next stage pass (a few minutes): it pushes the commits to a hive branch and opens the hive's copy. Nothing to do yet."},
      "adoption-stalled:contributor-lane:workflow-path": {"kind": "reason", "plain": "the PR edits CI workflow / action files, the workflow boundary guard's rule files, or pinned workflow golden files; the hive will not publish those edits, so it cannot adopt it", "detail": "The PR changes CI workflow / action files, the workflow boundary guard's rule files, or pinned workflow golden files. A workflow or action file would run with this repository's context once pushed to a branch here, and the boundary guard's rule files and golden pins set what that CI enforces, so the hive never publishes those edits on a branch of this repository, whatever the App's permissions. A maintainer pushes the fix to the PR's own branch and merges it, or cherry-picks it onto a maintainer-owned branch, or closes it as superseded."},
      "adoption-undone": {"kind": "reason", "plain": "the hive's copy was closed without merging and the adoption was undone", "detail": "The hive opened its copy, but the copy was closed without merging and a fresh one could not be opened, so the adoption was undone and the PR is back in its normal flow. Re-run the decision to adopt it again, or act on GitHub."},
      "adoption/supersede": {"kind": "action", "plain": "close this PR and open a fresh hive-authored PR with the same commits", "detail": "Supersede means the hive closes this PR and opens a fresh hive-authored PR carrying the same commits and sign-off, then finishes it itself."},
      "advisory-in-progress": {"kind": "rule", "plain": "a hive advisory the hive is still working; nothing to decide", "detail": "The issue is a hive advisory whose items are still being worked: the sweep ticks each as it closes or merges and closes the advisory when all are resolved. Nothing is written and nobody is parked on it."},
      "ci-pending": {"kind": "rule", "plain": "CI is still running on this branch; nothing to decide yet", "detail": "The pull request's checks have not finished and none has failed, so there is no fix to ask for and no green head to approve. The hive writes nothing and leaves it parked; decide again once the checks finish."},
      "mid-flight": {"kind": "rule", "plain": "checks or review are still running on this branch's current head; nothing decided", "detail": "CI is running, or the review of the current head is queued or unfinished, so a decision now would rest on a head nobody has finished checking. The hive writes nothing; decide once CI and review finish on that head."},
      "advisory-resolved": {"kind": "rule", "plain": "a hive advisory whose items are all resolved; closed as completed", "detail": "The issue is a hive advisory (a dedupe checklist or triage note) and every item it lists is closed or merged, so nothing is left to read; the hive closes it as completed."},
      "already-fixed": {"kind": "rule", "plain": "the issue was already fixed by a merged PR; closed as superseded", "detail": "The issue this PR fixes is already closed and a merged PR closed it (or a merged PR declares it supersedes this one), so nothing is left to deliver. The hive closes the PR as superseded with a note naming the merging PR and any files only the closed one changed; it never adopts it. A person's own PR is closed once somebody confirms the close in the preview."},
      "approve": {"kind": "action", "plain": "approved for merge", "detail": "The hive approved it; the merge queue merges it once every check passes.", "issue_plain": "approved to proceed — an agent may claim it", "issue_detail": "The hive approved the direction; the issue leaves Needs decision and an agent may claim it. Nothing is merged."},
      "approve-review": {"kind": "action", "plain": "approved for merge", "detail": "The hive approved it; the merge queue merges it once every check passes.", "issue_plain": "approved to proceed — an agent may claim it", "issue_detail": "The hive approved the direction; the issue leaves Needs decision and an agent may claim it. Nothing is merged."},
      "approved": {"kind": "action", "plain": "approved for merge", "detail": "The hive approved it; the merge queue merges it once every check passes.", "issue_plain": "approved to proceed — an agent may claim it", "issue_detail": "The hive approved the direction; the issue leaves Needs decision and an agent may claim it. Nothing is merged."},
      "author-association": {"kind": "reason", "plain": "no merge lane vouches for this PR's author; a maintainer merges", "detail": "The PR is ready, but its author is not a collaborator and holds no trusted or merger tier, so no merge lane vouches for them and the hive never merges it unattended. A maintainer approves it (Approve and let hive merge — hive merges on the next tick once CI is green — or Merge PR…), or trusts the author under 👥 Contributors."},
      "author-online": {"kind": "reason", "plain": "the author's clanker or hive is connected, so hive won't take the PR over", "detail": "Adoption is for authors whose clanker or hive has gone offline; this author's is connected, so the hive leaves the PR with them."},
      "behind": {"kind": "reason", "plain": "the branch is behind the base branch", "detail": "The branch is behind the base branch and must be updated before it can merge."},
      "blocker": {"kind": "reason", "plain": "the hive can't do this itself", "detail": "The item is blocked on something the hive cannot do: a permission the GitHub App lacks, or a step only a person may take. No decision clears it; grant the permission (and re-check) or do the step by hand (hivecommons/hive#15099)."},
      "capability": {"kind": "reason", "plain": "the hive can't do this itself", "detail": "The item is blocked on something the hive cannot do: a permission the GitHub App lacks, or a step only a person may take. No decision clears it; grant the permission (and re-check) or do the step by hand (hivecommons/hive#15099)."},
      "verified-done": {"kind": "rule", "plain": "the hive had already verified the issue is done; closed as completed", "detail": "The hive verified this issue is done but had not closed it, and the row asked whether to. The hive closed it as completed; reopen it if work remains."},
      "workflows-handoff": {"kind": "rule", "plain": "handed to the lane whose token can push workflow files", "detail": "The App grants workflows: write. The issue is routed to a capable lane for the next scheduler pass."},
      "capability-gap": {"kind": "rule", "plain": "the GitHub App lacks a permission; deciding cannot clear it", "detail": "The blocker is a missing GitHub App permission (for example `workflows`). Approving a direction would only re-apply needs-human, so the park stays until the owner grants the permission or a person applies the change. A claim that workflow files cannot be pushed is not a gap when the hive checked that it can push them in that repository: the App installation grants `workflows: write` and an enabled lane whose token carries it serves the repository."},
      "capability:workflows-permission": {"kind": "reason", "plain": "the reporting token cannot push workflow changes", "detail": "Check the GitHub App's `workflows: write` grant in App settings and the reporting agent's token tier. The trusted tier carries this permission when the App grants it."},
      "changes-requested": {"kind": "reason", "plain": "a reviewer asked for changes; a new commit is needed", "detail": "A reviewer asked for changes on this branch. Approving cannot override that: only a new commit, or a maintainer merging by hand, moves it."},
      "changes_requested": {"kind": "reason", "plain": "a reviewer asked for changes; a new commit is needed", "detail": "A reviewer asked for changes on this branch. Approving cannot override that: only a new commit, or a maintainer merging by hand, moves it."},
      "checks-failing": {"kind": "reason", "plain": "CI is failing on this branch", "detail": "Required checks are failing on this branch; nothing merges until they are green."},
      "ci-failing": {"kind": "reason", "plain": "CI is failing on this branch", "detail": "Required checks are failing on this branch; nothing merges until they are green."},
      "ci-ratchet": {"kind": "rule", "plain": "a CI hygiene gate, landed as a ratchet", "detail": "A new CI hygiene gate lands as a ratchet: it records today's baseline and fails only on increases, so existing work is never blocked."},
      "ci-red": {"kind": "reason", "plain": "CI is failing on this branch", "detail": "Required checks are failing on this branch; nothing merges until they are green."},
      "close": {"kind": "action", "plain": "closed as completed; its items are tracked by the hive", "detail": "The hive closed the advisory as completed: every item it listed is resolved, or the hive's sweep tracks the rest."},
      "close-as-duplicate": {"kind": "action", "plain": "closed as a duplicate", "detail": "Closed because an older item already tracks the same work."},
      "close-completed": {"kind": "action", "plain": "closed as completed; its items are tracked by the hive", "detail": "The hive closed the advisory as completed: every item it listed is resolved, or the hive's sweep tracks the rest."},
      "close-duplicate": {"kind": "action", "plain": "closed as a duplicate", "detail": "Closed because an older item already tracks the same work."},
      "close-not-now": {"kind": "action", "plain": "declined for now; closed as not planned", "detail": "The hive declined the proposal for now and closed it as not planned, with the reason and what evidence would reopen it."},
      "close-superseded": {"kind": "action", "plain": "closed because another PR carries the work", "detail": "Closed because another PR carries the same work; the author is credited there.", "issue_plain": "closed because another issue carries the work", "issue_detail": "Closed because another issue already tracks the same work; the discussion continues there."},
      "closed": {"kind": "action", "plain": "closed because another PR carries the work", "detail": "Closed because another PR carries the same work; the author is credited there.", "issue_plain": "closed because another issue carries the work", "issue_detail": "Closed because another issue already tracks the same work; the discussion continues there."},
      "comment-decision": {"kind": "action", "plain": "recorded the decision on GitHub", "detail": "The hive posted the decision as a `/hive decision` comment, the way a maintainer would."},
      "conflict": {"kind": "reason", "plain": "the branch conflicts with the base branch", "detail": "The branch has merge conflicts with the base branch; it needs a rebase before anything can merge."},
      "conflicting": {"kind": "reason", "plain": "the branch conflicts with the base branch", "detail": "The branch has merge conflicts with the base branch; it needs a rebase before anything can merge."},
      "contributor-lane:author-association": {"kind": "reason", "plain": "no merge lane vouches for this PR's author; a maintainer merges", "detail": "The PR is ready, but its author is not a collaborator and holds no trusted or merger tier, so no merge lane vouches for them and the hive never merges it unattended. A maintainer approves it (Approve and let hive merge — hive merges on the next tick once CI is green — or Merge PR…), or trusts the author under 👥 Contributors."},
      "contributor-lane:changes-requested": {"kind": "reason", "plain": "a reviewer asked for changes; a new commit is needed", "detail": "A reviewer asked for changes on this branch. Approving cannot override that: only a new commit, or a maintainer merging by hand, moves it."},
      "contributor-lane:sentinel-blocked": {"kind": "reason", "plain": "security-sensitive files changed; a maintainer must approve", "detail": "Security-sensitive files changed. The hive never merges until a maintainer reviews and removes the sentinel label."},
      "contributor-lane:workflow-path": {"kind": "reason", "plain": "the PR edits CI workflow / action files, the workflow boundary guard's rule files, or pinned workflow golden files; the hive will not publish those edits, so it cannot adopt it", "detail": "The PR changes CI workflow / action files, the workflow boundary guard's rule files, or pinned workflow golden files. A workflow or action file would run with this repository's context once pushed to a branch here, and the boundary guard's rule files and golden pins set what that CI enforces, so the hive never publishes those edits on a branch of this repository, whatever the App's permissions. A maintainer pushes the fix to the PR's own branch and merges it, or cherry-picks it onto a maintainer-owned branch, or closes it as superseded."},
      "contributor-offline": {"kind": "rule", "plain": "the author hasn't been reachable since the nudge", "detail": "The PR's author (or their clanker or hive) has been offline since the hive nudged them, so the hive takes the work over instead of waiting. The decision itself names which: the author's clanker, a connected hive, or the author."},
      "covered-by-other-pr": {"kind": "rule", "plain": "a person's or the hive's PR already covers the issue; closed as a duplicate, not adopted", "detail": "Another open PR from a person or from the hive covers the same issue (or a person or the hive holds a live claim on it). Adoption takes over work a contributor abandoned, and this work is not abandoned, so the hive closes the contributor PR as a duplicate with a thank-you note and credit instead of opening a copy beside it. Green first, then earlier-opened only breaks ties between PRs of equal trust."},
      "dco": {"kind": "reason", "plain": "a commit is missing its sign-off", "detail": "A commit on the branch is missing its Developer Certificate of Origin sign-off; the author must sign it off."},
      "dco-missing": {"kind": "reason", "plain": "a commit is missing its sign-off", "detail": "A commit on the branch is missing its Developer Certificate of Origin sign-off; the author must sign it off."},
      "dedupe": {"kind": "rule", "plain": "an older issue already tracks this", "detail": "An older issue already tracks the same work; one thread keeps it moving."},
      "competing-options": {"kind": "rule", "plain": "the issue asks a person to choose between options; the hive does not pick", "detail": "The issue offers competing options and recommends none. Choosing between them is the owner's call, so the hive did not decide: use Give direction to name the option, or reply `/hive decision <option>` on the issue."},
      "recommended-option": {"kind": "rule", "plain": "the issue offers options and recommends one; the hive went with that one", "detail": "The issue asks its owner to choose between options and recommends one. The hive went with the recommended option and named it in the recorded decision, so the agent that claims the issue builds that option, not one it picks itself."},
      "default-approve": {"kind": "rule", "plain": "no special rule applies; the hive took its own recommendation", "detail": "No owner rule singles this issue out, so the hive went with its own recommendation — the reversible choice that keeps work moving."},
      "default-release": {"kind": "rule", "plain": "no special rule applies; a green branch is approved", "detail": "No owner rule holds this PR back; its branch is green and a merge is reversible, so it is approved."},
      "design-proposal": {"kind": "rule", "plain": "a proposal with clear acceptance criteria, accepted as written", "detail": "The proposal states concrete acceptance criteria, so it is accepted as written; anything not stated keeps today's behaviour."},
      "directed": {"kind": "action", "plain": "told the author agent what to change", "detail": "The hive recorded direction for the author agent, which pushes a new commit with that change.", "issue_plain": "gave direction on the issue", "issue_detail": "The hive recorded direction on the issue; the agent that claims it works from that direction."},
      "direction": {"kind": "action", "plain": "told the author agent what to change", "detail": "The hive recorded direction for the author agent, which pushes a new commit with that change.", "issue_plain": "gave direction on the issue", "issue_detail": "The hive recorded direction on the issue; the agent that claims it works from that direction."},
      "dirty": {"kind": "reason", "plain": "the branch conflicts with the base branch", "detail": "The branch has merge conflicts with the base branch; it needs a rebase before anything can merge."},
      "effect-unknown": {"kind": "reason", "plain": "the hive did not say why", "detail": "The hive could not tell from the lane reason why the decision has not taken effect."},
      "fix-then-merge": {"kind": "rule", "plain": "the branch isn't mergeable yet", "detail": "The branch cannot merge as it is (conflicts, red CI or a missing sign-off); the hive told the author agent exactly what to fix."},
      "flaky-test": {"kind": "rule", "plain": "a flaky test, quarantined with a retry", "detail": "The failure is a flaky test: it is quarantined with a retry and a separate deflake task is filed, so it blocks nothing."},
      "re-review-pending": {"kind": "rule", "plain": "the reviewer who asked for changes has to look again; there is nothing left to fix", "detail": "The author pushed after the change request, or the review was requested again, and nothing else is owed on this head. GitHub keeps the old change request blocking until that reviewer reviews again or a maintainer dismisses it, so sending the PR back would give a worker nothing to do. The hive recommends the re-review and keeps the PR parked; it never dismisses a person's review."},
      "reviewer-handoff-maintainer": {"kind": "rule", "plain": "the adjudicator handed this head to a maintainer; the step it named is shown, not sent to a worker", "detail": "The reviewer lane's adjudicator ruled on exactly this head and handed it to a maintainer with one named step (a job only a maintainer can re-run, a fix that belongs on the base branch, and the like). Neither the author nor a worker can take that step, so the hive shows it and keeps the PR parked instead of sending someone to make CI green. Do the step, then reply /hive approve or remove the reviewer-handoff and needs-human labels; a new head voids the hand-off and the ordinary rules apply again."},
      "reviewer-handoff-confirmed": {"kind": "rule", "plain": "the hand-off's step was to confirm the adjudicator's own repair or de-escalation; the hive carried it out", "detail": "The adjudicator's hand-off asked a maintainer to confirm its own repair or de-escalation and reply /hive approve. The head is green with nothing else owed and the needs-human it kept was the hive's own — the one hold /hive approve lifts — so the hive carried that confirmation out itself: reviewer-passed on, reviewer-handoff off, and the head released. The merge still waits on every ordinary gate."},
      "fork-guard-maintainer": {"kind": "rule", "plain": "only a fork-guarded check is red; a maintainer's step, not the author's or the hive's fixer's", "detail": "Every red check on this fork PR refuses it only because its head is in a fork, and nothing else is owed. Neither the author nor the hive's fixer can turn such a check green, since both push to the fork's branch, so the hive hands the PR to neither. It recommends that a maintainer review the change, then do what the check's own message asks (run or admit it for this head, or push the branch to the base repository), or close the PR. The PR stays parked. When other items are owed too, they go to their owner as usual and the direction names the fork-guarded check as the maintainer's step after them."},
      "hive-policy": {"kind": "rule", "plain": "this changes the hive's own rules", "detail": "This changes the hive's own settings, governance or security posture; the hive only recommends and the owner confirms."},
      "hold": {"kind": "reason", "plain": "on hold; the hive does nothing until it is released", "detail": "The PR is on hold. The hive does nothing with it until a person releases the hold.", "issue_detail": "The issue is on hold. No agent claims it until a person releases the hold."},
      "human-changes-requested": {"kind": "reason", "plain": "a reviewer asked for changes; a new commit is needed", "detail": "A reviewer asked for changes on this branch. Approving cannot override that: only a new commit, or a maintainer merging by hand, moves it."},
      "human-merge": {"kind": "reason", "plain": "no merge lane vouches for this PR's author; a maintainer merges", "detail": "The PR is ready, but its author is not a collaborator and holds no trusted or merger tier, so no merge lane vouches for them and the hive never merges it unattended. A maintainer approves it (Approve and let hive merge — hive merges on the next tick once CI is green — or Merge PR…), or trusts the author under 👥 Contributors."},
      "human-only": {"kind": "reason", "plain": "the hive can't do this itself", "detail": "The item is blocked on something the hive cannot do: a permission the GitHub App lacks, or a step only a person may take. No decision clears it; grant the permission (and re-check) or do the step by hand (hivecommons/hive#15099)."},
      "label:needs-human": {"kind": "reason", "plain": "marked needs-human; a person must remove the label", "detail": "The item is marked needs-human: automated fixes ran out or a person flagged it. The hive waits until the label is removed."},
      "labels-add": {"kind": "action", "plain": "added labels", "detail": "The hive added labels to the item."},
      "labels-remove": {"kind": "action", "plain": "removed labels", "detail": "The hive removed labels from the item."},
      "link": {"kind": "action", "plain": "cross-linked a related item", "detail": "The hive left a comment linking a related issue or PR."},
      "llm-delegate": {"kind": "rule", "plain": "decided by the hive's model under the owner's rules", "detail": "No mechanical rule applied, so the hive's model decided under the owner's standing rules; the same safety rails applied."},
      "mergeable-as-is": {"kind": "rule", "plain": "mergeable and green; approved as it is, no adoption", "detail": "The head is mergeable with green CI, so no adoption is needed: the hive approves it as it is, and it merges by the repo's merge path — the merge queue where the hive merges, a person where the repo's auto-merge is off."},
      "needs-human": {"kind": "reason", "plain": "marked needs-human; a person must remove the label", "detail": "The item is marked needs-human: automated fixes ran out or a person flagged it. The hive waits until the label is removed."},
      "no-effect": {"kind": "reason", "plain": "the decision hasn't taken effect", "detail": "The hive recorded this decision, but what it was supposed to cause has not happened within the expected time."},
      "no-new-commit": {"kind": "reason", "plain": "no new commit has been pushed", "detail": "The hive gave direction, but no new commit has been pushed yet."},
      "author-lane-waiting": {"kind": "reason", "plain": "the author lane was told and has not pushed a new commit", "detail": "The hive told the author lane what to change, and that lane has not pushed a new commit on this branch since. It is still the lane's to fix, so nothing is being taken over yet."},
      "author-lane-failed": {"kind": "reason", "plain": "the author lane was told but its run failed", "detail": "The hive told the author lane what to change, and that lane's last run reported an error instead of a new commit. The branch is unchanged; re-run the decision or act on GitHub."},
      "author-lane-missing": {"kind": "reason", "plain": "no author lane carries a direction on this PR", "detail": "The hive recorded a direction, but this PR has no author agent, clanker or fixer to carry it: a person pushed this branch, so the direction has nowhere to go. Leave a changes-requested review on GitHub or fix it by hand."},
      "author-lane-new-commit": {"kind": "reason", "plain": "a new commit landed since the ask", "detail": "The author lane pushed a new commit after the direction was recorded, so the ask was carried out. Any stall is now about CI on the new head, not about the author being silent."},
      "not-closed-yet": {"kind": "reason", "plain": "the close didn't land", "detail": "The hive decided to close it, but it is still open; the close call did not land."},
      "not-merged-yet": {"kind": "reason", "plain": "the merge queue hasn't merged it", "detail": "The hive approved it but the merge queue has not merged it; its lane reason says what still blocks it."},
      "not-now": {"kind": "action", "plain": "declined for now; closed as not planned", "detail": "The hive declined the proposal for now and closed it as not planned, with the reason and what evidence would reopen it."},
      "one-pr-per-issue": {"kind": "rule", "plain": "two PRs fix the same issue; the merge queue keeps one", "detail": "Two open PRs declare the same closing issue. The merge queue carries one PR per issue — a green head first, then the earlier-opened — and the other closes as superseded with credit."},
      "operator-action": {"kind": "action", "plain": "told the spoke owner what to do; nothing for an agent here", "detail": "The hive named the spoke owner and the one action they take (for example re-authenticate the provider). The item stays parked, gets no approved-direction, and clears when the report stops recurring."},
      "owner-only": {"kind": "rule", "plain": "only the hive owner can do this", "detail": "This needs a secret, token or organization permission that only the hive owner holds; the hive cannot do it for you."},
      "owner_only": {"kind": "rule", "plain": "only the hive owner can do this", "detail": "This needs a secret, token or organization permission that only the hive owner holds; the hive cannot do it for you."},
      "park-label-stuck": {"kind": "reason", "plain": "waiting for your decision; the park label is still on the issue", "detail": "The hive approved the issue and applied approved-direction, but the stage/045-needs-decision park label was never removed, so the scanner still skips the issue. Lift the park (it removes the label through the hive's audited label path) or re-evaluate the issue so the stage engine re-reads it."},
      "person-only": {"kind": "rule", "plain": "only a person can answer this; the hive keeps it parked for the owner", "detail": "The ask is a person's alone: a security review routed the change to a person, or the issue carries the human-only marker or label. A default approve would hand it to an agent that cannot act on it, so the hive labels it needs-owner and leaves it parked until a person decides or closes it."},
      "prefer-contributor": {"kind": "rule", "plain": "a contributor's PR and a hive PR do the same work", "detail": "A contributor's PR and a hive-authored PR cover the same work; the hive prefers the contributor's when it is mergeable and current."},
      "proposal-approve-evidence": {"kind": "rule", "plain": "a proposal backed by an incident or a repeated class; approved", "detail": "The hive-filed proposal names an incident it would have prevented, or prior instances of the same class fixed one at a time, so its cost is justified and it is approved as proposed."},
      "proposal-not-now": {"kind": "rule", "plain": "a hive-filed proposal with no incident or recurrence behind it; declined for now", "detail": "The proposal shows neither an incident it would have prevented nor a repeated class it would end, so its value is speculative. The hive declines it for now and closes it as not planned; re-propose with evidence."},
      "quarantine-flaky": {"kind": "action", "plain": "quarantined the flaky test", "detail": "The flaky test is quarantined with a retry and a deflake task is filed."},
      "rail-hold": {"kind": "rule", "plain": "the item is on hold", "detail": "The item carries the hold label; the hive never acts on a held item until a person releases the hold."},
      "ready-for-human-merge": {"kind": "reason", "plain": "no merge lane vouches for this PR's author; a maintainer merges", "detail": "The PR is ready, but its author is not a collaborator and holds no trusted or merger tier, so no merge lane vouches for them and the hive never merges it unattended. A maintainer approves it (Approve and let hive merge — hive merges on the next tick once CI is green — or Merge PR…), or trusts the author under 👥 Contributors."},
      "rebase-then-merge": {"kind": "rule", "plain": "only conflicts block it; a rebase then merge", "detail": "Conflicts are the only blocker. The unattended rebase-then-merge path lands with hivecommons/hive#15104; until then the ladder records this rung and moves on."},
      "recommend-only": {"kind": "action", "plain": "recommended only; a person confirms", "detail": "The hive only recommended; the item stays parked until a person confirms."},
      "recommended": {"kind": "action", "plain": "recommended only; a person confirms", "detail": "The hive only recommended; the item stays parked until a person confirms."},
      "red": {"kind": "reason", "plain": "CI is failing on this branch", "detail": "Required checks are failing on this branch; nothing merges until they are green."},
      "refused": {"kind": "action", "plain": "did not decide", "detail": "The hive did not decide this item; its safety rails stopped it (for example, the item is on hold)."},
      "reporter-trust": {"kind": "rule", "plain": "the hold on an unknown reporter is cleared because the fix is sound", "detail": "The PR was held until the reporter's trust was known; its fix is green and mergeable, so the hold is cleared."},
      "request_changes": {"kind": "reason", "plain": "a reviewer asked for changes; a new commit is needed", "detail": "A reviewer asked for changes on this branch. Approving cannot override that: only a new commit, or a maintainer merging by hand, moves it."},
      "requires_human": {"kind": "reason", "plain": "marked needs-human; a person must remove the label", "detail": "The item is marked needs-human: automated fixes ran out or a person flagged it. The hive waits until the label is removed."},
      "return-to-author": {"kind": "rule", "plain": "a person pushed this PR; the hive asked them, not adopted it", "detail": "The PR was pushed by a person (author/human or one of this hive's owners), so the hive never adopts it. It told the author by name what to fix (rebase, sign-off, CI) and relayed the reviewer's question."},
      "return-to-contributor": {"kind": "rule", "plain": "the author's clanker or hive is connected; returned to them with the fix list", "detail": "The author's clanker or hive is connected (or has picked the rework up), so the hive hands the PR back to them with the exact fix list instead of adopting it."},
      "review-backlog": {"kind": "rule", "plain": "the PR closed without merging, so the issue stays open", "detail": "The fixing PR closed unmerged; the issue stays open and is re-triaged rather than auto-closed."},
      "reviewer-verdict:request_changes": {"kind": "reason", "plain": "a reviewer asked for changes; a new commit is needed", "detail": "A reviewer asked for changes on this branch. Approving cannot override that: only a new commit, or a maintainer merging by hand, moves it."},
      "security-read-only-scopes": {"kind": "rule", "plain": "the security hold was only an added read-only workflow permission; proved from the diff and released", "detail": "The security review handed this PR to a person only because the workflow newly grants a permission at read level. The hive proved from the diff that read-level permission lines are the entire change — never write, never id-token, no triggers, no new actions — that every other perspective approved, and that checks are green, so it released the hold itself. The decision text and the audit row name the exact permission lines. Off unless the operator turns on decisions.delegate.requires_human_default_approve.read_only_scopes."},
      "self-decision-read-as-changes": {"kind": "reason", "plain": "hive's own decision comment was read as a reviewer asking for changes", "detail": "The merge queue read the hive's own `/hive decision` comment as a reviewer asking for changes, so the decision blocked the PR it meant to advance (hivecommons/hive#14822). A new commit or a maintainer merge clears it."},
      "selfreport-operator-action": {"kind": "rule", "plain": "a spoke self-report only its operator can fix; not code work", "detail": "The issue is a fleet self-report (expired login, credentials, disk, network, App setup) whose remedy is on the reporting spoke. The hive tells that spoke's owner what to do and keeps it out of the actionable set; no agent is sent to code."},
      "sentinel": {"kind": "reason", "plain": "security-sensitive files changed; a maintainer must approve", "detail": "Security-sensitive files changed. The hive never merges until a maintainer reviews and removes the sentinel label."},
      "sentinel-alert": {"kind": "reason", "plain": "security-sensitive files changed; a maintainer must approve", "detail": "Security-sensitive files changed. The hive never merges until a maintainer reviews and removes the sentinel label."},
      "sentinel-blocked": {"kind": "reason", "plain": "security-sensitive files changed; a maintainer must approve", "detail": "Security-sensitive files changed. The hive never merges until a maintainer reviews and removes the sentinel label."},
      "sentinel-trusted": {"kind": "rule", "plain": "security-sensitive files changed, but the author is trusted", "detail": "Security-sensitive files changed; because the author is trusted the hive approved, but a person must still remove the sentinel label before it merges."},
      "sentinel-untrusted": {"kind": "rule", "plain": "security-sensitive files changed; a maintainer must approve", "detail": "Security-sensitive files changed in a PR from an author without write access; a maintainer must review and approve it."},
      "small-low-risk": {"kind": "rule", "plain": "a small, low-risk change on a green branch", "detail": "The change is small and low-risk (docs, CI pins, text, workflow hygiene) and CI is green, so it is approved."},
      "still-parked": {"kind": "reason", "plain": "the item is still waiting on a person", "detail": "The item is still parked for a person's decision; the recorded decision did not move it."},
      "supersede": {"kind": "action", "plain": "close this PR and open a fresh hive-authored PR with the same commits", "detail": "Supersede means the hive closes this PR and opens a fresh hive-authored PR carrying the same commits and sign-off, then finishes it itself."},
      "supersede-now": {"kind": "action", "plain": "close this PR and open a fresh hive-authored PR with the same commits", "detail": "Supersede means the hive closes this PR and opens a fresh hive-authored PR carrying the same commits and sign-off, then finishes it itself."},
      "superseded": {"kind": "action", "plain": "closed because another PR carries the work", "detail": "Closed because another PR carries the same work; the author is credited there.", "issue_plain": "closed because another issue carries the work", "issue_detail": "Closed because another issue already tracks the same work; the discussion continues there."},
      "trusted-author-change-request": {"kind": "rule", "plain": "a change request on a trusted author's own PR; the hive posts it itself, never a note to the author", "detail": "The PR was pushed by a trusted author (one of this hive's owners, or a writer on the repository), so the person a change request would go to is the owner the dialog asks. The hive posts the change request itself, in its own words, and records the direction for the author's own agent to carry; if nothing carries it, the takeover clock takes the work over. Nobody is asked to approve a note to themselves (hivecommons/hive#27736)."},
      "untrusted-author": {"kind": "reason", "plain": "no merge lane vouches for this PR's author; a maintainer merges", "detail": "The PR is ready, but its author is not a collaborator and holds no trusted or merger tier, so no merge lane vouches for them and the hive never merges it unattended. A maintainer approves it (Approve and let hive merge — hive merges on the next tick once CI is green — or Merge PR…), or trusts the author under 👥 Contributors."},
      "workflow-path": {"kind": "reason", "plain": "the PR edits CI workflow / action files, the workflow boundary guard's rule files, or pinned workflow golden files; the hive will not publish those edits, so it cannot adopt it", "detail": "The PR changes CI workflow / action files, the workflow boundary guard's rule files, or pinned workflow golden files. A workflow or action file would run with this repository's context once pushed to a branch here, and the boundary guard's rule files and golden pins set what that CI enforces, so the hive never publishes those edits on a branch of this repository, whatever the App's permissions. A maintainer pushes the fix to the PR's own branch and merges it, or cherry-picks it onto a maintainer-owned branch, or closes it as superseded."},
    };
