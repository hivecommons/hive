    // What a PR row's issue slot shows: the issue the PR closes (number,
    // title, url) — an open one first, else the closed one GitHub links
    // it to, with closed: true so the row draws it struck through under a
    // "closed" chip (a superseded PR whose body still says `Fixes #N`
    // pairs with an issue an earlier PR already fixed) — or { text } for
    // the "no linked issue" placeholder when its body names none. A closed
    // issue whose title the server could not resolve shows the muted
    // STAGE_TRACKER_CLOSED_ISSUE_TITLE placeholder, never a blank.
    // A link the server tagged with a soft `via` (refs / title / mention —
    // the PR works towards the issue without closing it) carries soft: true
    // so the row draws a "refs" chip beside it; a closing link never does.
    function stageTrackerPRIssueSlot(item) {
      const linked = (Array.isArray(item.linked_issues) ? item.linked_issues : []).filter(li => li && Number(li.number) > 0);
      const soft = li => STAGE_TRACKER_SOFT_LINK_VIAS.indexOf(li.via || '') >= 0;
      // The issue it closes first. A mention is the row's issue only while it is
      // open and the only one; a closed issue never is (hivecommons/hive#27866:
      // a forward-merge read as an issue closed months earlier).
      const isOpen = li => (li.state || '') !== 'closed' && (li.listed || (li.state || '') === 'open');
      const mentioned = linked.filter(li => soft(li) && isOpen(li));
      const open = linked.find(li => Number(li.number) === Number(item.nested_under) && (li.state || '') !== 'closed') || linked.find(li => !soft(li) && isOpen(li)) || (mentioned.length === 1 ? mentioned[0] : null);
      if (open) {
        const slot = { number: Number(open.number), title: open.title || '', url: open.url || '' };
        if (soft(open)) slot.soft = true;
        return slot;
      }
      const li = linked.find(l => !soft(l) && (l.state || '') === 'closed') || linked.find(l => !soft(l));
      if (li) {
        const closed = (li.state || '') === 'closed';
        const title = li.title || '';
        const slot = { number: Number(li.number), title: title, url: li.url || '', closed: closed, placeholder: !title && closed ? STAGE_TRACKER_CLOSED_ISSUE_TITLE : (!title ? STAGE_TRACKER_UNTITLED_ISSUE : '') };
        if (soft(li)) slot.soft = true;
        if (closed) {
          // closed_issue is the same link after the server's closed-by pass;
          // prefer its closer / state reason when it names this issue.
          const ci = item.closed_issue && Number(item.closed_issue.number) === slot.number ? item.closed_issue : li;
          const by = Number(ci.closed_by || li.closed_by) || 0;
          if (by > 0) slot.closed_by = by;
          const reason = String(ci.state_reason || li.state_reason || '').toLowerCase();
          if (reason) slot.state_reason = reason;
        }
        return slot;
      }
      return { number: 0, text: 'no linked issue' };
    }
    // Pure: the chip(s) beside a closed issue in a PR row's issue slot.
    // `closed by #N` linking to the merged PR that closed it (GitHub's
    // closedByPullRequestsReferences, else the server's merged ledger) when
    // another PR delivered the issue — the open PR on this row is then a
    // follow-up or a duplicate (hivecommons/hive#15232). When no merged
    // closer is known the chip still says the issue closed while THIS PR is
    // unmerged, so the row cannot read as the issue having been closed by
    // an unmerged PR: the hive only ever closes an issue after its PR has
    // merged. A not-planned close adds an "issue closed (not planned)"
    // chip: the PR may be moot (hivecommons/hive#14655).
    function stageTrackerClosedChipHtml(item, slot) {
      // Inline (not a module const): the UI test lifts this function alone.
      const unmergedTip = 'Issue #' + slot.number + ' is closed, but this PR is still open and unmerged: it did not close the issue. A person or another merged PR did (the hive closes an issue only after its PR merges); this hive could not name the closer.';
      const notPlanned = String(slot.state_reason || '') === 'not_planned';
      const by = Number(slot.closed_by) || 0;
      let chip;
      if (by > 0 && by !== Number(item.number)) {
        const url = stageTrackerItemURL(item.repo, by, 'pull', item.url);
        chip = `<a class="ham-badge ham-issue-closed-chip ham-closed-by-chip" href="${esc(url)}" target="_blank" rel="noopener" title="${esc('Issue #' + slot.number + ' was closed by the merge of #' + by + '; this PR is still open against it and merging it will not close anything')}">closed by #${by}</a>`;
      } else {
        chip = `<span class="ham-badge ham-issue-closed-chip" title="${esc(unmergedTip)}">closed · this PR unmerged</span>`;
      }
      return chip + (notPlanned ? ' <span class="ham-badge ham-issue-closed-chip ham-closed-not-planned" title="The issue this PR closes was closed as not planned; the PR may be moot.">issue closed (not planned)</span>' : '');
    }
    // Pure: the GitHub URL of #number in repo, derived from a sibling item's
    // URL when one is at hand (same host, same owner/repo), else from the
    // repo name on github.com.
    function stageTrackerItemURL(repo, number, kind, siblingURL) {
      const m = /^(https?:\/\/[^/]+\/[^/]+\/[^/]+)\/(?:pull|issues)\/\d+/.exec(String(siblingURL || ''));
      const base = m ? m[1] : 'https://github.com/' + String(repo || '');
      return base + '/' + (kind === 'pull' ? 'pull' : 'issues') + '/' + (Number(number) || 0);
    }

    function stageTrackerNeedsAttention(item) {
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      const n = Number(item.stage) || 0;
      // An advisory is a note, not work (hivecommons/hive#15381).
      if (item && item.advisory) return false;
      if (stageTrackerRegressionHandled(item)) return false;
      return mods.length > 0 || STAGE_TRACKER_ATTENTION_STAGES.indexOf(n) >= 0;
    }

    // Ordering tier of a row within its column (mirrors Go
    // stageTrackerAttentionTier): rows parked on a person first, then the
    // rest, then rows nobody should act on — hold (incl. do-not-merge/*),
    // draft, and a PR standing in for a closed issue. Only the pills a row
    // shows count (deferred_modifiers never promote it); the direction
    // toggle leaves the tier order alone.
    function stageTrackerAttentionTier(row) {
      const mods = Array.isArray(row.modifiers) ? row.modifiers : [];
      if (STAGE_TRACKER_SUNK_MODS.some(m => mods.indexOf(m) >= 0) || (row.closed_issue && Number(row.closed_issue.number) > 0)) return STAGE_TRACKER_TIER_SUNK;
      return stageTrackerNeedsAttention(row) ? STAGE_TRACKER_TIER_ATTENTION : STAGE_TRACKER_TIER_NORMAL;
    }

    // The instant an item's current wait began: when it entered its step,
    // else when it was opened (an item with no step yet is waiting since then).
    function stageTrackerWaitSince(item) {
      return Date.parse(item.stage_since || '') || Date.parse(item.created_at || '') || 0;
    }

    // How old an item is for the Since filter, in MILLISECONDS, on the basis
    // its value names: a `stage-` value reads stage_since (time in the
    // current stage), every other value reads the age the row shows
    // (stageTrackerSimpleAge: an issue since it was opened, a PR since its
    // first commit). Returns -1 when the chosen basis has no readable
    // timestamp; the caller excludes such a row rather than guessing, so a
    // missing created_at cannot make an item look young or old.
    function stageTrackerAgeMs(item, ageKey, nowMs) {
      const inStage = String(ageKey || '').indexOf('stage-') === 0;
      const at = inStage ? Date.parse(item.stage_since || '') || 0 : stageTrackerSimpleAge(item).ms;
      return at > 0 ? nowMs - at : -1;
    }

    // Label family a label belongs to for the chip row: the text before the
    // first "/" or the "needs-" prefix; '' for everything else. Chips from one
    // family OR together, families AND together.
    function stageTrackerLabelFamily(label) {
      const l = String(label || '').toLowerCase();
      for (const fam of STAGE_TRACKER_LABEL_FAMILIES) if (l.startsWith(fam)) return fam;
      return '';
    }

    // label facet helpers begin
    // A hold pauses the row when the next move is not the operator's: with an
    // ownership decision the row counts as on hold unless the decision says
    // your_turn (a held your-turn row is a needs-human row — the hold is
    // yours to release), so no row wearing the hold pill drops out of both
    // chips. A row with no ownership decision still uses its hold modifier.
    function stageTrackerItemOnHold(item) {
      const mods = item && Array.isArray(item.modifiers) ? item.modifiers : [];
      return mods.includes('hold') && (!item.ownership || item.ownership.your_turn !== true);
    }
    // Use the ownership decision shared with the overview. Older rows
    // without ownership still carry the stage and its human-gate reasons.
    // This legacy fallback can differ from Go stageTrackerNeedsHuman, which
    // also reads current-head CI, recorded review answers and fork takeover
    // facts (stage_needs_human_reclassify.go).
    function stageTrackerItemNeedsHuman(item) {
      if (!item || item.advisory) return false;
      if (item.ownership) return item.ownership.your_turn === true;
      // An issue riding the stage of the PR that covers it waits on that PR,
      // not on a person (Go stageTrackerIssueWaitingOnCoveringPR): the PR's
      // own row is the human gate and the server counts the issue in
      // waiting_on_pr, so the chip's count and this filter agree.
      if (item.waiting_on_pr) return false;
      // The server names every wait on a person (a hive
      // gate, a decision, an approval) in needs_human_why; it outranks a
      // hold the hive itself placed.
      if (item.needs_human_why && typeof item.needs_human_why === 'object') return true;
      if (stageTrackerItemOnHold(item)) return false;
      // A blocked issue whose blocker is a person's action (owner-action
      // marker); the server also names it in needs_human_why.
      if (item.blocked_owner_reason) return true;
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      if (mods.some(m => STAGE_TRACKER_NEEDS_HUMAN_MODS.indexOf(m) >= 0)) return true;
      const n = Number(item.stage) || 0;
      if (STAGE_TRACKER_NEEDS_HUMAN_STAGES.indexOf(n) >= 0) return true;
      return STAGE_TRACKER_NEEDS_HUMAN_AUTHOR_STAGES.indexOf(n) >= 0 && (item.author_kind || '') === 'human';
    }

    // The phone tier of the Activity monitor: the same media query the
    // sheet-vs-popover decision uses (STAGE_TRACKER_SHEET_QUERY in
    // tracker-actions.js), so the two cannot drift.
    function stageTrackerPhone() {
      return stageTrackerIsPhoneSheet();
    }

    // Chip order: every stage/NNN-* label first by NNN, then everything
    // else alphabetically, case-insensitive.
    function stageTrackerLabelCompare(a, b) {
      a = String(a || ''); b = String(b || '');
      const sa = /^stage\/(\d+)/i.exec(a), sb = /^stage\/(\d+)/i.exec(b);
      if (sa && sb) return (Number(sa[1]) - Number(sb[1])) || a.toLowerCase().localeCompare(b.toLowerCase()) || a.localeCompare(b);
      if (sa) return -1;
      if (sb) return 1;
      return a.toLowerCase().localeCompare(b.toLowerCase()) || a.localeCompare(b);
    }
    // label facet helpers end

    // Normalise a filter object: unknown values fall back to the default.
    function stageTrackerNormalizeFilter(raw) {
      const d = stageTrackerDefaultFilter();
      const f = Object.assign(d, raw && typeof raw === 'object' ? raw : {});
      if (['all', 'pr', 'issue'].indexOf(f.kind) < 0) f.kind = 'all';
      f.repo = typeof f.repo === 'string' ? f.repo : '';
      f.q = typeof f.q === 'string' ? f.q : '';
      f.labels = Array.isArray(f.labels) ? f.labels.filter(l => typeof l === 'string' && l).map(l => l.toLowerCase()) : [];
      // Stage chips name the row's resolved stage. A raw stage/NNN label or
      // the old On hold flag, saved or in an old link, becomes its chip.
      const stageNames = ['Open', 'Actionable', 'Claimed', 'PR in progress', 'CI', 'Review', 'Merge queue', 'Needs decision', 'On hold'];
      const stageOfLabel = { '000': 0, '005': 0, '010': 1, '015': 1, '017': 1, '018': 1, '020': 2, '030': 3, '040': 3, '045': 7, '050': 5, '060': 6, '070': 3, '071': 3, '072': 3, '074': 3, '080': 6, '085': 7, '090': 6, '095': 6, '100': 6 };
      const wanted = (Array.isArray(f.stages) ? f.stages : []).concat(f.onHold ? ['On hold'] : [], f.labels.map(l => stageNames[stageOfLabel[(/^stage\/(\d{3})/.exec(l) || [])[1]]]));
      f.stages = stageNames.filter(n => wanted.indexOf(n) >= 0);
      f.labels = f.labels.filter(l => !/^stage\/\d/.test(l));
      f.onHold = false;
      f.needsHuman = !!f.needsHuman;
      f.starred = !!f.starred;
      f.waitingOnYou = !!f.waitingOnYou;
      f.health = typeof f.health === 'string' ? f.health : '';
      // The 🙋 needs-human chip is retired (hivecommons/hive#24141 P0-3):
      // its filter folds into Your turn, so a stored filter or an old
      // am.needsHuman=1 link migrates here instead of surviving as an
      // invisible narrowing no chip can clear.
      if (f.needsHuman) { f.waitingOnYou = true; f.needsHuman = false; }
      f.yourTurn = f.waitingOnYou;
      if (typeof STAGE_TRACKER_YOUR_TURN_FILTERS === 'undefined' || !STAGE_TRACKER_YOUR_TURN_FILTERS.some(x => x.id === f.yourTurnKind)) f.yourTurnKind = 'all';
      f.attentionFirst = f.attentionFirst !== false;
      if (!(f.age in STAGE_TRACKER_AGE_MS) && f.age !== 'stale') f.age = 'any';
      if (['human', 'clanker', 'hive'].indexOf(f.author) < 0) f.author = 'any';
      f.filedBy = typeof f.filedBy === 'string' ? f.filedBy.trim().toLowerCase() : '';
      f.attention = !!f.attention;
      if (STAGE_TRACKER_ACTED_FILTERS.indexOf(f.acted) < 0) f.acted = 'any';
      if (STAGE_TRACKER_SORTS.indexOf(f.sort) < 0) f.sort = 'furthest';
      f.col = typeof f.col === 'string' && /^(\d{1,3}|ci|review|wf:[^:]+:\d{1,2})$/.test(f.col) ? f.col : '';
      if (f.sort === 'column' && !f.col) f.sort = 'furthest';
      if (f.sort !== 'column') f.col = '';
      f.dir = f.dir === 'asc' ? 'asc' : 'desc';
      f.size = STAGE_TRACKER_PAGE_SIZES.indexOf(Number(f.size)) >= 0 ? Number(f.size) : STAGE_TRACKER_DEFAULT_PAGE_SIZE;
      f.page = Math.max(1, Math.floor(Number(f.page)) || 1);
      return f;
    }

    // True when any narrowing filter (not sort / paging) is set.
    function stageTrackerFilterActive(f) {
      return f.kind !== 'all' || !!f.repo || !!f.q || f.labels.length > 0 || f.stages.length > 0 || f.starred || f.waitingOnYou || f.age !== 'any' || f.author !== 'any' || !!f.filedBy || f.attention || f.acted !== 'any' || f.yourTurnKind !== 'all' || !!f.health;
    }

    // How many narrowing filters the phone Filters sheet holds are set:
    // everything stageTrackerFilterActive counts except the kind /
    // attention / waiting-on-you chips, which sit on the compact bar.
    // needsHuman is not counted: stageTrackerNormalizeFilter migrates it to
    // waitingOnYou, which lives on the compact bar, not in the sheet.
    function stageTrackerSheetFilterCount(f) {
      f = stageTrackerNormalizeFilter(f);
      return (f.repo ? 1 : 0) + (f.q ? 1 : 0) + (f.age !== 'any' ? 1 : 0) + (f.author !== 'any' ? 1 : 0) + (f.filedBy ? 1 : 0) + (f.acted !== 'any' ? 1 : 0) + f.labels.length + f.stages.length + (f.starred ? 1 : 0) + (f.yourTurnKind !== 'all' ? 1 : 0);
    }

    // Pure: the one stage a row is in, for the stage chips: On hold, else
    // Needs decision, else the lit chevron. Every row is in exactly one.
    function stageTrackerRowStage(item) {
      const s = stageTrackerSimpleState(item);
      if (s.marker === 'hold') return STAGE_TRACKER_SIMPLE_MARKERS.hold;
      return s.needs_decision ? STAGE_TRACKER_SIMPLE_DECISION_WORD : s.stage;
    }

    // Does one row pass the narrowing filters? members is everything drawn on
    // the row (stageTrackerRowSet): who, which label and which number match on
    // any of them, while stage and age are the ones the row itself shows.
    // ctx.nowMs anchors the age test; ctx.stages supplies the dwell for the
    // "stale" age; ctx.items finds the PR an issue row speaks for.
    function stageTrackerMatches(item, f, ctx, members) {
      ctx = ctx || {};
      members = members || [item];
      if (f.kind !== 'all' && item.kind !== f.kind) return false;
      if (f.stages && f.stages.length && f.stages.indexOf(stageTrackerRowStage(item)) < 0) return false;
      if (f.waitingOnYou && !members.some(m => m.waiting_on_you && (f.yourTurnKind === 'all' || typeof stageTrackerYourTurnMatch !== 'function' || stageTrackerYourTurnMatch(m, f.yourTurnKind)))) return false;
      if (f.health && typeof stageTrackerHealthMatch === 'function' && !members.some(m => stageTrackerHealthMatch(m, f.health))) return false;
      if (f.repo && item.repo !== f.repo) return false;
      const q = f.q.trim().toLowerCase();
      const authorQuery = q.startsWith('author:') && /^author:(@?[\w-]+(?:\[bot\])?)$/.exec(q);
      if (f.filedBy || authorQuery) {
        const viewer = String(ctx.viewerLogin || '').toLowerCase();
        const filed = login => !!login && members.some(m => String(m.author || '').toLowerCase() === login);
        if (f.filedBy && !filed(f.filedBy === '@me' ? viewer : f.filedBy)) return false;
        if (authorQuery && !filed(authorQuery[1] === '@me' ? viewer : authorQuery[1].replace(/^@/, ''))) return false;
      }
      // A list of references (Throughput's chart sends one): any of them.
      const refs = /^[\w.-]+(?:\/[\w.-]+)*#\d+(?:\s+[\w.-]+(?:\/[\w.-]+)*#\d+)*$/.test(q) ? q.split(/\s+/) : null;
      if (refs && !members.some(m => { const own = String(m.repo || '').toLowerCase() + '#' + m.number; return refs.some(r => r === own || r.endsWith('/' + own) || own.endsWith('/' + r)); })) return false;
      if (f.q && !authorQuery && !refs) {
        const num = q.replace(/^#/, '');
        const byNumber = /^\d+$/.test(num) && members.some(m => String(m.number) === num);
        const byTitle = members.some(m => String(m.title || '').toLowerCase().indexOf(q) >= 0);
        const byLinked = (Array.isArray(item.linked_prs) ? item.linked_prs : []).some(lp => (/^\d+$/.test(num) && String(lp.number) === num) || String(lp.title || '').toLowerCase().indexOf(q) >= 0);
        const byIssue = (Array.isArray(item.linked_issues) ? item.linked_issues : []).some(li => (/^\d+$/.test(num) && String(li.number) === num) || String(li.title || '').toLowerCase().indexOf(q) >= 0);
        if (!byNumber && !byTitle && !byLinked && !byIssue) return false;
      }
      if (f.labels.length) {
        const have = stageTrackerLabelsOn(members);
        const byFamily = {};
        f.labels.forEach(l => { const fam = stageTrackerLabelFamily(l) || l; (byFamily[fam] = byFamily[fam] || []).push(l); });
        for (const fam in byFamily) if (!byFamily[fam].some(l => have.has(l))) return false;
      }
      // needsHuman needs no branch here: stageTrackerNormalizeFilter
      // migrates it to waitingOnYou, which the line above already applies.
      if (f.starred && !members.some(m => stageTrackerItemStarred(m, ctx.starred))) return false;
      if (f.author !== 'any' && !members.some(m => (m.author_kind || '') === f.author)) return false;
      if (f.attention && !(item.simple && item.simple.needs_decision) && !members.some(stageTrackerNeedsAttention)) return false;
      if (f.acted !== 'any' && !(f.acted === 'awaiting' ? [item] : members).some(m => stageTrackerActedMatches(m, f.acted, Number(ctx.nowMs) || Date.now()))) return false;
      if (f.age !== 'any') {
        const nowMs = Number(ctx.nowMs) || Date.now();
        // The clocks of the item the row shows: an issue's covering PR.
        const subject = stageTrackerSimpleSubject(item, ctx.items);
        const since = stageTrackerWaitSince(subject);
        if (f.age === 'stale') {
          const stalled = members.some(m => (Array.isArray(m.modifiers) ? m.modifiers : []).indexOf('stalled') >= 0);
          const st = (ctx.stages || []).find(x => Number(x.number) === (Number(subject.stage) || 0)) || {};
          const dwellMs = (Number(st.dwell_seconds) || 0) * 1000;
          if (!(stalled || (dwellMs > 0 && since > 0 && nowMs - since > dwellMs))) return false;
        } else if (f.age.indexOf('new-') === 0) {
          // "Opened in the last ...": something drawn on the row, the issue or
          // a pull request on it, was opened (created_at) inside the window.
          const openedAfter = nowMs - STAGE_TRACKER_AGE_MS[f.age];
          if (!members.some(m => { const at = Date.parse(m.created_at || '') || 0; return at >= openedAfter && at <= nowMs; })) return false;
        } else {
          // A fixed-window value keeps rows OLDER than its threshold ("Older
          // than 1 hour", "In stage over 1 day") on the basis the VALUE names
          // (stageTrackerAgeMs): item age for bare keys, current-stage time
          // for `stage-` keys. Both sides are milliseconds. A row whose basis
          // timestamp is unreadable has age −1 and is excluded, as is a
          // future timestamp; neither can be claimed to be over the window.
          const ageMs = stageTrackerAgeMs(subject, f.age, nowMs);
          if (!(ageMs >= 0 && ageMs > STAGE_TRACKER_AGE_MS[f.age])) return false;
        }
      }
      return true;
    }

    // Pure: the lowercase labels on any of a row's members.
    function stageTrackerLabelsOn(members) {
      const have = new Set();
      members.forEach(m => (Array.isArray(m.labels) ? m.labels : []).forEach(l => have.add(String(l).toLowerCase())));
      return have;
    }

    // The rows of a kind tab before any filter, each { item, members }:
    // members is the item plus what is drawn on its row instead of on one of
    // its own. Filters then choose among these rows, so shown + filtered out
    // is always the length of this list and no filter can add a row.
    // Outside the Pull requests view a PR that is nested under a listed issue
    // is a member of that issue's row.
    // A `blocked` review-backlog issue (review_note_of = its source PR) is
    // never a row of its own while that PR is open: it folds under the PR's
    // row (one muted "N review notes blocked on this PR" line), or, when the
    // PR is not drawn in this view, into the lowest-numbered note of its
    // group, so a PR with eight notes costs the count one row, not eight.
    // A standing meta issue is never a row (stageTrackerIsStandingMeta).
    function stageTrackerRowSet(items, kind) {
      const key = (type, repo, number) => type + '|' + repo + '#' + Number(number);
      const list = (items || []).filter(it => it && !stageTrackerIsStandingMeta(it));
      const issues = new Set(kind === 'pr' ? [] : list.filter(it => it.kind === 'issue').map(it => key('issue', it.repo, it.number)));
      const drawnPRs = new Set(kind === 'issue' ? [] : list.filter(it => it.kind === 'pr').map(it => key('pr', it.repo, it.number)));
      const host = it => it.kind === 'pr' && it.nested_under && issues.has(key('issue', it.repo, it.nested_under)) ? key('issue', it.repo, it.nested_under) : '';
      const lead = {};
      list.filter(stageTrackerIsReviewNote).forEach(it => {
        const k = key('pr', it.repo, it.review_note_of);
        if (!drawnPRs.has(k) && !(Number(it.number) >= lead[k])) lead[k] = Number(it.number);
      });
      const noteHost = it => {
        const k = key('pr', it.repo, it.review_note_of);
        return drawnPRs.has(k) ? k : key('issue', it.repo, lead[k]);
      };
      const rows = [], at = {}, folded = [];
      list.forEach(it => {
        const own = key(it.kind, it.repo, it.number);
        const under = host(it) || (stageTrackerIsReviewNote(it) ? noteHost(it) : own);
        if (under !== own) { folded.push({ it, own, under }); return; }
        if (kind !== 'all' && it.kind !== kind) return;
        at[own] = { item: it, members: [it] };
        rows.push(at[own]);
      });
      // PRs first, so a review note finds the row its PR is drawn on.
      folded.sort((x, y) => (x.it.kind === 'pr' ? 0 : 1) - (y.it.kind === 'pr' ? 0 : 1)).forEach(m => {
        if (!at[m.under]) return;
        at[m.under].members.push(m.it);
        at[m.own] = at[m.under];
      });
      return rows;
    }

    // Rows for the current filter.
    function stageTrackerVisible(items, filter, ctx) {
      const f = stageTrackerNormalizeFilter(filter || _stageTrackerFilter);
      return stageTrackerRowSet(items, f.kind).filter(r => stageTrackerMatches(r.item, f, ctx, r.members)).map(r => r.item);
    }

    // Row counts for the Repo filter's options. Each option is counted with
    // every filter applied EXCEPT the Repo filter itself, so a number answers
    // "how many rows would I see if I picked this?" — it moves with the kind
    // tabs, search, chips, author, age and decisions, and holds still while
    // the Repo filter is the thing that changed. The All repos option is the
    // same rule with no repo, so it is what the view draws once the Repo
    // filter is cleared. Counted over stageTrackerVisible, the same row rule
    // as the monitor, so a PR drawn on its issue's row counts once. A repo
    // whose rows are all filtered out still lists, at 0.
    function stageTrackerRepoCounts(items, filter, ctx) {
      const f = stageTrackerNormalizeFilter(filter || _stageTrackerFilter);
      const repos = Array.from(new Set((items || []).map(it => it && it.repo).filter(Boolean))).sort();
      const byRepo = {};
      for (const repo of repos) byRepo[repo] = stageTrackerVisible(items, Object.assign({}, f, { repo }), ctx).length;
      const all = stageTrackerVisible(items, Object.assign({}, f, { repo: '' }), ctx).length;
      return { repos, all, byRepo };
    }

    // Pure: an issue the tracker folds as a review note (see stageTrackerVisible).
    function stageTrackerIsReviewNote(it) {
      return !!(it && it.kind === 'issue' && Number(it.review_note_of) > 0);
    }

    // Pure: a standing meta issue — a bot Dependency Dashboard or the Hive
    // Advisory Report, the enumeration's hive_advisory / dependency_dashboard
    // buckets. It is a control panel, not pipeline work, so the monitor never
    // draws it (hivecommons/hive#13257). It stays in the payload's items, so
    // open_issues still equals the Overview tile, and the count line names
    // the difference.
    function stageTrackerIsStandingMeta(it) {
      return !!(it && it.kind === 'issue' && (it.bucket === 'hive_advisory' || it.bucket === 'dependency_dashboard'));
    }

    // Pure: how many items are standing meta issues (not rows).
    function stageTrackerStandingCount(items) {
      return (items || []).filter(stageTrackerIsStandingMeta).length;
    }

    // Pure: the review notes folded into this row. On a PR row, its
    // review_notes; on the lead note of a group whose PR is not drawn, the
    // other open notes of that group (from the full item list).
    function stageTrackerFoldedReviewNotes(item, items) {
      if (!item) return [];
      if (item.kind === 'pr') return Array.isArray(item.review_notes) ? item.review_notes : [];
      if (!stageTrackerIsReviewNote(item)) return [];
      return (items || []).filter(it => stageTrackerIsReviewNote(it) && it.repo === item.repo && it.review_note_of === item.review_note_of && it.number !== item.number)
        .sort((a, b) => a.number - b.number);
    }

    // The muted one-line summary of a row's folded review notes, with each
    // note's number as a link so nothing becomes unreachable.
    function stageTrackerReviewNotesHtml(item, ctx) {
      const notes = stageTrackerFoldedReviewNotes(item, ctx && ctx.items);
      if (!notes.length) return '';
      const links = notes.map(n => n.url ? `<a href="${esc(n.url)}" target="_blank" rel="noopener" title="${esc(n.title || '')}">#${Number(n.number)}</a>` : `<span title="${esc(n.title || '')}">#${Number(n.number)}</span>`).join(', ');
      const lead = item.kind === 'pr'
        ? `${notes.length} review note${notes.length === 1 ? '' : 's'} blocked on this PR`
        : `+${notes.length} more review note${notes.length === 1 ? '' : 's'} blocked on PR #${Number(item.review_note_of)}`;
      return `<div class="ham-review-notes" data-ham-review-notes="${notes.length}">${esc(lead)} · ${links}</div>`;
    }

    // Who finishes a row, for the 'finisher' sort: 0 Hive end to end, 1 not
    // known, 2 waiting on someone else, 3 needs a person. An issue riding one
    // covering PR takes the PR's answer (as its chip does); an issue with
    // several takes the one furthest from Hive.
    const STAGE_TRACKER_FINISHER_RANK = { hive: 0, elsewhere: 2, person: 3 };
    function stageTrackerFinisherRank(item, stages) {
      const rank = f => (Object.prototype.hasOwnProperty.call(STAGE_TRACKER_FINISHER_RANK, f || '') ? STAGE_TRACKER_FINISHER_RANK[f] : 1);
      const linked = item && item.kind === 'issue' ? stageTrackerLinkedSorted(item, stages) : [];
      if (linked.length === 1 && linked[0].finisher) return rank(linked[0].finisher);
      if (linked.length > 1) return Math.max(...linked.map(lp => rank(lp.finisher)));
      return rank(item && item.finisher);
    }

    /* ---- Maintainer notes (JS) --------------------------------------------
       Private per-item notes maintainers leave for each other on a row
       (/api/notes, api_maintainer_notes.go). They never reach GitHub; every
       signed-in maintainer of the hive sees them, and the scheduler types
       them into the item's agent kicks. The row's 🗒 button opens an inline
       expander (list + one-line composer, ⌘/Ctrl+Enter adds). Pure helpers
       (…Html, hamNotesIndex) run under node in
       stage_tracker_maintainer_notes_test.go; the handlers below fetch. */
    const MAINTAINER_NOTES_MAX = 2000;
    const MAINTAINER_NOTES_GLYPH = '🗒';
    const MAINTAINER_NOTES_AVATAR_PX = 32;
    const MAINTAINER_NOTES_PRIVACY = 'Private to this hive\u2019s maintainers \u2014 not posted to GitHub; included in agent kicks for the item.';
    var _hamNotes = {};
    var _hamNotesOpen = new Set();
    var _hamNotesDraft = {};
    var _hamNotesLoaded = false;
    var _hamNotesBusy = new Set();

    function hamNotesKey(repo, number) { return String(repo || '').toLowerCase() + '#' + (Number(number) || 0); }
    // ★ stars (per-user, server-side): the set of lowercase owner/repo#N keys.
    var _hamStars = new Set();
    var _hamStarsLoaded = false;
    var _hamStarsPending = Promise.resolve();
    // Stars clicked and not saved yet, key to { on }: they stand over any
    // list the hive answers in the meantime.
    var _hamStarsWanted = new Map();
    var _hamStarsSaved = []; // the hive's own list, as it last answered it
    // Stars that could not be saved, key to the reason the save gave: the
    // row itself says so until the next try (#28425).
    var _hamStarsError = {};
    // The star note (#28425): the row a star just moved out of sight, and
    // the page it landed on (null when it left the viewport on this page).
    // One note at a time; any view change drops it.
    var _hamStarMoved = null;
    // The page each row of the render's list sits on, keyed by star key —
    // written by renderStageTracker, read by the star note.
    var _stageTrackerRowPage = null;
    function hamStarsAdopt(list) {
      _hamStarsSaved = Array.isArray(list) ? list : [];
      _hamStars = new Set(_hamStarsSaved);
      _hamStarsWanted.forEach((want, key) => { if (want.on) _hamStars.add(key); else _hamStars.delete(key); });
    }
    function hamStarKey(item) { return hamNotesKey(item && item.repo, item && item.number); }
    // Pure: is this item starred in `stars` (a Set)?
    function stageTrackerItemStarred(item, stars) { return !!(stars && item && stars.has(hamStarKey(item))); }
    function hamStarsLoad() {
      if (!window._hiveUser || _hamStarsLoaded) return;
      _hamStarsLoaded = true;
      _hamStarsPending = _hamStarsPending.then(async () => {
        try {
          const r = await fetch('/api/stars');
          if (!r.ok) throw new Error('HTTP ' + r.status);
          const d = await r.json();
          hamStarsAdopt(d && d.stars);
          renderStageTracker();
        } catch (e) { _hamStarsLoaded = false; /* the next poll retries */ }
      });
    }
    function hamStarToggle(e, btn) {
      const row = btn && btn.closest ? btn.closest('[data-ham-star-key]') : null;
      const key = row ? row.getAttribute('data-ham-star-key') : '';
      if (!key) return;
      // The star changes on the click, also while an earlier save is retried.
      const was = _hamStars.has(key);
      const want = { on: !was };
      const settle = () => { if (_hamStarsWanted.get(key) === want) _hamStarsWanted.delete(key); };
      _hamStarsWanted.set(key, want);
      delete _hamStarsError[key]; // a new try starts clean
      if (was) _hamStars.delete(key); else _hamStars.add(key);
      let drawError = null;
      try { renderStageTracker(); } catch (err) { drawError = err; }
      // The row the star moved out of sight says so (#28425); best effort,
      // a note that cannot be drawn must not fail the save.
      if (!drawError && typeof hamStarMovedNote === 'function') { try { hamStarMovedNote(key, !was); } catch (e) { /* nothing to say */ } }
      _hamStarsPending = _hamStarsPending.then(async () => {
        try {
          if (drawError) throw drawError;
          const r = await hiveSaveWithRetry('/api/stars', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ key, starred: !was }) });
          const d = await r.json();
          settle();
          hamStarsAdopt(d && d.stars);
        } catch (err) {
          settle();
          hamStarsAdopt(_hamStarsSaved);
          // The row itself says the star was not saved (#28425), and the
          // note about where it moved to goes: the row went back.
          _hamStarsError[key] = err.message || String(err);
          if (typeof hamStarMovedClear === 'function') hamStarMovedClear();
          if (typeof showToast === 'function') showToast('Could not save star: ' + err.message, 'error');
        }
        renderStageTracker();
      }).catch(err => console.error('Could not render stars:', err));
    }

    // Pure: the star note's words — what moved, where it went, and the way
    // to it (#28425).
    function stageTrackerStarMovedHtml(note) {
      if (!note) return '';
      return `<span class="ham-star-note-text">${note.on ? '★ Starred ' : '☆ Unstarred '}${esc(note.key)} — it moved out of view${note.page ? ', to page ' + note.page : ''}.</span> <button type="button" class="ham-chip ham-star-goto" data-action="hamStarGoTo" title="Show the row where it is now">Go to it</button>`;
    }
    // Stateful: draw the note when the row a star just moved left the
    // screen — not drawn on this page, or drawn outside the viewport. The
    // row was in sight when its star was clicked, so anything else moved.
    function hamStarMovedNote(key, on) {
      if (typeof document === 'undefined' || !document.querySelector) return;
      const safe = (typeof CSS !== 'undefined' && CSS.escape) ? CSS.escape(key) : String(key).replace(/["\\]/g, '\\$&');
      const node = document.querySelector('[data-ham-star-key="' + safe + '"]');
      let page = null;
      if (node && typeof node.getBoundingClientRect === 'function') {
        const r = node.getBoundingClientRect();
        if (r.height > 0 && r.bottom > 0 && r.top < window.innerHeight) return; // still in sight
      } else {
        page = _stageTrackerRowPage ? _stageTrackerRowPage.get(key) : null;
        if (!page) return; // drawn nowhere this render knows: nothing to say
      }
      _hamStarMoved = { key, on: !!on, page };
      const el = document.getElementById('activity-monitor-star-note');
      if (el) { el.hidden = false; setIfChanged(el, stageTrackerStarMovedHtml(_hamStarMoved)); }
    }
    // Stateful: drop the star note — the viewer changed the view, or the
    // star came back unsaved.
    function hamStarMovedClear() {
      _hamStarMoved = null;
      const el = typeof document !== 'undefined' && document.getElementById ? document.getElementById('activity-monitor-star-note') : null;
      if (el && !el.hidden) { el.hidden = true; el.textContent = ''; }
    }
    // Stateful: the note's "Go to it" — the page the row landed on, then
    // the row itself in view. The viewer asked for this row, so the view
    // pin stands down rather than holding their old place.
    function hamStarGoTo() {
      const note = _hamStarMoved;
      if (!note) return;
      hamStarMovedClear();
      if (note.page && note.page !== _stageTrackerFilter.page) hamFilter('page', note.page);
      if (typeof hamViewPinDrop === 'function') hamViewPinDrop();
      if (typeof document === 'undefined' || !document.querySelector) return;
      const safe = (typeof CSS !== 'undefined' && CSS.escape) ? CSS.escape(note.key) : String(note.key).replace(/["\\]/g, '\\$&');
      const row = document.querySelector('[data-ham-star-key="' + safe + '"]');
      if (row && typeof row.scrollIntoView === 'function') row.scrollIntoView({ block: 'center' });
    }

    function hamNotesPanelId(key) { return 'ham-notes-' + String(key || '').replace(/[^a-z0-9]+/gi, '-'); }
    // Pure: a /api/notes list → { 'owner/repo#n': [notes, oldest first] }.
    function hamNotesIndex(notes) {
      const out = {};
      for (const n of (Array.isArray(notes) ? notes : [])) {
        if (!n || !n.repo || !(Number(n.number) > 0)) continue;
        const k = hamNotesKey(n.repo, n.number);
        (out[k] = out[k] || []).push(n);
      }
      for (const k of Object.keys(out)) out[k].sort((a, b) => (Date.parse(a.created_at || '') || 0) - (Date.parse(b.created_at || '') || 0));
      return out;
    }
    function hamNotesFor(item) { return (item && _hamNotes[hamNotesKey(item.repo, item.number)]) || []; }
    function hamNotesCount(item) { return hamNotesFor(item).length; }
    // The identity the notes UI draws for: signed in, login, write on the
    // repo (null = not known yet), verified owner (may delete any note).
    function hamNotesCtx(item) {
      const base = typeof stageTrackerActionCtx === 'function' && item ? (stageTrackerActionCtx(item.repo) || {}) : {};
      const role = (typeof window !== 'undefined' && window._hiveRole) || 'read';
      const owner = typeof dashboardRoleAtLeast === 'function' && dashboardRoleAtLeast(role, 'owner');
      return { user: !!base.user, login: String(base.login || ''), canHold: base.canHold, owner: !!owner };
    }
    // Pure: the row's notes affordance — nothing for a signed-out visitor
    // (the notes are the maintainers' own), a count badge once the item
    // has any. Sits with the row's decision controls.
    // The phone card tier (hivecommons/hive#17161) renders the badge
    // only once an item has notes, so an unnoted row keeps its two-line
    // head; the ⋯ menu's "Maintainer notes…" is the way in there.
    function hamNotesPhoneTier() {
      return typeof matchMedia === 'function' && matchMedia('(max-width: 640px), ((pointer: coarse) and (max-width: 820px))').matches;
    }
    function stageTrackerNotesButtonHtml(item, ctx) {
      if (!item || !ctx || !ctx.user) return '';
      const key = hamNotesKey(item.repo, item.number);
      const n = hamNotesCount(item);
      if (!n && hamNotesPhoneTier()) return '';
      const open = _hamNotesOpen.has(key);
      const ref = stageTrackerRefOf(item);
      const tip = (n ? n + ' maintainer note' + (n === 1 ? '' : 's') + '. ' : 'Leave a note for other maintainers. ') + MAINTAINER_NOTES_PRIVACY;
      return `<button type="button" class="ham-notes-btn${n ? ' ham-notes-has' : ''}" data-action="hamNotesToggle" data-arg-types="e,t" data-stop="1" data-prevent="1" data-ham-notes-key="${esc(key)}" aria-expanded="${open ? 'true' : 'false'}" aria-controls="${esc(hamNotesPanelId(key))}" aria-label="${esc('Maintainer notes for ' + ref + (n ? ' (' + n + ')' : ''))}" title="${esc(tip)}"><span class="ham-notes-glyph" aria-hidden="true">${MAINTAINER_NOTES_GLYPH}</span>${n ? `<span class="ham-notes-count">${n}</span>` : ''}</button>`;
    }
    // Pure: one note — avatar, login, relative time (ticked in place by
    // stageTrackerCueAgeSync via .cue-event-age), Delete for its author
    // or an owner, then the text (plain, pre-wrapped).
    function stageTrackerNoteHtml(n, ctx) {
      const login = String(n.author || '');
      const ms = Date.parse(n.created_at || '') || 0;
      const mine = !!(ctx && ctx.login) && login.toLowerCase() === String(ctx.login).toLowerCase();
      const canDelete = mine || !!(ctx && ctx.owner);
      return `<li class="ham-note" data-ham-note-id="${esc(n.id || '')}"><div class="ham-note-meta"><img class="ham-note-avatar" src="${ghAvatarURL(login, MAINTAINER_NOTES_AVATAR_PX)}" alt="" loading="lazy" width="${MAINTAINER_NOTES_AVATAR_PX}" height="${MAINTAINER_NOTES_AVATAR_PX}"><span class="ham-note-author">@${esc(login)}</span><time class="cue-event-age ham-note-when" data-at="${ms}" datetime="${esc(n.created_at || '')}" title="${esc(n.created_at || '')}"></time>${canDelete ? `<button type="button" class="ham-note-del" data-action="hamNoteDelete" data-arg-types="e,t" data-stop="1" data-prevent="1" aria-label="${esc('Delete note by @' + login)}">Delete</button>` : ''}</div><div class="ham-note-text">${esc(n.text || '')}</div></li>`;
    }
    // Pure: the open expander — the notes, then the composer (a signed-in
    // user without write on the repo reads but cannot add). '' when the
    // row's expander is closed.
    function stageTrackerNotesPanelHtml(item, ctx) {
      if (!item || !ctx || !ctx.user) return '';
      const key = hamNotesKey(item.repo, item.number);
      if (!_hamNotesOpen.has(key)) return '';
      const notes = hamNotesFor(item);
      const ref = stageTrackerRefOf(item);
      const draft = _hamNotesDraft[key] || '';
      const list = notes.length
        ? `<ul class="ham-notes-list">${notes.map(n => stageTrackerNoteHtml(n, ctx)).join('')}</ul>`
        : `<p class="ham-notes-empty">No maintainer notes on ${esc(ref)} yet.</p>`;
      const add = ctx.canHold !== false
        ? `<div class="ham-notes-add"><textarea class="ham-notes-input" rows="1" maxlength="${MAINTAINER_NOTES_MAX}" placeholder="Note for other maintainers\u2026" aria-label="${esc('New maintainer note for ' + ref)}" data-input-action="hamNotesDraft" data-keydown-action="hamNotesKeydown" data-keys="Enter" data-arg-types="e,t">${esc(draft)}</textarea><button type="button" class="hv-btn btn-secondary ham-notes-submit" data-action="hamNoteAdd" data-arg-types="e,t" data-stop="1" data-prevent="1" title="Add note (\u2318/Ctrl+Enter)">Add note</button></div>`
        : `<p class="ham-notes-empty">${esc(STAGE_TRACKER_WHY_WRITE)} to add a note.</p>`;
      return `<div class="ham-notes" id="${esc(hamNotesPanelId(key))}" data-ham-notes="${notes.length}" data-ham-notes-key="${esc(key)}" role="region" aria-label="${esc('Maintainer notes for ' + ref)}"><div class="ham-notes-head">${esc(MAINTAINER_NOTES_PRIVACY)}</div>${list}${add}</div>`;
    }
    function hamNotesKeyOf(el) { const p = el && el.closest ? el.closest('[data-ham-notes-key]') : null; return p ? p.getAttribute('data-ham-notes-key') || '' : ''; }
    function hamNotesSplitKey(key) { const i = String(key).lastIndexOf('#'); return { repo: String(key).slice(0, i), number: Number(String(key).slice(i + 1)) || 0 }; }
    // Loads every live note once a maintainer is signed in (the count
    // badges), or one item's after its `maintainer-notes` SSE frame.
    async function hamNotesLoad(key) {
      const role = window._hiveRole || 'read';
      if (!window._hiveUser && !(typeof dashboardRoleAtLeast === 'function' && dashboardRoleAtLeast(role, 'owner'))) return;
      try {
        const q = key ? hamNotesSplitKey(key) : null;
        const r = await fetch(q ? '/api/notes?repo=' + encodeURIComponent(q.repo) + '&number=' + q.number : '/api/notes');
        if (!r.ok) return;
        const d = await r.json();
        const idx = hamNotesIndex(d && d.notes);
        if (q) { if (idx[key]) _hamNotes[key] = idx[key]; else delete _hamNotes[key]; }
        else { _hamNotes = idx; _hamNotesLoaded = true; }
        renderStageTracker();
      } catch (e) { /* keep the previous notes; the next poll or frame retries */ }
    }
    // Pure: the row menu's entry — the count in its label once there are notes.
    function stageTrackerNotesMenuItem(item) {
      const n = hamNotesCount(item);
      return { id: 'notes', label: 'Maintainer notes' + (n ? ' (' + n + ')' : '') + '\u2026', hint: 'private', enabled: true, why: '' };
    }
    function hamNotesOpenFor(item) {
      const key = hamNotesKey(item.repo, item.number);
      _hamNotesOpen.add(key);
      renderStageTracker();
      const p = document.getElementById(hamNotesPanelId(key));
      const ta = p && p.querySelector('.ham-notes-input');
      if (ta) ta.focus({ preventScroll: true }); else if (p && p.focus) { p.setAttribute('tabindex', '-1'); p.focus({ preventScroll: true }); }
      if (!_hamNotesLoaded) hamNotesLoad();
    }
    function hamNotesToggle(e, btn) {
      const key = btn && btn.getAttribute ? btn.getAttribute('data-ham-notes-key') : '';
      if (!key) return;
      if (_hamNotesOpen.has(key)) _hamNotesOpen.delete(key); else _hamNotesOpen.add(key);
      renderStageTracker();
      if (_hamNotesOpen.has(key)) {
        const p = document.getElementById(hamNotesPanelId(key));
        const ta = p && p.querySelector('.ham-notes-input');
        if (ta) ta.focus({ preventScroll: true });
        if (!_hamNotesLoaded) hamNotesLoad();
      }
    }
    function hamNotesDraft(e, ta) { const key = hamNotesKeyOf(ta); if (key && ta) _hamNotesDraft[key] = ta.value; }
    function hamNotesKeydown(e, ta) { if (e && e.key === 'Enter' && (e.metaKey || e.ctrlKey)) { e.preventDefault(); hamNoteAdd(e, ta); } }
    async function hamNoteAdd(e, el) {
      const key = hamNotesKeyOf(el);
      if (!key || _hamNotesBusy.has(key)) return;
      const p = document.getElementById(hamNotesPanelId(key));
      const ta = p && p.querySelector('.ham-notes-input');
      const text = String(ta ? ta.value : (_hamNotesDraft[key] || '')).trim();
      if (!text) { if (ta) ta.focus({ preventScroll: true }); return; }
      if (text.length > MAINTAINER_NOTES_MAX) { showToast('A note is at most ' + MAINTAINER_NOTES_MAX + ' characters', 'error'); return; }
      const q = hamNotesSplitKey(key);
      _hamNotesBusy.add(key);
      try {
        const r = await fetch('/api/notes', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ repo: q.repo, number: q.number, text }) });
        const d = await r.json().catch(() => ({}));
        if (!r.ok) { showToast('Could not add the note: ' + (d && d.error ? d.error : 'HTTP ' + r.status), 'error'); return; }
        delete _hamNotesDraft[key];
        if (d && d.note) { const cur = (_hamNotes[key] || []).filter(n => n.id !== d.note.id); cur.push(d.note); _hamNotes[key] = cur; }
        renderStageTracker();
        const p2 = document.getElementById(hamNotesPanelId(key));
        const ta2 = p2 && p2.querySelector('.ham-notes-input');
        if (ta2) ta2.focus({ preventScroll: true });
      } catch (err) {
        showToast('Could not add the note: ' + (err && err.message ? err.message : 'network error'), 'error');
      } finally { _hamNotesBusy.delete(key); }
    }
    async function hamNoteDelete(e, btn) {
      const li = btn && btn.closest ? btn.closest('.ham-note[data-ham-note-id]') : null;
      const id = li ? li.getAttribute('data-ham-note-id') : '';
      const key = hamNotesKeyOf(btn);
      if (!id || !key) return;
      try {
        const r = await fetch('/api/notes/' + encodeURIComponent(id), { method: 'DELETE' });
        const d = await r.json().catch(() => ({}));
        if (!r.ok) { showToast('Could not delete the note: ' + (d && d.error ? d.error : 'HTTP ' + r.status), 'error'); return; }
        _hamNotes[key] = (_hamNotes[key] || []).filter(n => n.id !== id);
        if (!_hamNotes[key].length) delete _hamNotes[key];
        renderStageTracker();
      } catch (err) {
        showToast('Could not delete the note: ' + (err && err.message ? err.message : 'network error'), 'error');
      }
    }

    // The canonical tracker count (owner): rows of the default view — every
    // item on its own row except a PR drawn on a listed issue's row.
    function stageTrackerRowCount(items, ctx) {
      return stageTrackerVisible(items, stageTrackerDefaultFilter(), ctx).length;
    }

    // Order rows. 'furthest' is the strip order (furthest along first, then
    // longest on step); 'waiting' is longest wait first; 'newest' is most
    // recently opened first; 'number' is repo then number; 'finisher' is
    // Hive end to end first, then waiting on someone else, then needs a
    // person, each in strip order. Under 'furthest' and 'waiting' rows tier
    // attention-first within a column (stageTrackerAttentionTier); dir 'asc'
    // reverses the strip / age / repo / number keys but never the tier, and
    // reverses 'finisher' whole (rows that need a person first). 'column'
    // is a clicked column header (f.col, stageTrackerInSortColumn): the rows
    // lit in that column first, attention-first then longest on step (dir
    // 'asc' flips the age key to shortest first), then every other row in
    // 'furthest' order.
    // On a phone (opts.phone) with f.attentionFirst the tier becomes the
    // top-level group, ahead of the column, so rows parked on a person lead
    // the list; desktop ordering never reads it.
    function stageTrackerSort(rows, stages, f, opts) {
      f = stageTrackerNormalizeFilter(f);
      const tierFirst = !!(opts && opts.phone) && f.attentionFirst && (f.sort === 'furthest' || f.sort === 'waiting');
      const byRepoNumber = (x, y) => ((x.repo || '').localeCompare(y.repo || '')) || ((x.number || 0) - (y.number || 0));
      const sign = f.dir === 'asc' ? -1 : 1;
      const byTier = (x, y) => stageTrackerAttentionTier(x) - stageTrackerAttentionTier(y);
      let cmp;
      switch (f.sort) {
        case 'waiting': cmp = (x, y) => byTier(x, y) || sign * (((stageTrackerWaitSince(x) || Infinity) - (stageTrackerWaitSince(y) || Infinity)) || byRepoNumber(x, y)); break;
        case 'newest': cmp = (x, y) => sign * (((Date.parse(y.created_at || '') || 0) - (Date.parse(x.created_at || '') || 0)) || byRepoNumber(y, x)); break;
        case 'number': cmp = (x, y) => sign * byRepoNumber(y, x); break;
        case 'finisher': {
          const keyOf = it => stageTrackerSortKey(it, stages);
          cmp = (x, y) => { const a = keyOf(x), b = keyOf(y); return sign * ((stageTrackerFinisherRank(x, stages) - stageTrackerFinisherRank(y, stages)) || (b.anchor - a.anchor) || (a.since - b.since) || byRepoNumber(x, y)); };
          break;
        }
        case 'column': {
          const keys = new Map(), inCol = new Map();
          const keyOf = it => { if (!keys.has(it)) keys.set(it, stageTrackerSortKey(it, stages)); return keys.get(it); };
          const lit = it => { if (!inCol.has(it)) inCol.set(it, stageTrackerInSortColumn(it, f.col, stages, opts && opts.workflows) ? 0 : 1); return inCol.get(it); };
          cmp = (x, y) => {
            const lx = lit(x), ly = lit(y);
            if (lx !== ly) return lx - ly;
            const a = keyOf(x), b = keyOf(y);
            if (!lx) return byTier(x, y) || sign * (a.since - b.since) || byRepoNumber(x, y);
            return (b.anchor - a.anchor) || byTier(x, y) || (a.since - b.since) || byRepoNumber(x, y);
          };
          break;
        }
        default: {
          const keyOf = it => stageTrackerSortKey(it, stages);
          // A genuinely New (000-new) row leads in BOTH directions: it is
          // the newest thing on the board, not the furthest behind, and the
          // arrow must not sink it back below work that is already moving
          // (hivecommons/hive#25848). Held, blocked, draft and filtered
          // stage-0 rows carry no `unplaced` (see stageTrackerSortKey), so
          // they keep sinking by tier instead of flooding page 1.
          const unplacedFirst = (x, y) => { const a = keyOf(x), b = keyOf(y); return (a.unplaced ? 0 : 1) - (b.unplaced ? 0 : 1); };
          cmp = (x, y) => { const a = keyOf(x), b = keyOf(y); return unplacedFirst(x, y) || sign * (b.anchor - a.anchor) || byTier(x, y) || sign * ((a.since - b.since) || byRepoNumber(x, y)); };
        }
      }
      const ordered = cmp;
      if (tierFirst) cmp = (x, y) => byTier(x, y) || ordered(x, y);
      return (rows || []).slice().sort(cmp);
    }

    // Pure: whether a row is lit in header column `col` — a
    // data-ham-sort-col value: a path stage number, 'ci' / 'review' for the
    // two column-050 lanes, or 'wf:<name@version>:<index>' for a bound
    // workflow model's column. It reads the column the strip draws (the
    // presentation anchor of the row's lead), so a header click lifts the
    // rows lit under that header. A 050 row with neither lane leading
    // (both done) counts under CI and Review alike.
    function stageTrackerInSortColumn(item, col, stages, workflows) {
      const wf = typeof stageTrackerWorkflowOf === 'function' ? stageTrackerWorkflowOf({ workflows }, item.repo) : null;
      if (wf) return col === 'wf:' + wf.name + '@' + wf.version + ':' + Math.max(0, stageTrackerWorkflowColumnIndex(wf, item.stage));
      if (String(col).indexOf('wf:') === 0) return false;
      const l = stageTrackerLead(item, stages);
      const anchor = stageTrackerAnchor(l.stage, stages, l.kind, l.lead);
      if (col !== 'ci' && col !== 'review') return anchor === Number(col);
      if (anchor !== 50) return false;
      const lead = typeof stageTrackerTrackLead === 'function' ? stageTrackerTrackLead(l.lead) : null;
      return !lead || lead.track === col;
    }

    // Pure: the Sort menu's per-column entries — hive-default's header
    // columns (named as stageTrackerHeaderHtml names them), then each bound
    // workflow model's columns with the model key — as { value, label }.
    // Values are 'column:' + the header's data-ham-sort-col.
    function stageTrackerSortColumnOptions(stages, workflows) {
      const byNum = {};
      (stages || []).forEach(st => { byNum[st.number] = st; });
      const out = [];
      STAGE_TRACKER_PATH.forEach(n => {
        if (n === 50) { out.push({ value: 'column:ci', label: 'CI' }, { value: 'column:review', label: 'Review' }); return; }
        out.push({ value: 'column:' + n, label: n === 0 ? 'Open' : String((byNum[n] || {}).short || (byNum[n] || {}).label || n) });
      });
      const seen = {};
      const repos = workflows && workflows.repos ? Object.keys(workflows.repos).sort() : [];
      repos.forEach(repo => {
        const wf = typeof stageTrackerWorkflowOf === 'function' ? stageTrackerWorkflowOf({ workflows }, repo) : null;
        if (!wf) return;
        const key = wf.name + '@' + wf.version;
        if (seen[key]) return;
        seen[key] = true;
        wf.columns.forEach((c, i) => out.push({ value: 'column:wf:' + key + ':' + i, label: (c.label || String(i)) + ' (' + key + ')' }));
      });
      return out;
    }

    // One page of rows plus the numbers the "showing X–Y of N" line needs.
    // A page past the end clamps to the last page. weightOf(row), when given,
    // is how many rows an entry stands for (a pull request group).
    function stageTrackerPage(rows, f, weightOf) {
      f = stageTrackerNormalizeFilter(f);
      if (weightOf) return stageTrackerUnitPage(rows || [], f, weightOf);
      const total = (rows || []).length;
      const pages = Math.max(1, Math.ceil(total / f.size));
      const page = Math.min(f.page, pages);
      const from = total ? (page - 1) * f.size + 1 : 0;
      const to = Math.min(total, page * f.size);
      return { rows: (rows || []).slice(from ? from - 1 : 0, to), page, pages, from, to, total, size: f.size };
    }

    // Pure: the page each row of a paged list sits on, keyed by star key
    // (lowercase owner/repo#N), for the star note's "go to it" (#28425).
    // groups, when given, is the grouped list the pager cut (a collapsed
    // group's rows are not paged); weightOf is the pager's own weight;
    // membersOf flattens a folded entry onto the rows it stands for. The
    // same cuts stageTrackerPage / stageTrackerGroupPage make.
    function stageTrackerRowPageMap(ordered, groups, weightOf, membersOf, size) {
      const m = new Map();
      size = Number(size) || 0;
      if (size <= 0) return m;
      const rows = groups ? groups.filter(g => !g.collapsed).flatMap(g => g.rows || []) : (ordered || []);
      const at = weightOf ? stageTrackerUnitPages(rows.map(it => weightOf(it)), size) : rows.map((_, i) => ({ page: Math.floor(i / size) + 1 }));
      rows.forEach((it, i) => (membersOf ? membersOf(it) : [it]).forEach(row => m.set(hamStarKey(row), at[i].page)));
      return m;
    }

    // label facet model begin
    // The chips under the toolbar, each counted in rows. A chip's number is
    // the rows the list shows once it is the choice of its own group (the
    // stages, or its label family) with every other filter as it is, so
    // alone it is exactly the rows it selects. Your turn is the exception: it
    // shows the one number the pill, the badge and the Overview tile show.
    // `stages` is the nine stage chips in workflow order (the first seven are
    // the chevrons); they replace the raw stage/NNN labels, which can lag
    // the row. Labels sort by stageTrackerLabelCompare: the row shows the
    // first STAGE_TRACKER_LABEL_CHIP_LIMIT plus every selected one, and `all`
    // is the complete list the "+N more" dialog offers. A selected label no
    // row carries any more stays listed, at 0, so it can be cleared.
    function stageTrackerLabelFacets(items, f, yourTurnCount, stars, ctx) {
      f = stageTrackerNormalizeFilter(f);
      const c = Object.assign({}, ctx, { starred: stars });
      const rows = stageTrackerRowSet(items, f.kind);
      const rowsWith = over => rows.filter(r => stageTrackerMatches(r.item, Object.assign({}, f, over), c, r.members));
      const inStage = {};
      rowsWith({ stages: [] }).forEach(r => { const n = stageTrackerRowStage(r.item); inStage[n] = (inStage[n] || 0) + 1; });
      const stages = STAGE_TRACKER_SIMPLE_COLUMNS.map(col => col.name).concat(STAGE_TRACKER_SIMPLE_DECISION_WORD, STAGE_TRACKER_SIMPLE_MARKERS.hold)
        .map(name => ({ name, count: inStage[name] || 0, on: f.stages.indexOf(name) >= 0 }));
      const labels = new Map(rows.map(r => [r, stageTrackerLabelsOn(r.members)]));
      const group = l => stageTrackerLabelFamily(l) || l;
      const chosen = new Set(f.labels.map(group));
      const bases = {};
      const count = l => {
        const g = chosen.has(group(l)) ? group(l) : '';
        bases[g] = bases[g] || rowsWith({ labels: f.labels.filter(x => group(x) !== g) });
        return bases[g].filter(r => labels.get(r).has(l)).length;
      };
      const names = new Set(f.labels);
      labels.forEach(have => have.forEach(l => { if (!/^stage\/\d/.test(l)) names.add(l); }));
      const all = Array.from(names).sort(stageTrackerLabelCompare);
      const shown = all.filter((l, i) => i < STAGE_TRACKER_LABEL_CHIP_LIMIT || f.labels.indexOf(l) >= 0);
      const chip = l => ({ label: l, count: count(l), on: f.labels.indexOf(l) >= 0 });
      const yourTurn = { count: yourTurnCount ?? stageTrackerVisible(items, { waitingOnYou: true }, c).length, on: f.waitingOnYou, kind: f.yourTurnKind };
      const starred = { count: stars ? rowsWith({ starred: true }).length : 0, on: f.starred };
      return { chips: shown.map(chip), all: all.map(chip), hidden: Math.max(0, all.length - shown.length), yourTurn, stages, starred, filter: f };
    }

    // Rows of the "all labels" dialog: `facets.all` narrowed by a
    // case-insensitive substring query; selected labels always stay listed
    // so they can be cleared. `all` rides along unfiltered — the dialog's
    // grouping reads it, so typing never moves a label to another group.
    function stageTrackerLabelDialogData(facets, query) {
      const q = String(query || '').trim().toLowerCase();
      const all = facets && Array.isArray(facets.all) ? facets.all : [];
      const rows = q ? all.filter(c => c.on || c.label.indexOf(q) >= 0) : all;
      const selected = all.filter(c => c.on).length + (facets && facets.yourTurn && facets.yourTurn.on ? 1 : 0) + (facets && facets.stages ? facets.stages.filter(c => c.on).length : 0);
      return { rows, total: all.length, selected, query: q, yourTurn: facets ? facets.yourTurn : null, stages: facets ? facets.stages : null, all };
    }
    // label facet model end

    // "showing X–Y of N (M filtered out)", the header's "N rows · M need
    // attention" and the sidebar pill — all from one call, so they cannot
    // disagree. The canonical count is ROWS (owner): allCount is the row
    // count of the default view (a filter narrows page.total, never
    // allCount), and the pill shows it. A covering PR is drawn on its
    // issue's row rather than its own, so rows can sit below the payload's
    // open items; `open` ({issues, prs}) lets the line footnote that gap
    // ("2 PRs shown on their issue's row") instead of printing two totals.
    // Because the sidebar Overview pill prints the same open set as
    // issues/PRs (33/13) while this pill prints rows (37), `breakdown`
    // spells out how the row count is made ("33 issues + 4 PRs on their
    // own row") in the header and the pill tooltip, so the two pills read
    // as different views of one population rather than a disagreement.
    // `tabRows` is how many rows the kind tab has before any other filter
    // (default: allCount); "filtered out" is measured against it.
    function stageTrackerCountsText(page, allCount, attention, open, attentionAll, folded, standing, tabRows) {
      const ofRows = tabRows ?? allCount;
      const filteredOut = Math.max(0, ofRows - page.total);
      const showing = page.total ? `showing ${page.from}–${page.to} of ${page.total}` : 'showing 0 of 0';
      const attnText = n => n ? n + ' need' + (n === 1 ? 's' : '') + ' attention' : 'nothing needs attention';
      const attn = attnText(attention);
      const attnAll = attnText(Number.isFinite(Number(attentionAll)) ? Number(attentionAll) : attention);
      const rowsWord = n => n === 1 ? 'row' : 'rows';
      const parts = stageTrackerRowBreakdown(allCount, open, folded, standing);
      const noteBits = [];
      if (parts.shared) noteBits.push(`${parts.shared} ${parts.shared === 1 ? 'PR' : 'PRs'} shown on ${parts.shared === 1 ? 'its' : 'their'} issue's row`);
      if (parts.folded) noteBits.push(`${parts.folded} review ${parts.folded === 1 ? 'note' : 'notes'} folded under ${parts.folded === 1 ? 'its' : 'their'} PR`);
      if (parts.standing) noteBits.push(`${parts.standing} bot ${parts.standing === 1 ? 'dashboard' : 'dashboards'} or advisory ${parts.standing === 1 ? 'report' : 'reports'} not listed`);
      const note = noteBits.join(' · ');
      const breakdown = parts.known ? `${parts.issues} ${parts.issues === 1 ? 'issue' : 'issues'} + ${parts.standalonePRs} ${parts.standalonePRs === 1 ? 'PR' : 'PRs'} on ${parts.standalonePRs === 1 ? 'its' : 'their'} own row` : '';
      return {
        showing: showing + (filteredOut ? ` (${filteredOut} filtered out)` : ''),
        header: `${page.total}${filteredOut ? ' of ' + ofRows : ''} ${rowsWord(page.total)}${breakdown && ofRows === allCount ? ` (${breakdown})` : ''} · ${attn}` + (note ? ` · ${note}` : ''),
        badge: allCount,
        badgeTitle: `${allCount} ${rowsWord(allCount)}` + (breakdown ? ` (${breakdown})` : '') + ` · ${attnAll}` + (note ? ` · ${note}` : ''),
        note,
        breakdown,
      };
    }

    // Pure: how the default view's row count decomposes against the open
    // item totals. Every open issue is a row except a review note folded
    // under its PR (`folded`, see stageTrackerVisible) and a standing meta
    // issue (`standing`); a PR is a row only when it is not drawn under a
    // listed issue, so standalonePRs = rows − (issues − folded − standing)
    // and shared = (issues − folded − standing + PRs) − rows. `known` is
    // false without totals. `issues` stays the open-issue total so the
    // breakdown still adds up to the Overview tile.
    function stageTrackerRowBreakdown(rowCount, open, folded, standing) {
      const rows = Math.max(0, Number(rowCount) || 0);
      if (!open || !Number.isFinite(Number(open.issues)) || !Number.isFinite(Number(open.prs))) return { known: false, rows, issues: 0, prs: 0, standalonePRs: 0, shared: 0, folded: 0, standing: 0 };
      const issues = Math.max(0, Number(open.issues)), prs = Math.max(0, Number(open.prs));
      const fold = Math.min(issues, Math.max(0, Number(folded) || 0));
      const meta = Math.min(issues - fold, Math.max(0, Number(standing) || 0));
      const standalonePRs = Math.min(prs, Math.max(0, rows - (issues - fold - meta)));
      return { known: true, rows, issues, prs, standalonePRs, shared: Math.max(0, issues - fold - meta + prs - rows), folded: fold, standing: meta };
    }

    // Pure: how many issues of the default view are folded review notes
    // rather than rows (stageTrackerVisible drops them; the count line
    // explains the difference).
    function stageTrackerFoldedCount(items, ctx) {
      const f = stageTrackerDefaultFilter();
      const shown = new Set(stageTrackerVisible(items, f, ctx).map(it => it.repo + '#' + it.number));
      return (items || []).filter(it => stageTrackerIsReviewNote(it) && stageTrackerMatches(it, f, ctx) && !shown.has(it.repo + '#' + it.number)).length;
    }

    // The tracker's open issue / PR counts: the payload's open_issues/open_prs
    // when present, else counted from the items. Items is the canonical
    // open-items set, so this equals the Overview tile's totals.
    function stageTrackerOpenCounts(d) {
      if (d && Number.isFinite(Number(d.open_issues)) && Number.isFinite(Number(d.open_prs))) return { issues: Number(d.open_issues), prs: Number(d.open_prs) };
      const items = Array.isArray(d?.items) ? d.items : [];
      return { issues: items.filter(it => it && it.kind !== 'pr').length, prs: items.filter(it => it && it.kind === 'pr').length };
    }

