
    // Segment list for one item: path segments with done/active state plus a
    // detour badge when the item sits on a side stage, and the merged end-cap.
    // ctx.trains (how many trains the page draws) lets a queue word name
    // its train when there is more than one.
    function stageTrackerSegments(item, stages, nowMs, ctx) {
      const trains = ctx && ctx.trains;
      const byNum = {};
      (stages || []).forEach(st => { byNum[st.number] = st; });
      const cur = Number(item.stage) || 0;
      const curStage = byNum[cur] || {};
      const anchor = stageTrackerAnchor(cur, stages, item.via_pr ? 'pr' : item.kind, item);
      const terminal = anchor >= STAGE_TRACKER_TERMINAL;
      // A 071 / 072 row whose author has pushed is back with the hive: the
      // chevron reads the column's own word ("CI / Review"), not "Needs
      // @author" (hivecommons/hive#15784). Guarded: the harnesses load by name.
      const pushedBack = (cur === 71 || cur === 72) && typeof stageTrackerPushedBack === 'function' && stageTrackerPushedBack(item);
      // 005-excluded is the Open column's own state, not a detour: it must
      // draw like any other open row, never as a badge on Open.
      const detour = (!terminal && !pushedBack && STAGE_TRACKER_PATH.indexOf(cur) < 0 && cur !== 5 && cur !== STAGE_TRACKER_TRIAGE_NEEDED && cur !== STAGE_TRACKER_POSSIBLY_EXISTS && cur !== STAGE_TRACKER_OPEN_FOR_DISCUSSION && cur !== 40 && cur !== 60 && cur !== STAGE_TRACKER_PRE_MERGE_SOAK && cur !== 100)
        ? { text: (cur === STAGE_TRACKER_HUMAN_GATED && typeof stageTrackerTrainWord === 'function' && stageTrackerTrainWord(item)) || (cur === STAGE_TRACKER_READY_FOR_HUMAN_MERGE && item.manual_merge ? stageTrackerManualMergeWord(item) : (cur === STAGE_TRACKER_HUMAN_GATED && stageTrackerUnauthorizedWord(item)) || (typeof stageTrackerBlockerWord === 'function' && cur === STAGE_TRACKER_ISSUE_NEEDS_DECISION && stageTrackerBlockerWord(item)) || ((cur === STAGE_TRACKER_ADOPTED_BY_HIVE || (cur === STAGE_TRACKER_HUMAN_GATED && item.adopted_by_state)) && stageTrackerAdoptedWord(item)) || (cur === STAGE_TRACKER_READY_FOR_HUMAN_MERGE && stageTrackerReadyForHumanWord(item, STAGE_TRACKER_ACTIVE_WORD[cur] || curStage.short || curStage.label || String(cur))) || (STAGE_TRACKER_ACTIVE_WORD[cur] || curStage.short || curStage.label || String(cur))) } : null;
      if (detour && cur === 70 && typeof stageTrackerFixingWord === 'function') detour.text = stageTrackerFixingWord(item, detour.text);
      // A human gate (sentinel alert, hold label, a reviewer's question, a
      // needs-decision park) is never a chevron word: the bar lights the
      // real stage with the amber ham-human-gated outline and the one
      // human-gate pill beside it names the reasons and carries the verbs
      // (hivecommons/hive#17470: "needs human, approve, let hive decide all
      // in the same line"). A 085 PR that is merge-ready still anchors at
      // the Merge queue column and reads that column's own word there.
      if (detour && cur === STAGE_TRACKER_NEEDS_DECISION && (item.kind === 'pr' || item.via_pr) && detour.text === STAGE_TRACKER_ACTIVE_WORD[cur]) {
        detour.text = String((byNum[anchor] || {}).short || (byNum[anchor] || {}).label || detour.text);
        detour.gate = true;
      }
      if (detour && (cur === 71 || cur === 72) && typeof stageTrackerReturnedWord === 'function') {
        detour.text = stageTrackerReturnedWord(item, detour.text);
      }
      const code = item.code_activity;
      const codeMatches = code && String(code.head || '') === String(item.head || '');
      const codeObserved = codeMatches && code.observed_at ? Date.parse(code.observed_at) : NaN;
      const activityFreshMS = 2 * 60 * 1000;
      const clock = Number(nowMs) || Date.now();
      const codeWorking = codeMatches && code.source === 'fix-dispatch+successful-edit+verified-git-worktree' && code.active && Number.isFinite(codeObserved) && codeObserved <= clock && clock - codeObserved <= activityFreshMS;
      const codeCaption = codeMatches ? (!codeWorking && code.state === 'fixing' ? 'Fix task assigned · activity unknown' : (code.state === 'fixing' ? String(code.caption || '').replace(/^Fixing\b/, 'Remediating') : code.caption)) : 'Code activity unknown';
      if (detour && !code && cur === 70) detour.text = 'Waiting for fixer · activity unknown';
      if (detour && code && [70, 71, 72].includes(cur)) detour.text = codeCaption || detour.text;
      if (detour && code && cur === 74 && codeWorking) detour.text += ' · ' + codeCaption;
      if (detour && code && cur === 74 && !codeWorking) {
        if (detour.text === 'Adopting · fixer resolving conflicts') detour.text = 'Adopted repair' + (Number(item.adopted_by) ? ' → #' + Number(item.adopted_by) : '');
        detour.text += ' · activity unknown';
      }
      const segs = STAGE_TRACKER_PATH.map(n => {
        const st = n === 0 ? { label: 'Open', short: 'Open', description: 'Open, not yet in a stage' } : (byNum[n] || {});
        let state = 'todo';
        if (terminal || n < anchor) state = 'done';
        else if (n === anchor) state = 'active';
        // The lit column's tooltip names the real stage (030 vs 040, 060 vs
        // 080) — for a detour too: a 085 row lights the 080 column, and its
        // hover must say "Needs human decision", not borrow the column's
        // "Awaiting merge admission" text (hivecommons/hive#14821, #14822
        // read as 080 with "Next move: human").
        const tipStage = (state === 'active' && curStage.label) ? curStage : st;
        let word = state === 'active' && STAGE_TRACKER_ACTIVE_WORD[cur] ? STAGE_TRACKER_ACTIVE_WORD[cur] : (st.short || st.label || String(n));
        if (state === 'active' && n === 50) word = 'CI + Review';
        if (state === 'active' && n === 10 && cur === 10 && typeof stageTrackerTrackingWord === 'function') { const tw = stageTrackerTrackingWord(item); if (tw) word = tw; }
        // 015 with an open contributor PR names it (hivecommons/hive#19843).
        if (state === 'active' && cur === 15 && typeof stageTrackerTriagePRSuffix === 'function') word += stageTrackerTriagePRSuffix(item);
        if (state === 'active' && n === 30 && cur === 70 && !codeWorking) word = 'PR in progress';
        // A merge-train member's word is its place in the train (#15117).
        if (state === 'active' && !detour && n > 0 && typeof stageTrackerTrainWord === 'function') { const tw = stageTrackerTrainWord(item, trains); if (tw) word = tw; }
        // A PR the hive is rebasing (the train's or the fixer's episode)
        // reads "Rebasing · attempt 1/2" in the CI / Review column it sits
        // in (hive#15825) — its head has no CI yet, so no merge-queue word.
        if (state === 'active' && !detour && n > 0 && n < 80 && item.rebase && item.rebase.text && !(typeof stageTrackerTrain === 'function' && stageTrackerTrain(item))) word = String(item.rebase.text);
        if (state === 'active' && n === 30 && code && code.state === 'fixing') word = codeCaption;
        const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
        // An issue a person must move (held by a hive gate, for one)
        // reads "Needs human" in the Open column and shows the later stages
        // as not applicable, never as a stalled strip.
        const openNeedsHuman = n === 0 && state === 'active' && !detour && typeof stageTrackerOpenNeedsHuman === 'function' && stageTrackerOpenNeedsHuman(item);
        // An unclaimed issue at 010 can also be parked on a person. Keep
        // other stages' specific words (triage, decision, PR activity).
        const actionableNeedsHuman = n === 10 && cur === 10 && state === 'active' && !detour && item.kind === 'issue' && item.needs_human === true && typeof stageTrackerNeedsHumanWhyOf === 'function' && !!stageTrackerNeedsHumanWhyOf(item);
        // The Open word names the row's own reason through the shared helper
        // (stage/005 included): held, blocked, a tracker/umbrella, or the
        // filter that sidelined it. Without the helper (a harness lifting
        // this function alone) the modifier checks below are the fallback.
        let openQualifier = n === 0 && state === 'active' && !detour && !openNeedsHuman && typeof stageTrackerOpenQualifier === 'function' ? stageTrackerOpenQualifier(item) : '';
        // A stage-0 row keeps its old two qualifiers; the wider vocabulary
        // (tracker, filtered, RFC) is the excluded bucket's.
        if (cur !== 5 && openQualifier !== 'hold' && openQualifier !== 'blocked') openQualifier = '';
        const openHold = n === 0 && state === 'active' && !openNeedsHuman && (openQualifier === 'hold' || mods.indexOf('hold') >= 0);
        // hold is a human instruction, so it wins over blocked when both are present.
        const openBlocked = n === 0 && state === 'active' && !openNeedsHuman && !openHold && (openQualifier === 'blocked' || mods.indexOf('blocked') >= 0);
        // A draft PR with no stage is the author's, not the hive's: the
        // Open word says so, muted, and it never tints stale (#14572).
        const openDraft = n === 0 && state === 'active' && !openNeedsHuman && !openHold && !openBlocked && mods.indexOf('draft') >= 0;
        // 000-new: the payload says nothing has placed the item yet and
        // names who moves it next (hivecommons/hive#15094).
        const openNew = n === 0 && state === 'active' && !openNeedsHuman && !openHold && !openBlocked && !openDraft && typeof stageTrackerNewState === 'function' && !!stageTrackerNewState(item);
        const advisory = n === 0 && state === 'active' && !openNeedsHuman && !openHold && !openBlocked && typeof stageTrackerAdvisoryOf === 'function' ? stageTrackerAdvisoryOf(item) : null;
        // An issue waiting on a maintainer's triage says so in the column
        // (hivecommons/hive#15437 read "New" while the caption held the ask).
        const openTriage = n === 0 && state === 'active' && !openNeedsHuman && !openHold && !openBlocked && !openDraft && !advisory && typeof stageTrackerOpenTriageNeeded === 'function' && stageTrackerOpenTriageNeeded(item);
        if (openNeedsHuman || actionableNeedsHuman) word = STAGE_TRACKER_NEEDS_HUMAN_WORD;
        else if (openQualifier && typeof stageTrackerOpenWord === 'function') word = stageTrackerOpenWord(item);
        else if (openHold) word = 'Open · hold';
        else if (openBlocked) word = 'Open · blocked';
        else if (advisory) word = advisory.chip || 'Advisory · read & close';
        else if (openDraft) word = 'Draft';
        else if (openTriage) word = 'Triage needed' + (typeof stageTrackerTriagePRSuffix === 'function' ? stageTrackerTriagePRSuffix(item) : '');
        else if (openNew) word = 'New';
        // A plain, blocked or draft Open step (no stage label, not held)
        // says how long it has sat there, from the same instant the since
        // column shows — a stale blocked item is exactly what should stand
        // out. An advisory never does: nothing waits on it.
        let openSince = null;
        if (n === 0 && state === 'active' && !openHold && !advisory && !detour && nowMs) {
          const os = stageTrackerOpenSince(item);
          if (os.ms) { word += ' · since ' + stageTrackerShortAgo(nowMs - os.ms); openSince = Object.assign({ stale: !openDraft && !openNeedsHuman && nowMs - os.ms > STAGE_TRACKER_OPEN_STALE_DAYS * 86400000 }, os); }
        }
        // An issue parked on a blocker whose strip a human's covering PR
        // drives (via_pr): the issue's own column keeps the blocker in
        // view — "Blocked · App lacks workflows permission 👤" — rather
        // than reading as a passed step (hivecommons/docs#612 under #620).
        const blockerNote = state === 'done' && n === STAGE_TRACKER_ISSUE_DECISION_COLUMN && item.via_pr && item.kind === 'issue' && item.blocker && typeof stageTrackerBlockerWord === 'function' && (item.needs_human === true || (typeof stageTrackerItemNeedsHuman === 'function' && stageTrackerItemNeedsHuman(item))) ? stageTrackerBlockerWord(item) : '';
        return { number: n, code: n ? String(n).padStart(3, '0') : '', short: word, blockerNote, label: (typeof stageTrackerStageName === 'function' && (stageTrackerStageName(tipStage) || stageTrackerStageName(st))) || tipStage.label || st.label || String(n), description: tipStage.description || st.description || '', state, terminal: false, detour: n === anchor ? detour : null, hold: openHold, needsHuman: openNeedsHuman || actionableNeedsHuman, na: n > 0 && anchor === 0 && !terminal && typeof stageTrackerOpenNeedsHuman === 'function' && stageTrackerOpenNeedsHuman(item), blocked: openBlocked, draft: openDraft, isNew: openNew && !advisory, advisory: !!advisory, openSince };
      });
      segs.push({ number: STAGE_TRACKER_TERMINAL, code: '', short: 'Merged', label: 'Merged', description: 'Merged — the pipeline is complete', state: terminal ? 'active' : 'todo', terminal, cap: true, detour: null });
      return segs;
    }

    const STAGE_TRACKER_MOD_PRIORITY = ['stalled', 'regressed', 'hold', 'unauthorized', 'needs-human', 'needs-decision', 'needs-triage', 'possible-dupe', 'needs-rebase', 'blocked', 'draft'];
    // hive:unauthorized reads "hive bot lacks permission", never "unauthorized": the App
    // installation is missing a permission, nobody did anything illegitimate (hivecommons/hive#16639).
    const STAGE_TRACKER_MOD_TEXT = { 'needs-decision': 'needs human decision', 'needs-triage': 'triage needed', 'possible-dupe': 'possible dupe', unauthorized: 'hive bot lacks permission' };
    // The draft pill and the Draft chevron explain themselves on hover: no
    // maintainer action is pending, the lanes resume when the author is ready.
    const STAGE_TRACKER_DRAFT_TIP = 'Draft PR — hive review and merge lanes skip drafts until the author marks it ready for review.';
    // 16-unit monochrome stroke icons, one per strip column (and the two kinds).
    // History (the right-most column): a clock face with a counter-clockwise
    // arrow — the row's decisions and actions, never a "done" mark (owner,
    // 2026-10-28: the ✓ read as passed). One path (`history` below), shared
    // by the column header, the unmerged cap chevron and the acted badge.
    const STAGE_TRACKER_ICONS = {
      0: '<circle cx="8" cy="8" r="5"/>',
      10: '<path d="M9 1 3 9h4l-1 6 6-8H8z"/>',
      20: '<rect x="3" y="7" width="10" height="7" rx="1"/><path d="M5 7V5a3 3 0 0 1 6 0v2"/>',
      30: '<circle cx="4" cy="3" r="1.5"/><circle cx="4" cy="13" r="1.5"/><circle cx="12" cy="5" r="1.5"/><path d="M4 4.5v7M12 6.5c0 3-8 1-8 4"/>',
      40: '<circle cx="4" cy="3" r="1.5"/><circle cx="4" cy="13" r="1.5"/><circle cx="12" cy="12" r="1.5"/><path d="M4 4.5v7M4 6c0 3 6 2 6.5 5"/>',
      // Column 50 splits into two tracks: CI wears a flask (checks run, no
      // verdict implied), Review keeps the eye. The eye alone on both read
      // as one duplicated glyph (operator, 2026-11-03).
      50: '<path d="M1 8s2.5-5 7-5 7 5 7 5-2.5 5-7 5-7-5-7-5z"/><circle cx="8" cy="8" r="2"/>',
      ci: '<path d="M5.5 1.5h5M6.5 1.5v4.6L2.6 12.9a1 1 0 0 0 .9 1.6h9a1 1 0 0 0 .9-1.6L9.5 6.1V1.5"/><path d="M4.4 10.5h7.2"/>',
      // Merge queue: the same merge sign as the column header and train chip
      // (STAGE_TRACKER_TRAIN_ICON_PATH in tracker-words.js; a test keeps them equal).
      80: '<path stroke-width="2" d="M6 14.5V3M3 6l3-3 3 3M13 14.5c0-3.8-3.4-4.6-7-6.5"/>',
      100: '<path d="M3 5h10M3 8h10M3 11h10"/>',
      110: '<path d="M3 8l3 3 7-7"/>',
      // Where an item came from: a dot, the path away from it, the place it reached.
      provenance: '<circle cx="3" cy="13" r="1.75" fill="currentColor" stroke="none"/><path d="M5.5 13H11a2.5 2.5 0 0 0 0-5H5a2.5 2.5 0 0 1 0-5h4"/><circle cx="12" cy="3" r="2"/>',
      history: '<path d="M2 8a6 6 0 1 0 6-6 6.5 6.5 0 0 0-4.5 1.83L2 5.33"/><path d="M2 2v3.33h3.33"/><path d="M8 4.67V8l2.67 1.33"/>',
      issue: '<circle cx="8" cy="8" r="6"/><circle cx="8" cy="8" r="1.5"/>',
      human: '<circle cx="8" cy="5" r="3"/><path d="M2.5 14.5a5.5 5.5 0 0 1 11 0"/>',
      clanker: '<rect x="3" y="5" width="10" height="8" rx="1.5"/><path d="M8 5V2M5 2h6"/><circle cx="6" cy="9" r="0.9"/><circle cx="10" cy="9" r="0.9"/>',
      // A contributor's relay: a mast sending both ways, unlike the robot head
      // of a worker loop.
      relay: '<circle cx="8" cy="6" r="1.4"/><path d="M8 7.4V14M5.2 14h5.6M4.6 9.2a4.5 4.5 0 0 1 0-6.4M11.4 9.2a4.5 4.5 0 0 0 0-6.4"/>',
      hive: '<path d="M8 1.5 13.6 4.75v6.5L8 14.5 2.4 11.25v-6.5z"/>',
      // A non-hive automation account (github-actions[bot], renovate): a cog,
      // distinct from the clanker's robot head.
      bot: '<circle cx="8" cy="8" r="2.2"/><path d="M8 1.5v2M8 12.5v2M1.5 8h2M12.5 8h2M3.4 3.4l1.4 1.4M11.2 11.2l1.4 1.4M3.4 12.6l1.4-1.4M11.2 4.8l1.4-1.4"/>',
      // No producer was recorded for this item: a question mark, deliberately
      // unlike the person, robot, hive or cog, so "unknown" never reads as a
      // confident actor (tracker-row-producer.js).
      unknown: '<circle cx="8" cy="8" r="6"/><path d="M6.1 6.2a2 2 0 1 1 2.7 1.9c-.5.2-.8.6-.8 1.2v.4"/><circle cx="8" cy="11.6" r="0.7"/>',
      pr: '<circle cx="4" cy="3" r="1.5"/><circle cx="4" cy="13" r="1.5"/><circle cx="12" cy="13" r="1.5"/><path d="M4 4.5v7M12 11.5V7a2 2 0 0 0-2-2H8"/>',
      // Merge-gate cues (#15073): sweep = two arrows chasing (spins while
      // hive's sweep is on the PR); wait = a clock (waiting for the next pass).
      sweep: '<path d="M13.5 8a5.5 5.5 0 0 1-9.6 3.7M2.5 8a5.5 5.5 0 0 1 9.6-3.7"/><path d="M12.5 1.5v3h-3M3.5 14.5v-3h3"/>',
      wait: '<circle cx="8" cy="8" r="6"/><path d="M8 4.5V8l2.5 1.5"/>',
    };
    // label is exposed to assistive tech only (aria-label, no <title>): hover
    // text in a tracker row belongs to the links, titles and the lit chevron.
    function stageTrackerIcon(key, cls, label) {
      const body = STAGE_TRACKER_ICONS[key];
      if (!body) return '';
      return `<svg class="${cls}" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"${label ? ` role="img" aria-label="${esc(label)}"` : ' aria-hidden="true"'}>${body}</svg>`;
    }

    // The covering PR's base_ref badge, shared by the sub-row and single-PR refs.
    function stageTrackerBaseRefBadge(lp) {
      return lp.base_ref ? ` <span class="ham-badge">${esc(lp.base_ref)}</span>` : '';
    }

    // "[author icon] #N title" for the PR in progress column of the title line.
    // tip, when given, replaces the default "title / Author" hover text.
    // showTitle=false leaves the title off: a PR-only row draws it on the
    // row's own full-width title line instead of inside this chip.
    function stageTrackerPRRef(number, url, authorKind, author, title, tip, showTitle) {
      const ak = authorKind || 'hive';
      const who = ak + (author ? ' · @' + author : '');
      const titleSpan = showTitle !== false && title ? `<span class="ham-pr-title">${esc(title)}</span>` : '';
      // A clanker's contributor face stands where the robot glyph was: the
      // link names the item, the face names whose relay is on it (operator
      // ask, 2026-12). No login -> the glyph, exactly as before.
      const authorCls = 'ham-author-ico ham-author-' + esc(ak);
      const authorIco = typeof clankerFace === 'function' ? clankerFace(ak, author, authorCls, who) : stageTrackerIcon(ak, authorCls, who);
      // Only a glyph accepts the per-person <title>; a face keeps its own.
      const ico = typeof stageTrackerWithPersonCard === 'function' ? stageTrackerWithPersonCard(authorIco, author) : authorIco;
      return `<a class="ham-pr-ref" href="${esc(url || '#')}" target="_blank" rel="noopener" title="${esc(tip || ((title ? title + '\n' : '') + 'Author: ' + who))}">${ico}<span class="ham-pr-num">#${Number(number) || 0}</span>${titleSpan}</a>`;
    }

    // Rendered size of the issue slot's face, in CSS pixels. It matches the
    // .ham-kind-ico glyph it replaces (12px), so an issue row's height does not
    // change when a face stands in for the glyph.
    const STAGE_TRACKER_ISSUE_FACE_PX = 12;

    // The issue slot's leading glyph: the holder's clanker face when the issue
    // is held by one, else the issue glyph exactly as before. The issue ref is
    // a different call site from stageTrackerPRRef, so it needs its own entry
    // point into clankerFace (operator, 2026-12).
    //
    // The holder leads, because that is who is working the issue; an unclaimed
    // issue filed BY a clanker falls back to its author. Both carry a login, so
    // a contributor id (c-<hex>) alone is never turned into a face.
    function stageTrackerIssueLeadActor(item) {
      const c = typeof stageTrackerClaimant === 'function' ? stageTrackerClaimant(item) : null;
      if (c && c.login && typeof stageTrackerClaimantIconKind === 'function') {
        return { kind: stageTrackerClaimantIconKind(c), login: String(c.login), holder: c };
      }
      const kind = String((item && item.author_kind) || '');
      const login = String((item && item.author) || '').replace(/^@/, '');
      return kind === 'clanker' && login ? { kind: 'clanker', login, holder: null } : null;
    }
    function stageTrackerIssueLeadLabel(item) {
      const actor = stageTrackerIssueLeadActor(item);
      if (!actor || actor.kind !== 'clanker') return '';
      if (actor.holder && typeof stageTrackerClaimantLine === 'function') return stageTrackerClaimantLine(actor.holder);
      return 'Filed by @' + actor.login + "'s clanker";
    }
    function stageTrackerIssueLeadIcon(item) {
      const actor = stageTrackerIssueLeadActor(item);
      if (actor && actor.kind === 'clanker' && typeof clankerFace === 'function') {
        const face = clankerFace('clanker', actor.login, 'ham-kind-ico', stageTrackerIssueLeadLabel(item), STAGE_TRACKER_ISSUE_FACE_PX);
        // The same card every other face opens; the claim line rides it as
        // context instead of being a second, one-off title.
        if (typeof actorCardAttach === 'function' && typeof actorCardForLogin === 'function') {
          const card = actorCardForLogin(actor.login, {
            kind: 'clanker',
            extra: actor.holder ? stageTrackerClaimantLine(actor.holder) : '',
          });
          if (typeof actorCardText === 'function' && actorCardText(card)) return actorCardAttach(face, card);
        }
        return face;
      }
      return stageTrackerIcon('issue', 'ham-kind-ico');
    }

    // Author kind of whoever must move on the item's current stage ('' = none).
    // The server's stage_actor {kind, login, since, why} is the source of
    // truth when present (kind 'none' → no icon); the stage-table heuristic
    // below only serves payloads from an older server.
    const STAGE_TRACKER_ACTOR_NONE = 'none';
    const STAGE_TRACKER_NOBODY_LEAD = 'no one is working on this right now';
    function stageTrackerStageActor(item) {
      const sa = item && item.stage_actor;
      return sa && typeof sa === 'object' && sa.kind ? sa : null;
    }
    // The login whose face stands for the next mover: stage_actor's login, but
    // only when stage_actor is the same kind the chevron shows. The stage-0
    // "new" path can name the author's kind while stage_actor is someone
    // else, and a face must never show the wrong account. '' -> the glyph.
    function stageTrackerActorFaceLogin(item, actorKind) {
      const sa = stageTrackerStageActor(item);
      if (sa && String(sa.kind) === String(actorKind) && sa.login) return String(sa.login);
      // A claimant-driven stage (the "Claimed" chevron, stage 20) gets its kind
      // from claimant_kind while stage_actor is usually absent, so the login has
      // to come from the holder. Without this the chevron showed the robot glyph
      // for every claimed item even though its tooltip named the holder.
      const c = typeof stageTrackerClaimant === 'function' ? stageTrackerClaimant(item) : null;
      if (c && c.login && typeof stageTrackerClaimantIconKind === 'function' &&
          String(stageTrackerClaimantIconKind(c)) === String(actorKind)) return String(c.login);
      return '';
    }
    // The hover / accessible name of the next mover's icon. On a row a live
    // holder works (the payload's live_holder, set on a held 070/072 PR) the
    // face is the holder's, so it says who is remediating in the words the
    // left menu groups by: "Remediating: @alice's scanner clanker"
    // (hivecommons/hive#25986). The name is used only when the face drawn is
    // that holder's own login; every other row keeps "Next move: <kind>".
    const STAGE_TRACKER_LIVE_HOLDER_LEAD = 'Remediating: ';
    function stageTrackerActorFaceLabel(item, actorKind, actorLogin) {
      const fallback = 'Next move: ' + actorKind;
      const h = item && item.live_holder;
      const login = h && typeof h === 'object' ? String(h.login || '').trim().replace(/^@/, '') : '';
      if (!login || login.toLowerCase() !== String(actorLogin || '').trim().replace(/^@/, '').toLowerCase()) return fallback;
      const role = String(h.role || '').trim();
      return STAGE_TRACKER_LIVE_HOLDER_LEAD + '@' + login + "'s " + (role ? role + ' ' : '') + 'clanker';
    }
    function stageTrackerActorKind(item) {
      // Guarded: test harnesses lift this function by name without the 000-new helpers.
      const fresh = typeof stageTrackerNewState === 'function' ? stageTrackerNewState(item) : null;
      if (fresh) {
        if (fresh.next_mover === 'maintainer') return 'human';
        // The PR's author pushes next (the hive's review returned the head).
        if (fresh.next_mover === 'author') return item.author_kind || 'human';
        return 'hive';
      }
      const sa = stageTrackerStageActor(item);
      if (sa) return sa.kind === STAGE_TRACKER_ACTOR_NONE ? '' : String(sa.kind);
      const role = STAGE_TRACKER_ACTOR[Number(item.stage) || 0] || '';
      if (role === 'claimant') return item.claimant_kind || '';
      if (role === 'author') {
        if (item.kind === 'pr') return item.author_kind || '';
        const lp = Array.isArray(item.linked_prs) ? item.linked_prs[0] : null;
        return (lp && lp.author_kind) || '';
      }
      return role;
    }
    // " · Next move: hive @fixer — fixer commented · 3m ago", or, with
    // nobody on it, " · no one is working on this right now — <why>".
    // A person's move with no stage_actor.why says why from the row's own
    // reason, so the 👤 marker never leaves the question unanswered.
    function stageTrackerHumanWhy(item, kind) {
      if (kind !== 'human' && kind !== 'maintainer') return '';
      return String(item.human_merge_reason_text || item.reason || '').trim();
    }
    // The short "what for" after the chevron word on a person's move
    // ("PR in progress · #15759 needs a decision"): the server's
    // stage_actor.human_reason (≤40 chars), else the row's own reason
    // clipped, else a generic ask — never '' for a human move, so no 👤
    // marker ships without its why (hivecommons/hive#15773). The full
    // question stays in the tooltip (stageTrackerActorTip).
    const STAGE_TRACKER_HUMAN_REASON_MAX = 40;
    const STAGE_TRACKER_HUMAN_REASON_FALLBACK = 'needs a person';
    function stageTrackerHumanReason(item, kind) {
      if (kind !== 'human' && kind !== 'maintainer') return '';
      const sa = stageTrackerStageActor(item);
      const r = String((sa && sa.human_reason) || stageTrackerHumanWhy(item, kind) || STAGE_TRACKER_HUMAN_REASON_FALLBACK).replace(/\s+/g, ' ').trim();
      return r.length > STAGE_TRACKER_HUMAN_REASON_MAX ? r.slice(0, STAGE_TRACKER_HUMAN_REASON_MAX - 1).replace(/\s+\S*$/, '') + '…' : r;
    }
    function stageTrackerExternalPRWork(item) {
      if (!item || (item.kind !== 'pr' && !item.via_pr)) return null;
      let source = item;
      if (item.via_pr) {
        const linked = (item.linked_prs || []).filter(lp => lp && stageTrackerLinkedDrawnHere(lp, item) && !stageTrackerLinkedSupersededGone(lp, item));
        source = linked.length === 1 ? linked[0] : {};
      }
      const who = stageTrackerReturnedAuthor(source);
      const holder = typeof stageTrackerClaimant === 'function' ? stageTrackerClaimant(item) : null;
      if (holder && (!who.author || holder.source !== 'author')) return Object.assign({}, who, { owner: stageTrackerClaimantShort(holder) });
      return who.kind === 'hive' || who.kind === 'bot' ? null : who;
    }
    function stageTrackerActorTip(item) {
      // Guarded: test harnesses lift this function by name without stageTrackerHumanWhy.
      const humanWhy = typeof stageTrackerHumanWhy === 'function' ? stageTrackerHumanWhy : () => '';
      const sa = stageTrackerStageActor(item);
      if (!sa) { const k = stageTrackerActorKind(item); const w = humanWhy(item, k); return k ? ' · Next move: ' + k + (w ? ' — ' + w : '') : ''; }
      if (sa.kind === STAGE_TRACKER_ACTOR_NONE) {
        const external = typeof stageTrackerExternalPRWork === 'function' ? stageTrackerExternalPRWork(item) : null;
        if (external) {
          if (external.owner) return ' · Recorded PR owner ' + external.owner + ' — current work activity is unknown';
          return external.author ? ' · Author-owned PR @' + external.author + ' — current work activity is unknown' : ' · PR ownership and current work activity are unknown';
        }
        return sa.why ? ' · ' + STAGE_TRACKER_NOBODY_LEAD + ' — ' + sa.why : '';
      }
      const why = sa.why || humanWhy(item, sa.kind);
      return ' · Next move: ' + sa.kind + (sa.login ? ' @' + sa.login : '') + (why ? ' — ' + why : '');
    }
    // Who holds the row: the payload's claimant {kind, login, agent, hive,
    // since, source} (hivecommons/hive#15422). The chevron gets one short
    // token after the stage word; the hover gets one "Held by:" line.
    const STAGE_TRACKER_HIVE_PREFIXES = ['hosted-ibm-', 'hosted-'];
    // The last three are a live holder's evidence (live_holder.source), which
    // the server writes as the claimant's source on a held 070/072 PR.
    const STAGE_TRACKER_CLAIMANT_SOURCE = { 'claim-ledger': 'claim ledger', 'claim-comment': 'claim comment', assignee: 'assignee', 'kick-history': 'kick history', author: 'PR author', 'role-work-claim': 'role-work claim', 'worker-presence': 'worker presence', 'live-roster': 'live roster' };
    function stageTrackerShortHive(hive) {
      const h = String(hive || '');
      const p = STAGE_TRACKER_HIVE_PREFIXES.find(x => h.startsWith(x));
      return p ? h.slice(p.length) : h;
    }
    function stageTrackerClaimant(item) {
      const c = item && item.claimant;
      return c && typeof c === 'object' && c.kind && (c.login || c.agent) ? c : null;
    }
    // The strip icon for a holder's kind: ⬡ hive agent, robot clanker, person.
    const STAGE_TRACKER_CLAIMANT_ICON = { 'hive-agent': 'hive', clanker: 'clanker', person: 'human' };
    function stageTrackerClaimantIconKind(c) {
      return (c && STAGE_TRACKER_CLAIMANT_ICON[c.kind]) || 'human';
    }
    // "quality", "quality@alchemy", "@alice" or "@bob's clanker"; '' when unknown.
    function stageTrackerClaimantShort(c) {
      if (!c) return '';
      if (c.kind === 'hive-agent') return c.agent ? c.agent + (c.hive ? '@' + stageTrackerShortHive(c.hive) : '') : (c.login ? '@' + c.login : '');
      if (!c.login) return '';
      return '@' + c.login + (c.kind === 'clanker' ? "'s clanker" : '');
    }
    // "Held by: hive agent quality@hosted-ibm-alchemy since 3h ago (claim comment)".
    function stageTrackerClaimantLine(c, nowMs) {
      if (!c) return '';
      let who;
      if (c.kind === 'hive-agent') who = 'hive agent ' + (c.agent || '@' + c.login) + (c.hive ? '@' + c.hive : '');
      else who = '@' + c.login + (c.kind === 'clanker' ? "'s clanker" : '');
      const sinceMs = Date.parse(c.since || '');
      let since = '';
      if (sinceMs && nowMs) { const ago = stageTrackerShortAgo(nowMs - sinceMs); since = ago === 'now' ? ' since just now' : ' since ' + ago + ' ago'; }
      const src = STAGE_TRACKER_CLAIMANT_SOURCE[c.source] || c.source || '';
      // The relay identity rides the hover when the ledger recorded one, so a
      // face names the same relay the decision dialog names. It is an identity,
      // never a login, and the avatar is still built from c.login only.
      const relay = c.contributor_id ? ' · relay ' + c.contributor_id : '';
      return 'Held by: ' + who + relay + since + (src ? ' (' + src + ')' : '');
    }
    // Who works a lit "PR in progress" chevron (word is the chevron's bare
    // word; any other word → null), named the way "Waiting for @x" names
    // its person: `{ who: '@login', kind }` with kind one of the
    // actor icons (hive / clanker / human). The recorded holder (claimant)
    // leads, then the server's stage_actor login, then the PR's author (for
    // an issue drawn through its one covering PR, that PR's author). Null
    // when nobody is known — a bot author or an unlabelled one — so the
    // chevron keeps the bare word; it never guesses a kind from a login.
    const STAGE_TRACKER_PR_PROGRESS_WORD = 'PR in progress';
    const STAGE_TRACKER_PR_PROGRESS_KINDS = ['hive', 'clanker', 'human'];
    function stageTrackerPRProgressActor(item, word) {
      if (String(word) !== STAGE_TRACKER_PR_PROGRESS_WORD) return null;
      const c = typeof stageTrackerClaimant === 'function' ? stageTrackerClaimant(item) : null;
      if (c) {
        const who = stageTrackerClaimantShort(c);
        return who ? { who, kind: stageTrackerClaimantIconKind(c) } : null;
      }
      const sa = stageTrackerStageActor(item);
      const kindOf = k => k === 'maintainer' ? 'human' : String(k || '');
      if (sa && sa.login && STAGE_TRACKER_PR_PROGRESS_KINDS.indexOf(kindOf(sa.kind)) >= 0) return { who: '@' + String(sa.login).replace(/^@/, ''), kind: kindOf(sa.kind) };
      // An issue's own author filed the issue; only a PR row, or the one
      // covering PR an issue is drawn through, has a PR author to name.
      if (!item) return null;
      let src = null;
      if (item.kind === 'pr' && !item.via_pr) src = item;
      else if (item.via_pr && Array.isArray(item.linked_prs)) {
        const here = item.linked_prs.filter(lp => lp && (!Number(lp.drawn_under) || Number(lp.drawn_under) === (Number(item.number) || 0)));
        if (here.length === 1) src = here[0];
      }
      const author = String((src && src.author) || '').trim().replace(/^@/, '');
      const kind = kindOf(src && src.author_kind);
      return author && STAGE_TRACKER_PR_PROGRESS_KINDS.indexOf(kind) >= 0 ? { who: '@' + author, kind } : null;
    }

    // The Fixing column word when nobody is fixing: a bot-authored PR the
    // hive does not touch, or an unowned red PR, reads as its state in
    // plain words instead of an active "Fixing" (hivecommons/docs#500).
    function stageTrackerFixingWord(item, fallback) {
      const sa = stageTrackerStageActor(item);
      if (!sa || (sa.kind !== STAGE_TRACKER_ACTOR_NONE && sa.kind !== 'bot')) return fallback;
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      const external = sa.kind === STAGE_TRACKER_ACTOR_NONE && typeof stageTrackerExternalPRWork === 'function' ? stageTrackerExternalPRWork(item) : null;
      // The red verdict is the CI / Review chevron's word; this lane says
      // who owes the fix (hivecommons/hive#16643).
      if (external) return (mods.indexOf('needs-rebase') >= 0 ? 'Conflicting' : 'Fix owed') + (external.owner ? ' · owner recorded' : (external.author ? ' · author-owned' : ''));
      const state = mods.indexOf('needs-rebase') >= 0 ? 'Conflicting' : 'Fix owed';
      return state + (sa.kind === 'bot' ? ' · bot PR' : ' · nobody on it');
    }

    // Advisory (hivecommons/hive#15381): a payload `advisory` block means
    // the issue is a note for maintainers, not work — the chevron word is
    // its chip, it never reads stale or "since Nh", and the row action is
    // Close (read). Pure so the fixture tests can lift it by name.
    // Needs human (one state for "blocked on a person, not on an agent"):
    // the payload's needs_human_why block names the kind of wait and its
    // one-line reason. An Open issue with one reads "Needs human" in the
    // Open column; its later stages are not applicable until a person acts.
    function stageTrackerNeedsHumanWhyOf(item) {
      if (!item || item.advisory || !item.needs_human_why || typeof item.needs_human_why !== 'object') return null;
      return item.needs_human_why;
    }
    function stageTrackerOpenNeedsHuman(item) {
      if (!item || item.kind === 'pr' || (Number(item.stage) || 0) !== 0) return false;
      return !!stageTrackerNeedsHumanWhyOf(item);
    }
    function stageTrackerAdvisoryOf(item) {
      if (!item || item.kind === 'pr' || !item.advisory || typeof item.advisory !== 'object') return null;
      return item.advisory;
    }
    // 000-new (hivecommons/hive#15094): a payload `new` block on a stage-0
    // row means nothing has placed the item yet. These are pure so the
    // fixture tests can lift them by name.
    const STAGE_TRACKER_NEW_GATE_MARK = { done: ' ✓', next: ' (next)' };
    function stageTrackerNewState(item) {
      if (!item || (Number(item.stage) || 0) !== 0 || !item.new || typeof item.new !== 'object') return null;
      return item.new;
    }
    // Pure: an issue in the Open column that waits on a maintainer's triage
    // — the needs-triage pill, or a 000-new reporter-trust hold whose next
    // mover is the maintainer (triage gate next) before the awaiting label
    // has landed. The chevron then says "Triage needed", not "New": the ask
    // is in the column, not only in the caption.
    function stageTrackerOpenTriageNeeded(item) {
      if (!item || item.kind === 'pr' || (Number(item.stage) || 0) !== 0) return false;
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      if (mods.indexOf('needs-triage') >= 0) return true;
      const fresh = stageTrackerNewState(item);
      if (!fresh || fresh.next_mover !== 'maintainer') return false;
      const gates = Array.isArray(fresh.gates) ? fresh.gates : [];
      return gates.some(g => g && g.name === 'triage' && g.state === 'next');
    }
    // Pure: the open contributor PR on an issue waiting on triage — the
    // payload's triage_pr block — or null (hivecommons/hive#19843). An
    // untriaged issue whose reporter already opened a PR asks the
    // maintainer "accept the issue and review PR #N", not a bare triage.
    function stageTrackerTriagePROf(item) {
      if (!item || item.kind === 'pr' || !item.triage_pr || typeof item.triage_pr !== 'object') return null;
      return Number(item.triage_pr.number) > 0 ? item.triage_pr : null;
    }
    // Pure: " · contributor PR #N open" for the "Triage needed" chevron
    // word, or '' when the issue has no open contributor PR.
    function stageTrackerTriagePRSuffix(item) {
      const pr = stageTrackerTriagePROf(item);
      return pr ? ' · contributor PR #' + Number(pr.number) + ' open' : '';
    }
    // "Next: …" and "Gates ahead: triage ✓ → actionable → claimed" for the
    // row tooltip and the lit chevron. nowMs refreshes the next-pass countdown.
    function stageTrackerNewLines(item, nowMs) {
      const fresh = stageTrackerNewState(item);
      if (!fresh) return [];
      let next = 'Next: ' + (fresh.next_mover_text || fresh.next_mover || 'the next pass');
      const passMs = Date.parse(fresh.next_pass_at || '');
      if (passMs && nowMs) {
        const left = passMs - nowMs;
        next += left > 0 ? ' · next hive pass in ' + stageTrackerShortAgo(left) : ' · next hive pass due now';
      }
      const lines = [next];
      const gates = Array.isArray(fresh.gates) ? fresh.gates : [];
      if (gates.length) {
        lines.push('Gates ahead: ' + gates.map(g => (g.name || '') + (STAGE_TRACKER_NEW_GATE_MARK[g.state] || '')).join(' → '));
        gates.forEach(g => { if (g.text) lines.push('  ' + (g.name || '') + ': ' + g.text); });
      }
      return lines;
    }

    // An Open item is tinted stale once it has sat unlabelled this long.
    const STAGE_TRACKER_OPEN_STALE_DAYS = 2;
    // When an item entered its current (Open) state: the payload's
    // stage_since — the value the since column draws — else the time it was
    // opened. fromCreated marks the fallback so the tooltip can say so.
    function stageTrackerOpenSince(item) {
      const since = Date.parse((item && item.stage_since) || '');
      if (since) return { ms: since, fromCreated: false };
      const created = Date.parse((item && item.created_at) || '');
      return { ms: created || 0, fromCreated: !!created };
    }

    function stageTrackerShortAgo(ms) {
      const sec = Math.max(0, Math.floor((Number(ms) || 0) / 1000));
      if (sec < 60) return 'now';
      const min = Math.floor(sec / 60);
      if (min < 60) return min + 'm';
      const hours = Math.floor(min / 60);
      if (hours < 48) return hours + 'h';
      return Math.floor(hours / 24) + 'd';
    }
