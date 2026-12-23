    // What an Activity Monitor row knows but does not draw. A row shows who
    // and what it is, its chevrons, and the one control a person needs; the
    // status words that used to be pills and lines around it ride the lit
    // chevron's hover instead. Every function here returns plain text.
    function stageTrackerPriorityText(item) {
      const reasons = item && Array.isArray(item.priority_reasons) ? item.priority_reasons.filter(r => typeof r === 'string' && r) : [];
      if (!reasons.length) return '';
      const words = { starred: 'starred by a user whose stars count', end_user: 'filed by an end-user customer', high_priority: 'carries a high-priority label' };
      return 'Priority item, handed out first: ' + reasons.map(r => (Object.prototype.hasOwnProperty.call(words, r) ? words[r] : r)).join('; ');
    }
    function stageTrackerEndUserText(item) {
      if (!item || item.kind !== 'issue' || item.end_user_issue !== true) return '';
      return 'Filed by an end-user customer' + (item.author ? ' (@' + item.author + ')' : '') + '; listed first for pickup';
    }
    // What keeps a fully reviewed PR out of the merge queue (merge_blocker,
    // stage_tracker_merge_blocker.go).
    function stageTrackerMergeBlockerText(item) {
      const b = item && item.merge_blocker;
      const text = String((b && b.text) || '').trim();
      const detail = String((b && b.detail) || '').trim();
      return text ? 'Not merging: ' + text + (detail && detail !== text ? ' · ' + detail : '') : '';
    }
    // A PR whose sign-off ask is answered: who approved, and what it waits on.
    function stageTrackerGateWaitingText(item) {
      if (typeof stageTrackerGateAnswered !== 'function' || !stageTrackerGateAnswered(item)) return '';
      const g = stageTrackerServerGate(item);
      const by = String((g && g.answered_by) || item.human_approver || '').replace(/^@/, '').trim();
      const wait = stageTrackerGateWaitText(item);
      return (by ? STAGE_TRACKER_GATE_APPROVED_BY + by : STAGE_TRACKER_GATE_NO_DECISION) + (wait ? ' · ' + STAGE_TRACKER_GATE_WAIT_WORD + wait : '');
    }
    // The hive's copy of an adopted PR (hivecommons/hive#15126).
    function stageTrackerAdoptedFromText(pr, nowMs) {
      const af = pr && pr.adopted_from;
      if (!af || !af.number) return '';
      const what = af.decided_action === 'let-hive-decide' ? 'let hive decide' : 'approved';
      return 'adopted from #' + af.number + (af.author ? ' by @' + af.author : '')
        + (af.decided_at ? ' · ' + (af.decided_by ? '@' + af.decided_by + ' ' : '') + what + ' ' + agentNowClockTime(Date.parse(af.decided_at), nowMs) : '')
        + ' ·' + (stageTrackerSupersededOriginalClause(Number(af.number), af.state) || ' #' + af.number + ' is closed as superseded when this merges.');
    }
    function stageTrackerAlsoClosesText(lp) {
      const list = Array.isArray(lp && lp.also_closes) ? lp.also_closes.filter(li => li && Number(li.number) > 0) : [];
      return list.length ? 'this PR also resolves ' + list.map(li => '#' + Number(li.number) + (li.title ? ' (' + li.title + ')' : '')).join(', ') : '';
    }
    // The closed issue in a PR row's issue slot: the merged PR that closed it
    // when the server knows it (hivecommons/hive#15232), and whether it was
    // closed as not planned (hivecommons/hive#14655).
    function stageTrackerClosedIssueText(item, slot) {
      if (!slot || !slot.closed) return '';
      const by = Number(slot.closed_by) || 0;
      return 'issue #' + Number(slot.number) + (by > 0 && by !== Number(item.number) ? ' closed by #' + by : ' closed · this PR unmerged')
        + (String(slot.state_reason || '') === 'not_planned' ? ' · closed as not planned; the PR may be moot' : '');
    }
    // The actor trail of an item from a Spek pipeline (hivecommons/hive#22377).
    function stageTrackerPipelineText(pipeline) {
      const p = pipeline && typeof pipeline === 'object' ? pipeline : null;
      const note = p && typeof p.note === 'string' ? p.note.trim() : '';
      if (!note) return '';
      const filer = [p.filer_role, p.filer].filter(Boolean).join(' ');
      return [note, p.root ? 'root: ' + p.root : '', filer ? 'filed by: ' + filer : '', p.claimer ? 'claimed by: ' + p.claimer : '',
        p.consolidator ? 'consolidated by: ' + p.consolidator : '', p.pr ? 'PR: ' + p.pr : ''].filter(Boolean).join(' · ');
    }
    // The modifiers' own words, less the hold the row still marks and the
    // asks its Needs human marker stands for.
    function stageTrackerModsText(item, nowMs) {
      const mods = (Array.isArray(item && item.modifiers) ? item.modifiers : []).filter(m => m !== 'hold' && STAGE_TRACKER_ASK_MODS.indexOf(m) < 0);
      const handled = stageTrackerRegressionHandled(item);
      const pushReset = !!(item.push && item.push.state === 'pushed') || /\b(push|new head|head changed)\b/i.test(String(item.regressed_reason || ''));
      const words = mods.map(m => {
        if (m === 'regressed' && handled) return pushReset ? STAGE_TRACKER_HANDLED_PUSH_TEXT : STAGE_TRACKER_HANDLED_TEXT;
        if (m === 'unauthorized' && String(item.unauthorized || '').trim()) return STAGE_TRACKER_MOD_TEXT[m] + ': ' + String(item.unauthorized).trim();
        return STAGE_TRACKER_MOD_TEXT[m] || m.replace(/-/g, ' ');
      });
      const regressed = mods.indexOf('regressed') >= 0 ? stageTrackerRegressionText(item, typeof nowMs === 'number' ? nowMs : Date.now()) : '';
      if (regressed) words.push(regressed);
      if (mods.indexOf('blocked') >= 0) {
        const pr = stageTrackerBlockedOnPR(item);
        const decision = pr ? null : stageTrackerBlockedForDecisionPR(item);
        if (pr) words.push(pr.tip);
        if (decision) words.push('Blocked only because PR #' + Number(decision.number) + ' waits on a human decision');
        const recheck = Date.parse((/^blocked until (\S+)/i.exec(String(item.bucket_reason || '')) || [])[1] || '');
        if (!isNaN(recheck)) words.push('re-check at ' + agentNowClockTime(recheck, typeof nowMs === 'number' ? nowMs : Date.now()));
      }
      return words.join(' · ');
    }
    // Every fact of one row, joined for the hover; '' when it has none. The
    // row's #N hover keeps the longer sentences (adoption, presence, push,
    // withheld, Sentinel). o: { lp, slot, stages, subRows, ctx, key }.
    function stageTrackerRowFacts(item, shown, nowMs, o) {
      o = o || {};
      shown = shown || item;
      const ctx = o.ctx || {};
      const lp = o.lp || item;
      const w = item.withheld;
      const tk = stageTrackerTakeoverOf(shown);
      const gap = stageTrackerWorkflowGapOf(item, ctx.workflows);
      const ev = ctx.events && o.key ? ctx.events[o.key] : null;
      const prep = shown.preparation;
      const passive = stageTrackerPassivePR(item, o.subRows, nowMs);
      const deferred = stageTrackerDeferredMods(shown);
      const facts = [
        stageTrackerHumanContextText(item, o.stages, nowMs, o.subRows),
        stageTrackerMergeBlockerText(shown),
        stageTrackerGateWaitingText(shown),
        typeof stageTrackerMidFlightWhy === 'function' ? stageTrackerMidFlightWhy(shown) : '',
        passive ? 'decision pending on #' + passive : '',
        shown.review_conversation_blocker ? 'Blocked: ' + shown.review_conversation_blocker : '',
        shown.sentinel_alert && deferred.indexOf(STAGE_TRACKER_SENTINEL_CHIP) < 0 ? 'Sentinel: ' + stageTrackerSentinelTipWithPaths(shown) : '',
        stageTrackerModsText(shown, nowMs),
        w && !item.linked_pr && !(item.linked_prs || []).length ? String(w.pill || '') : '',
        shown.adoption ? stageTrackerAdoptionChipText(shown) : stageTrackerPresenceChipText(shown),
        stageTrackerPushChipText(shown, nowMs),
        tk && tk.rerouted && tk.rerouted.to ? tk.rerouted.text || 'rerouted to @' + tk.rerouted.to : '',
        stageTrackerLineageText(lp, nowMs) || stageTrackerAdoptedFromText(lp, nowMs),
        stageTrackerLineageTip(lp),
        stageTrackerAlsoClosesText(lp),
        stageTrackerSupersedesTip(shown, nowMs),
        stageTrackerClosedIssueText(item, o.slot),
        stageTrackerTrainStatePhrase(stageTrackerTrain(shown)),
        stageTrackerOverlapBadgeText(shown) || stageTrackerLeftTrainBadgeText(shown),
        stageTrackerHeadOverlap(shown) ? 'Not in the merge queue yet: ' + stageTrackerHeadOverlapTip(shown) : '',
        prep && prep.state !== 'inactive' ? stageTrackerPreparationNoteText(shown) || stageTrackerPreparationWord(prep) : '',
        stageTrackerExecutionText(shown),
        gap ? gap.word + ' · ' + gap.tip : '',
        stageTrackerEndUserText(item),
        stageTrackerPriorityText(item),
        (item.credits || []).length ? 'credited: ' + item.credits.join(', ') : '',
        stageTrackerPipelineText(item.pipeline),
        stageTrackerProducerTip(item),
        stageTrackerWatched(shown) ? 'you watch this PR' : '',
        ev && ev.text ? (ev.who === 'you' ? 'You: ' : ev.who === 'merge' ? 'Merge: ' : 'Hive: ') + ev.text : '',
        stageTrackerActedTip(item, nowMs)
      ].map(t => String(t || '').replace(/\s*\n\s*/g, ' · ').trim());
      return facts.filter((t, i) => t && facts.indexOf(t) === i).join(' · ');
    }
    // The PR whose own row carries this row's decision (the lead action is
    // passive here), or 0.
    function stageTrackerPassivePR(item, subRows, nowMs) {
      if (typeof stageTrackerLeadActionOnRow !== 'function' || typeof stageTrackerActionCtx !== 'function') return 0;
      const actx = stageTrackerActionCtx(item.repo);
      if (!actx) return 0;
      actx.nowMs = nowMs;
      actx.rows = typeof _stageTrackerRows !== 'undefined' ? _stageTrackerRows : null;
      const a = stageTrackerLeadActionOnRow(item, actx, subRows);
      return a && a.passive ? Number(a.passive) || 0 : 0;
    }
