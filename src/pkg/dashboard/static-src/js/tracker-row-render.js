    // Column name for a group header's distribution tooltip (as the column header draws it).
    function stageTrackerColName(idx, stages) {
      if (idx >= STAGE_TRACKER_PATH.length) return 'Merged';
      const n = STAGE_TRACKER_PATH[idx];
      const st = (stages || []).find(s => Number(s.number) === n) || {};
      return n === 0 ? 'Open' : (st.short || st.label || String(n));
    }
    // Rows grouped by repo: [{ repo, key, rows, count, attention, cols,
    // collapsed }], the primary repo first, then by row count (desc), then
    // by name. cols is the per-column row count (a covered issue rides its
    // furthest PR, as the strip draws it); needs-attention is counted over
    // the rows. opts: { primary, collapsed: { repo: true }, stages, membersOf };
    // membersOf(row) is the rows an entry stands for (a pull request group).
    function stageTrackerGroups(rows, opts) {
      opts = opts || {};
      const by = {};
      for (const it of rows || []) {
        const r = it.repo || '';
        if (!by[r]) by[r] = { repo: r, key: STAGE_TRACKER_GROUP_KEY_PREFIX + r, rows: [], count: 0, attention: 0, cols: Array.from({ length: STAGE_TRACKER_PATH.length + 1 }, () => 0), collapsed: !!(opts.collapsed && opts.collapsed[r]) };
        const g = by[r];
        g.rows.push(it);
        for (const m of opts.membersOf ? opts.membersOf(it) : [it]) {
          g.count++;
          if (stageTrackerNeedsAttention(m)) g.attention++;
          const anchor = stageTrackerSortKey(m, opts.stages || []).anchor;
          const col = anchor >= STAGE_TRACKER_TERMINAL ? STAGE_TRACKER_PATH.length : STAGE_TRACKER_PATH.indexOf(anchor);
          if (col >= 0) g.cols[col]++;
        }
      }
      const prim = g => stageTrackerIsPrimary(g.repo, opts.primary) ? 0 : 1;
      return Object.keys(by).map(r => by[r]).sort((a, b) => (prim(a) - prim(b)) || (b.count - a.count) || a.repo.localeCompare(b.repo));
    }
    // One page of grouped entries: { group } headers and { group, item }
    // rows. Headers do not count toward the page size; a page that opens
    // mid-group repeats that group's header; a collapsed group is its
    // header alone. total counts every row (so a collapsed group is not
    // reported as filtered out); from/to and the pages run over the rows
    // of expanded groups (shown).
    // weightOf(row), when given, is how many rows an entry stands for.
    function stageTrackerGroupPage(groups, f, weightOf) {
      f = stageTrackerNormalizeFilter(f);
      const flat = [];
      let total = 0;
      for (const g of groups || []) { total += g.count; flat.push({ group: g }); if (!g.collapsed) for (const it of g.rows) flat.push({ group: g, item: it }); }
      const entries = flat.filter(e => e.item);
      let at = weightOf ? stageTrackerUnitPages(entries.map(e => weightOf(e.item)), f.size) : entries.map((e, i) => ({ page: Math.floor(i / f.size) + 1, from: i + 1, to: i + 1 }));
      const shown = at.length ? at[at.length - 1].to : 0;
      const page = Math.min(f.page, at.length ? at[at.length - 1].page : 1);
      if (typeof hamPageHold === 'function') at = hamPageHold(at, entries.map(e => stageTrackerItemKey(e.item)), page);
      const pages = at.length ? at[at.length - 1].page : 1;
      const rows = [];
      let n = 0, lastHeader = null;
      for (const e of flat) {
        if (!e.item) {
          // A header sits on the page of the next row; past the last row, on
          // the last page.
          if ((n < at.length ? at[n].page : pages) === page) { rows.push(e); lastHeader = e.group; }
          continue;
        }
        if (at[n].page === page) {
          if (lastHeader !== e.group) { rows.push({ group: e.group }); lastHeader = e.group; }
          rows.push(e);
        }
        n++;
      }
      const here = at.filter(p => p.page === page);
      return { rows, page, pages, from: here.length ? here[0].from : 0, to: here.length ? here[here.length - 1].to : 0, total, shown, size: f.size };
    }
    // Group header row: caret toggle, repo chip, owner/repo, row count,
    // needs-attention count and a mini per-column distribution. Keyed
    // `group:owner/repo` by the render so the reconcile keeps it stable.
    // A repository whose bound workflow is stopped wears the stopped
    // notice where a resolving model wears its badge, so the group never
    // draws hive-default's columns over a stopped workflow in silence
    // (hivecommons/hive#28667).
    function stageTrackerGroupHeaderHtml(g, stages, ctx) {
      const groupWorkflow = typeof stageTrackerWorkflowOf === 'function' ? stageTrackerWorkflowOf(ctx, g.repo) : null;
      const stoppedWorkflow = !groupWorkflow && typeof stageTrackerWorkflowStoppedOf === 'function' ? stageTrackerWorkflowStoppedOf(ctx, g.repo) : null;
      const max = Math.max(1, ...g.cols);
      const dist = g.cols.map((c, i) => `<i class="ham-gd ham-gd-${c ? Math.max(1, Math.ceil(c / max * STAGE_TRACKER_GROUP_DIST_STEPS)) : 0}" title="${esc(stageTrackerColName(i, stages) + ': ' + c)}"></i>`).join('');
      const attn = g.attention ? `<span class="ham-group-attn">${g.attention} need${g.attention === 1 ? 's' : ''} attention</span>` : '';
      // The header always carries the chip, whatever the row setting.
      const chipCtx = { repoChips: Object.assign({}, (ctx && ctx.repoChips) || {}) };
      return `<div class="ham-group${g.collapsed ? ' ham-group-collapsed' : ''}" data-ham-repo="${esc(g.repo)}" role="row">
        <button type="button" class="ham-group-toggle" data-action="hamGroupToggle" data-arg0="${esc(g.repo)}" data-stop="1" aria-expanded="${g.collapsed ? 'false' : 'true'}" aria-label="${esc((g.collapsed ? 'Expand ' : 'Collapse ') + g.repo)}"><span class="ham-group-caret" aria-hidden="true">${g.collapsed ? '▸' : '▾'}</span></button>
        ${stageTrackerRepoChipHtml(g.repo, chipCtx)}<span class="ham-group-name">${esc(g.repo)}</span>${groupWorkflow ? stageTrackerWorkflowBadgeHtml(groupWorkflow) : (stoppedWorkflow && typeof stageTrackerWorkflowStoppedHtml === 'function' ? stageTrackerWorkflowStoppedHtml(stoppedWorkflow) : '')}
        <span class="ham-group-n">${g.count} ${g.count === 1 ? 'row' : 'rows'}</span>${attn}
        ${groupWorkflow ? '' : `<span class="ham-group-dist" role="img" aria-label="${esc(g.cols.map((c, i) => stageTrackerColName(i, stages) + ' ' + c).join(', '))}">${dist}</span>`}
      </div>${typeof stageTrackerGroupColumnsHtml === 'function' ? stageTrackerGroupColumnsHtml(g, groupWorkflow, stages, ctx) : ''}`;
    }

    // ---- left-edge row tabs (HAM) -------------------------------------
    // The row's left edge carries a notebook-page tab for two states, both
    // already in the payload: the operator's ★ (per-user, `ctx.starred`)
    // and an issue an end-user customer filed (`item.end_user_issue`, the
    // hive's own end-user classification that also sorts these rows
    // first). No new backend field: the tab reflects data the row already
    // has. A row can be both; there the priority tab is the base and the
    // starred state rides inside it (an amber stripe plus the ★ glyph).
    // Pure: which tab a row earns.
    function stageTrackerRowTabFlags(item, ctx) {
      const starred = typeof stageTrackerItemStarred === 'function' ? stageTrackerItemStarred(item, ctx && ctx.starred) : false;
      const priority = !!item && item.kind === 'issue' && item.end_user_issue === true;
      return { starred: starred, priority: priority };
    }
    // Pure: the row's tab classes ('' when it earns none). `ham-tabbed`
    // marks a row that draws the tab; the variants name the meaning.
    function stageTrackerRowTabClass(item, ctx) {
      const f = stageTrackerRowTabFlags(item, ctx);
      if (!f.starred && !f.priority) return '';
      return ' ham-tabbed' + (f.priority ? ' ham-tab-priority' : '') + (f.starred ? ' ham-tab-starred' : '');
    }
    // Pure: the tab itself — decoration only (absolutely positioned in the
    // channel the row always reserves, so it never changes the row's width
    // or reflows its content). Accessibility never depends on colour: the
    // glyph (★ / !) and the aria-label both name the meaning. The existing
    // star button keeps its own aria-pressed alongside this.
    function stageTrackerRowTabHtml(item, ctx) {
      const f = stageTrackerRowTabFlags(item, ctx);
      if (!f.starred && !f.priority) return '';
      const label = f.priority && f.starred ? 'End-user priority and starred'
        : f.priority ? 'End-user priority (filed by an end-user customer)'
          : 'Starred';
      return `<span class="ham-tab${f.priority ? ' ham-tab-priority' : ''}${f.starred ? ' ham-tab-starred' : ''}" role="img" aria-label="${esc(label)}" title="${esc(label)}"><span class="ham-tab-glyph" aria-hidden="true"></span></span>`;
    }

    // Row = title line (number, title, chips, since) + thin strip. Non-active
    // chevrons carry only a grey icon; the active one carries words.
    // Everything else is in the tooltip on the row's own #N link: the issue
    // ref on the left for an issue row, the ham-pr-ref in the PR column for a
    // PR row (the row container, kind/author icons, chips, the since cell and
    // a PR row's issue slot carry none).
    // An issue with no PR yet, or exactly one covering PR, is a single entry
    // (the PR's stage drives the strip and its "[icon] #N title" sits in the
    // PR column). With two or more covering PRs the issue strip stops at
    // Claimed and one sub-row per PR continues it. A PR drawn on its own
    // row owns the whole strip; its issue slot names the issue it closes or
    // the "no linked issue" placeholder, never the PR itself.
    function stageTrackerRowHtml(item, stages, ctx) {
      ctx = ctx || {};
      const nowMs = Number(ctx.nowMs) || Date.now();
      const isIssue = item.kind === 'issue';
      const title = item.title || '';
      // The item's own title is drawn on its own full-width line below the
      // metadata chips (owner, hivecommons/hive#23972): in the chip row a
      // crowded chip cluster squeezed it into a sliver, and break-anywhere
      // rules split words mid-word ("reques/ts", "reposi/tory").
      let titleLine = '', prRefs = [], shown = item, range = null, subs = '', subRows = null, prTargetKey = '', basePill = '';
      // Shared-PR group (stageTrackerSharedPRGroups in ctx.shared): the row
      // heads a group when secondaries are drawn right under it; it is a
      // child when it rides a PR drawn under a row of this list.
      let sharedCls = '', sharedUnder = 0, sharedGroup = null;
      if (isIssue && ctx.shared) {
        const key = stageTrackerItemKey(item);
        const kids = ctx.shared.children && ctx.shared.children[key];
        const folded = !!(ctx.shared.collapsed && ctx.shared.collapsed[key]);
        if (kids && kids.length) {
          sharedGroup = { key, count: kids.length, collapsed: folded };
          if (!folded) sharedCls += ' ham-shared-head';
        }
        const parentKey = ctx.shared.parentOf && ctx.shared.parentOf[key];
        if (parentKey) {
          sharedCls += ' ham-shared-child';
          const sib = ctx.shared.children[parentKey] || [];
          if (sib[sib.length - 1] === key) sharedCls += ' ham-shared-last';
          sharedUnder = Number(String(parentKey).split('#').pop()) || 0;
        }
      }
      if (isIssue) {
        const linked = stageTrackerLinkedSorted(item, stages);
        // The primary (first-sorted) PR's base; an issue with no PR shows none.
        if (linked.length) basePill = stageTrackerBasePillHtml(linked[0].base_ref, linked[0].number);
        // One covering PR drawn here, or every covering PR drawn under
        // another row (hivecommons/hive#17324): a single entry whose strip
        // the PR's stage drives. Only the PR drawn here takes the PR column;
        // a PR drawn elsewhere is named by the "under #M" chip in the lead
        // cell and the PR column stays empty.
        // Guarded: test harnesses lift this function by name without stageTrackerLinkedRiding.
        const riding = linked.length === 1 ? linked[0] : (!linked.length && typeof stageTrackerLinkedRiding === 'function' ? stageTrackerLinkedRiding(item, stages) : null);
        if (riding) {
          const lp = riding;
          if (linked.length === 1) {
            const pr = stageTrackerLinkedPRItem(item, lp);
            prTargetKey = stageTrackerItemKey(pr);
            const who = (lp.author_kind || 'hive') + (lp.author ? ' · @' + lp.author : '');
            const lineage = (lp.lineage && typeof stageTrackerLineageChipHtml === 'function' ? stageTrackerLineageChipHtml(lp, nowMs) : '') || (typeof stageTrackerAdoptedFromChipHtml === 'function' ? stageTrackerAdoptedFromChipHtml(lp, nowMs) : '');
            prRefs = [STAGE_TRACKER_LINKED_GLYPH + stageTrackerPRPillsHtml(stageTrackerPRRef(lp.number, lp.url, lp.author_kind || '', lp.author, lp.title, (lp.title ? lp.title + '\n' : '') + 'Author: ' + who + ' · ' + stageTrackerLinkedTip(item, lp.number, ctx)), typeof stageTrackerLinkedChipsHtml === 'function' ? stageTrackerLinkedChipsHtml(lp, lineage, sharedGroup && ctx.shared.prs && ctx.shared.prs[sharedGroup.key] && ctx.shared.prs[sharedGroup.key][Number(lp.number)] ? sharedGroup : null) : (lineage || null))];
          }
          const fin = lp.finisher ? lp : item;
          shown = Object.assign({}, item, { via_pr: true, stage: stageTrackerLeadStage(lp), stage_since: lp.stage_since || item.stage_since, modifiers: lp.modifiers || item.modifiers, deferred_modifiers: lp.deferred_modifiers || item.deferred_modifiers || [], caption: lp.caption || item.caption, reason: lp.reason || item.reason, preparation: lp.preparation || null,
            ci_activity: lp.ci_activity || null, review_activity: lp.review_activity || null, code_activity: lp.code_activity || null, display_column: lp.display_column || 0,
            terminal_merge: !!lp.terminal_merge, merged_by: lp.merged_by || '',
            human_approver: lp.human_approver || '', manual_merge: !!lp.manual_merge, human_merge_reason: lp.human_merge_reason || '', human_merge_reason_text: lp.human_merge_reason_text || '', sentinel_alert: !!lp.sentinel_alert, sentinel_reason: lp.sentinel_reason || '', sentinel_details: lp.sentinel_details || [], sentinel_notice: !!lp.sentinel_notice, head: lp.head || '', decision_needed: lp.decision_needed || null, unauthorized_step: lp.unauthorized_step || '', hold: lp.hold || null, adoption: lp.adoption || null, stage_actor: lp.stage_actor || item.stage_actor || null, claimant: lp.claimant || null, presence: lp.presence || null, rework: lp.rework || null, push: lp.push || null, merge_gate: lp.merge_gate || null, merge_train: lp.merge_train || null, left_train: lp.left_train || null, overlap: lp.overlap || null, head_overlap: lp.head_overlap || null, decided: lp.decided || item.decided || null, human_gate: lp.human_gate || null, merge_blocker: lp.merge_blocker || null, mid_flight: lp.mid_flight || null,
            finisher: fin.finisher || '', finisher_verb: fin.finisher_verb || '', finisher_reason: fin.finisher_reason || '' });
        } else if (linked.length) {
          // Several covering PRs: the issue strip ends at Claimed, all passed
          // and nothing lit; one sub-row per PR carries the live chevron.
          range = { to: 20 };
          if (stageTrackerAnchor(item.stage, stages, item.kind) <= 20) shown = Object.assign({}, item, { stage: 40 });
          subs = typeof stageTrackerPreparationSubRows === 'function' ? stageTrackerPreparationSubRows(linked, item, stages, nowMs, ctx) : linked.map(lp => stageTrackerSubRowHtml(lp, item, stages, nowMs, ctx)).join('');
          subRows = linked;
        }
      }
      // Invariant (owner): the issue slot on the left never holds a PR. A
      // PR whose issue is listed is nested under it; a PR seen on its own
      // (no issue, or the Pull requests view) puts the issue it closes — or
      // a muted "no linked issue" placeholder — on the left and names
      // itself in the PR column, exactly where a covering PR sits on an
      // issue row. That holds when the issue is already closed too
      // (closed_issue set, hivecommons/hive#14655): the issue still leads,
      // struck through with a `closed` chip — `closed by #N` when the
      // server knows the merged PR that closed it, so a duplicate fix reads
      // as one (hivecommons/hive#15232) — and the PR stays in the PR column
      // rather than taking the issue slot. A not-planned close adds a chip
      // saying the PR may be moot.
      // The repo chip (when on) leads the row, before the issue slot's #N;
      // the PR's base pill follows it as a quieter sibling.
      if (!isIssue) basePill = stageTrackerBasePillHtml(item.base_ref, item.number);
      const chip = (ctx.repoChips ? stageTrackerRepoChipHtml(item.repo, ctx) : '') + basePill;
      let leadHtml;
      if (isIssue) {
        leadHtml = `<div class="ham-head-main">
            ${typeof stageTrackerIssueLeadIcon === 'function' ? stageTrackerIssueLeadIcon(item) : stageTrackerIcon('issue', 'ham-kind-ico')}${chip}
            <a class="ham-ref" href="${esc(item.url || '#')}" target="_blank" rel="noopener" title="${esc(stageTrackerTooltip(shown, nowMs))}" aria-label="#${Number(item.number) || 0} (opens GitHub in a new tab)">#${Number(item.number) || 0}</a>
            ${typeof stageTrackerCreditHtml === 'function' ? stageTrackerCreditHtml(item.credits) : ''}
            ${typeof stageTrackerPipelineNoteHtml === 'function' ? stageTrackerPipelineNoteHtml(item.pipeline) : ''}
            ${item.claim_reference ? `<span class="ham-badge ham-issue-refs-chip" title="${esc(STAGE_TRACKER_SOFT_LINK_TIP)}">refs</span>` : ''}
            ${typeof stageTrackerLinkedElsewhereHtml === 'function' ? stageTrackerLinkedElsewhereHtml(item) : ''}
            ${item.umbrella ? `<span class="ham-badge" title="${esc('Umbrella (' + String(item.umbrella) + '): the owner and the hive coordinate it; it is not offered to contributors and can still be closed')}">Umbrella · owner${item.children && item.children.total ? ' ' + Number(item.children.completed) + '/' + Number(item.children.total) : ''}</span>` : item.is_tracker ? `<span class="ham-badge">tracker${item.children && item.children.total ? ' ' + Number(item.children.completed) + '/' + Number(item.children.total) : ''}</span>` : ''}
            ${item.owner_only ? `<span class="ham-badge" title="${esc('Owner only (' + String(item.owner_only) + '): waits on a person; it is not offered to contributors')}">Owner only</span>` : ''}
          </div>`;
        titleLine = stageTrackerTitleHtml(title);
      } else {
        const li = stageTrackerPRIssueSlot(item);
        // The PR's own title moves to the row's full-width title line; the
        // PR cell keeps its identity (#N, author, lineage, credit) and the
        // full text stays in the link's title= tooltip.
        titleLine = title ? stageTrackerTitleHtml(title) : '';
        prRefs = [stageTrackerPRRef(item.number, item.url, item.author_kind || '', item.author, title, (title ? title + ' · ' : '') + stageTrackerTooltip(shown, nowMs), false) + (item.lineage && typeof stageTrackerLineageChipHtml === 'function' ? ' ' + stageTrackerLineageChipHtml(item, nowMs) : '') + (typeof stageTrackerCreditHtml === 'function' && item.credits && item.credits.length ? ' ' + stageTrackerCreditHtml(item.credits) : '') + (typeof stageTrackerPipelineNoteHtml === 'function' ? ' ' + stageTrackerPipelineNoteHtml(item.pipeline) : '')];
        leadHtml = li.number
          // The linked issue's slot keeps the plain glyph: `item` here is the
          // PR, so its claimant and author are the PR's, not the issue's, and
          // linked_issues carries no holder of its own. A face from `item`
          // would attribute the issue to the PR's holder.
          ? `<div class="ham-head-main${li.closed ? ' ham-issue-closed' : ''}">
            ${stageTrackerIcon('issue', 'ham-kind-ico')}${chip}
            <a class="ham-ref" href="${esc(li.url || '#')}" target="_blank" rel="noopener" aria-label="#${li.number} (opens GitHub in a new tab)">#${li.number}</a>
            ${li.title ? stageTrackerTitleHtml(li.title) : `<span class="ham-title ham-no-issue-t">${esc(li.placeholder)}</span>`}${li.soft ? ` <span class="ham-badge ham-issue-refs-chip" title="${esc(STAGE_TRACKER_SOFT_LINK_TIP)}">refs</span>` : ''}${li.closed ? ' ' + stageTrackerClosedChipHtml(item, li) : ''}
          </div>`
          : `<div class="ham-head-main ham-no-issue">
            ${stageTrackerIcon('issue', 'ham-kind-ico')}${chip}
            <span class="ham-title ham-no-issue-t">${esc(li.text)}</span>
          </div>`;
        if (typeof stageTrackerLinkedIssueToolsHtml === 'function') leadHtml += stageTrackerLinkedIssueToolsHtml(item);
      }
      // The first thing of every row's head. Sub-rows carry their own icon, so
      // an issue drawn over several does not list them again.
      if (typeof stageTrackerProvenanceIconHtml === 'function') leadHtml = stageTrackerProvenanceIconHtml(item, !!subRows) + leadHtml;
      const prs = typeof stageTrackerRowPRKeys === 'function' ? stageTrackerRowPRKeys(item) : '';
      const trainKey = typeof stageTrackerTrainKey === 'function' ? stageTrackerTrainKey(item) : '';
      if (typeof stageTrackerPreparationMark === 'function') stageTrackerPreparationMark(shown);
      // One note line per row: the human line takes the stage note (folded
      // or dropped), so the event slot below the caption renders nothing.
      const rowKey = stageTrackerItemKey(item);
      // A repository bound to a workflow model draws the model's columns
      // (tracker-workflows.js); null keeps the built-in strip byte for byte.
      const rowWorkflow = typeof stageTrackerWorkflowOf === 'function' ? stageTrackerWorkflowOf(ctx, item.repo) : null;
      const humanNote = typeof stageTrackerHumanContextHtml === 'function' ? stageTrackerHumanContextHtml(item, stages, nowMs, subRows, ctx, rowKey) : '';
      const noteCtx = humanNote && typeof stageTrackerNoteTakenCtx === 'function' ? stageTrackerNoteTakenCtx(ctx, rowKey) : ctx;
      // One human-gate pill per gated row (hivecommons/hive#17470): it
      // absorbs the sentinel / hold / needs-human chips and the lead verbs;
      // a secondary row of a shared PR gets only the chip that links to its
      // primary. Guarded: the harnesses load helpers by name.
      const gate = typeof stageTrackerHumanGateHtml === 'function' ? stageTrackerHumanGateHtml(item, shown, nowMs, subRows, { sharedUnder }) : '';
      // The desktop row's tail (the human note, current-stage caption, event,
      // execution/review notes, notes panel and nested PR sub-rows) is shared
      // with the phone row, so a phone render keeps every panel the strip
      // layout has. The phone row itself is built by tracker-row-phone.js.
      const rowTail = (typeof stageTrackerRowResultHtml === 'function' ? stageTrackerRowResultHtml(item, nowMs) : '')
        + (typeof stageTrackerForgeWarningsHtml === 'function' ? stageTrackerForgeWarningsHtml(item) : '')
        + humanNote
        + (typeof stageTrackerCurrentStageHtml === 'function' ? stageTrackerCurrentStageHtml(shown, stages, range, nowMs) : '')
        + (typeof stageTrackerPreparationCommentHtml === 'function' ? stageTrackerPreparationCommentHtml(shown, noteCtx, rowKey) : typeof stageTrackerEventHtml === 'function' ? stageTrackerEventHtml(rowKey, noteCtx) : '')
        + (typeof stageTrackerExecutionHtml === 'function' ? stageTrackerExecutionHtml(shown) : '')
        + (typeof stageTrackerReviewNotesHtml === 'function' ? stageTrackerReviewNotesHtml(item, ctx) : '')
        + (typeof stageTrackerNotesPanelHtml === 'function' ? stageTrackerNotesPanelHtml(item, hamNotesCtx(item)) : '')
        + subs;
      const trainClass = typeof stageTrackerTrainRowClass === 'function' ? stageTrackerTrainRowClass(item, ctx.prevRow || null, ctx.nextRow || null, ctx.trainIndex && trainKey ? ctx.trainIndex[trainKey] : undefined) : '';
      // Preparation fronts keep their rail and connector classes; the phone
      // row carries them on extraClass and its panels on extra.tail, so the
      // compact header, title, meta and verbs are the same as an ordinary
      // row's (the rail geometry itself is a desktop contract).
      const prepClass = typeof stageTrackerPreparationRowClass === 'function' ? stageTrackerPreparationRowClass(item, stages, ctx) : '';
      // Every row kind, train/connector rows included, draws the phone form
      // in the phone tier: the preparation classes ride extraClass and its
      // panels ride extra.tail, so the compact header, title, meta and verbs
      // are the same as an ordinary row's. Desktop never reaches this branch.
      if (typeof stageTrackerPhoneRowHtml === 'function' && stageTrackerPhoneLayout()) {
        return stageTrackerPhoneRowHtml(item, shown, stages, nowMs, ctx, {
          extraClass: trainClass + prepClass + sharedCls,
          prs, trainKey, sharedUnder, subRows, tail: rowTail,
          actionsHtml: typeof stageTrackerLeadButtonHtml === 'function' ? stageTrackerLeadButtonHtml(item, nowMs, subRows) : ''
        });
      }
      return `<div class="ham-row${typeof stageTrackerCueClasses === 'function' ? stageTrackerCueClasses(shown, ctx) : ''}${trainClass}${prepClass}${sharedCls}${typeof stageTrackerRowTabClass === 'function' ? stageTrackerRowTabClass(item, ctx) : ''}" tabindex="0" data-ham-kind="${esc(item.kind)}" data-ham-repo="${esc(item.repo || '')}" data-ham-stage="${Number(item.stage) || 0}"${prs ? ` data-ham-prs="${esc(prs)}"` : ''}${sharedUnder ? ` data-ham-shared-under="${sharedUnder}"` : ''}${trainKey ? ` data-ham-train="${esc(trainKey)}"` : ''}>
        ${typeof stageTrackerRowTabHtml === 'function' ? stageTrackerRowTabHtml(item, ctx) : ''}
        ${stageTrackerRowToolsHtml(item)}
        <div class="ham-row-head">
          ${stageTrackerHeadColsHtml(prRefs, leadHtml, stageTrackerActedBadgeHtml(item, nowMs) + (typeof stageTrackerProducerBadgeHtml === 'function' ? stageTrackerProducerBadgeHtml(item) : '') + (typeof stageTrackerWorkflowGapHtml === 'function' ? stageTrackerWorkflowGapHtml(item, ctx.workflows) : '') + stageTrackerChipsHtml(shown, { gate: !!gate }) + (gate || (typeof stageTrackerLeadButtonHtml === 'function' ? stageTrackerLeadButtonHtml(item, nowMs, subRows) : '')) + (!gate && !shown.merge_blocker && typeof stageTrackerGateWaitingHtml === 'function' ? stageTrackerGateWaitingHtml(shown) : '') + (typeof stageTrackerNotesButtonHtml === 'function' ? stageTrackerNotesButtonHtml(item, hamNotesCtx(item)) : ''), prTargetKey, titleLine)}
        </div>
        <div class="ham-strip-row">
          ${typeof stageTrackerPreparationNodeHtml === 'function' ? stageTrackerPreparationNodeHtml(item, stages, ctx) : ''}
          <ol class="ham-strip" aria-label="Pipeline progress"${stageTrackerMoveAttrs(stageTrackerItemKey(item), ctx)}>${rowWorkflow ? stageTrackerWorkflowStripItems(shown, rowWorkflow, stages) : stageTrackerStripItems(shown, stages, range, nowMs, sharedUnder ? Object.assign({}, ctx, { gateElsewhere: true }) : ctx)}</ol>
          ${typeof stageTrackerTrainStateChipHtml === 'function' ? stageTrackerTrainStateChipHtml(item) : ''}
          ${stageTrackerSinceHtml(shown, nowMs)}${typeof stageTrackerPillHtml === 'function' ? stageTrackerPillHtml(shown, stages, range, nowMs, ctx) : ''}
        </div>${rowTail}
      </div>`;
    }

    /* ---- tracker-cues (JS): working / waiting / event line ----------------
       See the CSS block of the same name. Pure helpers, run under node by
       stage_tracker_cues_test.go. */
    // Pure: which open items a hive agent is on right now, from the status
    // payload the dashboard already polls: busy agents whose lastAction is
    // in their current round. Keyed owner/repo#number (lower-case); an
    // action names the item but not its kind, so rows match by number.
    const STAGE_TRACKER_WORK_WORDS = {
      agent_pr_created: 'opened a pull request', agent_issue_created: 'opened an issue', agent_comment_created: 'commented', agent_issue_claimed: 'claimed it',
      agent_label_applied: 'changed labels', agent_review_requested: 'asked for review', agent_issue_closed: 'closed it', pr_closed: 'closed it', agent_pr_reviewed: 'reviewed it', pr_merged: 'merged it',
    };
