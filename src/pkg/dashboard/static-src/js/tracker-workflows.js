    /* ---- Workflow-model columns (hivecommons/hive#17620, RFC phase 2) -----
       GET /api/stage-tracker carries `workflows` only when at least one
       repository is bound to a model other than hive-default. For such a
       repository the group header names the model and draws the model's own
       column header, and each row's strip is one chevron per model column,
       placed by the stage/NNN number the row wears. Everything else on the
       row (lead cell, chips, human gate, notes) is unchanged. Hives with no
       binding never reach this code: stageTrackerWorkflowOf returns null and
       the built-in strip renders exactly as before. Pure helpers so the node
       harness (stage_tracker_workflows_ui_test.go) can run them. */
    const STAGE_TRACKER_WORKFLOW_UNCOVERED_WORD = 'Not covered';

    // The model block for repo, or null when the repo follows hive-default
    // (unbound, bound to a model that draws the same as it, such as an
    // unedited copy, or bound to a model the server reported as unusable —
    // the row then falls back to the built-in strip).
    function stageTrackerWorkflowOf(ctx, repo) {
      const w = ctx && ctx.workflows;
      if (!w || !w.repos) return null;
      const wf = w.repos[String(repo || '')];
      if (!wf || wf.error || !Array.isArray(wf.columns) || !wf.columns.length) return null;
      // The default's columns, replies and hand-offs are the built-in strip,
      // whatever the model is called.
      const drawn = m => JSON.stringify([m.columns, m.replies, m.dispatch]);
      if (w.default && drawn(wf) === drawn(w.default)) return null;
      return wf;
    }

    // Pure: the stopped-workflow block for repo, or null — the binding
    // names a model the server could not resolve or compile, and the
    // payload carries why (`workflows.repos[repo].error`,
    // hivecommons/hive#28667). The rows still fall back to hive-default's
    // strip (what the engine does too), but the row group says the
    // workflow is stopped instead of drawing hive-default silently.
    function stageTrackerWorkflowStoppedOf(ctx, repo) {
      const w = ctx && ctx.workflows;
      if (!w || !w.repos) return null;
      const wf = w.repos[String(repo || '')];
      return wf && wf.error ? wf : null;
    }

    // Pure: the stopped notice a bound repository's row group wears — the
    // workflow's key inline, the server's reason on hover, and what the
    // rows do meanwhile. '' for a repository whose workflow resolves.
    function stageTrackerWorkflowStoppedHtml(w) {
      if (!w) return '';
      const key = `${w.name}@${w.version}`;
      return `<span class="ham-wf-badge ham-wf-stopped" title="${esc('The ' + key + ' workflow this repository is bound to is stopped: ' + w.error + '. Its rows follow hive-default until the model is saved again or the binding is changed.')}">workflow stopped: ${esc(key)}</span>`;
    }

    // Index of the column holding stage number `stage`; 0 for an unstaged
    // item (the first column is the model's entry), the terminal column for
    // a terminal stage, -1 when no column anchors the number (the model
    // does not cover it: the engine abstained with "workflow: not covered").
    function stageTrackerWorkflowColumnIndex(wf, stage) {
      const n = Number(stage) || 0;
      const cols = wf.columns;
      if (n === 0) return 0;
      if (n >= (typeof STAGE_TRACKER_TERMINAL === 'number' ? STAGE_TRACKER_TERMINAL : 110)) {
        const t = cols.findIndex(c => c.terminal);
        return t >= 0 ? t : cols.length - 1;
      }
      return cols.findIndex(c => Array.isArray(c.numbers) && c.numbers.indexOf(n) >= 0);
    }

    // Pure: the reply verbs the bound model declares for the item's
    // current state (RFC phase 4, `workflows.repos[repo].replies` keyed by
    // stage number), in the model's order; [] for an unbound repository, a
    // state without replies, or an issue drawn through its covering PR
    // (whose gate settles on the row that leads it). Pull-request rows are
    // offered the verbs too (hivecommons/hive#28667): the model's state is
    // wherever the item sits, a PR at review included.
    function stageTrackerWorkflowReplies(item, workflows) {
      if (!item || item.via_pr) return [];
      const wf = stageTrackerWorkflowOf({ workflows }, item.repo);
      if (!wf || !wf.replies) return [];
      const list = wf.replies[String(Number(item.stage) || 0)];
      return Array.isArray(list) ? list.map(v => String(v || '').trim()).filter(Boolean) : [];
    }

    // Pure: the agent profile the bound model hands the item's current
    // state to (`workflows.repos[repo].dispatch` keyed by stage number,
    // cncf/techdocs#395), or null: an unbound repository, a PR row drawn
    // under its issue, a state the model keeps for people, or a state that
    // does not apply to the row's kind.
    function stageTrackerWorkflowDispatchOf(item, workflows) {
      if (!item || item.via_pr) return null;
      const wf = stageTrackerWorkflowOf({ workflows }, item.repo);
      if (!wf || !wf.dispatch) return null;
      const t = wf.dispatch[String(Number(item.stage) || 0)];
      if (!t || !t.profile) return null;
      const kind = item.kind === 'pr' ? 'pr' : 'issue';
      if (Array.isArray(t.kinds) && t.kinds.length && t.kinds.indexOf(kind) < 0) return null;
      return { profile: String(t.profile), state: String(t.state || ''), reply: String(t.reply || ''), agent: String(t.agent || ''), problem: String(t.problem || '') };
    }

    // Pure: the row's short reason when its hand-off cannot happen or did
    // not start. No hive agent fills the profile its state is handed to
    // (hivecommons/hive#18690), or the agent it was handed to declined or
    // did not act (`workflows.repos[repo].handoffs` keyed by item number,
    // hivecommons/hive#18749). No other lane is offered the item either
    // way, so the row says so instead of looking claimed and idle. null
    // when an agent fills the profile and the hand-off is under way.
    function stageTrackerWorkflowGapOf(item, workflows) {
      const t = stageTrackerWorkflowDispatchOf(item, workflows);
      if (!t) return null;
      if (t.problem) return { profile: t.profile, word: 'no agent for ' + t.profile, tip: 'Not handed off: ' + t.problem + '. Pick an agent for it on the repository\'s workflow row in Settings → Repos.' };
      const wf = stageTrackerWorkflowOf({ workflows }, item.repo);
      const h = wf && wf.handoffs ? wf.handoffs[String(Number(item.number) || 0)] : null;
      if (!h || String(h.profile || '') !== t.profile || (h.state && String(h.state) !== t.state)) return null;
      const next = h.retrying
        ? 'The hive hands it to another agent that may do the work, if there is one.'
        : 'It waits for an owner: use Send to ' + t.profile + ' in this row\'s ⋯ menu.';
      return { profile: t.profile, word: 'not started: ' + t.profile, tip: 'Hand-off not started: ' + String(h.reason || (String(h.agent || 'the agent') + ' did not act')) + '. ' + next };
    }
    function stageTrackerWorkflowGapHtml(item, workflows) {
      const g = stageTrackerWorkflowGapOf(item, workflows);
      return g ? `<span class="ham-badge ham-badge-wf-gap" title="${esc(g.tip)}">${esc(g.word)}</span>` : '';
    }

    function stageTrackerForgeWarningsHtml(item) {
      return (item.forge_warnings || []).map(warning => `<p class="ham-simple-why ham-simple-why-you">${esc(warning)}</p>`).join('');
    }

    // Pure: the ⋯ menu entry for that hand-off — owner only, since it
    // kicks an agent with a prompt.
    function stageTrackerWorkflowDispatchAction(item, workflows, ctx) {
      const t = stageTrackerWorkflowDispatchOf(item, workflows);
      if (!t) return null;
      const owner = !!(ctx && ctx.owner);
      const hint = t.problem ? 'no agent fills it' : (t.reply ? 'also runs on ' + t.reply : 'hand off now');
      return { id: 'wf-dispatch', label: 'Send to ' + t.profile, hint, profile: t.profile, enabled: owner, why: owner ? '' : 'Needs the owner role' };
    }

    // Pure: a model verb as the pill prints it — "approve analysis" →
    // "Approve analysis".
    function stageTrackerWorkflowReplyLabel(verb) {
      const v = String(verb || '').trim();
      return v ? v.charAt(0).toUpperCase() + v.slice(1) : '';
    }

    function stageTrackerWorkflowBadgeHtml(wf) {
      if (!wf) return '';
      const key = `${wf.name}@${wf.version}`;
      return `<span class="ham-wf-badge" role="button" tabindex="0" data-action="openWorkflowLibraryEntry" data-keydown-action="openWorkflowLibraryEntry" data-arg0="${esc(wf.name)}" data-arg1="${esc(wf.version)}" data-stop="1" title="${esc('This repository follows the ' + key + ' workflow model; its columns are the model\'s, not hive-default\'s. Click to open it in Settings → Workflows.')}">${esc(key)}</span>`;
    }

    // The model's column header, drawn under a bound repository's group
    // header in place of the shared hive-default header.
    function stageTrackerWorkflowHeaderHtml(wf) {
      const cols = wf.columns.map((c, i) => `<li class="ham-seg ham-wf-col${c.terminal ? ' cap' : ''}" title="${esc(c.hint || c.label)}" data-ham-sort-col="${esc('wf:' + wf.name + '@' + wf.version + ':' + i)}"><span class="ham-seg-t">${stageTrackerWorkflowColumnIconHtml(c, 'ham-ico ham-col-ico ham-stage-ico')}${esc(c.label)}</span></li>`).join('');
      return `<div class="ham-cols ham-wf-cols" aria-hidden="true" data-ham-workflow="${esc(wf.name + '@' + wf.version)}"><div class="ham-strip-row"><ol class="ham-strip">${cols}</ol><span class="ham-since">since</span></div></div>`;
    }

    // Pure: the key a row's model resolves to ('' for hive-default).
    function stageTrackerWorkflowKey(wf) { return wf ? wf.name + '@' + wf.version : ''; }

    // Pure: the column header the rows under it follow — the model's own
    // when they are bound to one, else hive-default's. The one path for
    // the sticky header and the run headers, so the names above a strip
    // are always the names its chevrons wear (hivecommons/hive#18002:
    // hive-default's "PR in progress / Merge queue" over model chevrons).
    function stageTrackerColumnsHeaderHtml(wf, stages) {
      return wf ? stageTrackerWorkflowHeaderHtml(wf) : stageTrackerHeaderHtml(stages);
    }

    // Pure: an ungrouped page's rows partitioned, stably and in first-seen
    // order, by the model each row's repository follows: [{ wf, key, rows }].
    // One run when every row follows the same model (or none does), so a
    // hive-default page is left exactly as sorted. A repository whose
    // workflow is stopped gets its own run (key 'stopped:<name>@<version>',
    // stopped = the error block) so its rows are not drawn under
    // hive-default's header in silence (hivecommons/hive#28667).
    // Starred rows (lead, a Set) are partitioned by themselves, ahead of the
    // rest, so a model's section never puts an unstarred row above one.
    function stageTrackerWorkflowRuns(rows, ctx, lead) {
      if (lead && lead.size) {
        const top = stageTrackerWorkflowRuns(rows.filter(it => lead.has(it)), ctx), rest = stageTrackerWorkflowRuns(rows.filter(it => !lead.has(it)), ctx);
        // The last starred section goes on with that model's other rows.
        const last = top[top.length - 1], more = last ? rest.findIndex(run => run.key === last.key) : -1;
        if (more >= 0) last.rows.push(...rest.splice(more, 1)[0].rows);
        return top.concat(rest);
      }
      const runs = [];
      const by = {};
      for (const it of rows || []) {
        const wf = stageTrackerWorkflowOf(ctx, it.repo);
        const stopped = !wf && typeof stageTrackerWorkflowStoppedOf === 'function' ? stageTrackerWorkflowStoppedOf(ctx, it.repo) : null;
        const key = stopped ? 'stopped:' + stageTrackerWorkflowKey(stopped) : stageTrackerWorkflowKey(wf);
        if (!by[key]) { by[key] = { wf, key, rows: [], stopped: stopped || undefined }; runs.push(by[key]); }
        by[key].rows.push(it);
      }
      return runs;
    }

    // Run headers are keyed under the group prefix so the selection and
    // the reconcile treat them as headers, never as item rows.
    const STAGE_TRACKER_WORKFLOW_HEADER_KEY_PREFIX = STAGE_TRACKER_GROUP_KEY_PREFIX + 'workflow:';

    // Pure: the page's keyed rows with a column header spliced in before
    // each run after the first (the first run sits under the sticky
    // header). A stopped run's header leads with the stopped notice, then
    // hive-default's column names — the strips its rows wear — and the
    // first run gets one too when it is stopped, so a stopped workflow is
    // never silent just because it sorted first (hivecommons/hive#28667).
    // A run whose lead row the train/preparation wrappers did not
    // keep by key gets no header rather than a misplaced one.
    function stageTrackerWorkflowRunHeaderRows(rows, runs, stages) {
      const out = (rows || []).slice();
      const headed = new Set();
      (runs || []).forEach((run, i) => {
        if (i === 0 && !run.stopped) return;
        const lead = run.rows[0] ? stageTrackerItemKey(run.rows[0]) : null;
        const at = out.findIndex(r => r.key === lead);
        // A model with starred and other rows can head two runs.
        let key = STAGE_TRACKER_WORKFLOW_HEADER_KEY_PREFIX + (run.key || 'hive-default');
        if (headed.has(key)) key += ':rest';
        headed.add(key);
        if (at >= 0) out.splice(at, 0, { key, html: (run.stopped && typeof stageTrackerWorkflowStoppedHtml === 'function' ? stageTrackerWorkflowStoppedHtml(run.stopped) : '') + stageTrackerColumnsHeaderHtml(run.wf, stages) });
      });
      return out;
    }

    // Under a group header: a bound repository's own column header; a
    // hive-default repository's only when the sticky header above is a
    // model's (ctx.leadWorkflow), so its rows are not read against that
    // model's names. Collapsed groups draw none.
    function stageTrackerGroupColumnsHtml(g, groupWorkflow, stages, ctx) {
      if (!g || g.collapsed) return '';
      if (groupWorkflow) return stageTrackerWorkflowHeaderHtml(groupWorkflow);
      return ctx && ctx.leadWorkflow ? stageTrackerHeaderHtml(stages) : '';
    }

    // The glyph a model column wears (hivecommons/hive#18033): its `icon`
    // override when valid, else the icon its label resolves to. Guarded so
    // harnesses that lift the strip alone still render.
    function stageTrackerWorkflowColumnIconHtml(c, cls, label) {
      return typeof stageIconColumnHtml === 'function' ? stageIconColumnHtml(c, cls, label) : '';
    }

    // One row's strip under its model: done before the anchored column,
    // active at it (the stage's own word from `stages`, or the column
    // label), todo after. An uncovered stage lights the first column amber
    // with the "Not covered" word so the gap is visible, not silent.
    // Done and todo chevrons wear the column's icon alone (the label is
    // the header's and the hover's; in a chevron it only clipped); the
    // active one leads its word with the icon (hivecommons/hive#18033).
    // A merged item claims nothing past its terminal column: the columns
    // after Merged (Main CI, Release, Deploy, Done on an ingested model)
    // draw dashed and read "not observed" on hover, never done, until a
    // post-merge fact covers them — the follow reads pipeline.status
    // while the merged pull request's post-merge pipelines run
    // (hivecommons/hive#28698, #28725). `item.post_merge.status` "green" is an
    // observer's evidence that every post-merge pipeline ran, and the
    // only thing that marks those columns done — the final terminal
    // Done column included, which the terminal-active rule below would
    // otherwise light a second time.
    // Pure: what an unobserved post-merge column's hover says
    // (hivecommons/hive#28725, #28698). While the follow reads the merged
    // pull request's post-merge pipelines, the hover names the followed
    // pipeline.status and why it is not green; with no observation yet it
    // says nothing reports the column. What the row says once the follow
    // window passes is the board's half (#28657).
    function stageTrackerPostMergeTip(item) {
      const pm = item && item.post_merge;
      if (pm) {
        const status = String(pm.status || 'unknown').trim().toLowerCase();
        const why = String(pm.reason || '').trim();
        return ` — followed: pipeline.status is ${status}${why ? ` (${why})` : ''}`;
      }
      return ' — not observed: nothing reports this column for a merged pull request yet (pipeline.status is unknown)';
    }
    function stageTrackerWorkflowStripItems(item, wf, stages) {
      const cur = Number(item.stage) || 0;
      const terminal = cur >= (typeof STAGE_TRACKER_TERMINAL === 'number' ? STAGE_TRACKER_TERMINAL : 110);
      let at = stageTrackerWorkflowColumnIndex(wf, cur);
      const uncovered = at < 0;
      if (uncovered) at = 0;
      const st = (stages || []).find(s => Number(s.number) === cur) || {};
      const postMergeGreen = !!(item && item.post_merge && String(item.post_merge.status || '').trim().toLowerCase() === 'green');
      return wf.columns.map((c, i) => {
        let state = 'todo';
        if (terminal || i < at) state = 'done';
        else if (i === at) state = 'active';
        if (terminal && c.terminal && !(i > at && postMergeGreen)) state = 'active';
        const unobserved = terminal && i > at && !postMergeGreen;
        if (unobserved) state = 'todo';
        const parked = state === 'active' && !c.terminal && typeof stageTrackerParkedWord === 'function' ? stageTrackerParkedWord(item) : '';
        const word = state !== 'active' ? c.label : (uncovered ? STAGE_TRACKER_WORKFLOW_UNCOVERED_WORD : (st.short || st.label || c.label)) + (parked ? ' · ' + parked : '');
        const tip = state === 'active' && uncovered
          ? `stage/${String(cur).padStart(3, '0')} is not a state of ${wf.name}@${wf.version}; the engine leaves this item where it is.`
          : (c.hint || c.label) + (state === 'active' && cur ? ` — stage/${String(cur).padStart(3, '0')}` : '') + (unobserved ? stageTrackerPostMergeTip(item) : '');
        const cls = ['ham-seg', 'ham-wf-seg', state, c.terminal ? 'cap' : '', uncovered && state === 'active' ? 'ham-wf-uncovered' : '', unobserved ? 'ham-wf-unobserved' : ''].filter(Boolean).join(' ');
        const ico = stageTrackerWorkflowColumnIconHtml(c, 'ham-ico ham-stage-ico');
        const inner = state === 'active' ? `${ico}<span class="ham-seg-t">${parked && typeof stageTrackerChevronFitHtml === 'function' ? stageTrackerChevronFitHtml(word, esc(word), parked) : esc(word)}</span>` : (ico || `<span class="ham-seg-t">${esc(word)}</span>`);
        return `<li class="${cls}" title="${typeof stageTrackerChevronHover === 'function' ? stageTrackerHoverAttr(stageTrackerChevronHover(word, [parked ? stageTrackerParkedLine(item) : '', tip])) : esc(tip)}">${inner}</li>`;
      }).join('');
    }
