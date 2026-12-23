    /* ---- The human gate's one source of truth (hivecommons/hive#18769) ---
       The gate pill and its verbs used to read two different things: the
       pill lit "Needs human · review" from the cached reviewer verdict for
       the head (review_activity.state === 'human_decision'), while every
       verb acted only on a PR the hive had actually parked on a person
       (runRowAction → stageTrackerDecisionTarget). A verdict never changes
       for a head, so once a person approved it the pill stayed and each
       verb answered "nothing to act on" (hivecommons/hive#18667).

       One rule now, shared by the pill and the action:
         stageTrackerGateParked  — the hive parks the row on a person; the
                                   review reason and a bare needs_human
                                   stand only while it does
         stageTrackerGateAccepts — a verb is drawn only when runRowAction
                                   would find something to act on
       The server states the same rule per row as `human_gate`
       (stage_tracker_gate.go; testdata/gate_states.json pins both to one
       table) and names what an item with no decision pending actually
       waits on — required checks (running, stuck, unreported, red), the
       review of a new head, the merge queue, its author, a conflict. */
    const STAGE_TRACKER_GATE_WAIT_WORD = 'waiting on ';
    const STAGE_TRACKER_GATE_NO_DECISION = 'No decision pending';
    const STAGE_TRACKER_GATE_APPROVED_BY = 'Approved by @';
    const STAGE_TRACKER_GATE_STALE = ' is not waiting on that decision';
    /* ---- Mid-flight PRs (hivecommons/hive#18889) --------------------------
       A decision is a call on the head as it stands. While the CURRENT
       head's CI is running, its review is queued or unfinished, or the CI /
       review on file belong to an earlier head (a push restarted both), the
       call is premature. The server states it per row as `mid_flight`
       ({kind, text, head, park}); the verbs that rest on the head being
       checked are drawn disabled with the reason instead of offered. A park
       recorded for an earlier head does not count. */
    const STAGE_TRACKER_MIDFLIGHT_VERBS = ['decide:delegate', 'decide:approve', 'decide:direction', 'gate:decide'];
    // Pure: the server's mid_flight on the row, null when the head is settled.
    function stageTrackerMidFlightOf(item) {
      const m = item && item.mid_flight;
      return m && typeof m === 'object' && String(m.text || '').trim() ? m : null;
    }
    // Pure: the reason a decision on the row is not offered yet, '' when it is.
    function stageTrackerMidFlightWhy(item) {
      const m = stageTrackerMidFlightOf(item);
      if (!m) return '';
      const park = String(m.park || '').trim();
      return 'Waiting on ' + String(m.text).trim() + ': the decision opens when CI and review finish on the current head' + (park ? ' (parked because ' + park + ')' : '');
    }
    // Pure: disables, in place, the options that rest on the head being
    // checked while the row is mid-flight; the options come back unchanged
    // otherwise.
    function stageTrackerMidFlightApply(options, item) {
      const why = stageTrackerMidFlightWhy(item);
      if (!why) return options;
      (options || []).forEach(o => { if (o && STAGE_TRACKER_MIDFLIGHT_VERBS.indexOf(o.id) >= 0) { o.enabled = false; o.why = why; } });
      return options;
    }
    // Pure: the server's gate for the row (`human_gate`), null when absent.
    function stageTrackerServerGate(item) {
      const g = item && item.human_gate;
      return g && typeof g === 'object' && Array.isArray(g.reasons) ? g : null;
    }
    /* ---- The CI gate on a decision ---------------------------------------
       A row reading "CI 73/77 · 4 failing" still offered "Approve as-is"
       and a vague "Let hive decide" — two answers that contradict the row
       and each other. The head's CI state now decides which answers a
       person is offered:
         green         approve and merge are offered; delegate is the merge
                       decision it always was
         red           no approve, no merge; delegate reads "Ask author to
                       fix CI" (one instruction, nothing else)
         inconclusive  no approve, no merge; there is no failing blocking
                       check, so delegate keeps its plain label and the row
                       says CI has no verdict
         running       in flight: the mid-flight rule already disables the
                       decision verbs; nothing extra here
         ''            no evidence: nothing is hidden
       The nudge is the author's move and is offered only when a check is
       actually failing: a head whose checks all passed but whose required
       set the hive has not read reads "unknown" and must not ask its author
       to repair green checks (the sentinel row the owner saw on a hive
       PR, hivecommons/hive#24344). A sentinel hold never takes the nudge:
       its delegate verb is "Let hive decide", the hive's own answer, and
       "Confirm safe" is the person's.
       The server states the state per row as `human_gate.ci`; the client
       derives it from the CI track when an older payload omits it. */
    const STAGE_TRACKER_CI_NUDGE_LABEL = 'Ask author to fix CI';
    const STAGE_TRACKER_CI_NUDGE_POSTS = 'Posts one instruction to the author: make the failing checks pass. Nothing is approved, merged, or re-authored.';
    const STAGE_TRACKER_CI_BLOCKED_VERBS = ['decide:approve', 'decide:merge-now', 'decide:queue-merge'];
    // How many failing checks the nudge's hover names before "and N more".
    // The Go side spells the same rule for decision_needed.options
    // (decisionCINudgeChecksNamed in stage_tracker_decision.go): keep the
    // two in step.
    const STAGE_TRACKER_CI_FAILING_NAMED = 3;
    // Pure: the CI state of the item whose decision is asked — its own PR,
    // or the one parked nested PR an issue row decides.
    function stageTrackerCICIActivityOf(item) {
      if (!item) return null;
      if ((item.via_pr ? 'pr' : item.kind) === 'pr') return item.ci_activity || null;
      const target = typeof stageTrackerDecisionTarget === 'function' ? stageTrackerDecisionTarget(item) : null;
      return target && target.ci_activity ? target.ci_activity : null;
    }
    // Pure: "green" | "red" | "inconclusive" | "running" | ''. The server's
    // human_gate.ci wins when it is there; else the CI track's own state.
    function stageTrackerCIGateState(item) {
      const g = typeof stageTrackerServerGate === 'function' ? stageTrackerServerGate(item) : null;
      if (g && typeof g.ci === 'string' && g.ci) return g.ci;
      const ci = stageTrackerCICIActivityOf(item);
      if (!ci) return '';
      if (ci.head && item.head && String(ci.head) !== String(item.head)) return '';
      switch (ci.state) {
        case 'passing': return 'green';
        case 'failing': return 'red';
        case 'missing': case 'unknown': return 'inconclusive';
        case 'running': case 'queued': return 'running';
      }
      return '';
    }
    // Pure: whether the head's CI forbids an approval or a merge. An
    // inconclusive head is blocked too: the checks gave no verdict, so
    // nothing is approved or merged on it.
    function stageTrackerCIBlocksHead(item) {
      const s = stageTrackerCIGateState(item);
      return s === 'red' || s === 'inconclusive';
    }
    // Pure: whether the head carries a failing blocking check, so its author
    // may be asked to fix CI. A head with no verdict (every observed check
    // passed but the required set is unknown, or nothing reported) is not
    // failing and never wears the nudge: the server classifies it
    // "inconclusive", and its reason line says CI has no verdict.
    function stageTrackerCIFixWarranted(item) {
      return stageTrackerCIGateState(item) === 'red';
    }
    // Pure: the head's failing checks, as the nudge names them.
    function stageTrackerCIFailingChecks(item) {
      const ci = typeof stageTrackerCICIActivityOf === 'function' ? stageTrackerCICIActivityOf(item) : null;
      const list = ci && Array.isArray(ci.checks_failing) ? ci.checks_failing : [];
      return list.map(n => String(n || '').trim()).filter(Boolean);
    }
    // Pure: whether the nudge is offered on this row. Only a head with a
    // check actually failing asks its author to fix anything, and a
    // sentinel hold is a maintainer confirmation, not a repair, so its
    // delegate verb is "Let hive decide" even on a red head.
    function stageTrackerCINudgeOffered(item) {
      if (stageTrackerCIGateState(item) !== 'red') return false;
      return !(item && item.sentinel_alert && !item.sentinel_notice);
    }
    // Pure: " (lint, build)", the failing checks named for the hover and the
    // nudge dialog; '' when the row does not say which.
    function stageTrackerCIFailingWord(item) {
      const failing = stageTrackerCIFailingChecks(item);
      if (!failing.length) return '';
      const named = failing.slice(0, STAGE_TRACKER_CI_FAILING_NAMED);
      const more = failing.length - named.length;
      return ' (' + named.join(', ') + (more > 0 ? ' and ' + more + ' more' : '') + ')';
    }
    // Pure: why approve and merge are not offered on a red head — the
    // sentence that rides in front of the delegate option's own
    // consequence. The Go side's twin is decisionCINudgeWhyRedFor
    // (stage_tracker_decision.go), with the same named-checks limit.
    function stageTrackerCIWhyRed(item) {
      return 'CI is red on this head' + stageTrackerCIFailingWord(item) + ', so nothing is approved or merged. ';
    }
    // Pure: why approve and merge are not offered, in the option's hover.
    function stageTrackerCIBlockReason(item) {
      if (stageTrackerCIGateState(item) !== 'red') {
        return 'CI has not reported a verdict on this head, so nothing is approved or merged.';
      }
      return stageTrackerCIWhyRed(item) + STAGE_TRACKER_CI_NUDGE_POSTS;
    }
    // Pure: the options a CI-blocked head must not offer.
    function stageTrackerCIVerbBlocked(id, item) {
      return STAGE_TRACKER_CI_BLOCKED_VERBS.indexOf(id) >= 0 && stageTrackerCIBlocksHead(item);
    }
    // Pure: whether a server or client action id may stand on this row.
    function stageTrackerCIAllowsAction(action, item) {
      return !stageTrackerCIVerbBlocked(String(action || ''), item);
    }
    // Pure: a decline/merge option list narrowed by the head's CI state, the
    // same rule the server applies to decision_needed.options: the approval
    // and the merges go on a red or inconclusive head, and only a head with a
    // failing blocking check reads delegate as the author nudge. A sentinel
    // hold on a red head keeps "Let hive decide", but its consequence still
    // carries the CI-red warning (the server's decisionApplyCIGate does the
    // same for the popover), so a delegate decision is never offered beside
    // failing CI with no hint of it.
    function stageTrackerCIGateOptions(options, item) {
      const blocked = stageTrackerCIBlocksHead(item);
      const nudge = blocked && stageTrackerCINudgeOffered(item);
      const red = stageTrackerCIGateState(item) === 'red';
      const reason = nudge ? stageTrackerCIBlockReason(item) : '';
      return (options || []).filter(o => !(blocked && o && STAGE_TRACKER_CI_BLOCKED_VERBS.indexOf(o.id) >= 0)).map(o => {
        if (!o || o.id !== 'decide:delegate') return o;
        if (nudge) return Object.assign({}, o, { label: STAGE_TRACKER_CI_NUDGE_LABEL, consequence: stageTrackerCIBlockReason(item) });
        if (red) return Object.assign({}, o, { consequence: stageTrackerCIWhyRed(item) + String(o.consequence || '') });
        return o;
      });
    }
    // Pure: whether the hive parks the row on a person. A PR (or an issue
    // drawn through its one covering PR) by its own stage and pills; a
    // plain issue when a decision can be recorded on it.
    function stageTrackerGateParked(item) {
      if (!item) return false;
      if ((item.via_pr ? 'pr' : item.kind) === 'pr') return typeof stageTrackerPRParked === 'function' ? stageTrackerPRParked(item) : true;
      return typeof stageTrackerDecisionTarget === 'function' ? !!stageTrackerDecisionTarget(item) : true;
    }
    // Pure: what a decide:* action on the row acts on — runRowAction's own
    // mapping, so the pill and the click can never disagree.
    function stageTrackerGateTargets(item, id) {
      if (id === 'decide:delegate') return stageTrackerDelegateTargets(item);
      return [stageTrackerDecisionTarget(item)].filter(Boolean);
    }
    // Pure: the action precondition — whether a gate verb would act on the
    // row. Only the decide:* verbs have one; the rest post on the row itself.
    // On a PR with an open sentinel alert Let hive decide only records the
    // hive's view: its approval is deferred until a person clears the label
    // (delegatedPlanGateSentinel), so the pill does not offer it there
    // (hivecommons/hive#26485). The row menu keeps it and says so.
    function stageTrackerGateAccepts(item, id) {
      if (String(id || '').indexOf('decide:') !== 0) return true;
      const targets = stageTrackerGateTargets(item, id);
      if (id === 'decide:delegate' && targets.length === 1 && stageTrackerGateSentinelOpen(targets[0])) return false;
      return targets.length > 0;
    }
    function stageTrackerGateSentinelOpen(item) {
      return !!(item && item.sentinel_alert && !item.sentinel_notice);
    }
    // Pure: whether the reviewer's sign-off ask on this head is no longer
    // open — the verdict still reads human_decision but the hive does not
    // park the PR on it (a person approved, or the head is not there yet).
    function stageTrackerGateAnswered(item) {
      if (!item || (item.via_pr ? 'pr' : item.kind) !== 'pr') return false;
      // A closed, merged, superseded or draft head has no ask to answer.
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      if (item.state === 'closed' || item.superseded || item.superseded_by || item.adopted_by || mods.indexOf('merged') >= 0 || mods.indexOf('draft') >= 0) return false;
      if (Number(item.stage) >= (typeof STAGE_TRACKER_TERMINAL === 'number' ? STAGE_TRACKER_TERMINAL : 110)) return false;
      const a = item.review_activity;
      if (!a || a.state !== 'human_decision' || (a.head && item.head && String(a.head) !== String(item.head))) return false;
      return !stageTrackerGateParked(item);
    }
    // Pure: the CI words of a head with stuck required checks, '' when none
    // is stuck: "'PR Type', 'PR Issue' stuck", or "13 running · 2 stuck".
    function stageTrackerStuckChecksWord(a, pendingCount) {
      const stuck = a && Array.isArray(a.checks_stuck) ? a.checks_stuck.map(String).filter(Boolean) : [];
      if (!stuck.length) return '';
      const names = stuck.map(n => "'" + n + "'").join(', ');
      const moving = Math.max(0, (Number(pendingCount) || 0) - stuck.length);
      return moving ? moving + ' running · ' + stuck.length + ' stuck (' + names + ')' : names + ' stuck';
    }
    // Pure: what the row waits on when no decision is pending — the
    // server's sentence, else the CI track's own words. '' when unknown.
    function stageTrackerGateWaitText(item) {
      const g = stageTrackerServerGate(item);
      if (g && g.waiting_on && g.waiting_on.text) return String(g.waiting_on.text);
      const ci = item && item.ci_activity;
      if (!ci || (ci.head && item.head && String(ci.head) !== String(item.head))) return '';
      const stuck = stageTrackerStuckChecksWord(ci, Array.isArray(ci.checks_pending) ? ci.checks_pending.length : 0);
      if (stuck) return 'required checks: ' + stuck;
      const tally = Number(ci.checks_total) > 0 ? ' (' + (Number(ci.checks_passed) || 0) + '/' + Number(ci.checks_total) + ')' : '';
      if (ci.state === 'failing' && Array.isArray(ci.checks_failing) && ci.checks_failing.length) return 'required checks failing: ' + ci.checks_failing.join(', ');
      if (ci.state === 'missing' && Array.isArray(ci.checks_pending) && ci.checks_pending.length) return 'required checks not reported: ' + ci.checks_pending.join(', ');
      return ci.state === 'running' || ci.state === 'queued' ? 'CI running' + tally : '';
    }
    // Pure: the passive pill of a PR whose sign-off ask is answered: who
    // approved (when the lane recorded it) and the real blocker. '' when
    // the ask is still open or the row never had one.
    function stageTrackerGateWaitingHtml(item) {
      if (!stageTrackerGateAnswered(item)) return '';
      const g = stageTrackerServerGate(item);
      const by = String((g && g.answered_by) || item.human_approver || '').replace(/^@/, '').trim();
      const wait = stageTrackerGateWaitText(item);
      const lead = by ? STAGE_TRACKER_GATE_APPROVED_BY + by : STAGE_TRACKER_GATE_NO_DECISION;
      const text = lead + (wait ? ' · ' + STAGE_TRACKER_GATE_WAIT_WORD + wait.replace(/ \(in progress [^)]*\)/, '') : '');
      const tip = (by ? 'A person approved this head; the reviewer\'s sign-off question is answered.' : 'The reviewer\'s sign-off question is not open: the hive does not park this head on a person.') + (wait ? ' It is ' + STAGE_TRACKER_GATE_WAIT_WORD + wait + '.' : '') + ' Nothing here needs a decision.';
      return `<span class="ham-badge ham-gate-waiting" role="status" data-ham-gate-waiting="${esc(String((g && g.waiting_on && g.waiting_on.kind) || ''))}" title="${esc(tip)}" aria-label="${esc(text)}">${esc(text)}</span>`;
    }
    // The toast of a verb clicked where nothing waits on it (a stale view):
    // it names what the item IS waiting on, and the tracker re-reads the
    // server so the row drops the verb.
    function stageTrackerGateStaleNote(rows) {
      const list = (rows || []).filter(Boolean);
      const refs = list.map(stageTrackerRefOf).filter(Boolean).join(', ');
      if (!refs) return '';
      const wait = list.length === 1 ? stageTrackerGateWaitText(list[0]) : '';
      return ' — ' + refs + (wait ? ' is ' + STAGE_TRACKER_GATE_WAIT_WORD + wait : STAGE_TRACKER_GATE_STALE);
    }
    function stageTrackerGateRefresh() {
      if (typeof fetchStageTracker !== 'function') return;
      _stageTrackerEtag = ''; _stageTrackerSig = '';
      fetchStageTracker();
    }
