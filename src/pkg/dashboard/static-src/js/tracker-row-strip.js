
    // Column header: the stage names once, aligned with the chevrons below.
    // It is sticky under the Merged bar (tracker-cues CSS), so the names
    // and the chip stay in view while the list scrolls.
    function stageTrackerHeaderHtml(stages) {
      const byNum = {};
      (stages || []).forEach(st => { byNum[st.number] = st; });
      const cols = STAGE_TRACKER_PATH.map(n => {
        if (n === 50) return '<li class="ham-seg ham-track-head" data-ham-sort-col="ci"><span class="ham-seg-t">CI</span></li><li class="ham-seg ham-track-head" data-ham-sort-col="review"><span class="ham-seg-t">Review</span></li>';
        const name = n === 0 ? 'Open' : ((byNum[n] || {}).short || (byNum[n] || {}).label || String(n));
        // The Merge queue column wears the same train as the train header chip.
        const ico = n === 80 && typeof stageTrackerTrainIconHtml === 'function' ? stageTrackerTrainIconHtml('ham-ico ham-train-icon ham-col-ico') : '';
        return `<li class="ham-seg" data-ham-sort-col="${n}"><span class="ham-seg-t">${ico}${esc(name)}</span></li>`;
      }).join('');
      return `<div class="ham-cols" aria-hidden="true"><div class="ham-strip-row"><ol class="ham-strip">${cols}<li class="ham-seg cap ham-history-head" title="History — decisions and actions on this item">${stageTrackerIcon('history', 'ham-ico ham-history-ico', 'History — decisions and actions on this item')}</li></ol><span class="ham-since">since</span></div></div>`;
    }

    // The backend's word that the pushed head waits on the hive's own
    // reviewer, not the author (`rework.owed_by`, hivecommons/hive#16615):
    // the re-review is the hive's move, so the row is not parked on a
    // person and the Review track reads "re-review of <sha>".
    function stageTrackerHiveOwesReReview(item) {
      const r = item && item.rework;
      return !!(r && r.state === 'pushed' && r.owed_by === 'hive-reviewer' && (!r.head || !item.head || r.head === item.head));
    }

    // Pure: which of the two column-50 tracks the hive is waiting on when
    // both share the current phase (hivecommons/hive#16484). Review
    // findings and red CI are the fixer's turn ("the fix"); otherwise CI
    // leads until it is green, then review. newHead: the head was just
    // pushed, so CI is (re)running on it and the review is a re-review.
    function stageTrackerTrackLead(item) {
      if (!item || !item.head) return null;
      const stateOf = k => { const a = item[k + '_activity']; return a && a.head === item.head && a.state ? a.state : 'unknown'; };
      const ci = stateOf('ci');
      const review = stateOf('review');
      const done = s => s === 'passing' || s === 'approved';
      const code = item.code_activity;
      const push = item.push;
      const newHead = !!((code && code.head === item.head && code.state === 'pushed') || (push && push.state === 'pushed' && push.sha === item.head) || (typeof stageTrackerHiveOwesReReview === 'function' && stageTrackerHiveOwesReReview(item)));
      if (review === 'changes_requested') return { track: 'review', waitingOn: 'the fix', newHead: false };
      if (ci === 'failing') return { track: 'ci', waitingOn: 'the fix', newHead: false };
      if (done(ci) && done(review)) return null;
      if (done(ci)) return { track: 'review', waitingOn: 'review', newHead };
      return { track: 'ci', waitingOn: 'CI', newHead };
    }

    // Pure: the chevron's primary words — the count grammar the operator
    // asked for (hivecommons/hive#16484): "CI 12/14 passed", "CI 11/14 · 1
    // failing (lint)", "CI 0/14 · queued", "CI ?/? · no checks reported
    // yet"; "Review 3/5 perspectives", "Review 5/5 approved", "Review 0/5 ·
    // re-review of d88928e", "Review 2/5 · awaiting human
    // decision". '' means the track has not started on this head (the
    // chevron shows its glyph alone). current: column 50 is the row's
    // active phase, so even absent evidence is "in progress" there.
    function stageTrackerTrackWord(item, kind, current) {
      const a = item && item[kind + '_activity'];
      const matches = !!(a && item.head && a.head === item.head);
      const state = matches ? a.state || 'unknown' : 'unknown';
      if (state === 'unknown' && !current && !stageTrackerTrackRunning(item, kind)) return '';
      const n = k => matches ? Number(a[k]) || 0 : 0;
      if (kind === 'ci') {
        const total = n('checks_total');
        const passed = n('checks_passed');
        const failed = n('checks_failed');
        const names = matches && Array.isArray(a.checks_failing) ? a.checks_failing : [];
        const count = 'CI ' + (total ? passed + '/' + total : '?/?');
        // A check name inside the words wears single quotes ('test' not
        // reported) so it stands apart from the words around it.
        const q = n => "'" + n + "'";
        const failing = failed ? failed + ' failing' + (names.length ? ' (' + names.slice(0, 2).map(q).join(', ') + (names.length > 2 ? ', …' : '') + ')' : '') : '';
        const blocker = matches && a.blocker ? String(a.blocker) : '';
        // The unfinished count carries information; "no verdict yet" or a
        // bare "running" beside 12/66 did not (hivecommons/hive#16630). The
        // last one or two unfinished names are spelled out.
        const pendingNames = matches && Array.isArray(a.checks_pending) ? a.checks_pending.map(String).filter(Boolean) : [];
        const pendingCount = total ? Math.max(total - passed - failed, pendingNames.length) : pendingNames.length;
        const pending = verb => !pendingCount ? verb : pendingNames.length && pendingNames.length <= STAGE_TRACKER_PENDING_CHECKS_NAMED ? pendingNames.map(q).join(', ') + ' ' + verb : pendingCount + ' ' + verb;
        switch (state) {
          case 'passing': return count + ' passed';
          case 'failing': return count + ' · ' + (failing || 'failing' + (blocker ? ' (' + q(blocker) + ')' : ''));
          case 'running': return count + ' · ' + ((typeof stageTrackerStuckChecksWord === 'function' && stageTrackerStuckChecksWord(matches ? a : null, pendingCount)) || pending('running')) + (failing ? ' · ' + failing : '');
          case 'queued': return count + ' · ' + pending('queued') + (failing ? ' · ' + failing : '');
          case 'skipped': return count + ' · ' + (blocker ? q(blocker) + ' skipped' : 'skipped');
          case 'missing': {
            if (stageTrackerWorkflowApprovalPending(a) > 0) return count + ' · waiting on workflow approval' + (failing ? ' · ' + failing : '');
            return count + ' · ' + (passed ? (blocker ? q(blocker) + ' not reported' : 'not all reported') : 'no checks reported yet') + (failing ? ' · ' + failing : '');
          }
          default: {
            if (!total) return count + ' · no checks reported yet';
            if (failing) return count + ' · ' + failing + (pendingCount ? ' · ' + pending('running') : '');
            // A blocker here is a phrase ("commit statuses not observed") or
            // the one check whose result cannot be read.
            if (blocker) return count + ' · ' + (/\s/.test(blocker) ? blocker : q(blocker) + ' unclear');
            if (pendingCount) return count + ' · ' + pending('running');
            return count + ' · required set unknown';
          }
        }
      }
      const total = n('perspectives_total');
      const done = n('perspectives_done');
      const count = 'Review' + (total ? ' ' + done + '/' + total : '');
      const actor = matches && a.actor ? String(a.actor) : '';
      // How long a reviewer has held the PR, or how long a review has sat
      // queued with nobody on it (the server's elapsed word). It is what
      // separates "someone is on it" from "this queue is not draining".
      const elapsed = matches && a.elapsed ? ' · ' + String(a.elapsed) : '';
      const code = item.code_activity;
      const push = item.push;
      const newHead = !!((code && code.head === item.head && code.state === 'pushed') || (push && push.state === 'pushed' && push.sha === item.head) || (typeof stageTrackerHiveOwesReReview === 'function' && stageTrackerHiveOwesReReview(item)));
      // "re-review of d88928e": the hive reviewer's owed pass, named by
      // head so it never reads as the author's turn (hivecommons/hive#16615).
      const reReview = 're-review of ' + String(item.head || '').slice(0, 7);
      switch (state) {
        case 'approved': return count + ' approved';
        case 'changes_requested': return count + ' · changes requested';
        // The hive on the repair (adopted / remediating) is not a human
        // decision: the findings are the changes requested. Otherwise the
        // reviews are done and a person's sign-off is what is left — the
        // viewer's when the ask names them, else the owner's. Never
        // "awaiting human" to the human it waits on (hivecommons/hive#16572:
        // "why does review say awaiting humans if 5/5 reviews are good?").
        case 'human_decision': {
          if (stageTrackerHiveOwnsRepair(item)) return count + ' · changes requested';
          const q = item.decision_needed && item.decision_needed.question ? String(item.decision_needed.question).toLowerCase() : '';
          const me = typeof window !== 'undefined' && window._hiveUser ? String(window._hiveUser).toLowerCase() : '';
          const mine = !!me && new RegExp('@' + me.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + '(?![\\w-])').test(q);
          if (typeof stageTrackerGateAnswered === 'function' && stageTrackerGateAnswered(item)) return count + ' · ' + stageTrackerGateAnsweredWord(item);
          return count + (mine ? ' · needs your sign-off' : ' · needs owner sign-off');
        }
        case 'reviewing': return count + ' · ' + (actor ? actor + ' reviewing' : 'in progress') + elapsed;
        case 'adjudicating': return count + ' · ' + (actor ? actor + ' adjudicating' : 'adjudicating');
        case 'assigned': return count + ' · ' + (actor ? actor + ' queued' : 'queued') + elapsed + stageTrackerQueueAheadWord(a);
        case 'unassigned': return count + ' · queued' + elapsed + stageTrackerQueueAheadWord(a);
        // Derived from the PR's own state when no reviewer has touched the
        // head (stage_tracker_review_fallback.go): the words are the
        // statement itself (hivecommons/hive#16661).
        case 'waiting_ci': case 'not_started': case 'not_requested': case 'closed': case 'unverified': return a.caption || count;
        default: return count + ' · ' + (newHead ? reReview : total && done ? 'perspectives' : 'queued');
      }
    }

    // How an answered sign-off ask was answered (human_gate.answered_via,
    // stage_tracker_gate.go gateAnsweredVia*).
    const STAGE_TRACKER_ANSWERED_VIA_REVIEW = 'review';
    const STAGE_TRACKER_ANSWERED_VIA_DASHBOARD = 'dashboard';
    const STAGE_TRACKER_ANSWERED_VIA_POLICY = 'policy';
    // Pure: the review word once the reviewer's sign-off ask on this head is
    // answered. "signed off" only for a GitHub Approve review (the
    // human_approver the lane recorded); a dashboard approval names who
    // approved; the owner-delegate policy reads "answered by policy"; else
    // "decision answered". Never "no sign-off pending", which read like a
    // missing DCO Signed-off-by.
    function stageTrackerGateAnsweredWord(item) {
      const g = item && item.human_gate && typeof item.human_gate === 'object' ? item.human_gate : null;
      const via = g && g.answered_via ? String(g.answered_via) : '';
      const by = String((g && g.answered_by) || '').trim().replace(/^@/, '');
      if (via === STAGE_TRACKER_ANSWERED_VIA_REVIEW || (!via && String((item && item.human_approver) || '').trim())) return 'signed off';
      if (via === STAGE_TRACKER_ANSWERED_VIA_POLICY) return 'answered by policy';
      if (via === STAGE_TRACKER_ANSWERED_VIA_DASHBOARD && by) return 'approved by ' + by;
      return 'decision answered';
    }

    // Unreported checks whose workflow runs sit behind GitHub's
    // approve-workflows gate (dependabot, forks): the CI blocker reads
    // "workflow-approval-required:<n>" (stage_tracker_activity.go). A
    // person's click moves them, so the chevron names the wait and wears
    // the person icon (hivecommons/hive#16599).
    const STAGE_TRACKER_WORKFLOW_APPROVAL_BLOCKER = 'workflow-approval-required:';
    // Up to this many unfinished check names are spelled out in the CI
    // chevron word; beyond it the count speaks (hivecommons/hive#16630).
    const STAGE_TRACKER_PENDING_CHECKS_NAMED = 2;
    const STAGE_TRACKER_WORKFLOW_APPROVAL_TIP = 'Needs a maintainer to approve the workflow runs on GitHub before the checks can start';
    function stageTrackerWorkflowApprovalPending(a) {
      if (!a) return 0;
      const b = String(a.blocker || '');
      if (b.indexOf(STAGE_TRACKER_WORKFLOW_APPROVAL_BLOCKER) === 0) return Math.max(1, Number(b.slice(STAGE_TRACKER_WORKFLOW_APPROVAL_BLOCKER.length)) || 0);
      return a.workflow_approval && Number(a.workflow_approval.pending) > 0 ? Number(a.workflow_approval.pending) : 0;
    }

    // The tiny ring in a CI / Review chevron: total steps around the
    // circle, filled clockwise from twelve — done (green or the state's
    // colour) first, then failed (red), the rest the muted track. Steps are
    // separated by a gap up to 16 of them, a continuous arc beyond. While
    // the track runs the next step pulses. Colours are CSS classes only
    // (tracker.css tokens); the SVG carries no raw colour.
    const STAGE_TRACKER_RING_SEGMENT_GAP_MAX = 16;
    const STAGE_TRACKER_RING_RADIUS = 6;
    const STAGE_TRACKER_RING_GAP_DEG = 14;
    function stageTrackerRingSvg(done, total, failed, state, label) {
      const t = Math.max(0, Math.floor(Number(total) || 0));
      const d = Math.min(t, Math.max(0, Math.floor(Number(done) || 0)));
      const f = Math.min(t - d, Math.max(0, Math.floor(Number(failed) || 0)));
      const st = String(state || '');
      const running = ['running', 'queued', 'reviewing', 'adjudicating', 'assigned'].includes(st);
      const tone = st === 'changes_requested' || st === 'failing' ? 'fail' : st === 'approved' || st === 'passing' ? 'pass' : st === 'human_decision' ? 'decided' : running ? 'live' : 'pass';
      const a11y = label || (t ? `${d} of ${t} done` + (f ? `, ${f} failed` : '') : 'no steps');
      const r = STAGE_TRACKER_RING_RADIUS, c = 8;
      const pt = (deg) => { const rad = (deg - 90) * Math.PI / 180; return (c + r * Math.cos(rad)).toFixed(2) + ' ' + (c + r * Math.sin(rad)).toFixed(2); };
      const arc = (from, to, cls) => {
        if (to - from >= 360) return `<circle class="${cls}" cx="${c}" cy="${c}" r="${r}"/>`;
        if (to <= from) return '';
        const large = to - from > 180 ? 1 : 0;
        return `<path class="${cls}" d="M${pt(from)} A${r} ${r} 0 ${large} 1 ${pt(to)}"/>`;
      };
      const open = `<svg class="ham-ico ham-ring ham-ring-${tone}${running ? ' ham-ring-running' : ''}" viewBox="0 0 16 16" fill="none" stroke-width="2.2" stroke-linecap="butt" role="img" aria-label="${esc(a11y)}" data-ring-total="${t}" data-ring-done="${d}" data-ring-failed="${f}">`;
      if (!t) return open + `<circle class="ham-ring-track" cx="${c}" cy="${c}" r="${r}"/></svg>`;
      const next = Math.min(t - 1, d + f);
      const segs = [];
      if (t <= STAGE_TRACKER_RING_SEGMENT_GAP_MAX) {
        const step = 360 / t;
        const gap = t === 1 ? 0 : Math.min(STAGE_TRACKER_RING_GAP_DEG, step / 3);
        for (let i = 0; i < t; i++) {
          const cls = 'ham-ring-seg ' + (i < d ? 'ham-ring-done' : i < d + f ? 'ham-ring-failed' : 'ham-ring-rest') + (running && i === next ? ' ham-ring-pulse' : '');
          segs.push(arc(i * step + gap / 2, (i + 1) * step - gap / 2, cls));
        }
      } else {
        const unit = 360 / t;
        segs.push(arc(0, 360, 'ham-ring-seg ham-ring-rest ham-ring-track'));
        segs.push(arc(0, d * unit, 'ham-ring-seg ham-ring-done'));
        segs.push(arc(d * unit, (d + f) * unit, 'ham-ring-seg ham-ring-failed'));
        if (running && d + f < t) segs.push(arc(next * unit, (next + 1) * unit, 'ham-ring-seg ham-ring-rest ham-ring-pulse'));
      }
      return open + segs.join('') + '</svg>';
    }

    // Pure: whether the row is parked on a person's decision — the human
    // gate's "decision" reason (085, a needs-decision ask), not a CI
    // finding and not a structured blocker or a missing App permission,
    // which name their own pill. A pending decision belongs to the review /
    // human gate, never to CI (quorum-companion#289: "CI 5/5 · required set
    // unknown" sat in the CI chevron beside "Needs human · decision").
    function stageTrackerOwesHumanDecision(item) {
      if (!item || (item.via_pr ? 'pr' : item.kind) !== 'pr') return false;
      if (String(item.unauthorized_step || '').trim()) return false;
      if (item.blocker && String(item.blocker.short || '').trim()) return false;
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      if (mods.indexOf('needs-decision') >= 0) return true;
      const need = typeof STAGE_TRACKER_NEEDS_DECISION === 'number' ? STAGE_TRACKER_NEEDS_DECISION : 85;
      if (Number(item.stage) === need) return true;
      return !!(item.decision_needed && String(item.decision_needed.question || '').trim());
    }

    // Which chevron carries a row stuck at column 50 with no track in
    // motion: the track that has not settled — CI unless it passed, else
    // Review (a pending verdict or a sign-off). A row never shows no
    // filled chevron (hivecommons/hive#16599).
    function stageTrackerStalledTrack(item) {
      const on = kind => { const a = item && item[kind + '_activity']; return a && item.head && a.head === item.head ? a.state || 'unknown' : 'unknown'; };
      if (typeof stageTrackerStageTrack === 'function' && stageTrackerStageTrack(item)) return '';
      // A 085 PR a person acts on whose review already asked for that
      // person (human_decision) is at Review: the ask came from the
      // review, whatever CI has or has not reported (hivecommons/hive#17453).
      if (on('review') === 'human_decision' && typeof stageTrackerPersonActsOnPR === 'function' && stageTrackerPersonActsOnPR(item)) return 'review';
      // 060 reviewed with every check on the head concluded: the review is
      // the row's own stage, so Review is the lit chevron; CI is its
      // blocker only when a check is red (hivecommons/hive#17508).
      if (Number(item.stage) === 60 && on('ci') !== 'failing') return 'review';
      // A person's decision is the review / human gate's chevron, not CI's,
      // whatever CI's count reads. Only a red check — a CI finding the
      // person is being asked to act on — keeps CI lit.
      if (on('ci') !== 'failing' && typeof stageTrackerOwesHumanDecision === 'function' && stageTrackerOwesHumanDecision(item)) return 'review';
      if (on('ci') !== 'passing') return 'ci';
      return 'review';
    }

    // ", 3 ahead" when the backend knows the swarm queue position.
    function stageTrackerQueueAheadWord(a) {
      const n = a && Number(a.queue_ahead);
      return Number.isFinite(n) && n > 0 ? ', ' + n + ' ahead' : '';
    }

    // The track that IS the item's current stage: at review pending (050)
    // the Review column. It is lit whenever its verdict has not settled —
    // queued, in progress, adjudicating alike — because the chevron that
    // corresponds to the stage is the lit one (hivecommons/hive#16599,
    // reversing #16545's "queued = pending" for the stage column only).
    function stageTrackerStageTrack(item) {
      if (!item || Number(item.stage) !== 50) return '';
      const a = item.review_activity;
      const st = a && item.head && a.head === item.head ? a.state || 'unknown' : 'unknown';
      return ['approved', 'changes_requested', 'human_decision'].includes(st) ? '' : 'review';
    }

    function stageTrackerHiveOwnsRepair(item) {
      if (!item || item.needs_human || item.on_hold || item.hold) return false;
      const code = item.code_activity;
      const hive = code && code.head === item.head && ['adopted', 'remediating', 'unassigned', 'fix_pushed', 'fixing'].includes(code.state);
      return !!(hive || item.stage === 74 || item.adopted_by);
    }

    // A row parked on a person: the contributor's move (071/072 or a
    // waiting_owner code word), a hold, or a human decision. Nothing of
    // the hive's is in motion on it, so no CI / Review track is amber.
    function stageTrackerWaitingOnPerson(item) {
      if (!item) return false;
      if (item.needs_human || item.on_hold || item.hold) return true;
      const stage = Number(item.stage);
      // A freshly pushed head is in motion: checks run on it, matching
      // tracker-row-anchor's column-50 anchor (hivecommons/hive#16552).
      if ((stage === 71 || stage === 72) && !(item.push && ['pushed', 'checking'].includes(item.push.state)) && !(typeof stageTrackerHiveOwesReReview === 'function' && stageTrackerHiveOwesReReview(item))) return true;
      const code = item.code_activity;
      return !!(code && code.head === item.head && code.state === 'waiting_owner');
    }

    // A CI / Review track is in motion only on concrete evidence on the
    // current head: a check-run in_progress / queued, or a reviewer
    // running / queued (or the backend's own active flag). Checks that
    // have not reported, unknown evidence and settled verdicts are not
    // motion (hivecommons/hive#16540).
    function stageTrackerTrackRunning(item, kind) {
      const a = item && item[kind + '_activity'];
      if (!a || !item.head || a.head !== item.head) return false;
      // A 085 PR a person acts on (stageTrackerPersonActsOnPR) is parked,
      // but checks genuinely running on its head are still motion: the CI
      // track is its real stage and lights (hivecommons/hive#17453).
      // Inferred motion (the ring count below) stays off for it.
      const personActs = typeof stageTrackerPersonActsOnPR === 'function' && stageTrackerPersonActsOnPR(item);
      if (stageTrackerWaitingOnPerson(item) && !personActs) return false;
      const moving = kind === 'ci' ? ['running', 'queued'] : ['reviewing', 'adjudicating', 'assigned'];
      if (a.active || moving.includes(a.state)) return true;
      // A CI ring that is not full is a running ring: checks counted on
      // the head but not yet passed or failed are still in motion unless
      // the track has settled on a word of its own (a finding, a pass, a
      // skip, an unreported required check, a person's decision)
      // (hivecommons/hive#16631).
      if (kind !== 'ci') return false;
      // Inferred motion only; a row parked on a person's decision is not
      // waiting on checks, whatever its cached counts say.
      if ((item.decision_needed && item.decision_needed.question) || item.human_attention) return false;
      const total = Number(a.checks_total) || 0, done = (Number(a.checks_passed) || 0) + (Number(a.checks_failed) || 0);
      // The backend's own `unknown` (an ambiguous required run, statuses
      // not read) is not motion either: a 2/3 ring with a never-reported
      // check lit CI for eight hours on a green head (hivecommons/hive#17508).
      const settledWords = ['passing', 'failing', 'skipped', 'missing', 'human_decision', 'unknown'];
      return total > 0 && done < total && !settledWords.includes(a.state);
    }

    // Whether a CI / Review track would light on its own: it runs on the
    // current head, it is the stage's own track (column 50), or it is the
    // stalled blocker of a row with nothing in motion.
    function stageTrackerTrackWouldLight(item, kind, current, stalledTrack) {
      if (stageTrackerTrackRunning(item, kind)) return true;
      if (current && typeof stageTrackerStageTrack === 'function' && stageTrackerStageTrack(item) === kind) return true;
      return stalledTrack === kind;
    }

    // Pure: the ONE lit track of column 50 — exactly one chevron per row is
    // the current stage. When both tracks would light (a push lands while
    // the previous review is still being re-adjudicated: CI running AND
    // Review adjudicating, hivecommons/hive#17335 under PR #17308), the
    // earliest wins — CI — and Review is drawn dim with a "re-review
    // queued" note instead of a second amber chevron. '' when neither
    // track lights (the stage chevron is the row's one active chevron).
    function stageTrackerLeadTrack(item, current, stalledTrack) {
      return ['ci', 'review'].find(kind => stageTrackerTrackWouldLight(item, kind, current, stalledTrack)) || '';
    }

    // The muted note a demoted (would-light but not lead) track wears:
    // "re-review queued" for a Review whose head was just pushed, "review
    // in progress" while a reviewer genuinely runs beside CI, "review
    // queued" / "CI queued" otherwise.
    function stageTrackerQueuedTrackNote(item, kind) {
      if (kind === 'ci') return 'CI queued';
      const push = item && item.push;
      const code = item && item.code_activity;
      const newHead = !!((code && code.head === item.head && code.state === 'pushed') || (push && push.state === 'pushed' && push.sha === item.head) || (typeof stageTrackerHiveOwesReReview === 'function' && stageTrackerHiveOwesReReview(item)));
      if (newHead) return 're-review queued';
      const a = item && item.review_activity;
      const st = a && a.head === item.head ? a.state : '';
      return st === 'reviewing' || st === 'adjudicating' ? 'review in progress' : 'review queued';
    }

    // Pure: "12m ago" beside a timestamp; "just now" under a minute.
    function stageTrackerAgoWord(atMs, nowMs) { const mins = Math.floor((nowMs - atMs) / 60000); return !Number.isFinite(mins) || mins < 1 ? 'just now' : mins < 60 ? mins + 'm ago' : mins < 1440 ? Math.floor(mins / 60) + 'h ago' : Math.floor(mins / 1440) + 'd ago'; }
    // Evidence is supplied independently by the backend. A native 050 label
    // cannot say who reviews, whether checks run, or whether an author codes.
    // The chevron wears its glyph plus the count words from
    // stageTrackerTrackWord (hivecommons/hive#16484). Style follows the
    // track's own state on the current head: running = the full active
    // fill (both tracks may be lit at once; the words disambiguate); done,
    // a finding, pending and decided are words in their colour on the muted
    // field — only a running track is filled (hivecommons/hive#16540); not
    // started = the empty chevron with the glyph alone. Freshness gates only
    // the pulse.
    function stageTrackerActivityTrackHtml(item, kind, sg, blank, nowMs, opts) {
      if (blank) return `<li class="ham-seg blank" data-track="${kind}" data-route-state="blank" aria-hidden="true"></li>`;
      const name = kind === 'ci' ? 'CI' : 'Review';
      const a = item && item[kind + '_activity'];
      const matches = a && item.head && a.head === item.head;
      // No evidence for the head is still a statement with a next step —
      // never "activity unknown" (hivecommons/hive#16661).
      const noData = name + ' · no data for head ' + (item.head ? String(item.head).slice(0, 7) : 'unknown') + ' yet · refreshing';
      let caption = matches ? a.caption || noData : noData;
      // A legacy "CI unknown · reason" caption keeps its reason behind the statement.
      caption = caption.replace(/^(CI|Review) unknown(?= ·|$)/, noData);
      const observed = matches && a.observed_at ? Date.parse(a.observed_at) : NaN;
      const activityFreshMS = 2 * 60 * 1000;
      const clock = Number(nowMs) || Date.now();
      const stale = Number.isFinite(observed) && (clock - observed > activityFreshMS || observed > clock);
      const current = sg.state === 'active';
      const state = matches ? a.state || 'unknown' : 'unknown';
      // A settled verdict on the head stays known as its observation
      // ages; only motion needs a fresh observation (hivecommons/hive#16617).
      const settledState = ['approved', 'changes_requested', 'human_decision', 'passing', 'failing', 'skipped', 'missing', 'waiting_ci', 'not_started', 'not_requested', 'closed', 'unverified'].includes(state);
      const fresh = Number.isFinite(observed) && !stale;
      const known = matches && state !== 'unknown' && (settledState || fresh);
      let active = known && fresh && a.active;
      const perspectives = matches && kind === 'review' && Array.isArray(a.perspectives) ? a.perspectives : [];
      const perspectiveMark = v => v === 'approve' ? '✓' : ['changes_requested', 'reject'].includes(v) ? '✗' : v === 'requires_human' ? 'requires human' : String(v || '?');
      const perspectiveLine = p => String(p.name || 'perspective') + ' ' + perspectiveMark(p.verdict) + (p.summary ? ': ' + p.summary : '');
      const ownsPR = item.kind === 'pr' || item.via_pr;
      const text = typeof stageTrackerTrackWord === 'function' ? stageTrackerTrackWord(item, kind, current) : (matches ? a.caption || name + ' ' + state : '');
      const finished = matches && (state === 'passing' || state === 'approved');
      const finding = matches && (state === 'failing' || state === 'changes_requested');
      // A complete verdict parked on a person is settled (muted icon).
      const settled = matches && state === 'human_decision' && (!known || !a.active);
      // ACTIVE = filled amber with its words; exactly ONE active chevron on
      // a row. A track would light while it genuinely runs on the current
      // head, when it is the stage's own track (stageTrackerStageTrack), or
      // when it is the stalled blocker of a row with nothing in motion
      // (opts.stalled, still amber-muted) — but only the row's lead track
      // (opts.lead, the earliest that would light; stageTrackerLeadTrack)
      // is active. A demoted track is dim with a muted queued note
      // (hivecommons/hive#17335: CI 7/11 and Review 5/5 both amber after a
      // push). Everything else is the icon alone — green for a pass, red
      // for a finding, neutral when not run or decided — with its count
      // words in the tooltip (hivecommons/hive#16599).
      const running = stageTrackerTrackRunning(item, kind);
      const stageTrack = current && typeof stageTrackerStageTrack === 'function' && stageTrackerStageTrack(item) === kind;
      const stalled = !!(opts && opts.stalled) && current && !running;
      const wouldLight = running || stageTrack || stalled;
      // No lead named (harnesses lifting this function alone): this track leads itself.
      const lead = opts && opts.lead ? opts.lead : (wouldLight ? kind : '');
      const lit = wouldLight && lead === kind;
      const queued = wouldLight && !lit;
      const queuedNote = queued && typeof stageTrackerQueuedTrackNote === 'function' ? stageTrackerQueuedTrackNote(item, kind) : '';
      // A demoted track is still: no pulse beside the lead.
      if (queued) active = false;
      // The lit track of a 085 PR a person acts on wears an amber marker
      // (ham-human-gated): the chevron is the real stage, the gate is the
      // needs-human pill beside it (hivecommons/hive#17453).
      const humanGated = lit && !(opts && opts.gateElsewhere) && ((typeof stageTrackerPersonActsOnPR === 'function' && stageTrackerPersonActsOnPR(item)) || (typeof stageTrackerHumanGateReasons === 'function' && stageTrackerHumanGateReasons(item).length > 0));
      const cls = lit ? 'active' + (stalled ? ' ham-stalled' : '') + (humanGated ? ' ham-human-gated' : '') : (finished ? 'done' : finding ? 'failing' : settled ? 'done decided' : 'todo') + (queued ? ' ham-track-queued' : '');
      const approvalPending = kind === 'ci' && matches ? stageTrackerWorkflowApprovalPending(a) : 0;
      const humanAction = approvalPending > 0 ? STAGE_TRACKER_WORKFLOW_APPROVAL_TIP : kind === 'review' && state === 'human_decision' && !(typeof stageTrackerGateAnswered === 'function' && stageTrackerGateAnswered(item)) ? 'Needs a person\'s decision' : '';
      const personIco = stalled && humanAction ? stageTrackerIcon('human', 'ham-ico ham-actor-ico', humanAction) : '';
      const source = matches ? a.source || 'unavailable' : 'unavailable';
      const freshness = !Number.isFinite(observed) ? 'observation time unknown' : (stale ? 'stale · ' : 'observed · ') + new Date(observed).toISOString() + ' (' + stageTrackerAgoWord(observed, clock) + ')';
      const since = matches && a.since && Number.isFinite(Date.parse(a.since)) ? ' · since ' + new Date(a.since).toISOString() : '';
      // A sign-off ask: the tooltip carries the question itself (who should
      // decide what, and why — "workflow change from a fork") when the
      // review evidence did not already quote it.
      const ask = matches && state === 'human_decision' && item.decision_needed && item.decision_needed.question ? String(item.decision_needed.question) : '';
      // The backend's plain-language sentence behind the caption rides in
      // the tooltip only; the chevron clamps the caption.
      const detail = matches && a.detail ? String(a.detail) : '';
      const sinceAgo = matches && a.since && Number.isFinite(Date.parse(a.since)) && settledState ? ' · ' + stageTrackerAgoWord(Date.parse(a.since), clock) : '';
      // Each fact once (hivecommons/hive#16630): the count word, then the
      // caption unless the detail sentence already spells it out, then the
      // blocker and the ask unless an earlier fact already names them.
      const facts = [];
      const say = fact => { if (fact && !facts.some(f => f.toLowerCase().includes(fact.toLowerCase()))) facts.push(fact); };
      say(text);
      if (!(text && detail)) say(caption);
      say(detail);
      if (matches && a.blocker) say(String(a.blocker));
      say(ask);
      let tip = facts.join(' · ') + sinceAgo + (perspectives.length ? ' · ' + perspectives.map(perspectiveLine).join(' · ') : '') + ' · head ' + (item.head || 'unknown') + ' · ' + source + ' · ' + freshness + since;
      const code = item.code_activity;
      const codeNote = code && code.head === item.head && Number(item.display_column) === 50 &&
        ((kind === 'review' && code.state === 'waiting_fixer') || (kind === 'ci' && code.state === 'waiting_ci')) ? code.caption : '';
      if (codeNote) tip += ' · code source ' + (code.source || 'unavailable') + ' · observed ' + (code.observed_at || 'unknown') + ' · since ' + (code.since || 'unknown') + (code.blocker ? ' · ' + code.blocker : '');
      // The detour's words ride along, minus the code lane's "activity unknown"
      // (the Review tooltip states what is observed, hivecommons/hive#16661).
      const contextWord = kind === 'review' && sg.state === 'active' && !codeNote && sg.detour ? String(sg.detour.text || '').replace(/ · activity unknown$/, ' · no fix work observed yet').replace(/^Code activity unknown$/, 'no code work observed yet') : '';
      let decided = kind === 'review' && sg.state === 'active' && item.decided && typeof stageTrackerMergeGateWordHtml === 'function' ? stageTrackerMergeGateWordHtml(item, nowMs) : '';
      const codeObserved = Date.parse(code && code.observed_at || '');
      const codeFresh = code && code.head === item.head && code.source === 'fix-dispatch+successful-edit+verified-git-worktree' && code.active && code.state === 'fixing' && Number.isFinite(codeObserved) && codeObserved <= clock && clock - codeObserved <= activityFreshMS;
      if (!codeFresh) decided = decided.replace(/>(?:Fixing|Remediating)(?=\s|<)/g, '>Fix requested');
      const sha7 = item.head ? String(item.head).slice(0, 7) : '';
      const waitLead = current && ownsPR && typeof stageTrackerTrackLead === 'function' ? stageTrackerTrackLead(item) : null;
      // Only an active track carries words; an inactive one is its icon
      // (ring) in the pass / fail / neutral colour, words in the tooltip.
      const verdict = finished ? 'pass' : finding ? 'fail' : '';
      // A row on hold or blocked says so in the lit chevron.
      const parked = lit && typeof stageTrackerParkedWord === 'function' ? stageTrackerParkedWord(item) : '';
      const words = lit ? text + (parked ? ' · ' + parked : '') : queuedNote || name;
      const word = !lit ? '' : typeof stageTrackerChevronFitHtml === 'function' ? stageTrackerChevronFitHtml(words, esc(words), parked) : esc(words);
      const evidenceURL = matches && /^https?:\/\//i.test(String(a.url || '')) ? a.url : '';
      // The glyph is the ring of steps (checks / perspectives) once a
      // count exists; the flask / eye only while no total is known.
      const ringTotal = matches ? Number(a[kind === 'ci' ? 'checks_total' : 'perspectives_total']) || 0 : 0;
      const ringDone = matches ? Number(a[kind === 'ci' ? 'checks_passed' : 'perspectives_done']) || 0 : 0;
      const ringFailed = kind === 'ci' && matches ? Number(a.checks_failed) || 0 : 0;
      const ringLabel = name + ': ' + (text || (ringTotal ? ringDone + '/' + ringTotal : 'no count'));
      const icon = ringTotal && typeof stageTrackerRingSvg === 'function' ? stageTrackerRingSvg(ringDone, ringTotal, ringFailed, running ? (kind === 'ci' ? 'running' : 'reviewing') : state, ringLabel) : stageTrackerIcon(kind === 'ci' ? 'ci' : 50, 'ham-ico', name);
      const evidenceLink = ownsPR && evidenceURL ? `<a href="${esc(evidenceURL)}" target="_blank" rel="noopener noreferrer" aria-label="${esc('Open current-head ' + name + ' evidence')}">${icon}${word}</a>` : icon + word;
      const routeState = (sg.state || 'todo') + (sg.detour ? ' detoured' : '');
      const hold = item.hold;
      // Whether anybody is reviewing leads the hover, and wears a mark.
      const reviewLine = lit && kind === 'review' && typeof stageTrackerWorkLine === 'function' ? stageTrackerWorkLine(item, nowMs, true) : '';
      const detailTip = (current ? 'Current pipeline phase · ' : '') + name + ': ' + tip +
        (matches && a.actor ? ' · actor ' + a.actor : '') +
        (codeNote || contextWord ? ' · ' + (codeNote || contextWord) : '') +
        (hold ? ' · ' + (hold.pill || 'Held by @' + hold.by) + (hold.reason ? ' · ' + hold.reason : '') : '') +
        (humanGated && item.decision_needed && item.decision_needed.question && !String(tip).includes(String(item.decision_needed.question)) ? ' · needs a person: ' + String(item.decision_needed.question) : '') +
        (waitLead ? ' · hive is waiting on ' + waitLead.waitingOn + (waitLead.newHead && sha7 ? ' for new head ' + sha7 : '') : '') +
        (queuedNote ? ' · ' + queuedNote + ' behind ' + (lead === 'ci' ? 'CI' : 'Review') : '');
      const fullTip = typeof stageTrackerChevronHover === 'function' ? stageTrackerChevronHover(words, [parked ? stageTrackerParkedLine(item) : reviewLine, detailTip]) : detailTip;
      const tipID = 'ham-track-tip-' + [item.repo || '', item.kind || '', item.number || 0, kind].map(x => encodeURIComponent(String(x))).join('-');
      // The demoted track's note sits outside the copy span: inactive
      // chevrons carry no words, only this muted queued note.
      const queuedHtml = queuedNote ? `<span class="ham-track-note">${esc(queuedNote)}</span>` : '';
      const copy = `<span class="ham-chevron-copy ham-track-state${lit ? '' : ' ham-track-verdict'}">${evidenceLink}</span>${queuedHtml}${personIco}${reviewLine ? stageTrackerWorkMarkHtml(item, nowMs, true) : ''}`;
      return `<li class="ham-seg ham-activity-track ${cls}${current ? ' ham-current' : ''}" data-track="${kind}"${stalled ? ' data-stalled="true"' : ''}${queued ? ' data-queued="true"' : ''} data-route-state="${esc(routeState)}" data-activity-state="${esc(state)}" data-display-state="${known ? 'known' : 'unknown'}"${verdict ? ` data-verdict="${verdict}"` : ''}${current ? ' aria-current="step"' : ''}${active ? ' data-motion="active"' : ''}${ownsPR ? ` title="${typeof stageTrackerHoverAttr === 'function' ? stageTrackerHoverAttr(fullTip) : esc(fullTip)}"` : ''} aria-label="${esc(fullTip)}"><span class="ham-chevron-info config-info" tabindex="0" title="" aria-label="${esc(fullTip)}" aria-describedby="${esc(tipID)}">${copy}<span id="${esc(tipID)}" class="config-tooltip ham-chevron-tip" role="tooltip">${typeof stageTrackerChevronTipHtml === 'function' ? stageTrackerChevronTipHtml(fullTip) : esc(fullTip)}${decided ? `<span class="ham-track-context">${decided}</span>` : ''}</span></span></li>`;
    }

    // Chevrons for one item. range bounds the columns the item owns (an
    // issue row stops at PR in progress, a nested PR row starts there);
    // columns outside it are invisible spacers that keep the grid aligned.
    // Only the active chevron carries hover text (stage name, description,
    // whose move it is); passed and upcoming chevrons have none.
    function stageTrackerStripItems(item, stages, range, nowMs, ctx) {
      // Local: harnesses lift this function without the file's constants.
      const claimedColumn = 20;
      const segs = stageTrackerSegments(item, stages, nowMs, ctx);
      const trains = ctx && ctx.trains;
      const curStage = Number(item.stage) || 0;
      const from = range && range.from != null ? range.from : -Infinity;
      const to = range && range.to != null ? range.to : Infinity;
      const actorKind = stageTrackerActorKind(item);
      const humanIcon = actorKind === 'human' || actorKind === 'maintainer';
      // A current requirement from the server (human_attention), or a
      // decision the row carries itself (045 / 085 with decision_needed,
      // which the server leaves out of human_attention past the gate).
      const humanRequired = typeof stageTrackerHumanAttentionOf !== 'function' || !!stageTrackerHumanAttentionOf(item) || (typeof stageTrackerNeedsHumanAsk === 'function' && !!stageTrackerNeedsHumanAsk(item));
      // The next mover's face when a clanker is it: the server's stage_actor
      // carries the login, used only when it names the same kind. Without
      // one, the kind's glyph (unchanged).
      const actorLogin = typeof stageTrackerActorFaceLogin === 'function' ? stageTrackerActorFaceLogin(item, actorKind) : '';
      // On a row a live holder works the icon says who is remediating.
      const actorLabel = typeof stageTrackerActorFaceLabel === 'function' ? stageTrackerActorFaceLabel(item, actorKind, actorLogin) : 'Next move: ' + actorKind;
      const actorIco = actorKind && (!humanIcon || humanRequired)
        ? (typeof clankerFace === 'function'
          ? clankerFace(actorKind, actorLogin, 'ham-ico ham-actor-ico', actorLabel)
          : stageTrackerIcon(actorKind, 'ham-ico ham-actor-ico', actorLabel))
        : '';
      const actorTip = stageTrackerActorTip(item);
      // Guarded: test harnesses lift this function by name without stageTrackerHumanReason.
      const humanReason = (!humanIcon || humanRequired) && typeof stageTrackerHumanReason === 'function' ? stageTrackerHumanReason(item, actorKind) : '';
      const claimant = typeof stageTrackerClaimant === 'function' ? stageTrackerClaimant(item) : null;
      const holderShort = claimant ? stageTrackerClaimantShort(claimant) : '';
      // "· @odttlnt's clanker · ■ offline 3h": the holder's live state
      // rides after the holder when the row's presence is theirs.
      const holderPresence = holderShort && typeof stageTrackerHolderPresenceHtml === 'function' ? stageTrackerHolderPresenceHtml(item, claimant, nowMs) : '';
      const holderHtml = holderShort ? `<span class="ham-holder"> · ${esc(holderShort)}${holderPresence}</span>` : '';
      // A row whose next mover is nobody (an unclassified PR under its
      // issue reads "PR in progress") still shows WHO holds it: the
      // holder's own kind icon stands where the actor icon would
      // (hivecommons/hive#15541).
      const holderKind = claimant ? stageTrackerClaimantIconKind(claimant) : '';
      // The claim holder's face when the holder is a clanker: claimant.login
      // is the contributor's GitHub login (c-<hex> ids never reach here).
      const holderSvg = holderShort && !actorIco && (holderKind !== 'human' || humanRequired)
        ? (typeof clankerFace === 'function'
          ? clankerFace(holderKind, claimant.login, 'ham-ico ham-actor-ico', stageTrackerClaimantLine(claimant, nowMs))
          : stageTrackerIcon(holderKind, 'ham-ico ham-actor-ico', stageTrackerClaimantLine(claimant, nowMs)))
        : '';
      // The holder's clanker counts ride the icon's own hover (hivecommons/hive#22383).
      const holderIco = holderSvg && claimant.login && typeof stageTrackerWithPersonCard === 'function' ? stageTrackerWithPersonCard(holderSvg, claimant.login) : holderSvg;
      // Static chevrons carry no data-motion: the CSS only animates the two
      // moving buckets. The hive-acting pulse needs an agent actually on
      // the item (tracker-cues: working); a hive stage with nobody on it is
      // waiting, and its tooltip says so.
      // tracker-cues helpers are optional here so a lifted copy of this
      // function (tests, previews) renders without them.
      const worker = typeof stageTrackerWorkingOn === 'function' ? stageTrackerWorkingOn(item, ctx && ctx.workers) : null;
      const code = item.code_activity;
      const codeObserved = code && code.observed_at ? Date.parse(code.observed_at) : NaN;
      const codeFreshMS = 2 * 60 * 1000;
      const clock = Number(nowMs) || Date.now();
      const codeWorking = code && code.head === item.head && code.source === 'fix-dispatch+successful-edit+verified-git-worktree' && code.active && Number.isFinite(codeObserved) && codeObserved <= clock && clock - codeObserved <= codeFreshMS;
      let motion = stageTrackerMotion(item);
      if (code && !codeWorking && Number(item.display_column) === 30) motion = STAGE_TRACKER_MOTION_STATIC;
      if (motion === STAGE_TRACKER_MOTION_ACTIVE && !worker) motion = STAGE_TRACKER_MOTION_STATIC;
      if (codeWorking && Number(item.display_column) === 30) motion = STAGE_TRACKER_MOTION_ACTIVE;
      // Evidence-based remediation (stage_tracker_remediation.go): the PR in
      // progress chevron pulses only while somebody is KNOWN to be on a red
      // PR (kick / claim); "unassigned" is bright but still; a head the hive
      // deferred (hivecommons/hive#17347) is plain amber and still, its
      // successors and reason in the tooltip; a fix head pushed after the
      // red signal is done-style with its word.
      const codeOnHead = code && String(code.head || '') === String(item.head || '');
      const remediation = codeOnHead && ['unassigned', 'remediating', 'fix_pushed', 'deferred'].includes(code.state) ? code.state : '';
      if (remediation === 'remediating' && Number(item.display_column) === 30) motion = STAGE_TRACKER_MOTION_ACTIVE;
      const evidence = item.remediation && item.remediation.kind ? 'evidence: ' + item.remediation.kind + (item.remediation.actor ? ' by ' + item.remediation.actor : '') + (item.remediation.since ? ' since ' + item.remediation.since : '') + (item.remediation.source ? ' (' + item.remediation.source + ')' : '') : '';
      // Activation resolution (hivecommons/hive#16643): CI and Review are
      // resolved first. If either runs, the PR waits on it and nothing
      // else is active — the stage chevron (PR in progress, Merge queue …)
      // renders settled-current, icon only, its words in the tooltip, so
      // CI + Review is the one pair that can be active together and every
      // other row has exactly one active chevron. The stage chevron is the
      // ≥ 1 fallback: active only when no track is in motion.
      const tracksRunning = ['ci', 'review'].filter(kind => stageTrackerTrackRunning(item, kind)).length;
      const waitingOnTracks = tracksRunning >= 1;
      if (waitingOnTracks) motion = STAGE_TRACKER_MOTION_STATIC;
      const motionAttr = motion === STAGE_TRACKER_MOTION_STATIC ? '' : ` data-motion="${motion}"`;
      // Column 50 is the row's phase and no track moves: one track is
      // filled stalled so the row always shows where it is (#16599).
      const stalledTrack = tracksRunning === 0 && segs.some(sg => sg.number === 50 && sg.state === 'active') && typeof stageTrackerStalledTrack === 'function' ? stageTrackerStalledTrack(item) : '';
      // Exactly one lit track (hivecommons/hive#17335): the earliest that
      // would light leads; the other is dim with a queued note.
      const col50 = segs.find(sg => sg.number === 50);
      const leadTrack = col50 && typeof stageTrackerLeadTrack === 'function' ? stageTrackerLeadTrack(item, col50.state === 'active', stalledTrack) : '';
      return segs.map(sg => {
        if (sg.number === 50) return ['ci', 'review'].map(kind => stageTrackerActivityTrackHtml(item, kind, sg, sg.number < from || sg.number > to, nowMs, { stalled: stalledTrack === kind, lead: leadTrack, gateElsewhere: !!(ctx && ctx.gateElsewhere) })).join('');
        if (sg.number < from || sg.number > to) return `<li class="ham-seg blank${sg.cap ? ' cap' : ''}" aria-hidden="true"></li>`;
        // The one bar-level sign of a human gate: the lit chevron's amber
        // outline. The reasons and verbs live in the human-gate pill; a
        // secondary row of a shared PR (ctx.gateElsewhere) wears neither.
        const gateHere = sg.state === 'active' && !sg.cap && !(ctx && ctx.gateElsewhere) && typeof stageTrackerHumanGateReasons === 'function' && stageTrackerHumanGateReasons(item).length > 0;
        const fixPushed = sg.number === 30 && sg.state === 'done' && remediation === 'fix_pushed';
        const blockerNote = sg.state === 'done' && sg.blockerNote ? String(sg.blockerNote) : '';
        const cls = ['ham-seg', sg.state, sg.cap ? 'cap' : '', sg.state === 'active' && !sg.cap && waitingOnTracks ? 'ham-settled-current' : '', fixPushed ? 'ham-fix-pushed' : '', blockerNote ? 'ham-blocker-note' : '', sg.state === 'active' && sg.number === 30 && remediation ? 'ham-remediation-' + remediation : '', sg.cap && sg.terminal ? 'merged' : '', sg.detour ? 'detoured' : '', sg.hold ? 'ham-open-hold' : '', sg.blocked ? 'ham-open-blocked' : '', sg.draft ? 'ham-open-draft' : '', sg.isNew ? 'ham-open-new' : '', sg.advisory ? 'ham-open-advisory' : '', sg.needsHuman ? 'ham-open-needs-human' : '', sg.na ? 'ham-na' : '', sg.openSince && sg.openSince.stale ? 'ham-open-stale' : '', gateHere ? 'ham-human-gated' : ''].filter(Boolean).join(' ');
        const active = sg.state === 'active';
        let tip = '';
        let gateCaption = '';
        if (active) {
          tip = sg.label + (sg.description ? ' — ' + sg.description : '');
          if (sg.blocked) tip += ' — ' + stageTrackerBlockedTip(item);
          if (sg.draft) tip += ' — ' + STAGE_TRACKER_DRAFT_TIP;
          if (sg.isNew && typeof stageTrackerNewLines === 'function') tip = (typeof stageTrackerOpenTriageNeeded === 'function' && stageTrackerOpenTriageNeeded(item) ? 'Triage needed — ' : 'New — ') + stageTrackerNewLines(item, nowMs).join(' — ');
          if (sg.needsHuman) tip = STAGE_TRACKER_NEEDS_HUMAN_WORD + ': ' + String((item.needs_human_why && item.needs_human_why.reason) || '').trim() + (sg.number === 0 ? '. Later stages are not applicable until a person acts.' : '.');
          if (sg.advisory) tip = (item.advisory && item.advisory.caption) || 'Advisory for maintainers · read, then close';
          if (sg.openSince) tip += ' — open since ' + new Date(sg.openSince.ms).toISOString() + (sg.openSince.fromCreated ? ' (opened)' : '');
          // The shared Merge gate word hides 080 vs 095 vs 100; the chevron tooltip carries it.
          // With merge_gate in the payload the sentence is the gate's own
          // (what holds it, next sweep, soak left — #15073).
          const gateInfo = !sg.detour && typeof stageTrackerMergeGateInfo === 'function' ? stageTrackerMergeGateInfo(item, nowMs, trains) : null;
          if (gateInfo) {
            tip = sg.label + ' — ' + gateInfo.tip;
            gateCaption = [gateInfo.word, gateInfo.detail].filter(Boolean).join(' · ');
          }
          else if (!sg.detour && (curStage === 60 || curStage === 80)) tip = sg.label + ' — not yet admitted' + (item.caption || item.reason ? ' — ' + (item.caption || item.reason) : '');
          else if (curStage === STAGE_TRACKER_PRE_MERGE_SOAK) tip = sg.label + ' — admitted, soaking' + stageTrackerSoakLeft(item);
          else if (curStage === 100) tip = sg.label + ' — admitted, merging';
          // Why a person merges a 090 PR leads its tooltip (hivecommons/hive#14658).
          // The reason is the whole story; the stage description would only repeat it (hivecommons/hive#15394).
          else if (curStage === STAGE_TRACKER_READY_FOR_HUMAN_MERGE && item.human_merge_reason_text) tip = ((sg.detour && sg.detour.text) || sg.label) + ' — ' + String(item.human_merge_reason_text).trim();
          // A refusal on an earlier head is history, not the word: the
          // chevron reads the live stage and the hover keeps "merge attempt
          // on previous head failed: branch protection".
          const priorNote = !sg.cap && typeof stageTrackerPriorHeadMergeFailedNote === 'function' ? stageTrackerPriorHeadMergeFailedNote(item) : '';
          if (priorNote) tip += ' — ' + priorNote;
          if (actorTip && !sg.cap) tip += actorTip;
          if (claimant && !sg.cap) tip += ' · ' + stageTrackerClaimantLine(claimant, nowMs);
          // Working or waiting leads: what happens now, or what it waits on.
          if (!sg.cap && typeof stageTrackerCueLead === 'function') tip = stageTrackerCueLead(item, worker, nowMs) + tip;
          if (sg.number === 30 && item.code_activity && Number(item.display_column) === 30) {
            tip = (codeWorking ? code.caption : sg.detour ? sg.detour.text : 'Code activity unknown') + ' · head ' + (item.head || 'unknown') + ' · ' + (code.source || 'unavailable') + ' · observed ' + (code.observed_at || 'unknown') + ' · since ' + (code.since || 'unknown');
            if (code.detail) tip += ' · ' + code.detail;
            // A deferral names where the work went (hivecommons/hive#17347).
            if (remediation === 'deferred' && code.url) tip += ' · ' + code.url;
            if (remediation === 'deferred' && item.deferral && item.deferral.close_ok) tip += ' · Close now is on the row';
            if (evidence) tip += ' · ' + evidence;
            if (code.blocker) tip += ' · ' + code.blocker;
            if (claimant) tip += ' · ' + stageTrackerClaimantLine(claimant, nowMs);
          }
          if (waitingOnTracks && !sg.cap) tip = (tracksRunning === 2 ? 'Waiting on CI and review, both running' : 'Waiting on ' + (stageTrackerTrackRunning(item, 'ci') ? 'CI' : 'review') + ', running') + ' — ' + tip;
        }
        // Whether anybody is on it leads the hover, and wears a mark.
        const workLine = active && !waitingOnTracks && typeof stageTrackerWorkLine === 'function' && (sg.number === STAGE_TRACKER_PR_COLUMN || sg.number === claimedColumn) ? stageTrackerWorkLine(item, nowMs) : '';
        // A Claimed chevron always shows who holds it and for how long.
        const claim = active && !sg.cap && !waitingOnTracks && !sg.detour && sg.number === claimedColumn && typeof stageTrackerClaimFacts === 'function' ? stageTrackerClaimFacts(item, nowMs) : null;
        const workMark = workLine ? stageTrackerWorkMarkHtml(item, nowMs) : '';
        // A row on hold or blocked says so in the lit chevron, and why.
        const parked = active && !sg.cap && !waitingOnTracks && typeof stageTrackerParkedWord === 'function' ? stageTrackerParkedWord(item) : '';
        // The hover opens with the chevron's own text (stageTrackerChevronHover).
        const hover = (words, detail) => typeof stageTrackerChevronHover === 'function' ? stageTrackerChevronHover(words, [parked ? stageTrackerParkedLine(item) : '', claim ? stageTrackerClaimLine(item, nowMs) : '', parked ? '' : workLine, detail]) : [workLine, detail].filter(Boolean).join(' · ');
        let inner;
        const naTip = sg.na && !sg.cap ? sg.short + '\nNot applicable: waiting on a person (' + String((item.needs_human_why && item.needs_human_why.reason) || STAGE_TRACKER_NEEDS_HUMAN_WORD).trim() + ')' : '';
        // A lit chevron on a row parked on a person ("Needs human decision",
        // "Triage needed") is the trigger of the decision popover: the word
        // becomes a button and the chevron drops its native title so the
        // popover (which repeats the stage line) is its one hover text.
        const decision = active && !sg.cap && typeof stageTrackerDecisionOf === 'function' ? stageTrackerDecisionOf(item) : null;
        // On the merge gate the word carries its live detail and the
        // leading glyph says in words what hive is doing (#15073).
        const gateWord = active && !sg.cap && !sg.detour && typeof stageTrackerMergeGateWordHtml === 'function' ? stageTrackerMergeGateWordHtml(item, nowMs, trains) : '';
        // A detour word that already names the holder ("Returned to
        // @bob's clanker") does not repeat them after the dot.
        const detourHolder = sg.detour && holderShort && sg.detour.text.indexOf(holderShort) >= 0 ? '' : holderHtml;
        // A person's move says what for after the word, unless the word
        // already carries a why ("Ready for human merge · fenced files").
        const wordText = String(sg.detour ? sg.detour.text : (sg.short || ''));
        // A row that wears the one needs-human pill does not repeat "needs a
        // person" after the chevron word: the pill already names the person
        // owed and the hover keeps the actor's reason.
        const needsHumanPill = active && !sg.cap && (typeof stageTrackerNeedsHumanOf === 'function' ? !!stageTrackerNeedsHumanOf(item) : ((typeof stageTrackerHumanGateReasons === 'function' && stageTrackerHumanGateReasons(item).length > 0) || item.finisher === 'person'));
        const reasonHtml = active && !sg.cap && humanReason && !gateWord && !needsHumanPill && wordText.indexOf(' · ') < 0 && wordText.toLowerCase().indexOf(humanReason.toLowerCase()) < 0 ? `<span class="ham-human-reason"> · ${esc(humanReason)}</span>` : '';
        // A lit "PR in progress" names who works the PR with their kind
        // icon, the way "Waiting for @x" names its person (hive#16770): "PR in progress
        // · @thatguywob" + robot. The name rides inside the clamped copy
        // (truncates like every holder); the icon sits outside it. Nobody
        // known keeps the bare word. Guarded: harnesses lift by name.
        const progressActor = typeof stageTrackerPRProgressActor === 'function' && active && !sg.cap && sg.number === STAGE_TRACKER_PR_COLUMN && !sg.detour && !gateWord ? stageTrackerPRProgressActor(item, wordText) : null;
        // A Claimed chevron's face is its holder, so the words need no name.
        const progressHolderHtml = claim ? '' : holderHtml || (progressActor ? `<span class="ham-holder"> · ${esc(progressActor.who)}</span>` : '');
        // progressActor.who is "@login" (or a hive agent's name); only the
        // "@login" form carries a face, and only for a clanker.
        const progressLogin = progressActor && /^@/.test(String(progressActor.who || '')) ? String(progressActor.who).replace(/^@/, '') : '';
        const progressLabel = progressActor ? 'Working the PR: ' + progressActor.kind + ' ' + progressActor.who : '';
        const progressIco = progressActor && !actorIco && !holderIco
          ? (typeof clankerFace === 'function'
            ? clankerFace(progressActor.kind, progressLogin, 'ham-ico ham-actor-ico', progressLabel)
            : stageTrackerIcon(progressActor.kind, 'ham-ico ham-actor-ico', progressLabel))
          : '';
        // A deferral to a shared-CI incident links the incident in its
        // word, "Waiting on shared CI · #17463" (hivecommons/hive#17500).
        const incident = sg.detour && sg.number === 30 && remediation === 'deferred' && item.deferral && Number(item.deferral.incident) > 0 && item.deferral.incident_url ? '#' + Number(item.deferral.incident) : '';
        const detourText = incident && sg.detour.text.indexOf(incident) >= 0 ? esc(sg.detour.text).replace(esc(incident), `<a class="ham-incident-link" href="${esc(item.deferral.incident_url)}" target="_blank" rel="noopener" title="${esc('Shared-CI incident ' + incident)}">${esc(incident)}</a>`) : (sg.detour ? esc(sg.detour.text) : '');
        // A held / waived SHA requirement rides the lit chevron as a note (#18866).
        const shaHoldNote = active && !sg.cap && !sg.detour && !gateWord && typeof stageTrackerSHAHoldNoteHtml === 'function' ? stageTrackerSHAHoldNoteHtml(item) : '';
        // The owner-grace timer chip rides the lit chevron beside the stage
        // word (hivecommons/hive#29462): the row's countdown, not a pill.
        const graceChip = active && !sg.cap && !sg.detour && !gateWord && !waitingOnTracks && typeof stageTrackerOwnerGraceChipHtml === 'function' ? stageTrackerOwnerGraceChipHtml(item, nowMs) : '';
        const word = sg.detour ? `<span class="ham-detour${detourHolder ? ' ham-has-holder' : ''}">${detourText}${detourHolder}${reasonHtml}</span>` : (gateWord || `<span class="ham-seg-t${progressHolderHtml ? ' ham-has-holder' : ''}">${esc(sg.short)}${claim && claim.age && !parked ? ' · ' + esc(claim.age) : ''}${progressHolderHtml}${reasonHtml}${shaHoldNote}</span>`);
        const gateCue = gateWord && typeof stageTrackerGateCueHtml === 'function' ? stageTrackerGateCueHtml(item, nowMs, trains) : '';
        // The agent-working spinner (tracker-cues) names the agent and what
        // it did, so a spinning glyph is never unexplained.
        const workTip = code && Number(item.display_column) === 30 ? (codeWorking ? code.caption : '') : worker && typeof stageTrackerCueLead === 'function' ? stageTrackerCueLead(item, worker, nowMs).replace(/ — $/, '') : '';
        const workIco = workTip ? `<span class="ham-active-ico-wrap" role="img" aria-label="${esc(workTip)}">${stageTrackerIcon(sg.number, 'ham-ico ham-active-ico')}</span>` : stageTrackerIcon(sg.number, 'ham-ico ham-active-ico');
        // The cap chevron is the ✓ only once the PR is merged; until then
        // the column is the row's history and wears the history mark.
        if (sg.cap) inner = sg.terminal ? stageTrackerIcon(sg.number, 'ham-ico') : stageTrackerIcon('history', 'ham-ico ham-history-ico', 'History — no decisions or actions recorded yet');
        else if (active) {
          const shaHold = typeof stageTrackerSHAHoldOf === 'function' ? stageTrackerSHAHoldOf(item) : null;
          const shaHoldTip = shaHold ? shaHold.pill + ' — ' + shaHold.tip : '';
          const tipID = 'ham-chevron-tip-' + [item.repo || '', item.kind || '', item.number || 0, sg.number].map(x => encodeURIComponent(String(x))).join('-');
          const full = (gateWord || word) + (parked && !new RegExp(' · ' + parked + '\\b').test(wordText) ? `<span class="ham-human-reason"> · ${parked}</span>` : '');
          const words = typeof stageTrackerChevronText !== 'function' ? '' : waitingOnTracks && !sg.cap ? sg.short : stageTrackerChevronText(full);
          const caption = words && typeof stageTrackerChevronFitHtml === 'function' ? stageTrackerChevronFitHtml(words, full, parked) : full;
          const fullTip = hover(words, [tip, gateCaption || (sg.detour ? sg.detour.text : sg.short + (progressActor ? ' · ' + progressActor.who : '')), item.caption, item.reason,
            item.head ? 'head ' + item.head : '',
            item.hold ? (item.hold.pill || 'Held by @' + item.hold.by) + (item.hold.reason ? ' · ' + item.hold.reason : '') : '',
            shaHoldTip,
            graceChip ? stageTrackerOwnerGraceTip(item, stageTrackerOwnerGraceOf(item), Number(nowMs) || Date.now()) : ''].filter(Boolean).join(' · '));
          tip = hover(words, tip);
          const text = decision ? stageTrackerDecisionTriggerHtml(decision, caption, fullTip) : caption;
          // Deferred to a running track: the icon alone. A decision's
          // popover rides the human-gate pill's status segment then, so no
          // dim "Needs human …" words sit in the PR-in-progress slot
          // (hivecommons/hive#17470).
          const content = waitingOnTracks && !sg.cap ? stageTrackerIcon(sg.number, 'ham-ico') : `${gateCue}${workIco}<span class="ham-chevron-copy">${text}</span>${graceChip}${claim ? stageTrackerClaimFaceHtml(item) : actorIco || holderIco || progressIco}${workMark}`;
          // A decision's dialog is its sole hover/focus detail surface.
          inner = decision ? `<span class="ham-chevron-info ham-chevron-decision">${content}</span>` : `<span class="ham-chevron-info config-info" tabindex="0" title="" aria-label="${esc(fullTip)}" aria-describedby="${esc(tipID)}">${content}<span id="${esc(tipID)}" class="config-tooltip ham-chevron-tip" role="tooltip">${typeof stageTrackerChevronTipHtml === 'function' ? stageTrackerChevronTipHtml(fullTip) : esc(fullTip)}</span></span>`;
        } else if (fixPushed) {
          const pushedTip = [sg.short, code.caption, code.detail, evidence, item.head ? 'head ' + item.head : '', code.since ? 'since ' + code.since : ''].filter(Boolean).join(' · ');
          const tipID = 'ham-chevron-tip-' + [item.repo || '', item.kind || '', item.number || 0, sg.number].map(x => encodeURIComponent(String(x))).join('-');
          // Inactive = icon only (hivecommons/hive#16599): the pushed fix is
          // the green glyph; its caption rides the tooltip.
          inner = `<span class="ham-chevron-info config-info" tabindex="0" title="" aria-label="${esc(pushedTip)}" aria-describedby="${esc(tipID)}">${stageTrackerIcon(sg.number, 'ham-ico')}<span id="${esc(tipID)}" class="config-tooltip ham-chevron-tip" role="tooltip">${esc(pushedTip)}</span></span>`;
        } else if (blockerNote) {
          // The issue's own column keeps the blocker in view while the
          // covering PR's strip runs (hivecommons/docs#612): the word, the
          // person glyph, and the blocker's detail as the hover.
          const b = item.blocker || {};
          const noteTip = [blockerNote, b.detail, item.human_attention && item.human_attention.reason].filter(Boolean).join(' — ');
          const tipID = 'ham-chevron-tip-' + [item.repo || '', item.kind || '', item.number || 0, sg.number].map(x => encodeURIComponent(String(x))).join('-');
          inner = `<span class="ham-chevron-info config-info" tabindex="0" title="" aria-label="${esc(noteTip)}" aria-describedby="${esc(tipID)}">${stageTrackerIcon(sg.number, 'ham-ico')}<span class="ham-chevron-copy"><span class="ham-seg-t">${esc(blockerNote)}</span></span>${stageTrackerIcon('human', 'ham-ico ham-actor-ico', 'Next move: human')}<span id="${esc(tipID)}" class="config-tooltip ham-chevron-tip" role="tooltip">${esc(noteTip)}</span></span>`;
        } else if (naTip) inner = `<span class="ham-chevron-info" title="${typeof stageTrackerHoverAttr === 'function' ? stageTrackerHoverAttr(naTip) : esc(naTip)}" aria-label="${esc(naTip)}">${stageTrackerIcon(sg.number, 'ham-ico')}</span>`;
        else inner = stageTrackerIcon(sg.number, 'ham-ico');
        return `<li class="${cls}"${remediation && sg.number === 30 && (active || fixPushed) ? ` data-remediation="${esc(remediation)}"` : ''}${active ? `${sg.cap ? '' : motionAttr}${decision ? '' : ` title="${typeof stageTrackerHoverAttr === 'function' ? stageTrackerHoverAttr(tip) : esc(tip)}"`} aria-current="step"` : sg.cap || naTip || fixPushed || blockerNote ? '' : ` title="${esc(sg.short || sg.label || '')}"`}>${inner}</li>`;
      }).join('');
    }

    // Compact strips retain their column alignment; the current step gets a
    // full-width caption so detours and the next actor never need a hover.
    function stageTrackerCurrentStageHtml(item, stages, range, nowMs) {
      if (item.superseded && item.superseded.closer_pr) return `<p class="ham-current-stage">${esc(stageTrackerHeadline(item) + (item.superseded.keep_reason ? " · " + item.superseded.keep_reason : ""))}</p>`;
      const blocker = item.review_conversation_blocker ? `<p class="ham-current-stage ham-review-conversation-blocker">${esc('Blocked: ' + item.review_conversation_blocker)}</p>` : '';
      const active = stageTrackerSegments(item, stages, nowMs).find(sg => sg.state === 'active'
        && (!range || range.from == null || sg.number >= range.from)
        && (!range || range.to == null || sg.number <= range.to));
      if (!active) return blocker;
      const actor = active.cap || active.number === 50 ? '' : stageTrackerActorTip(item);
      const by = active.cap && item.terminal_merge && typeof stageTrackerMergedByText === 'function' ? stageTrackerMergedByText(item.merged_by) : '';
      const regressed = stageTrackerRegressionText(item, Date.now());
      let text = active.short + (by ? ' ' + by : '') + (active.detour && active.detour.text !== active.short ? ' · ' + active.detour.text : '') + actor + (regressed ? ' · ' + regressed : '');
      const decidedInfo = active.number === 50 && item.decided && typeof stageTrackerMergeGateInfo === 'function' ? stageTrackerMergeGateInfo(item, nowMs) : null;
      if (decidedInfo) {
        const code = item.code_activity;
        const observed = Date.parse(code && code.observed_at || '');
        const activityFreshMS = 2 * 60 * 1000;
        const clock = Number(nowMs) || Date.now();
        const working = code && code.head === item.head && code.source === 'fix-dispatch+successful-edit+verified-git-worktree' && code.active && code.state === 'fixing' && Number.isFinite(observed) && observed <= clock && clock - observed <= activityFreshMS;
        const word = !working && ['Fixing', 'Remediating'].includes(decidedInfo.word) ? 'Fix requested' : decidedInfo.word;
        text = word + (decidedInfo.detail ? ' · ' + decidedInfo.detail : '') + (regressed ? ' · ' + regressed : '');
      }
      const tracks = (item.kind === 'pr' || item.via_pr) && item.head ? ['ci', 'review'].map(kind => {
        const a = item[kind + '_activity'];
        const name = kind === 'ci' ? 'CI' : 'Review';
        const noData = name + ' · no data for head ' + String(item.head).slice(0, 7) + ' yet · refreshing';
        if (!a || a.head !== item.head) return noData;
        const observed = Date.parse(a.observed_at || '');
        const activityFreshMS = 2 * 60 * 1000;
        const clock = Number(nowMs) || Date.now();
        const fresh = Number.isFinite(observed) && observed <= clock && clock - observed <= activityFreshMS;
        const moving = a.active || ['running', 'reviewing', 'adjudicating'].includes(a.state);
        return (a.caption || noData).replace(/^(CI|Review) unknown(?= ·|$)/, noData) + (!Number.isFinite(observed) ? ' · observation time unknown' : !fresh ? ' · last observed ' + stageTrackerAgoWord(observed, clock) + (moving ? ' · refreshing' : '') : '');
      }).join(' · ') : '';
      return `<p class="ham-current-stage">${esc(text + (tracks ? ' · ' + tracks : ''))}</p>` + blocker;
    }

    // Phone progress pill (hivecommons/hive#17160): "Step 7/9 · Merge queue ·
    // 2h" stands in for the chevron strip at phone widths, where eight
    // chevrons cannot fit a 390px row. Pure: rendered into every strip-row
    // next to the <ol>, shown by tracker.css only inside the phone media
    // tier; tapping opens the full strip in a modal sheet
    // (stageTrackerPillSheet). Steps count chevrons as drawn — column 50 is
    // two (CI, Review) — within the row's range, so a nested PR row counts
    // only its own chevrons. Colour follows the strip: data-motion carries
    // the row's motion bucket, "merged" when the cap is lit.
    function stageTrackerPillHtml(item, stages, range, nowMs, ctx) {
      if (!item || (item.superseded && item.superseded.closer_pr)) return '';
      const from = range && range.from != null ? range.from : -Infinity;
      const to = range && range.to != null ? range.to : Infinity;
      const segs = stageTrackerSegments(item, stages, nowMs, ctx).filter(sg => sg.number >= from && sg.number <= to);
      let step = 0, total = 0, active = null;
      segs.forEach(sg => {
        const width = sg.number === 50 ? 2 : 1;
        if (sg.state === 'active' && !active) {
          active = sg;
          // Column 50: Review is the second chevron, lit when only it runs.
          step = total + (sg.number === 50 && typeof stageTrackerTrackRunning === 'function' && !stageTrackerTrackRunning(item, 'ci') && stageTrackerTrackRunning(item, 'review') ? 2 : 1);
        }
        total += width;
      });
      if (!active) return '';
      const parked = !active.cap && typeof stageTrackerParkedWord === 'function' ? stageTrackerParkedWord(item) : '';
      const said = active.detour && active.detour.text ? active.detour.text : active.short;
      const label = said + (parked && !new RegExp(' · ' + parked + '\\b').test(said) ? ' · ' + parked : '');
      const since = (stageTrackerSinceHtml(item, nowMs).match(/>([^<]*)<\/span>/) || [])[1] || '';
      const motion = active.cap && (active.terminal || item.terminal_merge) ? 'merged' : stageTrackerMotion(item);
      const words = `Step ${step}/${total} · ${label}${since ? ' · ' + since : ''}`;
      return `<button type="button" class="ham-pill" data-motion="${esc(motion)}" data-action="stageTrackerPillSheet" data-arg0="${esc(stageTrackerItemKey(item))}" data-stop="1" aria-label="${esc(words + ' — show pipeline steps')}"><span class="ham-pill-step">Step ${step}/${total}</span><span class="ham-pill-label">${typeof stageTrackerChevronFitHtml === 'function' ? stageTrackerChevronFitHtml(label, esc(label), parked) : esc(label)}</span>${since ? `<span class="ham-pill-since">${esc(since)}</span>` : ''}</button>`;
    }

    // Tap on the phone pill: the row's full chevron strip, its "since" age
    // and the current-stage caption in a bottom sheet (.hive-dialog
    // .modal-sheet, decorated by hiveWireDialog). The strip is cloned from
    // the row so the sheet shows exactly what the desktop row shows,
    // scrolling sideways when eight chevrons outgrow the sheet.
    function stageTrackerPillSheet(key) {
      const panel = document.getElementById('activity-monitor-panel');
      const row = panel && [...panel.querySelectorAll('.ham-row, .ham-sub')].find(r => (r.dataset.hamKey || r.dataset.hamSubKey || '') === String(key) || !!r.querySelector(`:scope > .ham-strip-row > .ham-pill[data-arg0="${CSS.escape(String(key))}"], :scope > .ham-phone-state > .ham-strip-row > .ham-pill[data-arg0="${CSS.escape(String(key))}"]`));
      if (!row) return;
      const stripRow = row.querySelector(':scope > .ham-strip-row') || row.querySelector(':scope > .ham-phone-state > .ham-strip-row');
      const pill = stripRow && stripRow.querySelector(':scope > .ham-pill');
      const caption = row.querySelector(':scope > .ham-current-stage');
      const head = row.querySelector(':scope > .ham-row-head .ham-ref, :scope > .ham-row-head .ham-pr-ref .ham-pr-num, .ham-phone-line .ham-ref');
      const active = stripRow && stripRow.querySelector('.ham-seg.active');
      const title = (head ? head.textContent.trim() + ' · ' : '') + (pill ? pill.querySelector('.ham-pill-label').textContent : 'Pipeline progress');
      // The phone card clamps the head to two lines and the needs-human note
      // to one (hivecommons/hive#17161); the sheet carries them in full.
      const fullTitle = ([...row.querySelectorAll(':scope > .ham-row-head .ham-title:not(.ham-no-issue-t), :scope > .ham-row-head .ham-pr-title')].map(n => n.textContent.trim()).filter(Boolean)
        .concat([...row.querySelectorAll(':scope > .ham-phone-title .ham-phone-title-text')].map(n => n.textContent.trim()).filter(Boolean))).join(' · ');
      const note = row.querySelector(':scope > .ham-human-context .cue-event-text') || row.querySelector(':scope > .ham-human-context > span');
      const overlay = document.createElement('div');
      overlay.className = 'hive-dialog-overlay';
      overlay.innerHTML = `<div class="hive-dialog ham-pill-sheet" role="dialog" aria-modal="true" aria-label="Pipeline progress"><div class="hive-dialog-title">${esc(title)}</div><div class="hive-dialog-body long modal-scroll">${fullTitle ? `<p class="ham-pill-sheet-title">${esc(fullTitle)}</p>` : ''}<div class="ham-pill-sheet-strip"></div>${note ? `<p class="ham-pill-sheet-note">${esc(note.textContent.trim())}</p>` : ''}${caption ? `<p class="ham-pill-sheet-caption">${esc(caption.textContent)}</p>` : ''}${active && active.title ? `<p class="ham-pill-sheet-tip">${esc(active.title)}</p>` : ''}</div><div class="hive-dialog-buttons"><button type="button" class="hv-btn btn-primary hive-dialog-btn primary" data-initial-focus>Close</button></div></div>`;
      const slot = overlay.querySelector('.ham-pill-sheet-strip');
      if (stripRow) {
        const copy = stripRow.cloneNode(true);
        copy.querySelectorAll('.ham-pill, .ham-anim-layer').forEach(n => n.remove());
        copy.querySelectorAll('[data-ham-prev-col]').forEach(n => n.removeAttribute('data-ham-prev-col'));
        copy.querySelectorAll('[tabindex]').forEach(n => n.removeAttribute('tabindex'));
        slot.appendChild(copy);
      }
      document.body.appendChild(overlay);
      if (typeof hiveRememberModalOpen === 'function') hiveRememberModalOpen(overlay);
      const done = () => { if (overlay.parentNode) overlay.remove(); if (pill && typeof pill.focus === 'function') pill.focus({ preventScroll: true }); };
      if (typeof hiveWireDialog === 'function') hiveWireDialog(overlay, done, undefined, '.primary', null, close => close());
      else overlay.querySelector('.primary').addEventListener('click', done);
    }

    // "040 Covered by PR" — the stage code plus the strip word the payload
    // names for it (the code alone when the stage table is not loaded yet).
    function stageTrackerStageWord(n) {
      const num = Number(n) || 0;
      const st = ((_stageTracker && _stageTracker.stages) || []).find(s => Number(s.number) === num);
      const code = String(num).padStart(3, '0');
      return st && (st.short || st.label) ? code + ' ' + (st.short || st.label) : code;
    }

    // Modifiers that park an item on a person. A regression on a row that
    // carries none of these and sits on a hive-driven stage is the hive's
    // to work through, so the dashboard must not dress it as a human call.
    const STAGE_TRACKER_HUMAN_MODS = ['hold', 'unauthorized', 'needs-human', 'needs-decision', 'needs-rebase', 'blocked', 'stalled'];
    // The modifiers the one human-gate pill absorbs when a row renders it.
    // The modifiers that only ever ride the one needs-human pill, never a
    // modifier pill of their own.
    const STAGE_TRACKER_ASK_MODS = ['needs-human', 'needs-decision'];
    const STAGE_TRACKER_GATE_MODS = ['hold'].concat(STAGE_TRACKER_ASK_MODS);
    // The pill says what happened in words ("stage ↓" read as a sort glyph,
    // hivecommons/hive#17335); after a push it says what caused the fall.
    const STAGE_TRACKER_HANDLED_TEXT = 'stage reset', STAGE_TRACKER_HANDLED_PUSH_TEXT = 'stage reset by push';
    const STAGE_TRACKER_HANDLED_NOTE = 'the hive is handling it — no action needed; clears on the next forward step';

    // True when the item is regressed but nothing about it waits on a
    // person: no human-gate modifier and not on a human-gated stage. Such a
    // row gets a muted "stage reset" pill and stays out of "Needs attention".
    function stageTrackerRegressionHandled(item) {
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      if (mods.indexOf('regressed') < 0) return false;
      if (mods.some(m => STAGE_TRACKER_HUMAN_MODS.indexOf(m) >= 0)) return false;
      return STAGE_TRACKER_ATTENTION_STAGES.indexOf(Number(item.stage) || 0) < 0;
    }

    // The regressed pill's explanation: which stage the item fell from and
    // to, when, and the reason recorded with the fall — so "regressed" never
    // needs a trip to the store to read. '' when the item is not regressed.
    // A hive-handled regression adds the note that nobody needs to act.
    function stageTrackerRegressionText(item, nowMs) {
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      const from = Number(item.regressed_from) || 0;
      if (mods.indexOf('regressed') < 0 || !from) return '';
      const cur = Number(item.stage) || 0;
      const to = Number(item.regressed_to) || cur;
      const atMs = Date.parse(item.regressed_at || '');
      let text = 'regressed: ' + stageTrackerStageWord(from) + ' → ' + stageTrackerStageWord(to);
      if (!isNaN(atMs)) text += ' at ' + agentNowClockTime(atMs, nowMs || Date.now());
      if (item.regressed_reason) text += ' because ' + String(item.regressed_reason);
      if (cur && cur !== to) text += ' · now ' + stageTrackerStageWord(cur);
      if (stageTrackerRegressionHandled(item)) text += ' · ' + STAGE_TRACKER_HANDLED_NOTE;
      return text;
    }

    // The name of one trail hop. The payload's history entries carry
    // {number, slug, at, ...} (StageTrackerHop); the strip word for the
    // number wins, the slug stands in before the stage table is loaded, and
    // '' means the hop cannot be named and is left out of the trail.
    function stageTrackerHopName(h) {
      if (!h || typeof h !== 'object') return '';
      const raw = h.number !== undefined ? h.number : h.stage;
      const num = Number(raw);
      if (raw !== undefined && raw !== null && raw !== '' && !isNaN(num)) {
        if (num === 0) return 'Open';
        const st = ((_stageTracker && _stageTracker.stages) || []).find(s => Number(s.number) === num);
        if (st && (st.short || st.label)) return st.short || st.label;
      }
      return h.slug ? String(h.slug) : '';
    }

    // "Trail: CI / Review → Needs human decision" — the last few hops of the
    // item's history by stage name; '' when fewer than two hops can be named.
    function stageTrackerTrailText(item) {
      const hist = Array.isArray(item && item.history) ? item.history : [];
      const names = hist.slice(-STAGE_TRACKER_TRAIL_HOPS).map(stageTrackerHopName).filter(Boolean);
      return names.length > 1 ? names.join(' → ') : '';
    }

    // Row tooltip: headline, reason, repo, author, flags, since, recent hops.
    function stageTrackerTooltip(item, nowMs) {
      const ak = item.author_kind || '';
      // Plain words for author_kind in hover text (hivecommons/hive#15394).
      const akPlain = { human: 'person', clanker: 'agent', hive: 'hive', bot: 'bot' };
      // How the kind was read: author/<kind> label (said nothing), hive
      // markers, the author's contributor-hub profile (hivecommons/hive#16015),
      // or hub-verified relay evidence from the audit trail, which outranks
      // the App login and stale author/* labels (hivecommons/hive#29474).
      const akSource = { inferred: ', inferred', registry: ', registered contributor', relay: ', relay evidence' }[item.author_kind_source] || '';
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      const sinceMs = Date.parse(item.stage_since || '');
      const trail = stageTrackerTrailText(item);
      const openHeld = (Number(item.stage) || 0) === 0 && mods.indexOf('hold') >= 0;
      const lines = openHeld
        ? [stageTrackerHeadline(item) + (item.caption || item.reason ? ' · ' + (item.caption || item.reason) : '') + (item.repo ? ' · ' + item.repo : '')]
        : [stageTrackerHeadline(item), item.caption || item.reason || '', item.repo || ''];
      if (item.author || ak) lines.push('Author: ' + (item.author ? '@' + item.author : '') + (ak ? ' (' + (akPlain[ak] || ak) + akSource + ')' : '') + (item.tier ? ' · ' + item.tier : ''));
      if (item.origin) lines.push('Origin: origin/' + item.origin);
      const claimant = typeof stageTrackerClaimant === 'function' ? stageTrackerClaimant(item) : null;
      if (claimant) lines.push(stageTrackerClaimantLine(claimant, nowMs));
      // Why the last contributor relay dropped this issue with no pull
      // request: last_idle.text is the server's clause, the one the withheld
      // list ends its completion cooldown row with.
      const lastIdle = item.kind === 'issue' && item.last_idle && item.last_idle.text ? String(item.last_idle.text) : '';
      if (lastIdle) lines.push(lastIdle.charAt(0).toUpperCase() + lastIdle.slice(1) + (item.last_idle.contributor ? ' (@' + item.last_idle.contributor + ')' : ''));
      if (item.kind === 'issue' && Array.isArray(item.linked_prs) && item.linked_prs.length) lines.push('Covering PR: ' + item.linked_prs.map(lp => Number(lp.number) || 0).sort((x, y) => x - y).map(n => '#' + n).join(', '));
      else if (item.kind === 'issue' && item.linked_pr) lines.push('Covering PR: #' + item.linked_pr + (typeof stageTrackerLineageClause === 'function' ? stageTrackerLineageClause(item) : ''));
      // Why the hive is not handing this issue to a contributor while its
      // stage reads as workable (the 2026-12-20 role-work incident).
      if (item.withheld && (item.withheld.short || item.withheld.detail)) lines.push('Not handed out to agents: ' + String(item.withheld.short || '') + (item.withheld.detail ? ' — ' + String(item.withheld.detail) : ''));
      let actorLine = stageTrackerActorTip(item).replace(/^ · /, '');
      // The 035 next-move why is the caption again in lower case ("a human
      // decision is owed — workflow path"): said once, the next-move line
      // then names only who moves (hivecommons/hive#15773).
      const whyAt = actorLine.indexOf(' — ');
      if (whyAt > 0 && lines[1] && actorLine.slice(whyAt + 3).trim().toLowerCase() === String(lines[1]).trim().toLowerCase()) actorLine = actorLine.slice(0, whyAt);
      if (actorLine) lines.push(actorLine);
      if (typeof stageTrackerNewLines === 'function') lines.push(...stageTrackerNewLines(item, nowMs));
      const blockedPR = mods.indexOf('blocked') >= 0 ? stageTrackerBlockedOnPR(item) : null;
      if (blockedPR) lines.push(blockedPR.tip);
      if (typeof stageTrackerTrainLines === 'function') lines.push(...stageTrackerTrainLines(item));
      // Guarded: the test harnesses load helpers by name, and this one is additive.
      const adoption = typeof stageTrackerAdoptionTip === 'function' ? stageTrackerAdoptionTip(item) : '';
      if (adoption) lines.push('Adoption: ' + adoption + (typeof stageTrackerAdoptNowOffered === 'function' && stageTrackerAdoptNowOffered(item) ? ' (row menu → ' + STAGE_TRACKER_ADOPT_LABEL + ')' : ''));
      const presence = typeof stageTrackerPresenceTip === 'function' ? stageTrackerPresenceTip(item, nowMs) : '';
      if (presence) lines.push('Presence: ' + presence);
      const rework = typeof stageTrackerReworkTip === 'function' ? stageTrackerReworkTip(item, nowMs) : '';
      if (rework) lines.push('Rework: ' + rework);
      const push = typeof stageTrackerPushTip === 'function' ? stageTrackerPushTip(item, nowMs) : '';
      if (push) lines.push('Push: ' + push);
      if (mods.length) lines.push('Flags: ' + mods.map(m => STAGE_TRACKER_MOD_TEXT[m] || m).join(', '));
      const stale = stageTrackerStaleLabelsText(item);
      if (stale) lines.push(stale);
      const suppressed = typeof stageTrackerLabelsSuppressedText === 'function' ? stageTrackerLabelsSuppressedText(item) : '';
      if (suppressed) lines.push(suppressed);
      const deferred = stageTrackerDeferredMods(item);
      if (deferred.length) lines.push(STAGE_TRACKER_DEFERRED_NOTE + deferred.map(m => STAGE_TRACKER_MOD_TEXT[m] || m).join(', '));
      if (item.sentinel_alert && deferred.indexOf(STAGE_TRACKER_SENTINEL_CHIP) < 0) lines.push(stageTrackerSentinelTip(item));
      const regressed = stageTrackerRegressionText(item, nowMs);
      if (regressed) lines.push(regressed.charAt(0).toUpperCase() + regressed.slice(1));
      if (mods.indexOf('unauthorized') >= 0 && item.unauthorized) lines.push('Hive bot lacks permission: ' + item.unauthorized);
      if (mods.indexOf('hold') >= 0 && typeof stageTrackerHoldPill === 'function' && stageTrackerHoldPill(item)) lines.push(stageTrackerHoldPill(item));
      if (sinceMs) lines.push('Since ' + agentNowClockTime(sinceMs, nowMs) + ' · ' + agentNowAgo(nowMs - sinceMs));
      if (trail) lines.push('Trail: ' + trail);
      if (typeof hamNotesCount === 'function') { const nn = hamNotesCount(item); if (nn) lines.push(nn + ' maintainer note' + (nn === 1 ? '' : 's') + ' (private to this hive)'); }
      // Say it once: a line the caption already said is not repeated (hivecommons/hive#15394).
      return lines.filter((l, i) => l && lines.indexOf(l) === i).join('\n');
    }

    // Pure: the "supersedes #N" chip on a live PR that replaced a closed
    // original (`supersedes`: {number, url, closed_at, open} — the hive's
    // close-first supersession, hivecommons/hive#15135). The closed PR is
    // never a row; this chip is its only trace. '' without one.
    function stageTrackerSupersedesTip(item, nowMs) {
      const sp = item && item.supersedes;
      if (!sp || !(Number(sp.number) > 0)) return '';
      const ago = stageTrackerAgoText(Date.parse(sp.closed_at || ''), nowMs);
      if (sp.open) return 'Replaces #' + Number(sp.number) + ' (left open with the note' + (ago ? ', ' + ago : '') + ')';
      return 'Replaces #' + Number(sp.number) + ' (closed' + (ago ? ' ' + ago : '') + ')';
    }
    function stageTrackerSupersedesChipHtml(item, nowMs) {
      const tip = stageTrackerSupersedesTip(item, nowMs);
      if (!tip) return '';
      const sp = item.supersedes;
      const text = 'supersedes #' + Number(sp.number);
      const attrs = `class="ham-badge ham-badge-supersedes" title="${esc(tip)}" aria-label="${esc(tip)}"`;
      if (sp.url) return `<a ${attrs} href="${esc(sp.url)}" target="_blank" rel="noopener">${esc(text)}</a>`;
      return `<span ${attrs}>${esc(text)}</span>`;
    }

    // Pure: the hold pill text from the row's `hold` provenance ('' when the
    // pass could not attribute the hold, so the plain "hold" word stays).
    function stageTrackerHoldPill(item) {
      const h = item && item.hold;
      if (!h || !h.by) return '';
      if (h.pill) return h.pill;
      const who = h.by === 'hive' ? 'hive' : '@' + h.by;
      return 'Held by ' + who + (h.reason ? ' · ' + h.reason : '');
    }
    // Pure: the row's SHA-hold state (hivecommons/hive#18866) — `needs-sha`
    // held, or `sha-waived` by a maintainer — as the server sends it in
    // `sha_hold` ({state, pill, tip, note, by}); null for a PR or no state.
    function stageTrackerSHAHoldOf(item) {
      const h = item && item.kind === 'issue' ? item.sha_hold : null;
      return h && (h.state === 'held' || h.state === 'waived') && h.pill ? h : null;
    }
    // The visible pill: "Held: needs commit SHA" / "SHA waived by <login>",
    // its hover saying how to lift (post a SHA, or waive) or restore.
    function stageTrackerSHAHoldChipHtml(item) {
      const h = stageTrackerSHAHoldOf(item);
      if (!h) return '';
      const label = String(h.pill) + (h.tip ? ' — ' + h.tip : '');
      return `<span class="ham-badge ham-badge-sha-hold ham-sha-${esc(h.state)}" title="${esc(h.tip || '')}" aria-label="${esc(label)}">${esc(h.pill)}</span>`;
    }
    // An issue the hive withholds from every contributor while its stage
    // still reads as workable. The server words the pill (withheld.pill):
    // what holds the issue, then what releases it. It is empty when the row
    // already shows that, and a row that draws its covering PR never wears
    // it (hivecommons/hive#26485). The hover carries the ladder's sentence
    // plus the filtered key the relay prints for the same refusal.
    function stageTrackerWithheldChipHtml(item) {
      const w = item && item.withheld;
      const text = String((w && w.pill) || '').trim();
      if (!text || item.linked_pr || (Array.isArray(item.linked_prs) && item.linked_prs.length)) return '';
      const tip = [w.detail || '', 'reason: ' + String(w.reason || ''), 'as the relay hears it: ' + String(w.filtered || '')].filter(Boolean).join(' · ');
      return `<span class="ham-badge ham-badge-withheld" title="${esc(tip)}" aria-label="${esc(text)}">${esc(text)}</span>`;
    }
    // The owner-grace countdown (hivecommons/hive#29462): an actionable row
    // the ladder withholds for owner_grace is not stalled — it waits out a
    // clock the card never showed, and the operator read the quiet window as
    // scanners idling. The server stamps the ladder's own deadline on the
    // row (withheld.until, created_at + the configured contributor grace),
    // so the chip never duplicates the window. Pure: { until } while the row
    // is inside the grace, null otherwise.
    function stageTrackerOwnerGraceOf(item) {
      const w = item && item.withheld;
      if (!w || w.reason !== 'owner_grace') return null;
      const until = Date.parse(String(w.until || ''));
      return Number.isFinite(until) && until > 0 ? { until } : null;
    }
    // Pure: the chip's hover sentence, in the tracker's own words — whose
    // pick the row is, and when (or how much sooner) workers get it.
    function stageTrackerOwnerGraceTip(item, g, nowMs) {
      const filed = Date.parse(String((item && item.created_at) || ''));
      const age = Number.isFinite(filed) && filed > 0 && typeof stageTrackerAgoWord === 'function' ? stageTrackerAgoWord(filed, nowMs) : 'moments ago';
      const clock = typeof stageTrackerClockText === 'function' ? stageTrackerClockText(g.until) : new Date(g.until).toISOString();
      return "Owner's first pick \u2014 filed by the owner " + age + "; workers are offered this at " + clock +
        " (or immediately if a person adds `help wanted`)";
    }
    // The timer chip on the lit chevron of an owner-grace row: a clock glyph
    // and what is left of the window ("7m"), "due" once it has passed (the
    // next refresh moves the row on). The title and the accessible name
    // carry the hover sentence, so a glance and a hover each answer the
    // "why is nobody on it" question the stage word cannot.
    function stageTrackerOwnerGraceChipHtml(item, nowMs) {
      const g = typeof stageTrackerOwnerGraceOf === 'function' ? stageTrackerOwnerGraceOf(item) : null;
      if (!g) return '';
      const now = Number(nowMs) || Date.now();
      const left = g.until - now;
      const word = left > 0 ? ((typeof stageTrackerShortLeft === 'function' ? stageTrackerShortLeft(left) : '') || 'under 1m') : 'due';
      const tip = stageTrackerOwnerGraceTip(item, g, now);
      const clock = typeof stageTrackerIcon === 'function' ? stageTrackerIcon('wait', 'ham-ico', tip) : '';
      return `<span class="ham-owner-grace" role="timer" title="${esc(tip)}" aria-label="${esc(tip)}">${clock}${esc(word)}</span>`;
    }
    // Why a PR whose review is complete is not in the merge queue
    // (merge_blocker, stage_tracker_merge_blocker.go): one pill that names
    // the blocker and what clears it. The modifier each kind stands for is
    // folded into it, so the row never says the same thing twice.
    const STAGE_TRACKER_BLOCKER_MODS = { hold: 'hold', conflict: 'needs-rebase', permission: 'unauthorized', blocked: 'blocked', 'needs-human': 'needs-human' };
    // Kinds whose own pill already names the blocker, with a link or the full
    // permission text: while that pill leads the row, no second one is drawn.
    const STAGE_TRACKER_BLOCKER_OWN_PILL = ['permission', 'blocked'];
    // Pure: the blocker the row draws a pill for, or null. leadMod is the
    // modifier whose own pill the row draws; a drawn Sentinel pill is itself
    // the reason, so an alert gets this pill only while that one is deferred.
    function stageTrackerMergeBlockerShown(item, leadMod) {
      const b = item && item.merge_blocker;
      if (!b || !String(b.text || '').trim()) return null;
      if (b.kind === 'sentinel' && typeof stageTrackerSentinelPillHtml === 'function' && stageTrackerSentinelPillHtml(item)) return null;
      if (STAGE_TRACKER_BLOCKER_OWN_PILL.indexOf(b.kind) >= 0 && leadMod === STAGE_TRACKER_BLOCKER_MODS[b.kind]) return null;
      return b;
    }
    function stageTrackerMergeBlockerHtml(b) {
      const text = String(b.text).trim();
      const detail = String(b.detail || '').trim();
      return `<span class="ham-badge ham-badge-merge-blocker" role="status" data-ham-merge-blocker="${esc(String(b.kind || ''))}" title="${esc(detail && detail !== text ? text + '\n' + detail : text)}" aria-label="${esc('Not merging: ' + text)}">${esc(text)}</span>`;
    }
    // An issue an end-user customer filed: the hive's own classification
    // (customers `end-user` tag) arrives as `end_user_issue`, and the server
    // orders these rows ahead of ordinary work. The chip carries the words,
    // not colour alone: "end user" is legible at a glance and its accessible
    // name says who filed it. It is non-interactive, so the phone tap-target
    // rules leave it alone.
    function stageTrackerEndUserChipHtml(item) {
      if (!item || item.kind !== 'issue' || item.end_user_issue !== true) return '';
      const who = item.author ? ' (@' + item.author + ')' : '';
      const label = 'Filed by an end-user customer' + who + '; listed first for pickup';
      return `<span class="ham-badge ham-badge-customer" title="${esc(label)}" aria-label="${esc(label)}">end user</span>`;
    }
    // A priority item (hub.priority_items): the server's `priority_reasons`
    // says why the hive hands this row out before others. One chip carries
    // the word; its hover and accessible name list the reasons in plain
    // words. An end-user issue whose only reason is `end_user` already wears
    // the "end user" chip, which says the same thing, so it gets no second
    // chip. The chip describes the offer order only: a held or withheld row
    // keeps its own chip.
    function stageTrackerPriorityChipHtml(item) {
      const reasons = item && Array.isArray(item.priority_reasons) ? item.priority_reasons.filter(r => typeof r === 'string' && r) : [];
      if (!reasons.length) return '';
      if (item.kind === 'issue' && item.end_user_issue === true && reasons.every(r => r === 'end_user')) return '';
      const words = { starred: 'starred by a user whose stars count', end_user: 'filed by an end-user customer', high_priority: 'carries a high-priority label', unblocks: 'a blocked item waits for it' };
      const label = 'Priority item, handed out first: ' + reasons.map(r => (Object.prototype.hasOwnProperty.call(words, r) ? words[r] : r)).join('; ');
      return `<span class="ham-badge ham-badge-priority" title="${esc(label)}" aria-label="${esc(label)}">priority</span>`;
    }
    // The note on the lit Open chevron, beside the stage word.
    function stageTrackerSHAHoldNoteHtml(item) {
      const h = stageTrackerSHAHoldOf(item);
      return h && h.note ? `<span class="ham-human-reason ham-sha-hold-note"> · ${esc(h.note)}</span>` : '';
    }
    // Pure: the hold pill's hover text — who, why, since when.
    function stageTrackerHoldTip(item, nowMs) {
      const h = item && item.hold;
      if (!h || !h.by) return '';
      const sinceMs = Date.parse(h.since || '');
      const lines = [stageTrackerHoldPill(item)];
      if (h.by === 'hive') lines.push(h.source === 'reporter-trust' ? 'The hive set this hold itself: the linked issue\'s reporter is below the trust the gate requires. Release it to let the lane merge, or keep it until a maintainer has reviewed the reporter.' : 'The hive set this hold itself.');
      if (sinceMs) lines.push('Since ' + agentNowClockTime(sinceMs, nowMs) + ' · ' + agentNowAgo(nowMs - sinceMs));
      return lines.join('\n');
    }

    // Pure: the one open covering PR an issue's `blocked` pill stands for
    // when nothing else blocks the issue — no structured blocker, no
    // blocked_on dependencies, no blocked-on-PR marker, no re-check
    // deadline — and that PR is parked on a human decision (085). The
    // pill then reads "decision on #N" rather than a bare "blocked"
    // (rationguard#431 under #480). null otherwise.
    function stageTrackerBlockedForDecisionPR(item) {
      if (!item || item.kind !== 'issue' || item.blocker) return null;
      if (Array.isArray(item.blocked_on) && item.blocked_on.length) return null;
      if (typeof stageTrackerBlockedOnPR === 'function' && stageTrackerBlockedOnPR(item)) return null;
      if (/^blocked until /i.test(String(item.bucket_reason || ''))) return null;
      const open = (Array.isArray(item.linked_prs) ? item.linked_prs : []).filter(lp => lp && (typeof stageTrackerLinkedPROpen !== 'function' || stageTrackerLinkedPROpen(lp, item)));
      if (open.length !== 1) return null;
      const lp = open[0];
      const parked = Number(lp.stage) === STAGE_TRACKER_NEEDS_DECISION || (Array.isArray(lp.modifiers) && lp.modifiers.indexOf('needs-decision') >= 0) || !!(lp.decision_needed && lp.decision_needed.question);
      return parked ? lp : null;
    }
    function stageTrackerChipsHtml(item, opts) {
      // opts.gate: the row renders the one human-gate pill, which carries the
      // hold / needs-human reasons itself — those chips step aside. The one
      // Sentinel pill stays beside it; the gate keeps the reason for its
      // verbs and hover without repeating the word.
      const gated = !!(opts && opts.gate);
      // A row Hive cannot finish on its own: the server's finisher
      // (item.finisher, from the status refresh rather than the current
      // step) says a person must act, now or at a gate further on such as a
      // required approval or a hand merge. When the row has no gate reason
      // this draws the SAME .ham-human-gate pill (one word, one accessible
      // name) instead of a second "🧑 needs a person" chip; when a gate pill
      // is already on the row this fact folds into its hover, so the row
      // never wears two needs-human pills.
      const allMods = Array.isArray(item.modifiers) ? item.modifiers : [];
      const person = !gated && typeof stageTrackerNeedsHumanOnlyHtml === 'function' ? stageTrackerNeedsHumanOnlyHtml(item) : '';
      const sentinel = (typeof stageTrackerSentinelPillHtml === 'function' ? stageTrackerSentinelPillHtml(item) : '') + (typeof stageTrackerPreparationChipHtml === 'function' ? stageTrackerPreparationChipHtml(item) : '') + (typeof stageTrackerAdoptionChipHtml === 'function' ? stageTrackerAdoptionChipHtml(item) : '') + (typeof stageTrackerPresenceChipHtml === 'function' ? stageTrackerPresenceChipHtml(item) : '') + (typeof stageTrackerPushChipHtml === 'function' ? stageTrackerPushChipHtml(item, Date.now()) : '') + (typeof stageTrackerReroutePillHtml === 'function' ? stageTrackerReroutePillHtml(item) : '') + (typeof stageTrackerSupersedesChipHtml === 'function' ? stageTrackerSupersedesChipHtml(item, Date.now()) : '') + (typeof stageTrackerOverlapBadgeHtml === 'function' ? stageTrackerOverlapBadgeHtml(item) : '') + (typeof stageTrackerHeadOverlapBadgeHtml === 'function' ? stageTrackerHeadOverlapBadgeHtml(item) : '') + (typeof stageTrackerSHAHoldChipHtml === 'function' ? stageTrackerSHAHoldChipHtml(item) : '');
      // The human pill leads, then the end-user mark (an issue a customer
      // filed), then the sentinel and the other chips.
      const endUser = typeof stageTrackerEndUserChipHtml === 'function' ? stageTrackerEndUserChipHtml(item) : '';
      // The viewer's own watch on a PR (#25219): the eye badge beside the
      // stage chip, only for the operator who watches it (the list is
      // per-viewer, from GET /api/pr-follow).
      const watch = typeof stageTrackerWatchBadgeHtml === 'function' ? stageTrackerWatchBadgeHtml(item) : '';
      const withheldChip = typeof stageTrackerWithheldChipHtml === 'function' ? stageTrackerWithheldChipHtml(item) : '';
      const priorityChip = typeof stageTrackerPriorityChipHtml === 'function' ? stageTrackerPriorityChipHtml(item) : '';
      // needs-human / needs-decision are never a modifier pill: the one
      // human pill above (or the gate pill beside these chips) is their only
      // rendering (operator, 2026-12-21). A row that also carries another
      // modifier keeps that modifier's own pill.
      let mods = allMods.slice()
        .filter(m => STAGE_TRACKER_ASK_MODS.indexOf(m) < 0)
        .filter(m => !gated || STAGE_TRACKER_GATE_MODS.indexOf(m) < 0)
        .sort((x, y) => STAGE_TRACKER_MOD_PRIORITY.indexOf(x) - STAGE_TRACKER_MOD_PRIORITY.indexOf(y));
      const blocker = typeof stageTrackerMergeBlockerShown === 'function' ? stageTrackerMergeBlockerShown(item, mods[0]) : null;
      if (blocker) mods = mods.filter(m => m !== STAGE_TRACKER_BLOCKER_MODS[blocker.kind]);
      const lead = (blocker ? stageTrackerMergeBlockerHtml(blocker) : '') + person + endUser + priorityChip + withheldChip + sentinel + watch;
      if (!mods.length) return lead;
      // A regression the hive is working through yields the lead pill to any
      // other modifier and, alone, draws muted as "stage reset" rather than red.
      const handled = stageTrackerRegressionHandled(item);
      if (handled && mods.length > 1) mods.push(mods.shift());
      const pushReset = !!(item.push && item.push.state === 'pushed') || /\b(push|new head|head changed)\b/i.test(String(item.regressed_reason || ''));
      let text = handled && mods[0] === 'regressed' ? (pushReset ? STAGE_TRACKER_HANDLED_PUSH_TEXT : STAGE_TRACKER_HANDLED_TEXT) : (STAGE_TRACKER_MOD_TEXT[mods[0]] || mods[0].replace(/-/g, ' '));
      // A hold the stage-label pass could attribute names who set it and why
      // ("Held by hive · reporter trust (issue #N by @X, contributor)"), so the
      // operator is not left reading "hold +1" (hivecommons/hive#15020).
      // Guarded: the test harnesses load helpers by name, and this one is additive.
      const holdPill = mods[0] === 'hold' && typeof stageTrackerHoldPill === 'function' ? stageTrackerHoldPill(item) : '';
      if (holdPill) text = holdPill;
      // A row the scheduler withholds for open GitHub "blocked by" dependencies names them (hivecommons/hive#14765);
      // one blocked on a PR (hive:blocked-on marker) names it and links to it (hivecommons/hive#14952).
      const blockedPR = mods[0] === 'blocked' ? stageTrackerBlockedOnPR(item) : null;
      const decisionPR = mods[0] === 'blocked' && !blockedPR ? stageTrackerBlockedForDecisionPR(item) : null;
      if (mods[0] === 'blocked' && Array.isArray(item.blocked_on) && item.blocked_on.length) text = stageTrackerBlockedTip(item);
      else if (blockedPR) text = 'blocked on ' + blockedPR.short;
      else if (decisionPR) text = 'decision on #' + Number(decisionPR.number);
      // A blocked row with a hive:recheck-after deadline ("blocked until <RFC3339>") names when the sweep re-checks it.
      const recheck = mods[0] === 'blocked' ? /^blocked until (\S+)/i.exec(String(item.bucket_reason || '')) : null;
      const recheckMs = recheck ? Date.parse(recheck[1]) : NaN;
      if (!isNaN(recheckMs)) text += ' · re-check at ' + agentNowClockTime(recheckMs, Date.now());
      // The regressed pill (lead or folded into "+1") explains itself on
      // hover; failing that, a draft pill (lead or folded) does.
      const regressed = stageTrackerRegressionText(item, Date.now());
      // A hive-bot-lacks-permission pill names the missing App permission and the human step;
      // the regressed pill explains itself; a blocked pill names what it waits on;
      // failing all three, a draft pill does.
      const anyBlockedPR = mods.indexOf('blocked') >= 0 ? stageTrackerBlockedOnPR(item) : null;
      const tip = (mods.indexOf('unauthorized') >= 0 && String(item.unauthorized || '').trim()) || regressed
        || (decisionPR ? 'Blocked only because PR #' + Number(decisionPR.number) + ' waits on a human decision' + (decisionPR.decision_needed && decisionPR.decision_needed.question ? ' — ' + decisionPR.decision_needed.question : '') : '')
        || (holdPill && typeof stageTrackerHoldTip === 'function' ? stageTrackerHoldTip(item, Date.now()) : '')
        || (mods.indexOf('blocked') >= 0 && Array.isArray(item.blocked_on) && item.blocked_on.length ? 'Withheld from the scanner until ' + item.blocked_on.join(', ') + (item.blocked_on.length > 1 ? ' close' : ' closes') : '')
        || (anyBlockedPR ? anyBlockedPR.tip : '')
        || (mods.indexOf('draft') >= 0 ? STAGE_TRACKER_DRAFT_TIP : '');
      const cls = 'ham-mod-' + mods[0] + (handled && mods[0] === 'regressed' ? ' ham-mod-handled' : '');
      const inner = `${esc(text)}${mods.length > 1 ? ' +' + (mods.length - 1) : ''}`;
      // The lead pill of a row blocked on a PR is the link to that PR.
      if (blockedPR && blockedPR.url) return lead + `<a class="ham-badge ham-badge-mod ${esc(cls)}" href="${esc(blockedPR.url)}" target="_blank" rel="noopener"${tip ? ` title="${esc(tip)}"` : ''} aria-label="${esc(blockedPR.tip)}" data-ham-peek="${esc((blockedPR.ref.charAt(0) === '#' ? item.repo : '') + blockedPR.ref)}">${inner}</a>`;
      // A hive-set hold is a decision too (release or keep): its pill opens
      // the one decision popover every parked row shares
      // (hivecommons/hive#24141 P1-1).
      const popAsk = (decisionPR || (holdPill && item.hold && item.hold.by === 'hive')) && typeof stageTrackerHumanAskOf === 'function' ? stageTrackerHumanAskOf(item) : null;
      if (popAsk && typeof stageTrackerDecisionTriggerHtml === 'function') return lead + stageTrackerDecisionTriggerHtml(popAsk, inner, tip, 'ham-badge ham-badge-mod ' + cls + ' ham-mod-ask');
      return lead + `<span class="ham-badge ham-badge-mod ${esc(cls)}"${tip ? ` title="${esc(tip)}"` : ''}>${inner}</span>`;
    }

    /* ---- "Did I act on this?" badge ------------------------------------
       Owner (2026-10-28): "I need a way to see if I selected an action on
       an item so I can keep track of whether or not I addressed it.
       Hovering over the indicator should show me what action I requested."
       The server keeps a ledger of every row action submitted from the
       dashboard (operator_actions.go) and the tracker payload carries the
       newest one per item as `last_operator_action` with a derived state:
       waiting (same stage, recent), addressed (the item moved on, or the
       control asked for is in effect), stuck (same stage past the window),
       pending (Let hive decide still running), failed. The row wears a
       history badge (clock + arrow, with the action count) in the cap cell
       — neutral at rest, amber when stuck, red when failed, dotted while
       pending — whose in-app tooltip names the action,
       when, the outcome and what hive did next. The in-flight spinner (the
       request still on the wire) is a different thing drawn on the chevron;
       this badge appears once the server has recorded the action. */
    const STAGE_TRACKER_ACTED_LABELS = {
      approve: 'Approve', 'give-direction': 'Give direction', 'close-superseded': 'Close as superseded', wontfix: "Close as won't-fix", 'close-read': 'Closed', 'close-issue': 'Close issue', 'release-filed-for-help': 'Let the filer work on it', 'give-back-to-agents': 'Give it back to agents', 'owner-will-do': 'I will do it',
      'let-hive-decide': 'Let hive decide', hold: 'Hold', release: 'Release hold', 'accept-triage': 'Accept triage', 'mark-needs-human': 'Mark needs-human',
      'queue-merge': 'Approve and let hive merge', 'merge-now': 'Merge PR…', 'allow-ci': 'Allow CI to run',
      adopt: STAGE_TRACKER_ADOPT_LABEL, 'adopt-now': STAGE_TRACKER_ADOPT_LABEL, reroute: 'Reroute to another clanker', 'release-queue': 'Release to the fix queue', 'confirm-sentinel': 'Confirm safe',
      // Historical ledger entries only: the hive now re-authors its own
      // exhausted PRs itself and a person's rewrite of a contributor PR is adopt.
      're-author': 'Re-author (now: adopt)',
    };
    // "Rebase, then merge as maintainer" is merge-now on a row that needs a
    // rebase (hivecommons/hive#14822): the server relabels the option and
    // answers 202 rebase-queued; the follow-through's steps come back in
    // last_operator_action.followed[] as hops without a stage number.
    const STAGE_TRACKER_REBASE_MERGE_LABEL = 'Rebase, then merge as maintainer';
    const STAGE_TRACKER_ACTION_REBASE_QUEUED = 'rebase-queued';
    function stageTrackerNeedsRebase(item) {
      if (!item) return false;
      if ((Array.isArray(item.modifiers) ? item.modifiers : []).indexOf('needs-rebase') >= 0) return true;
      // A label GitHub's merge state contradicts is listed as stale; a merge
      // train lists it too, while it repairs a real conflict.
      const outdated = !item.merge_train && Array.isArray(item.stale_labels) && item.stale_labels.indexOf('needs-rebase') >= 0;
      if (!outdated && (Array.isArray(item.labels) ? item.labels : []).some(l => String(l).toLowerCase() === 'needs-rebase')) return true;
      const rm = item.rebase_merge;
      return !!(rm && rm.state && rm.state !== 'merged' && rm.state !== 'failed');
    }
    function stageTrackerRebaseMergeLive(item) {
      const rm = item && item.rebase_merge;
      return !!(rm && (rm.state === 'approved' || rm.state === 'rebasing' || rm.state === 'ci-pending'));
    }
