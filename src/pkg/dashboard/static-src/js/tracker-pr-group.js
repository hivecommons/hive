    /* ---- Pull request groups (Simple view) --------------------------------
       Issues fixed by one pull request are drawn under one line for that pull
       request, the way a merge train draws its members: the line carries the
       one chevron strip, the age and the pull request's buttons, and each
       issue is a short line under it. A pull request with one issue, and an
       issue with none, keep their ordinary row.

       What counts as a row does not change: the issues are the rows, and the
       line over them is a heading, like the merge train's. So the chips, the
       "showing X-Y of Z" line, the pager and the badge all count issues, and a
       pull request with ten of them counts ten. Only a pull request that is a
       row of the list in its own right (its first issue is not on the board)
       counts itself too; the heading is then that row.

       While the list is sorted and paged, a group is one entry: its lead issue
       stands in for all of them (stageTrackerPRGroupFold), so nothing can
       split it. */
    // stageTrackerPRGroupMin in stage_tracker_consistency.go is the same number.
    const STAGE_TRACKER_PR_GROUP_MIN = 2;

    // Pure: row key → its group, for the issues on the board that one pull
    // request fixes and for that pull request itself. Read from the whole
    // payload, so a filter changes which issues are drawn, never the group.
    function stageTrackerPRGroups(items) {
      const byPR = new Map(), of = new Map();
      stageTrackerRowSet(items, 'all').forEach(({ item }) => {
        const number = item.kind === 'issue' ? Number(item.simple && item.simple.pr) || 0 : 0;
        if (!number) return;
        const key = stageTrackerItemKey({ repo: item.repo, kind: 'pr', number });
        if (!byPR.has(key)) byPR.set(key, { key, number, issues: [] });
        byPR.get(key).issues.push(stageTrackerItemKey(item));
      });
      byPR.forEach(g => {
        if (g.issues.length < STAGE_TRACKER_PR_GROUP_MIN) return;
        of.set(g.key, g);
        g.issues.forEach(k => of.set(k, g));
      });
      return of;
    }
    // Pure: { rows, units }: the sorted rows with each group folded into its
    // lead issue, where the group's first row stood, and lead key →
    // { group, issues, pr }, the rows it stands for. The lead is the issue the
    // pull request is drawn under when it is shown, so a merge train finds the
    // pull request on it.
    function stageTrackerPRGroupFold(rows, groups) {
      const shown = new Map();
      (rows || []).forEach(it => {
        const group = groups.get(stageTrackerItemKey(it));
        if (!group) return;
        if (!shown.has(group)) shown.set(group, { group, issues: [], pr: null });
        if (it.kind === 'pr') shown.get(group).pr = it; else shown.get(group).issues.push(it);
      });
      const out = [], units = new Map(), done = new Set();
      (rows || []).forEach(it => {
        const group = groups.get(stageTrackerItemKey(it));
        const unit = group && shown.get(group);
        // The pull request alone, no issue of it shown: its ordinary row.
        if (!unit || !unit.issues.length) { out.push(it); return; }
        if (done.has(group)) return;
        done.add(group);
        const drawnHere = x => (Array.isArray(x.linked_prs) ? x.linked_prs : []).some(lp => lp && Number(lp.number) === group.number && (!Number(lp.drawn_under) || Number(lp.drawn_under) === Number(x.number)));
        const lead = unit.issues.find(drawnHere) || unit.issues[0];
        units.set(stageTrackerItemKey(lead), unit);
        out.push(lead);
      });
      return { rows: out, units };
    }
    // Pure: the rows one entry of a folded list stands for.
    function stageTrackerPRGroupMembers(item, units) {
      const unit = units && item ? units.get(stageTrackerItemKey(item)) : null;
      return unit ? (unit.pr ? [unit.pr] : []).concat(unit.issues) : [item];
    }
    // Pure: stageTrackerStarredFirst over a folded list. The stars are read on
    // the rows each entry stands for, and an entry goes where its first row does.
    function stageTrackerPRGroupStarredFirst(entries, units, data, kind, stages, stars) {
      const rows = stageTrackerStarredFirst(entries.flatMap(it => stageTrackerPRGroupMembers(it, units)), data, kind, stages, stars);
      const at = new Map(rows.map((it, i) => [stageTrackerItemKey(it), i]));
      const place = it => Math.min(...stageTrackerPRGroupMembers(it, units).map(m => at.get(stageTrackerItemKey(m))));
      return entries.slice().sort((a, b) => place(a) - place(b));
    }

    // ---- paging ----
    // Pure: each entry's place, { page, from, to } in rows from 1. A page is
    // filled to `size` rows; an entry that does not fit opens the next page,
    // and one larger than a page has a page to itself.
    function stageTrackerUnitPages(weights, size) {
      let page = 1, used = 0, n = 0;
      return weights.map(w => {
        if (used && used + w > size) { page++; used = 0; }
        used += w;
        n += w;
        return { page, from: n - w + 1, to: n };
      });
    }
    // Pure: stageTrackerPage over entries that stand for weightOf(entry) rows.
    function stageTrackerUnitPage(rows, f, weightOf) {
      let at = stageTrackerUnitPages(rows.map(weightOf), f.size);
      const page = Math.min(f.page, at.length ? at[at.length - 1].page : 1);
      if (typeof hamPageHold === 'function') at = hamPageHold(at, rows.map(stageTrackerItemKey), page);
      const last = at[at.length - 1];
      const pages = last ? last.page : 1;
      const here = at.filter(p => p.page === page);
      return { rows: rows.filter((r, i) => at[i].page === page), page, pages, from: here.length ? here[0].from : 0, to: here.length ? here[here.length - 1].to : 0, total: last ? last.to : 0, size: f.size };
    }

    // ---- drawing ----
    // Pure: { subject, state } of the group's line: the pull request and its
    // own resolved state. A payload that lists it only on its issues gives the
    // state of the first issue that adds nothing of its own, and only its stage
    // when each of them does: what an issue asks for itself stays on its line.
    function stageTrackerPRGroupLead(unit, items) {
      const subject = unit.pr || stageTrackerSimpleSubject(unit.issues[0], items);
      if (subject.kind === 'pr' && subject.simple) return { subject, state: subject.simple };
      const rider = unit.issues.find(it => !stageTrackerSimpleState(it).own);
      return { subject, state: rider ? stageTrackerSimpleState(rider) : { stage: stageTrackerSimpleState(unit.issues[0]).stage, needs_decision: false } };
    }
    // The line's gutter: selection and menu act on the pull request. The star
    // is a sign that an issue below is starred; starring is done on the issue. A
    // pull request that is starred itself keeps its button, to take that off.
    function stageTrackerPRGroupToolsHtml(subject, starred, own) {
      if (own) return stageTrackerRowToolsHtml(subject);
      const tools = stageTrackerRowToolsHtml(subject).replace(/<button type="button" class="ham-star".*?<\/button>/, '');
      return starred ? tools.replace('<span class="ham-row-tools">', '<span class="ham-row-tools"><span class="ham-star ham-star-sign" role="img" aria-label="An issue in this group is starred" title="An issue in this group is starred">★</span>') : tools;
    }
    // One issue: star, chips, number, title. It says something of its own only
    // when the server marks the decision or the marker as the issue's.
    function stageTrackerPRGroupIssueHtml(item, subject, ctx) {
      const state = stageTrackerSimpleState(item);
      const number = Number(item.number) || 0;
      const chips = (ctx.repoChips ? stageTrackerRepoChipHtml(item.repo, ctx) : '') + stageTrackerBasePillHtml(subject.base_ref, subject.number);
      const refs = item.claim_reference ? `<span class="ham-badge ham-issue-refs-chip" title="${esc(STAGE_TRACKER_SOFT_LINK_TIP)}">refs</span>` : '';
      const marks = (state.own ? stageTrackerSimpleMarkerHtml(item, state) : '') + stageTrackerNotesButtonHtml(item, hamNotesCtx(item));
      return `<li class="ham-sub ham-pr-group-issue" tabindex="-1" data-ham-sub-key="${esc(stageTrackerItemKey(item))}"${state.own ? ' data-ham-own="1"' : ''}>
          ${stageTrackerRowToolsHtml(item)}
          <div class="ham-row-head">${typeof stageTrackerProvenanceIconHtml === 'function' ? stageTrackerProvenanceIconHtml(item, true) : ''}${stageTrackerIssueLeadIcon(item)}${chips}<a class="ham-ref" href="${esc(item.url || '#')}" target="_blank" rel="noopener" aria-label="#${number} (opens GitHub in a new tab)">#${number}</a>${refs}${stageTrackerTitleHtml(item.title || '')}${stageTrackerSimpleOtherPRs(item, subject).join('')}<span class="ham-pr-group-marks">${marks}</span></div>
          ${state.own ? stageTrackerSimpleWhyHtml(item, state) : ''}
          ${stageTrackerNotesPanelHtml(item, hamNotesCtx(item))}
        </li>`;
    }
    // One node: the pull request's line, its strip, and the list of issues.
    // Its key is the pull request's, so a decision on it animates this strip.
    function stageTrackerPRGroupRowHtml(unit, lead, stages, ctx) {
      ctx = ctx || {};
      const nowMs = Number(ctx.nowMs) || Date.now();
      const { subject, state } = stageTrackerPRGroupLead(unit, ctx.items);
      const number = unit.group.number, all = unit.group.issues.length, here = unit.issues.length;
      const open = _stageTrackerSimpleExpanded.has(unit.group.key);
      const says = `fixes ${all} issues${here < all ? ' · showing ' + here : ''}`;
      const link = stageTrackerPRRef(number, subject.url, subject.author_kind || '', subject.author, subject.title, subject.title || '', false);
      const notes = stageTrackerNotesButtonHtml(subject, hamNotesCtx(subject));
      const starred = unit.issues.some(it => stageTrackerItemStarred(it, ctx.starred));
      return `<div class="ham-row ham-simple ham-pr-group${ctx.simpleTrain || ''}" role="group" aria-label="${esc('Pull request #' + number + ' ' + says)}" tabindex="0" data-ham-kind="pr" data-ham-repo="${esc(subject.repo || '')}" data-ham-stage="${Number(subject.stage) || 0}" data-ham-prs="${esc(stageTrackerPRKey(subject.repo, number))}">
        ${stageTrackerPRGroupToolsHtml(subject, starred, stageTrackerItemStarred(subject, ctx.starred))}
        <div class="ham-row-head ham-train-head">${typeof stageTrackerProvenanceIconHtml === 'function' ? stageTrackerProvenanceIconHtml(subject) : ''}<span class="ham-train-chip">Pull request ${link} · ${esc(says)}</span>${stageTrackerTitleHtml(subject.title || '')}<span class="ham-pr-group-marks">${stageTrackerSimpleMarkerHtml(subject, state)}${notes}</span></div>
        ${stageTrackerSimpleWhyHtml(subject, state)}
        ${stageTrackerSimpleStripRowHtml(subject, subject, state, stageTrackerSimpleTrain(lead, stages), unit.group.key, open, nowMs)}
        <ul class="ham-pr-group-list" role="list" aria-label="${esc((here < all ? here + ' of ' + all : all) + ' issues fixed by pull request #' + number)}">${unit.issues.map(it => stageTrackerPRGroupIssueHtml(it, subject, ctx)).join('')}</ul>
        ${open ? stageTrackerSimpleDetailHtml(subject, subject, state, stages, ctx, nowMs) : stageTrackerNotesPanelHtml(subject, hamNotesCtx(subject))}
      </div>`;
    }
    // The keyed row: subs are the row keys drawn inside it.
    function stageTrackerPRGroupRow(unit, lead, stages, ctx) {
      return { key: unit.group.key, subs: unit.issues.map(stageTrackerItemKey), html: stageTrackerPRGroupRowHtml(unit, lead, stages, ctx) };
    }
