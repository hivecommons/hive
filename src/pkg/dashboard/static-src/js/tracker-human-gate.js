    /* ---- The human gate: one control per gated row ----------------------
       A row a person must settle used to say so three or four ways at once
       — a "Needs human · review" chevron word, a `sentinel` chip, a
       needs-decision pill, `Approve ▸` and `Let hive decide ▸` — and still
       offered no verb for some gates (a sentinel alert had nothing that
       confirmed it; a "needs decision" had nothing that decided). The
       maintainer on hivecommons/hive (2026-11-10): "I don't see a consistent
       way to settle each of these using the UI. Some are confusing, others
       have no controls to take action, others have too many."

       Now every gated row carries exactly ONE segmented pill:
         [👤 Needs human] [verb] [verb] [verb] [… more]
       The status segment's word never varies ("Needs human") and its
       accessible name is always "Needs human"; why the row is parked
       (review / decision / sentinel / hold / the server's finisher) rides
       data-ham-gate-reasons, the hover and the decision popover — never a
       second pill elsewhere on the row (operator, 2026-12-21: the same fact
       showed as "🧑 needs a person", "Needs human · decision", a lowercase
       "needs human" modifier pill and a "Needs human decision" chevron).
       A row a person must finish that is not parked at a gate
       (stageTrackerNeedsHumanOnlyHtml) draws the same component, word and
       accessible name without verbs; the verb segments are
       the fixed set for those reasons (STAGE_TRACKER_GATE_VERBS), unioned
       and de-duplicated, at most STAGE_TRACKER_GATE_VISIBLE visible with the
       rest behind a `…` menu. "Needs human" is never a chevron word: the lit
       chevron is the row's real stage with the amber ham-human-gated outline
       as the bar's only cue. A secondary row of a shared PR renders no gate
       of its own; its "decision pending on #N" chip is the link to the row
       that does. Every verb runs the row menu's path (runRowAction: in-app
       modal, result toast, acting row); the pill reads "settling…" until the
       next snapshot. */
    const STAGE_TRACKER_GATE_WORD = 'Needs human';
    const STAGE_TRACKER_GATE_SETTLING = 'settling…';
    const STAGE_TRACKER_GATE_VISIBLE = 3;
    const STAGE_TRACKER_GATE_FOLD_QUERY = '(max-width: 1100px)';
    // The phone sheet's title for the folded verbs, before the row's ref.
    const STAGE_TRACKER_GATE_SHEET_TITLE = 'More ways to settle';
    // Reason → verbs (their order on the pill is the labels table below). The same reason
    // always offers the same verbs (the maintainer's "consistent way").
    const STAGE_TRACKER_GATE_VERBS = {
      merge: ['decide:queue-merge', 'gate:request-changes', 'decide:delegate', 'gate:decide'],
      review: ['decide:approve', 'gate:request-changes', 'decide:delegate'],
      decision: ['gate:decide', 'decide:approve', 'decide:delegate'],
      sentinel: ['gate:confirm-sentinel', 'decide:delegate'],
      hold: ['release', 'decide:delegate'],
    };
    const STAGE_TRACKER_GATE_ORDER = ['merge', 'review', 'decision', 'sentinel', 'hold'];
    const STAGE_TRACKER_GATE_PR_ONLY = ['decide:approve', 'gate:request-changes'];
    // The verb's label on the pill; "Approve" reads "Approve as-is" when the
    // gate is a decision (a GitHub approval of the head as it stands).
    // The table's order is the one order the verbs stand in on every row,
    // whatever reasons put them there (hivecommons/hive#26485): what lets the
    // item go on, what sends it back, then who else answers. The server's
    // stageTrackerHumanGateVerbOrder lists them the same way.
    const STAGE_TRACKER_GATE_LABELS = {
      'decide:queue-merge': 'Approve and let hive merge', 'decide:merge-now': 'Merge PR…', 'decide:approve': 'Approve',
      'gate:confirm-sentinel': 'Confirm safe', release: 'Release hold',
      'gate:request-changes': 'Request changes…', 'decide:delegate': 'Let hive decide', 'gate:decide': 'Decide…',
    };
    const STAGE_TRACKER_GATE_APPROVE_AS_IS = 'Approve as-is';
    // What each verb posts, for the pill hover and the docs table.
    const STAGE_TRACKER_GATE_POSTS = {
      'decide:queue-merge': 'Records your approval; the hive merges it on its next pass once CI is green.',
      'decide:merge-now': 'Merges it now through the hive, credited to you.',
      'decide:approve': 'Posts a GitHub approval (/lgtm + /approve) on the current head.',
      'gate:request-changes': 'Posts your text as "/hive decision …" — the hive pushes a new head.',
      'decide:delegate': 'The hive decides for you under its policy and rails; recorded as your decision.',
      'gate:decide': 'Answers the question as "/hive decision …" — the hive carries on with your answer.',
      'gate:confirm-sentinel': 'Comments your confirmation and removes the sentinel label.',
      release: 'Removes the hold label; the lane may merge.',
    };

    // Pure: whether the row is a PR (its own, or an issue drawn through its
    // one covering PR) — the gate is a PR matter except for a parked issue.
    function stageTrackerGateIsPR(item) {
      return !!item && (item.via_pr ? 'pr' : item.kind) === 'pr';
    }
    // Pure: the merge answer of a ready-for-human-merge row: approve and let
    // the hive merge, or the person's own merge when the server refuses the
    // first and offers the second (a breaking change, a branch to rebase).
    // The server's own label and consequence win.
    function stageTrackerGateMergeVerb(item) {
      const d = item && item.decision_needed;
      const opts = d && Array.isArray(d.options) ? d.options : [];
      const of = id => opts.find(o => o && o.action === id) || null;
      const queue = of('decide:queue-merge');
      const now = of('decide:merge-now');
      const own = !!queue && queue.enabled === false && !!now && now.enabled !== false;
      const o = own ? now : queue;
      return { id: own ? 'decide:merge-now' : 'decide:queue-merge', label: String((o && o.label) || ''), posts: String((o && o.consequence) || '') };
    }
    // Pure: the reasons a person is owed on the row, each with the text the
    // status segment explains itself with. [] when nobody is owed anything.
    //   merge    = ready for human merge (090, a manual-merge rule), with no
    //              alert, hold or question in front of it; tip = why a person
    //   review   — the reviewer's verdict requires a human (review_activity
    //              human_decision on this head); tip = the reviewer's question
    //   decision — stage/085 (PR) or 045 (issue), or a needs-decision /
    //              needs-human modifier; tip = the decision question
    //   sentinel — a blocking sentinel alert; tip = the rule and paths
    //   hold     — a hold label; tip = who held it and why
    function stageTrackerHumanGateReasons(item) {
      if (!item || item.state === 'closed' || item.superseded || item.superseded_by || item.adopted_by) return [];
      if (Number(item.stage) >= (typeof STAGE_TRACKER_TERMINAL === 'number' ? STAGE_TRACKER_TERMINAL : 110)) return [];
      // While the row carries the one verdict (decisions.board_verdict:
      // evaluate, hivecommons/hive#28657), the pill reads it and works
      // nothing out: the ask is the verdict's ask, the hold its hold, and a
      // row it does not ask about draws no gate at all. Without a verdict
      // the row's own fields are read as before.
      // An abstaining verdict (no stage) answered nothing: the server left
      // the row as the legacy answer built it, and so does the pill.
      const verdict = item.simple && item.simple.verdict;
      if (verdict && verdict.stage) return stageTrackerVerdictGateReasons(verdict);
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      if (mods.indexOf('merged') >= 0 || mods.indexOf('draft') >= 0) return [];
      const out = [];
      const pr = stageTrackerGateIsPR(item);
      const onHead = a => !!a && (!a.head || !item.head || String(a.head) === String(item.head));
      const review = pr && onHead(item.review_activity) ? item.review_activity : null;
      // The verdict for a head never changes; the ask is live only while
      // the hive parks the row on a person — the predicate the verbs act
      // on (tracker-gate-truth.js, hivecommons/hive#18769).
      const parked = typeof stageTrackerGateParked === 'function' ? stageTrackerGateParked(item) : true;
      const asked = !!review && review.state === 'human_decision' && parked;
      if (asked) {
        out.push({ key: 'review', tip: String(review.blocker || review.detail || review.caption || '').trim() || 'A reviewer asked for a person\'s sign-off.' });
      }
      const stage = Number(item.stage) || 0;
      const prDecision = typeof STAGE_TRACKER_NEEDS_DECISION === 'number' ? STAGE_TRACKER_NEEDS_DECISION : 85;
      const issueDecision = typeof STAGE_TRACKER_ISSUE_NEEDS_DECISION === 'number' ? STAGE_TRACKER_ISSUE_NEEDS_DECISION : 45;
      // A pre-045 issue still wearing 085 is parked on a person all the same.
      const decisionStage = pr ? stage === prDecision : (stage === issueDecision || stage === prDecision);
      // A DCO sign-off ask (dco-missing, hive-signoff-attribution) is the
      // author's move, named by the waiting-on pill; needs_human alone does
      // not make it a decision (hivecommons/hive#17789).
      const authorDCO = /^(dco-missing|hive-signoff-attribution)$/.test(String(item.reason || '').trim());
      // needs_human alone (triage needed, a human author's turn) is a
      // decision only where one can be recorded; elsewhere the row's lead
      // (Accept triage, Adopt) is the control.
      const labelled = decisionStage || mods.indexOf('needs-decision') >= 0 || mods.indexOf('needs-human') >= 0;
      const flagged = labelled || (item.needs_human === true && !authorDCO && parked);
      const sentinelOpen = !!item.sentinel_alert && !item.sentinel_notice;
      const held = !!item.hold || mods.indexOf('hold') >= 0;
      // An issue row drawn through its PR carries no needs_human of its own,
      // so the PR's own human-merge fields decide.
      const merge = pr && parked && !labelled && !asked && !sentinelOpen && !held && !!(item.manual_merge || item.human_merge_reason);
      // An unauthorized step and a structured blocker name the person owed
      // in their own pills (hive-bot-lacks-permission, Blocked · …); they
      // are not a decision anyone is asked for.
      if (merge && !String(item.unauthorized_step || '').trim() && !(item.blocker && String(item.blocker.short || '').trim())) {
        const d = item.decision_needed || {};
        out.push({ key: 'merge', tip: String(item.human_merge_reason_text || d.question || '').trim() || 'A person merges this one.' });
      } else if (flagged && !String(item.unauthorized_step || '').trim() && !(item.blocker && String(item.blocker.short || '').trim())) {
        const d = item.decision_needed || {};
        const attention = typeof stageTrackerHumanAttentionOf === 'function' ? stageTrackerHumanAttentionOf(item) : null;
        const ask = typeof stageTrackerNeedsHumanAsk === 'function' ? stageTrackerNeedsHumanAsk(item) : null;
        const short = typeof stageTrackerNeedsHumanShort === 'function' ? stageTrackerNeedsHumanShort(item) : '';
        const tip = String(d.question || (attention && (attention.question || attention.reason)) || (ask && (ask.question || ask.reason)) || short || '').trim();
        // The review gate already carries the reviewer's question; the same
        // question is not a second reason.
        if (!(asked && out.length && (!tip || out[0].tip === tip))) out.push({ key: 'decision', tip: tip || 'A person\'s decision is owed.' });
      }
      if (sentinelOpen) {
        out.push({ key: 'sentinel', tip: typeof stageTrackerSentinelTipWithPaths === 'function' ? stageTrackerSentinelTipWithPaths(item) : (typeof stageTrackerSentinelTip === 'function' ? stageTrackerSentinelTip(item) : 'Sentinel alert') });
      }
      if (held) {
        const tip = typeof stageTrackerHoldTip === 'function' ? stageTrackerHoldTip(item, Date.now()) : '';
        out.push({ key: 'hold', tip: tip || 'A hold label keeps the hive off this item until a person releases it.' });
      }
      // The ownership fallback (hivecommons/hive#26500): the row's ownership
      // decision and its decision_needed are two more rule ladders that can
      // say a person is owed something. A row the ownership pass marks your
      // turn, or one whose decision has an enabled option, keeps at least
      // the Decide control even when no stage rule above matched, so the
      // pill and the server's human_gate cannot disagree. A row whose ask
      // has its own pill (an unauthorized step, a structured blocker) keeps
      // that pill instead.
      if (!out.length && !String(item.unauthorized_step || '').trim() && !(item.blocker && String(item.blocker.short || '').trim())) {
        // A row the server's gate already names a wait for — a nothing to
        // change withhold names the hive's CI re-run (its wait is the ask's
        // own pill; the server carves those rows out of its fallback too,
        // stage_tracker_gate_ownership.go) — keeps that wait instead of a
        // Decide control that would contradict the row's wording.
        const server = typeof stageTrackerServerGate === 'function' ? stageTrackerServerGate(item) : null;
        const waitedOn = !!(server && server.waiting_on && String(server.waiting_on.text || '').trim());
        const own = item && item.ownership;
        const dec = item && item.decision_needed;
        const enabled = !!(dec && Array.isArray(dec.options) && dec.options.some(o => o && o.enabled));
        if (!waitedOn && ((own && own.your_turn) || enabled)) {
          const tip = String((own && own.your_turn && own.reason) || (dec && dec.question) || '').trim() || 'Hive says this is your turn.';
          out.push({ key: 'decision', tip: tip });
        }
      }
      out.sort((x, y) => STAGE_TRACKER_GATE_ORDER.indexOf(x.key) - STAGE_TRACKER_GATE_ORDER.indexOf(y.key));
      return out;
    }
    // A model reply's action id: `wf:` + the verb as the model declares it.
    const STAGE_TRACKER_GATE_MODEL_PREFIX = 'wf:';
    // Pure: the verbs for a set of reasons: their union, de-duplicated, in
    // the one order of STAGE_TRACKER_GATE_LABELS ("Approve" on review +
    // decision, "Approve as-is" when the decision stands alone).
    // modelVerbs are the bound workflow model's replies for the row's
    // state (hivecommons/hive#17620, RFC phase 4): they follow the built-in
    // verbs as `wf:<verb>`, each posting "/hive <verb>", skipping any whose
    // label a built-in verb already reads.
    // Pure: the gate reasons as the one verdict states them
    // (hivecommons/hive#28657). The ask's kind picks the reason the pill's
    // verb tables key on, and the ask's own question is the tip; a verdict
    // that asks nobody and holds nothing draws no gate.
    function stageTrackerVerdictGateReasons(verdict) {
      const ask = verdict && verdict.ask;
      if (!ask) {
        if (verdict && verdict.hold && String(verdict.hold.by || '') === 'person') {
          const why = String(verdict.hold.reason || '').trim();
          return [{ key: 'hold', tip: why || 'A hold label keeps the hive off this item until a person releases it.' }];
        }
        return [];
      }
      const tip = String(ask.question || '').trim() || "A person's decision is owed.";
      switch (String(ask.kind || '')) {
        case 'pr-security': return [{ key: 'sentinel', tip: tip }];
        case 'pr-hive-may-not-merge': return [{ key: 'merge', tip: tip }];
        default: return [{ key: 'decision', tip: tip }];
      }
    }
    // Pure: the row action id a verdict button runs (hivecommons/hive#28657).
    // The server states each button as an askpolicy verb (approve, delegate,
    // send-back, close, hold) with the verdict's own word as its label; every
    // click path (runRowAction → stageTrackerActionRequest) resolves action
    // ids only, so the verb and word pick the id the row menu already runs.
    // '' for a verb the page has no action for (the button is not drawn).
    function stageTrackerVerdictButtonAction(button, item) {
      const verb = String((button && button.verb) || '');
      const word = String((button && button.label) || '').trim().toLowerCase();
      const pr = item == null || stageTrackerGateIsPR(item);
      switch (verb) {
        case 'approve':
          if (word === 'merge') return pr ? stageTrackerGateMergeVerb(item).id : '';
          if (word === 'allow ci') return pr ? 'decide:allow-ci' : '';
          if (word === 'accept triage') return item && item.kind === 'pr' ? '' : 'accept-triage';
          return 'decide:approve';
        case 'delegate': return 'decide:delegate';
        case 'send-back': return pr ? 'gate:request-changes' : 'decide:direction';
        case 'close': return item && item.kind === 'issue' ? 'decide:close-issue' : 'decide:close-wontfix';
        case 'hold': {
          const mods = item && Array.isArray(item.modifiers) ? item.modifiers : [];
          return item && (item.hold || mods.indexOf('hold') >= 0) ? 'release' : 'hold';
        }
      }
      return '';
    }
    function stageTrackerHumanGateVerbs(reasons, item, modelVerbs) {
      // While the row carries the one verdict, its buttons are the pill's
      // verbs (hivecommons/hive#28657): the server mapped the verdict's word
      // buttons onto the same action ids the row menu runs, so the page
      // renders them and works nothing out.
      const vd = item && item.simple && item.simple.verdict;
      if (vd && vd.stage && vd.ask && item.simple.surface && Array.isArray(item.simple.surface.buttons) && item.simple.surface.buttons.length) {
        const seen = [];
        return item.simple.surface.buttons.map(function (b) {
          const id = stageTrackerVerdictButtonAction(b, item);
          if (!id || seen.indexOf(id) >= 0) return null;
          seen.push(id);
          return { id, label: String((b && b.label) || STAGE_TRACKER_GATE_LABELS[id] || id), posts: STAGE_TRACKER_GATE_POSTS[id] || '' };
        }).filter(Boolean);
      }
      const ids = [];
      // A row with no PR has no head to approve or send back; those verbs
      // belong to PR rows (or an issue drawn through its covering PR).
      const onPR = item == null || stageTrackerGateIsPR(item);
      const mergeVerb = (reasons || []).some(r => r.key === 'merge') ? stageTrackerGateMergeVerb(item) : null;
      (reasons || []).forEach(r => (STAGE_TRACKER_GATE_VERBS[r.key] || []).map(id => id === 'decide:queue-merge' && mergeVerb ? mergeVerb.id : id).forEach(id => { if (ids.indexOf(id) < 0 && (onPR || STAGE_TRACKER_GATE_PR_ONLY.indexOf(id) < 0)) ids.push(id); }));
      const order = Object.keys(STAGE_TRACKER_GATE_LABELS);
      ids.sort((x, y) => order.indexOf(x) - order.indexOf(y));
      const onlyDecision = (reasons || []).length && reasons.every(r => r.key === 'decision');
      // A red or inconclusive head offers no approval or merge. Only a
      // failing blocking check turns the delegate verb into the author
      // nudge; a head with no verdict keeps it as a plain decision. A
      // sentinel hold is a maintainer confirmation, not a repair, so it
      // keeps "Let hive decide" even on a red head (hivecommons/hive#24344).
      const ciBlocked = typeof stageTrackerCIBlocksHead === 'function' && stageTrackerCIBlocksHead(item);
      // Only a failing blocking check warrants the author nudge; a head with
      // no verdict keeps its plain delegate label (the CI reason still says
      // why approve and merge are gone). A sentinel hold also keeps it.
      const ciNudge = ciBlocked && typeof stageTrackerCINudgeOffered === 'function' && stageTrackerCINudgeOffered(item);
      const ciReason = ciNudge && typeof stageTrackerCIBlockReason === 'function' ? stageTrackerCIBlockReason(item) : '';
      // A sentinel hold on a red head keeps the verb, not the warning: the
      // delegate verb's hover still says why approve and merge are gone.
      const ciRed = typeof stageTrackerCIGateState === 'function' && stageTrackerCIGateState(item) === 'red';
      const ciWhyRed = ciRed && !ciNudge && typeof stageTrackerCIWhyRed === 'function' ? stageTrackerCIWhyRed(item) : '';
      // A harness that lifts this module alone may not carry the CI tables;
      // no table, no narrowing (the shipped bundle always has them).
      const ciBlockedVerbs = typeof STAGE_TRACKER_CI_BLOCKED_VERBS !== 'undefined' ? STAGE_TRACKER_CI_BLOCKED_VERBS : [];
      const ciNudgeLabel = typeof STAGE_TRACKER_CI_NUDGE_LABEL === 'string' ? STAGE_TRACKER_CI_NUDGE_LABEL : 'Ask author to fix CI';
      const out = ids.map(id => mergeVerb && id === mergeVerb.id ? { id, label: mergeVerb.label || STAGE_TRACKER_GATE_LABELS[id], posts: mergeVerb.posts || STAGE_TRACKER_GATE_POSTS[id] } : ({ id, label: id === 'decide:approve' && onlyDecision ? STAGE_TRACKER_GATE_APPROVE_AS_IS : STAGE_TRACKER_GATE_LABELS[id] || id, posts: STAGE_TRACKER_GATE_POSTS[id] || '' }))
        .filter(v => !(ciBlocked && ciBlockedVerbs.indexOf(v.id) >= 0))
        .map(v => {
          if (v.id !== 'decide:delegate') return v;
          if (ciNudge) return Object.assign({}, v, { label: ciNudgeLabel, posts: ciReason || v.posts });
          if (ciWhyRed) return Object.assign({}, v, { posts: ciWhyRed + (v.posts || '') });
          return v;
        });
      const taken = out.map(v => String(v.label).replace(/…$/, '').toLowerCase());
      (Array.isArray(modelVerbs) ? modelVerbs : []).forEach(verb => {
        const v = String(verb || '').trim();
        const id = STAGE_TRACKER_GATE_MODEL_PREFIX + v;
        if (!v || out.some(x => x.id === id) || taken.indexOf(v.toLowerCase()) >= 0) return;
        taken.push(v.toLowerCase());
        out.push({ id, label: typeof stageTrackerWorkflowReplyLabel === 'function' ? stageTrackerWorkflowReplyLabel(v) : v, posts: 'Posts "/hive ' + v + '" — a reply the repository\'s workflow model declares for this state; the hive applies the state\'s label when the model maps one.', model: true });
      });
      return out;
    }
    // Pure: the status segment's words. Always the one label "Needs human":
    // the operator saw the same fact as "🧑 needs a person", "Needs human ·
    // decision", a lowercase "needs human" modifier pill and a
    // "Needs human decision" chevron in different positions on one row
    // (2026-12-21: "consolidate to 1 way to pin and show it"). Why the row
    // is parked (review / decision / sentinel / hold) rides the
    // data-ham-gate-reasons attribute, the hover and the decision popover,
    // never a second word inside the pill. `reasons` is still accepted so
    // every caller passes the one computed list.
    function stageTrackerHumanGateStatusText(reasons) {
      return STAGE_TRACKER_GATE_WORD;
    }
    // Pure: the status segment's hover — one line per reason, then the
    // server's finisher fact when the row carries one (it is no longer a
    // second chip of its own).
    function stageTrackerHumanGateTip(reasons, item) {
      const lines = (reasons || []).map(r => r.key + ': ' + r.tip);
      const why = stageTrackerFinisherWhy(item);
      if (why) lines.push('finishing: ' + why);
      return lines.join('\n');
    }
    // The server's "a person must finish this" reason (payload finisher,
    // from the status refresh rather than the current step). '' otherwise.
    function stageTrackerFinisherWhy(item) {
      if (!item || item.finisher !== 'person') return '';
      const why = [item.finisher_verb, item.finisher_reason].filter(Boolean).join(' — ');
      return 'Hive cannot finish this on its own' + (why ? ': ' + why : '');
    }
    // The one pill's status segment: the person icon plus the one word. Both
    // the gated pill and a finisher-only row draw it, so every needs-human
    // indicator on a row is the same component with the same accessible name.
    function stageTrackerNeedsHumanInnerHtml() {
      const ico = typeof stageTrackerIcon === 'function' ? stageTrackerIcon('human', 'ham-ico ham-mod-ico') : '';
      return `${ico}<span class="ham-mod-word">${esc(STAGE_TRACKER_GATE_WORD)}</span>`;
    }
    // Pure: the one computed "this row waits on a person" fact. Every
    // needs-human pill on a row is decided here, so the needs_human flag,
    // the needs-human / needs-decision modifiers, the human-gate reason list
    // and the server's finisher cannot each grow a pill of their own.
    //   { gate: true, reasons }  — the row draws the segmented gate pill
    //   { gate: false, tip }     — it draws the same pill without verbs
    //   null                     — no needs-human pill at all
    function stageTrackerNeedsHumanOf(item) {
      if (!item) return null;
      const reasons = typeof stageTrackerHumanGateReasons === 'function' ? stageTrackerHumanGateReasons(item) : [];
      if (reasons.length) return { gate: true, reasons, tip: stageTrackerHumanGateTip(reasons, item) };
      const tip = stageTrackerNeedsHumanOnlyTip(item);
      return tip ? { gate: false, reasons: [], tip } : null;
    }
    // Pure: the reason for a row that waits on a person but not at a gate —
    // the server's finisher: 'person', or a needs-human / needs-decision
    // input whose gate a more specific pill (unauthorized, a structured
    // blocker …) names instead. '' when the row waits on nobody.
    function stageTrackerNeedsHumanOnlyTip(item) {
      if (!item || item.advisory || item.superseded || item.superseded_by || item.adopted_by || item.state === 'closed') return '';
      if (Number(item.stage) >= (typeof STAGE_TRACKER_TERMINAL === 'number' ? STAGE_TRACKER_TERMINAL : 110)) return '';
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      if (mods.indexOf('merged') >= 0 || mods.indexOf('draft') >= 0) return '';
      const asked = item.needs_human === true || mods.some(m => STAGE_TRACKER_ASK_MODS.indexOf(m) >= 0);
      let tip = stageTrackerFinisherWhy(item);
      if (!tip && asked) {
        const ask = (typeof stageTrackerHumanAttentionOf === 'function' && stageTrackerHumanAttentionOf(item))
          || (typeof stageTrackerNeedsHumanAsk === 'function' && stageTrackerNeedsHumanAsk(item)) || null;
        const why = item.needs_human_why || {};
        tip = String((ask && (ask.reason || ask.question)) || why.reason || item.caption || '').trim() || 'Automated work is exhausted; a person must act.';
      }
      return tip;
    }
    // Pure: the whole status-only pill for a row a person must finish that
    // is not parked at a gate. Same .ham-human-gate component, word and
    // accessible name as the gated pill; it carries no verbs, so the row
    // keeps its own lead action beside it.
    function stageTrackerNeedsHumanOnlyHtml(item) {
      const fact = stageTrackerNeedsHumanOf(item);
      if (!fact || fact.gate) return '';
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      const tip = fact.tip;
      const folded = mods.filter(m => STAGE_TRACKER_ASK_MODS.indexOf(m) >= 0).map(m => STAGE_TRACKER_MOD_TEXT[m] || m.replace(/-/g, ' '));
      const key = typeof stageTrackerItemKey === 'function' ? stageTrackerItemKey(item) : '';
      const inner = stageTrackerNeedsHumanInnerHtml();
      const fullTip = tip + (folded.length ? ' · also flagged: ' + folded.join(', ') : '');
      // The same decision popover every parked row opens, when the server
      // supplies an ask for this one (needs_human_why / human_attention).
      const ask = typeof stageTrackerHumanAskOf === 'function' ? stageTrackerHumanAskOf(item) : null;
      const status = ask && typeof stageTrackerDecisionTriggerHtml === 'function'
        ? stageTrackerDecisionTriggerHtml(ask, inner, fullTip, 'ham-gate-status ham-mod-ask')
        : stageTrackerGateStatusSpan(fullTip, STAGE_TRACKER_GATE_WORD, inner);
      return stageTrackerGateWrapHtml(key, 'ham-human-gate ham-human-gate-only', '', STAGE_TRACKER_GATE_WORD, status);
    }
    // The gate pill's two shared fragments, so the gated pill and the
    // status-only pill cannot drift apart in class string, aria-label or
    // wrapper shape: the status span (no decision popover to open) and the
    // outer group wrapper. `attrs` is pre-escaped extra attributes.
    function stageTrackerGateStatusSpan(tip, label, inner) {
      return `<span class="ham-gate-status ham-mod-ask" title="${esc(tip)}" aria-label="${esc(label)}">${inner}</span>`;
    }
    function stageTrackerGateWrapHtml(key, cls, attrs, label, body) {
      return `<span class="${cls}" data-ham-gate="${esc(key)}"${attrs} role="group" aria-label="${esc(label)}">${body}</span>`;
    }
    // Pure: whether a verb is enabled for this viewer and why not. The
    // row's own lead actions (server-judged delegate, approve) are trusted
    // first; the rest follow the hold permission the endpoints share.
    function stageTrackerHumanGateVerbState(id, item, ctx, leads) {
      // A head whose CI or review is still running is not decided on yet
      // (hivecommons/hive#18889): the verb stays, disabled, with the reason.
      const flight = typeof stageTrackerMidFlightOf === 'function' && STAGE_TRACKER_MIDFLIGHT_VERBS.indexOf(id) >= 0 && stageTrackerMidFlightOf(item) ? stageTrackerMidFlightWhy(item) : '';
      if (flight) return { enabled: false, why: flight };
      // The server marks an option it will not run (decision_needed.options,
      // enabled: false): the verb stays, disabled, with the server's reason
      // (hivecommons/hive#23670). The server's refusal outranks the row's
      // own lead actions, which only judge the viewer's write access.
      const dec = typeof stageTrackerDecisionOf === 'function' ? stageTrackerDecisionOf(item) : (item && item.decision_needed ? { item } : null);
      const dn = dec && dec.item && dec.item.decision_needed;
      // Request changes… and Decide… post a direction, so on a merge row
      // the server's word on Give direction is theirs too.
      const acts = item && (item.manual_merge || item.human_merge_reason) && (id === 'gate:request-changes' || id === 'gate:decide') ? [id, 'decide:direction'] : [id];
      const off = dn && Array.isArray(dn.options) ? dn.options.find(o => o && acts.indexOf(o.action) >= 0 && o.enabled === false) : null;
      if (off) return { enabled: false, why: String(off.reason_if_disabled || 'Not available on this row') };
      const lead = (leads || []).find(a => a && a.id === id);
      if (lead) return { enabled: lead.enabled !== false, why: lead.enabled === false ? String(lead.why || '') : '' };
      return typeof stageTrackerActionAllowed === 'function' ? stageTrackerActionAllowed(id, ctx) : { enabled: true, why: '' };
    }
    function stageTrackerHumanGateVerbHtml(item, v, state, more) {
      const ref = typeof stageTrackerRefOf === 'function' ? stageTrackerRefOf(item) : '';
      const tip = state.enabled ? v.posts : state.why;
      const attrs = `data-ham-act="${esc(v.id)}"${state.enabled ? '' : ' aria-disabled="true"'}${tip ? ` title="${esc(tip)}"` : ''} aria-label="${esc(v.label + (ref ? ' — ' + ref : ''))}"`;
      if (more) return `<button type="button" role="menuitem" class="ham-menu-item ham-lead-act ham-gate-act" ${attrs} tabindex="-1">${esc(v.label)}</button>`;
      return `<button type="button" class="ham-lead-act ham-gate-act" ${attrs}>${esc(v.label)}</button>`;
    }
    // How many verbs ride inline: three on the strip tier; one on the
    // stacked head (≤ 1100px, which includes the phone card) so the pill
    // stays one line and leaves the title its room — the rest fold behind
    // the … menu. Rows re-render when the viewport crosses the breakpoint.
    function stageTrackerHumanGateVisible() {
      return typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia(STAGE_TRACKER_GATE_FOLD_QUERY).matches ? 1 : STAGE_TRACKER_GATE_VISIBLE;
    }
    if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
      const mq = window.matchMedia(STAGE_TRACKER_GATE_FOLD_QUERY);
      if (mq && typeof mq.addEventListener === 'function') mq.addEventListener('change', () => { if (typeof renderStageTracker === 'function') renderStageTracker(); });
    }
    // Pure: the pill. '' when the row has no gate. The status segment is
    // the decision popover's trigger when the row carries a decision, else
    // a plain segment with the reasons as its hover.
    function stageTrackerHumanGateHtml(item, shown, nowMs, subRows, opts) {
      shown = shown || item;
      if (!item) return '';
      const fact = stageTrackerNeedsHumanOf(shown);
      const reasons = fact && fact.gate ? fact.reasons : [];
      if (!reasons.length) return '';
      // A secondary row of a shared PR (drawn under another issue's row,
      // hivecommons/hive#17333) never carries the gate: the primary row
      // does, and this row's only control is the chip that links to it.
      if (opts && opts.sharedUnder) {
        if (typeof stageTrackerItemKey !== 'function') return '';
        const under = Number(opts.sharedUnder);
        const lp = (Array.isArray(item.linked_prs) ? item.linked_prs : []).find(x => x && Number(x.drawn_under) === under) || (shown.via_pr ? { number: shown.number } : null);
        const prNum = Number(lp && lp.number) || 0;
        const row = stageTrackerItemKey({ repo: item.repo, kind: 'issue', number: under });
        const to = prNum ? stageTrackerItemKey({ repo: item.repo, kind: 'pr', number: prNum }) : row;
        return `<button type="button" class="ham-badge ham-decision-pending" data-ham-scroll-to="${esc(to)}" data-ham-scroll-row="${esc(row)}" title="${esc('The human gate is settled on the row of #' + under + ', which draws ' + (prNum ? 'PR #' + prNum : 'the PR') + '. Click to go there.')}">decision pending on #${prNum || under}</button>`;
      }
      const ctx = typeof stageTrackerActionCtx === 'function' ? stageTrackerActionCtx(item.repo) : null;
      if (ctx) { ctx.nowMs = typeof nowMs === 'number' ? nowMs : Date.now(); ctx.rows = typeof _stageTrackerRows !== 'undefined' ? _stageTrackerRows : null; }
      const leads = ctx && typeof stageTrackerLeadActionsOnRow === 'function' ? stageTrackerLeadActionsOnRow(item, ctx, subRows) : [];
      // The decision lives on another listed row: that row carries the
      // gate; this one only points at it.
      const passive = leads.find(a => a && a.passive);
      if (passive) return typeof stageTrackerLeadPillHtml === 'function' ? stageTrackerLeadPillHtml(item, passive) : '';
      // A gate owed on a PR drawn under this issue row renders on that sub-row.
      if (Array.isArray(subRows) && subRows.length && item.kind === 'issue' && !item.via_pr && !leads.length && subRows.some(s => stageTrackerHumanGateReasons(s).length)) return '';
      const workflows = opts && opts.workflows !== undefined ? opts.workflows : (typeof _stageTracker !== 'undefined' && _stageTracker ? _stageTracker.workflows : null);
      const modelVerbs = typeof stageTrackerWorkflowReplies === 'function' ? stageTrackerWorkflowReplies(shown, workflows) : [];
      // Only the verbs the action would act on: a verb runRowAction answers
      // "nothing to act on" is never drawn (hivecommons/hive#18769).
      const verbs = stageTrackerHumanGateVerbs(reasons, shown, modelVerbs);
      const offered = verbs.filter(v => v.model || typeof stageTrackerGateAccepts !== 'function' || stageTrackerGateAccepts(item, v.id));
      const text = stageTrackerHumanGateStatusText(reasons);
      const tip = stageTrackerHumanGateTip(reasons, shown);
      const inner = stageTrackerNeedsHumanInnerHtml();
      // Every needs-human row opens the one popover (hivecommons/hive#24141
      // P1-1): the server's needs_human_why is enough, so a row with no
      // decision question is not left with a hover-only explanation. On the
      // stacked head (≤1100px) the status folds to its icon alone, so this
      // trigger is also the way to every action when the pill shows one verb.
      const ask = typeof stageTrackerHumanAskOf === 'function' ? stageTrackerHumanAskOf(shown) : null;
      const status = ask && typeof stageTrackerDecisionTriggerHtml === 'function'
        ? stageTrackerDecisionTriggerHtml(ask, inner, tip, 'ham-gate-status ham-mod-ask')
        : stageTrackerGateStatusSpan(tip, text, inner);
      const visibleCount = stageTrackerHumanGateVisible();
      const shownVerbs = offered.slice(0, visibleCount);
      const moreVerbs = offered.slice(visibleCount);
      const acts = shownVerbs.map(v => stageTrackerHumanGateVerbHtml(item, v, stageTrackerHumanGateVerbState(v.id, shown, ctx, leads), false)).join('');
      // The menu's items wait in a <template> (no hidden buttons in the row;
      // the header-geometry harness hit-tests every button it finds) and are
      // stamped into the wrap the first time the … opens.
      const more = moreVerbs.length ? `<span class="ham-gate-more-wrap"><button type="button" class="ham-lead-act ham-gate-act ham-gate-more" data-ham-gate-more aria-haspopup="menu" aria-expanded="false" aria-label="More ways to settle this gate" title="${esc(moreVerbs.map(v => v.label).join(' · '))}">…</button><template class="ham-gate-menu-tpl"><div class="ham-menu ham-gate-menu" role="menu" aria-label="More ways to settle this gate" hidden>${moreVerbs.map(v => stageTrackerHumanGateVerbHtml(item, v, stageTrackerHumanGateVerbState(v.id, shown, ctx, leads), true)).join('')}</div></template></span>` : '';
      const key = typeof stageTrackerItemKey === 'function' ? stageTrackerItemKey(item) : '';
      // The real reason the verbs are not live yet: the head's CI or review
      // is still running (hivecommons/hive#18889). The pill still names what
      // parked the row; this says why nothing can be decided on it now.
      const flightWhy = typeof stageTrackerMidFlightWhy === 'function' ? stageTrackerMidFlightWhy(shown) : '';
      const flightWord = flightWhy ? String(stageTrackerMidFlightOf(shown).text).trim() : '';
      const wait = flightWhy ? `<span class="ham-gate-wait" data-ham-gate-wait="${esc(String(stageTrackerMidFlightOf(shown).kind || ''))}" title="${esc(flightWhy)}" role="status">waiting on ${esc(flightWord)}</span>` : '';
      return stageTrackerGateWrapHtml(key, 'ham-human-gate', ` data-ham-gate-reasons="${esc(reasons.map(r => r.key).join(' '))}"`, text, status + wait + acts + more);
    }
    // The pill's optimistic state after one of its verbs ran: the status
    // reads "settling…" until the next snapshot re-renders the row.
    function stageTrackerHumanGateSettling(button) {
      const gate = button && button.closest ? button.closest('.ham-human-gate') : null;
      if (!gate) return;
      gate.classList.add('ham-gate-settling');
      const word = gate.querySelector('.ham-gate-status .ham-mod-word');
      if (word) word.textContent = STAGE_TRACKER_GATE_SETTLING;
      gate.querySelectorAll('.ham-gate-act').forEach(b => b.setAttribute('aria-disabled', 'true'));
    }
    // Whether the `…` menu opens as the phone sheet: the same query the
    // row's ⋯ menu uses (STAGE_TRACKER_SHEET_QUERY, tracker-actions.js).
    function stageTrackerHumanGateSheetOn() {
      return typeof stageTrackerIsPhoneSheet === 'function' && stageTrackerIsPhoneSheet();
    }
    // Pure: one folded verb as a sheet item. The pill classes go (the sheet
    // is not the row, so its taps are handled here, not by the row's lead
    // listener) and the verb's hover text is written out under the label:
    // what it posts, or why it is disabled. A phone has no hover, so a
    // greyed verb otherwise never says why.
    function stageTrackerHumanGateSheetItem(b) {
      if (!b || !b.classList) return b;
      b.classList.remove('ham-lead-act', 'ham-gate-act');
      b.removeAttribute('tabindex');
      const note = String(b.getAttribute('title') || '').trim();
      if (note && typeof document !== 'undefined') {
        const hint = document.createElement('span');
        hint.className = 'ham-menu-hint';
        hint.textContent = note;
        b.classList.add('ham-menu-item-hinted');
        b.appendChild(hint);
      }
      return b;
    }
    // Open the folded verbs as a full-screen sheet (phone tier,
    // hivecommons/hive#19655): tap-sized items, ✕ / backdrop / Esc close,
    // and a tap runs the verb on the row the `…` sits on, the same
    // runRowAction path an inline verb takes.
    function stageTrackerOpenHumanGateSheet(b, menu) {
      if (typeof stageTrackerOpenSheet !== 'function') return false;
      const sub = b.closest('[data-ham-sub-key]');
      const row = b.closest('.ham-row[data-ham-key]');
      const key = sub ? sub.dataset.hamSubKey : (row ? row.dataset.hamKey : '');
      const find = () => key && typeof stageTrackerItemByKey === 'function' && typeof _stageTracker !== 'undefined' ? stageTrackerItemByKey(_stageTracker, key) : null;
      const shown = find();
      const ref = shown && typeof stageTrackerRefOf === 'function' ? stageTrackerRefOf(shown) : '';
      const list = menu.cloneNode(true);
      list.hidden = false;
      list.classList.add('ham-menu-sheet');
      list.querySelectorAll('[data-ham-act]').forEach(stageTrackerHumanGateSheetItem);
      let host = null;
      list.addEventListener('click', e => {
        const i = e.target.closest ? e.target.closest('[data-ham-act]') : null;
        if (!i) return;
        e.preventDefault(); e.stopPropagation();
        if (i.getAttribute('aria-disabled') === 'true') return;
        const item = find();
        if (host && host.hiveDialogClose) host.hiveDialogClose();
        if (!item || typeof stageTrackerDecisionRun !== 'function') return;
        const run = stageTrackerDecisionRun(item, i.dataset.hamAct);
        if (run && typeof run.then === 'function') {
          run.then(r => { if (r && !r.cancelled && Array.isArray(r.results) && r.results.length && r.results.every(x => x && x.ok) && document.contains(b)) stageTrackerHumanGateSettling(b); }, () => {});
        }
      });
      b.setAttribute('aria-expanded', 'true');
      host = stageTrackerOpenSheet(STAGE_TRACKER_GATE_SHEET_TITLE + (ref ? ' ' + ref : ''), list, 'ham-menu-dialog ham-gate-sheet', () => {
        b.setAttribute('aria-expanded', 'false');
        if (document.contains(b) && typeof b.focus === 'function') b.focus({ preventScroll: true });
      }, () => {
        const f = document.activeElement && document.activeElement.closest ? document.activeElement.closest('[data-ham-act]') : null;
        if (f && list.contains(f)) f.click();
      });
      const first = list.querySelector('[role="menuitem"]:not([aria-disabled="true"])') || list.querySelector('[role="menuitem"]');
      if (first) setTimeout(() => first.focus({ preventScroll: true }), 0);
      return true;
    }
    // Anchor the popover under its button, clamped into the viewport. The
    // menu is position: fixed; left unplaced it fell to its static spot,
    // shifted by the page scroll, and opened off-screen (#19655).
    function stageTrackerPlaceHumanGateMenu(b, menu) {
      if (typeof stageTrackerMenuPosition !== 'function' || typeof b.getBoundingClientRect !== 'function') return;
      const r = b.getBoundingClientRect();
      const pos = stageTrackerMenuPosition(r.left, r.bottom, menu.offsetWidth, menu.offsetHeight, window.innerWidth, window.innerHeight);
      menu.style.setProperty('left', pos.left + 'px');
      menu.style.setProperty('top', pos.top + 'px');
    }
    // The `…` menu: open / close on its button, close on outside click,
    // scroll, resize or Escape. On a phone it opens as the row menu's sheet;
    // elsewhere as a popover anchored to the button.
    function stageTrackerWireHumanGate(el) {
      if (!el || el._hamGateWired) return;
      el._hamGateWired = true;
      const closeAll = () => el.querySelectorAll('.ham-gate-menu:not([hidden])').forEach(m => { m.hidden = true; const b = m.previousElementSibling; if (b) b.setAttribute('aria-expanded', 'false'); });
      el.addEventListener('click', e => {
        const b = e.target.closest ? e.target.closest('[data-ham-gate-more]') : null;
        // Outside the menu, or a live verb picked in it: close.
        if (!b) { if (!(e.target.closest && e.target.closest('.ham-gate-menu')) || e.target.closest('[data-ham-act]:not([aria-disabled="true"])')) closeAll(); return; }
        e.preventDefault(); e.stopPropagation();
        let menu = b.nextElementSibling;
        if (menu && menu.tagName === 'TEMPLATE') { const stamped = menu.content.firstElementChild.cloneNode(true); menu.replaceWith(stamped); menu = stamped; }
        const open = menu && menu.hidden;
        closeAll();
        if (!menu || !open) return;
        if (stageTrackerHumanGateSheetOn() && stageTrackerOpenHumanGateSheet(b, menu)) return;
        menu.hidden = false;
        b.setAttribute('aria-expanded', 'true');
        stageTrackerPlaceHumanGateMenu(b, menu);
        const first = menu.querySelector('[role="menuitem"]');
        if (first) first.focus({ preventScroll: true });
      });
      el.addEventListener('keydown', e => { if (e.key === 'Escape') closeAll(); });
      if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
        window.addEventListener('scroll', closeAll, true);
        window.addEventListener('resize', closeAll);
      }
    }
