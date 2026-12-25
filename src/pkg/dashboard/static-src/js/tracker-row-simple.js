    /* ---- Simple view -----------------------------------------------------
       One row answers three things: which column the item is in, whether it
       needs a person's decision, and how old it is. The server settles the
       first two (item.simple, stage_tracker_consistency.go); this file draws
       them and derives nothing. Everything else the Detailed row draws
       (tracker-row-render.js) is behind the history icon at the end of the
       chevrons. */
    const STAGE_TRACKER_VIEW_KEY = 'hive.tracker.view';
    const STAGE_TRACKER_VIEW_SIMPLE = 'simple';
    const STAGE_TRACKER_VIEW_DETAILED = 'detailed';
    // The seven chevrons in order; name is the server's simple.stage.
    const STAGE_TRACKER_SIMPLE_COLUMNS = [
      { name: 'Open', icon: 0, sort: '0' },
      { name: 'Actionable', icon: 10, sort: '10' },
      { name: 'Claimed', icon: 20, sort: '20' },
      { name: 'PR in progress', icon: 30, sort: '30' },
      { name: 'CI', icon: 'ci', sort: 'ci' },
      { name: 'Review', icon: 50, sort: 'review' },
      { name: 'Merge queue', icon: 80, sort: '80' },
    ];
    const STAGE_TRACKER_SIMPLE_MERGE = 'Merge queue';
    const STAGE_TRACKER_SIMPLE_PR = 'PR in progress';
    const STAGE_TRACKER_SIMPLE_REVIEW = 'Review';
    const STAGE_TRACKER_SIMPLE_CLAIMED = 'Claimed';
    // Merge queue stages whose own name says more than the column's.
    const STAGE_TRACKER_SIMPLE_WORDS = { 95: 'Soaking', 100: 'Merging', 110: 'Merged' };
    const STAGE_TRACKER_SIMPLE_MARKERS = { hold: 'On hold', blocked: 'Blocked' };
    const STAGE_TRACKER_SIMPLE_RELEASE = 'claim:release';
    const STAGE_TRACKER_SIMPLE_DECISION_WORD = 'Needs decision';
    const STAGE_TRACKER_SIMPLE_WHY_MAX = 90;
    const STAGE_TRACKER_SIMPLE_TRAIN_MIN = 2;
    const STAGE_TRACKER_SIMPLE_DATE_CHARS = 10;

    // ---- which view ----
    function stageTrackerSimpleOn() {
      let v = '';
      try { v = localStorage.getItem(STAGE_TRACKER_VIEW_KEY) || ''; } catch { v = ''; }
      if (v !== STAGE_TRACKER_VIEW_SIMPLE && v !== STAGE_TRACKER_VIEW_DETAILED) {
        const settings = typeof _stageTracker !== 'undefined' && _stageTracker && _stageTracker.settings;
        v = (settings && settings.view) || STAGE_TRACKER_VIEW_SIMPLE;
      }
      return v !== STAGE_TRACKER_VIEW_DETAILED;
    }
    function hamView(view) {
      const v = view === STAGE_TRACKER_VIEW_DETAILED ? STAGE_TRACKER_VIEW_DETAILED : STAGE_TRACKER_VIEW_SIMPLE;
      try { localStorage.setItem(STAGE_TRACKER_VIEW_KEY, v); } catch { /* private mode */ }
      _stageTrackerFilter.page = 1;
      // A view change, not rows arriving and leaving: nothing flashes.
      _stageTrackerViewSig = 'view:' + v;
      renderStageTracker();
    }
    // The toggle's pressed state, and the default sort under its real name:
    // "Furthest along" orders the Simple view by age.
    function stageTrackerSimpleSyncToolbar(simple) {
      document.querySelectorAll('[data-ham-view]').forEach(b => b.setAttribute('aria-pressed', (b.getAttribute('data-ham-view') === STAGE_TRACKER_VIEW_SIMPLE) === simple ? 'true' : 'false'));
      const sort = document.getElementById('activity-monitor-sort');
      const def = sort && sort.querySelector('option[value="furthest"]');
      const want = simple ? 'Oldest first' : 'Furthest along';
      if (def && def.textContent !== want) def.textContent = want;
    }
    // Settings: the view every browser without a choice of its own opens in.
    function stageTrackerSimpleSettingsHtml(view) {
      const option = (v, label) => `<option value="${v}"${v === view ? ' selected' : ''}>${label}</option>`;
      return `<section class="overview-settings-section" id="sts-view" aria-labelledby="sts-view-title">
          <div class="overview-settings-card-title" id="sts-view-title">Rows</div>
          <p class="sts-hint">Simple shows the column an item is in, whether it needs a decision, and its age. Detailed shows everything. The Simple / Detailed buttons above the list choose for this browser; this is the default for everyone else (dashboard.stage_tracker.view).</p>
          <div class="sts-row"><label class="overview-settings-field">Default view <select class="ham-select" id="sts-view-default" data-ux-tier="intermediate" data-change-action="stageTrackerSimpleDefaultChange" data-arg-types="v">${option(STAGE_TRACKER_VIEW_SIMPLE, 'Simple')}${option(STAGE_TRACKER_VIEW_DETAILED, 'Detailed')}</select></label></div>
        </section>`;
    }
    async function stageTrackerSimpleDefaultChange(view) {
      let saved = false;
      try {
        const r = await fetch('/api/config/dashboard', { method: 'PUT', headers: stageTrackerTimingHeaders(), body: JSON.stringify({ stage_tracker: { view } }) });
        saved = !!(r && r.ok);
      } catch { saved = false; }
      if (saved && _stageTracker) _stageTracker.settings = Object.assign({}, _stageTracker.settings, { view });
      stageTrackerRenderSettings();
      renderStageTracker();
      showToast(saved ? 'Default view saved' : 'Could not save the default view', saved ? 'success' : 'error');
      return saved;
    }

    // ---- what a row says ----
    // Pure: the item a row speaks for: an issue's covering PR (simple.pr), or
    // the item itself. rows is the payload's item list, whose PR entries carry
    // more than the issue's nested copy.
    function stageTrackerSimpleSubject(item, rows) {
      const n = Number(item.simple && item.simple.pr) || 0;
      if (item.kind !== 'issue' || !n) return item;
      const listed = (rows || []).find(x => x && x.kind === 'pr' && x.repo === item.repo && Number(x.number) === n);
      const nested = (Array.isArray(item.linked_prs) ? item.linked_prs : []).find(lp => lp && Number(lp.number) === n);
      return listed || (nested ? stageTrackerLinkedPRItem(item, nested) : item);
    }
    // Does this Simple row speak for the item with this key? Then an action on
    // the item animates the row too.
    function stageTrackerSimpleSpeaksFor(row, key) {
      return stageTrackerSimpleOn() && stageTrackerItemKey(stageTrackerSimpleSubject(row, _stageTracker && _stageTracker.items)) === key;
    }
    // Pure: the resolved state. A payload from a server without it (a cached
    // one, right after an upgrade) reads as Open and asks for nothing.
    function stageTrackerSimpleState(item) {
      return (item && item.simple) || { stage: STAGE_TRACKER_SIMPLE_COLUMNS[0].name, needs_decision: false };
    }
    // Pure: the lit chevron's words: the column, at most one short fact, and
    // a train member's place (a member keeps its seat while its CI runs again).
    function stageTrackerSimpleWords(state, subject, place) {
      if (state.stage !== STAGE_TRACKER_SIMPLE_MERGE) return [state.stage, state.fact, place ? stageTrackerOrdinal(place) : ''].filter(Boolean).join(' · ');
      const word = STAGE_TRACKER_SIMPLE_WORDS[Number(subject.stage) || 0];
      const soak = word === STAGE_TRACKER_SIMPLE_WORDS[STAGE_TRACKER_TERMINAL] ? '' : stageTrackerSoakLeft(subject).replace(/^\W+/, '');
      const fact = soak || (place && !word ? stageTrackerOrdinal(place) : '');
      return (word || state.stage) + (fact ? ' · ' + fact : '');
    }
    // Pure: one plain line, cut at a word, without the login it opens with.
    function stageTrackerSimpleClip(text) {
      const t = String(text || '').replace(/\s+/g, ' ').replace(/^@[\w-]+[,:]?\s+/, '').trim();
      return t.length > STAGE_TRACKER_SIMPLE_WHY_MAX ? t.slice(0, STAGE_TRACKER_SIMPLE_WHY_MAX - 1).replace(/\s+\S*$/, '') + '…' : t;
    }

    // ---- age ----
    // Pure: { ms, tip }: an issue's age runs from when it was opened, a PR's
    // from its first commit, or from when it was opened when the hive has not
    // read its commits. Never the time in the current stage.
    function stageTrackerSimpleAge(subject) {
      const first = subject.kind === 'pr' ? Date.parse(subject.first_commit_at || '') : NaN;
      const ms = first || Date.parse(subject.created_at || '') || 0;
      const what = subject.kind !== 'pr' ? 'issue opened ' : first ? 'PR first commit ' : 'PR opened ';
      return { ms, tip: ms ? what + new Date(ms).toISOString().slice(0, STAGE_TRACKER_SIMPLE_DATE_CHARS) : '' };
    }
    // Pure: oldest first; rows on hold after the rest, unknown ages last.
    function stageTrackerSimpleSort(items, rows, dir) {
      const sign = dir === 'asc' ? -1 : 1;
      const keyed = (items || []).map(item => ({
        item, held: stageTrackerSimpleState(item).marker === 'hold' ? 1 : 0,
        at: stageTrackerSimpleAge(stageTrackerSimpleSubject(item, rows)).ms || Infinity,
      }));
      return keyed.sort((a, b) => (a.held - b.held) || (a.at === b.at ? 0 : sign * (a.at < b.at ? -1 : 1)) || (a.item.number - b.item.number)).map(k => k.item);
    }

    // ---- the row ----
    var _stageTrackerSimpleExpanded = new Set();
    function hamSimpleToggle(key) {
      if (_stageTrackerSimpleExpanded.has(key)) _stageTrackerSimpleExpanded.delete(key); else _stageTrackerSimpleExpanded.add(key);
      renderStageTracker();
    }
    function stageTrackerSimpleHeaderHtml() {
      const cols = STAGE_TRACKER_SIMPLE_COLUMNS.map(c => `<li class="ham-seg" data-ham-sort-col="${c.sort}"><span class="ham-seg-t">${esc(c.name)}</span></li>`).join('');
      return `<div class="ham-cols" aria-hidden="true"><div class="ham-strip-row"><ol class="ham-strip">${cols}<li class="ham-seg cap"></li></ol><span class="ham-simple-age">age</span></div></div>`;
    }
    // Pure: a sentence with its #N and owner/repo#N as links beside the item's.
    function stageTrackerSimpleRefsHtml(text, item) {
      const base = /^(https?:\/\/[^/]+)\//.exec(String(item.url || ''));
      return esc(text).replace(/(^|[\s(])((?:[\w.-]+\/[\w.-]+)?)#(\d+)\b/g, (all, lead, repo, number) => (base
        ? `${lead}<a class="ham-ref" href="${esc(base[1] + '/' + (repo || item.repo) + '/issues/' + number)}" target="_blank" rel="noopener">${repo}#${number}</a>` : all));
    }
    // The only pill of a Simple row, and its buttons. They come and go
    // together: a decision nobody can press would say nothing. "Approve" is
    // drawn where approving moves the item.
    function stageTrackerSimpleMarkerHtml(subject, state) {
      const why = esc(stageTrackerSimpleClip(state.why));
      // Why it is blocked stands beside the pill; the answer slot below shows
      // the same sentence once the hive repeated it.
      const reason = state.blocked && state.why && !state.answer ? `<span class="ham-simple-answer">${stageTrackerSimpleRefsHtml(state.why, subject)}</span>` : '';
      if (state.marker) return `<span class="ham-badge ham-simple-marker" title="${why}">${esc(STAGE_TRACKER_SIMPLE_MARKERS[state.marker])}</span>${reason}`;
      if (!state.needs_decision) return '';
      const ref = stageTrackerRefOf(subject);
      const button = (id, label) => `<button type="button" class="ham-lead-act ham-simple-act" data-ham-act="${esc(id)}" aria-label="${esc(label + ' ' + ref)}">${esc(label)}</button>`;
      const pill = `<span class="ham-badge ham-simple-marker ham-simple-decision" title="${why}">${esc(STAGE_TRACKER_SIMPLE_DECISION_WORD)}</span>`;
      // The hive answered and could not decide: its sentence, and what the
      // owner can do. "Let hive decide" would only repeat the answer.
      if (state.answer) return `${pill}<span class="ham-simple-answer" title="${esc(state.answer)}">${stageTrackerSimpleRefsHtml(stageTrackerSimpleClip(state.answer), subject)}</span>${(state.actions || []).map(a => button(a.id, a.label)).join('')}`;
      if (state.approve === STAGE_TRACKER_SIMPLE_RELEASE) return pill + button(state.approve, 'Release');
      return `${pill}${reason}${state.approve ? button(state.approve, 'Approve') : ''}${button('decide:delegate', 'Let hive decide')}`;
    }
    function stageTrackerSimpleStripHtml(state, words, key, open, work) {
      const lit = STAGE_TRACKER_SIMPLE_COLUMNS.findIndex(c => c.name === state.stage);
      const cells = STAGE_TRACKER_SIMPLE_COLUMNS.map((c, i) => {
        const icon = stageTrackerIcon(c.icon, 'ham-ico', i === lit ? '' : c.name);
        if (i !== lit) return `<li class="ham-seg ${i < lit ? 'done' : 'todo'}" title="${esc(c.name)}">${icon}</li>`;
        return `<li class="ham-seg active${c.name === STAGE_TRACKER_SIMPLE_MERGE ? ' ham-simple-go' : ''}${work.state ? ' ham-work-' + work.state : ''}" aria-current="step" title="${stageTrackerHoverAttr(stageTrackerChevronHover(words, work.lines))}">${work.state ? work.say : work.mark || icon}<span class="ham-chevron-copy"><span class="ham-seg-t">${stageTrackerChevronFitHtml(words, esc(words), work.parked)}</span></span>${work.face || ''}</li>`;
      }).join('');
      const label = open ? 'Hide details' : 'Show details';
      return `${cells}<li class="ham-seg cap todo"><button type="button" class="ham-simple-more" data-ux-tier="beginner" data-action="hamSimpleToggle" data-arg0="${esc(key)}" data-stop="1" aria-expanded="${open ? 'true' : 'false'}" aria-label="${label}" title="${label}">${stageTrackerIcon('history', 'ham-ico ham-history-ico')}</button></li>`;
    }
    // Pure: links, by number, to an issue's other open pull requests.
    function stageTrackerSimpleOtherPRs(item, subject) {
      return (Array.isArray(item.linked_prs) ? item.linked_prs : []).filter(lp => lp && Number(lp.number) !== Number(subject.number) && stageTrackerLinkedPROpen(lp, item))
        .map(lp => stageTrackerPRRef(lp.number, lp.url, lp.author_kind || '', lp.author, lp.title, lp.title || '', false));
    }
    // Line 1: the issue on the left, its PR on the right. Line 2: the title.
    function stageTrackerSimpleHeadHtml(item, subject, ctx, chips) {
      const issue = item.kind === 'issue';
      const slot = issue ? { number: item.number, url: item.url, soft: !!item.claim_reference } : stageTrackerPRIssueSlot(item);
      const base = subject.kind === 'pr' ? subject : null;
      const chip = (ctx.repoChips ? stageTrackerRepoChipHtml(item.repo, ctx) : '') + (base ? stageTrackerBasePillHtml(base.base_ref, base.number) : '');
      const icon = issue ? stageTrackerIssueLeadIcon(item) : stageTrackerIcon('issue', 'ham-kind-ico');
      const number = Number(slot.number) || 0;
      const ref = number ? `<a class="ham-ref" href="${esc(slot.url || '#')}" target="_blank" rel="noopener" aria-label="#${number} (opens GitHub in a new tab)">#${number}</a>` : `<span class="ham-title ham-no-issue-t">${esc(slot.text || '')}</span>`;
      const refs = slot.soft ? `<span class="ham-badge ham-issue-refs-chip" title="${esc(STAGE_TRACKER_SOFT_LINK_TIP)}">refs</span>` : '';
      const lead = `<div class="ham-head-main">${icon}${chip}${ref}${refs}</div>`;
      const links = base ? [stageTrackerPRRef(base.number, base.url, base.author_kind || '', base.author, base.title, base.title || '', issue)].concat(issue ? stageTrackerSimpleOtherPRs(item, base) : []) : [];
      return stageTrackerHeadColsHtml(links, lead, chips, '', stageTrackerTitleHtml(item.title || ''));
    }
    // The chevrons and the age, once per row (or per pull request group).
    function stageTrackerSimpleStripRowHtml(item, subject, state, train, key, open, nowMs) {
      const age = stageTrackerSimpleAge(subject);
      const seated = train.size >= STAGE_TRACKER_SIMPLE_TRAIN_MIN || state.stage === STAGE_TRACKER_SIMPLE_MERGE;
      // A Claimed row always shows who holds it and for how long.
      const claim = state.stage === STAGE_TRACKER_SIMPLE_CLAIMED && typeof stageTrackerClaimFacts === 'function' ? stageTrackerClaimFacts(item, nowMs) : null;
      const stageWords = stageTrackerSimpleWords(claim && !state.fact ? Object.assign({}, state, { fact: claim.age }) : state, subject, seated ? train.place : 0);
      // Is somebody on it? Asked of Claimed, PR in progress and Review. On
      // PR in progress and Review the chevron itself answers: solid with the
      // worker's face, or dimmed and reading "waiting", with no icon either
      // way, so the words keep their room. Claimed keeps its mark.
      const review = state.stage === STAGE_TRACKER_SIMPLE_REVIEW;
      const claimed = state.stage === STAGE_TRACKER_SIMPLE_CLAIMED;
      const worked = (review || state.stage === STAGE_TRACKER_SIMPLE_PR || claimed) && typeof stageTrackerWorkLine === 'function';
      const parked = typeof stageTrackerParkedLine === 'function' ? stageTrackerParkedLine(Object.assign({}, subject, { simple: state, hold: item.hold || subject.hold })) : '';
      const filled = worked && !claimed && !parked ? stageTrackerWorkState(item, review) : '';
      const words = filled ? stageTrackerWaitingWords(stageWords, item, review) : stageWords;
      const work = { lines: [parked, claim ? stageTrackerClaimLine(item, nowMs) : '', worked ? stageTrackerWorkLine(item, nowMs, review) : ''], face: claim ? stageTrackerClaimFaceHtml(item) : filled ? stageTrackerWorkFaceHtml(item, review) : '', parked: parked ? stageTrackerParkedWord({ simple: state }) : '',
        mark: worked && claimed ? stageTrackerWorkMarkHtml(item, nowMs, review) : '', state: filled, say: filled ? stageTrackerWorkSayHtml(item, nowMs, review) : '' };
      return `<div class="ham-strip-row"><ol class="ham-strip" aria-label="Pipeline progress">${stageTrackerSimpleStripHtml(state, words, key, open, work)}</ol><span class="ham-simple-age" title="${esc(age.tip)}">${esc(age.ms ? stageTrackerShortAgo(nowMs - age.ms) : '')}</span></div>`;
    }
    function stageTrackerSimpleRowHtml(item, stages, ctx) {
      ctx = ctx || {};
      const nowMs = Number(ctx.nowMs) || Date.now();
      const subject = stageTrackerSimpleSubject(item, ctx.items);
      const state = stageTrackerSimpleState(item);
      const key = stageTrackerItemKey(item);
      const open = _stageTrackerSimpleExpanded.has(key);
      const notes = stageTrackerNotesButtonHtml(item, hamNotesCtx(item));
      const prKeys = stageTrackerRowPRKeys(item);
      return `<div class="ham-row ham-simple${ctx.simpleTrain || ''}" tabindex="0" data-ham-kind="${esc(item.kind)}" data-ham-repo="${esc(item.repo || '')}" data-ham-stage="${Number(item.stage) || 0}"${prKeys ? ` data-ham-prs="${esc(prKeys)}"` : ''}>
        ${stageTrackerRowToolsHtml(item)}
        <div class="ham-row-head">${stageTrackerSimpleHeadHtml(item, subject, ctx, stageTrackerSimpleMarkerHtml(state.own ? item : subject, state) + notes)}</div>
        ${stageTrackerSimpleStripRowHtml(item, subject, state, stageTrackerSimpleTrain(item, stages), key, open, nowMs)}
        ${open ? stageTrackerSimpleDetailHtml(item, subject, state, stages, ctx, nowMs) : stageTrackerNotesPanelHtml(item, hamNotesCtx(item))}
      </div>`;
    }
    // The Detailed row, under the reason and the time in the current stage.
    function stageTrackerSimpleDetailHtml(item, subject, state, stages, ctx, nowMs) {
      const since = Date.parse(subject.stage_since || '');
      const facts = [state.why, since ? 'In this stage for ' + stageTrackerShortAgo(nowMs - since) : ''].filter(Boolean).join(' · ');
      return `<div class="ham-simple-detail">${facts ? `<p class="ham-simple-facts">${esc(facts)}</p>` : ''}${stageTrackerRowHtml(item, stages, ctx)}</div>`;
    }

    // ---- merge trains ----
    // The train a row belongs to: a merge train, or the recorded base-refresh
    // group (tracker-preparation.js). size, front and place come from one list
    // of the members the train has now, so the header counts the places the
    // rows show and names the one marked 1st. place is 1-based, 0 unknown.
    function stageTrackerSimpleTrain(item, stages) {
      const rt = stageTrackerRowTrain(item);
      if (rt) return { key: stageTrackerTrainKey(item), size: Number(rt.mt.size) || 0, front: Number((rt.mt.members || [])[0] || rt.mt.front) || 0, place: Number(rt.mt.position) || 0 };
      const info = stageTrackerPreparationRowInfo(item, stages);
      if (!info) return { key: '', size: 0, front: 0, place: 0 };
      // Tickets that expired or whose PR closed are not in group.members; one
      // whose PR this payload does not carry has no row to be counted with.
      const riders = _stageTrackerPreparationInline[info.groupIndex].members.filter(m => m.row);
      return { key: 'preparation:' + info.groupIndex, size: riders.length, front: Number(riders[0].ticket.number), place: riders.indexOf(info.members[0]) + 1 };
    }
    // Rows with one header line above each run of train members. rowOf draws
    // entry i; its third argument is the rail class for a member.
    function stageTrackerSimpleRows(entries, rowOf, stages) {
      const trains = entries.map(e => {
        const it = e && e.group ? e.item : e;
        const t = it ? stageTrackerSimpleTrain(it, stages) : null;
        return t && t.key && t.size >= STAGE_TRACKER_SIMPLE_TRAIN_MIN ? t : null;
      });
      const out = [], runs = {};
      entries.forEach((e, i) => {
        const t = trains[i], prev = trains[i - 1], next = trains[i + 1];
        if (t && (!prev || prev.key !== t.key)) {
          runs[t.key] = (runs[t.key] || 0) + 1;
          out.push({ key: 'simple-train:' + t.key + ':' + runs[t.key], html: `<div class="ham-train-head" role="row"><span class="ham-train-chip">${stageTrackerTrainIconHtml('ham-train-icon')} ${esc('Merge train · ' + t.size + ' PRs · front #' + t.front)}</span></div>` });
        }
        out.push(rowOf(e, i, t ? ' ham-train' + (!next || next.key !== t.key ? ' ham-train-last' : '') : ''));
      });
      return out;
    }

    // ---- actions and toasts ----
    // Pure: what a Simple row's button acts on: the item the row speaks for,
    // or the issue itself when the question is its own (simple.own).
    // null when the click did not come from a row that asks for a decision,
    // so the Detailed view's own mapping stands.
    const STAGE_TRACKER_SIMPLE_VERBS = ['decide:approve', 'decide:direction', 'decide:queue-merge', 'decide:merge-now', 'decide:delegate', 'gate:confirm-sentinel'];
    function stageTrackerSimpleActionItems(items, id) {
      if (STAGE_TRACKER_SIMPLE_VERBS.indexOf(id) < 0 || !items.length || !stageTrackerSimpleOn()) return null;
      const rows = _stageTracker && _stageTracker.items;
      return items.every(it => stageTrackerSimpleState(it).needs_decision) ? items.map(it => stageTrackerSimpleState(it).own ? it : stageTrackerSimpleSubject(it, rows)) : null;
    }
    const STAGE_TRACKER_SIMPLE_UNREACHABLE = 'could not reach GitHub, try again';
    const STAGE_TRACKER_SIMPLE_FAILED = 'not done, try again';
    const STAGE_TRACKER_SIMPLE_NETWORK_RE = /HTTP 5\d\d|gateway|network|failed to fetch|load failed|timed? ?out|rate limit/i;
    // What happened, by the action the server says it took.
    const STAGE_TRACKER_SIMPLE_OUTCOMES = {
      approved: 'approved', 'queued-for-merge': 'approved, merging', merged: 'merged', 'rebase-queued': 'approved, rebasing first', 'sentinel-confirmed': 'approved', 'triage-accepted': 'approved',
      adopted: 'sent back for rework', directed: 'sent back for rework', dispatched: 'sent back for rework', closed: 'closed', 'released-to-queue': 'sent back for rework',
      recommended: 'left to you', refused: 'left to you', 'no-effect': 'left to you', 'noop-already-applied': 'already done', 'decided-each': 'decided for each PR',
    };
    // The rules whose outcome is already one plain sentence (the early-stage
    // answers, pkg/delegatedecision/early_stage.go).
    const STAGE_TRACKER_SIMPLE_SENTENCE_RE = /^(owner-must-choose-|blocker-resolved$|stale-claim-released$|claim-already-done$|open-proposal-accepted$)/;
    // Pure: "crux#299: approved". A failure is a person's old change request,
    // or an error worth a retry; status codes stay behind "details".
    function stageTrackerSimpleToastLine(result, item) {
      const t = result.target || {};
      const repo = String(t.repo || item.repo || '');
      const who = Array.isArray(item.changes_requested_by) ? item.changes_requested_by.map(w => String(w).replace(/^@/, '')).filter(Boolean).join(', ') : '';
      const failed = result.action === 'error' || result.action === 'refused';
      const ref = repo.split('/').pop() + '#' + (Number(t.number) || Number(item.number) || 0) + ': ';
      if (!failed && result.outcome && STAGE_TRACKER_SIMPLE_SENTENCE_RE.test(String(result.rule || ''))) return ref + result.outcome.replace(/\.$/, '');
      const what = failed && who ? 'not approved, old change request from ' + who + ' is still open'
        : result.action === 'noop-already-applied' && result.rule && result.outcome && !/^No change/.test(result.outcome) ? stageTrackerSimpleClip(result.outcome)
        : result.action === 'error' ? (STAGE_TRACKER_SIMPLE_NETWORK_RE.test(String(result.outcome || '')) ? STAGE_TRACKER_SIMPLE_UNREACHABLE : STAGE_TRACKER_SIMPLE_FAILED)
          : STAGE_TRACKER_SIMPLE_OUTCOMES[result.action] || STAGE_TRACKER_ACTION_WORDS[result.action] || 'done';
      return ref + what;
    }
    // The toast's one line, and the element its long text goes into.
    function stageTrackerSimpleToastBody(el, line) {
      const head = document.createElement('div');
      head.className = 'ham-result-head';
      head.textContent = line;
      const more = document.createElement('details');
      more.className = 'ham-simple-toast-more';
      const summary = document.createElement('summary');
      summary.textContent = 'details';
      more.appendChild(summary);
      more.addEventListener('click', e => e.stopPropagation());
      el.appendChild(head);
      el.appendChild(more);
      return more;
    }
