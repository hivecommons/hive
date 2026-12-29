    /* ---- Merge queue popover (hivecommons/hive#15395) ----------------------
       The sticky bar's "Merge queue" chip lists every merge train in the
       payload in merge order — #, title, state, ETA — so an operator can
       read which PR goes next without hovering each chevron. Same popover
       pattern as "Merged" (hamMergedToggle). */
    // Pure: the trains in the payload, each as {key, mt, members[]} with
    // members in merge order (head first).
    function stageTrackerQueueTrains(items) {
      const byKey = {};
      const order = [];
      for (const it of (Array.isArray(items) ? items : [])) {
        const mt = typeof stageTrackerTrain === 'function' ? stageTrackerTrain(it) : null;
        if (!mt) continue;
        const k = (it.repo || '') + '|' + (mt.id || ('#' + mt.front));
        if (!byKey[k]) { byKey[k] = { key: k, repo: it.repo || '', mt, members: [] }; order.push(k); }
        byKey[k].members.push(it);
      }
      return order.map(k => {
        const t = byKey[k];
        t.members.sort((a, b) => (Number(a.merge_train.position) || 0) - (Number(b.merge_train.position) || 0) || ((a.number || 0) - (b.number || 0)));
        // The head's own row carries the freshest head facts.
        t.mt = t.members[0].merge_train;
        return t;
      });
    }
    // Pure: one member's state in plain words — never the state slug.
    function stageTrackerQueueMemberState(it, nowMs) {
      const mt = it.merge_train || {};
      if (mt.state === STAGE_TRACKER_TRAIN_STATE_FRONT || (Number(mt.position) || 0) === 1) return String(mt.head_reason || '').trim() || 'merges next';
      if (mt.state === STAGE_TRACKER_TRAIN_STATE_REBASING) return 'being rebased · attempt ' + (Number(mt.attempt) || 0) + '/' + (Number(mt.max_attempts) || 0);
      if (mt.state === STAGE_TRACKER_TRAIN_STATE_EXHAUSTED) return 'needs a human rebase';
      const mg = it.merge_gate || {};
      return 'waiting its turn' + (mg.sweep_running ? ' · checking now' : '');
    }
    // Pure: the popover body.
    function stageTrackerPreparationWord(p) {
      if (!p) return '';
      if (p.state === 'inactive') return 'Inactive merge-train ticket · ' + (p.detail || 'not currently eligible');
      if (p.state !== 'current') return (p.role === 'owner' ? 'Recorded first for the base refresh' : 'Recorded base-refresh ticket') + ' · ' + (p.detail || 'current state unknown').replace(/\bunverified\b/gi, 'not yet confirmed').replace(/\bpreparation\b/gi, 'base refresh');
      return p.role === 'owner' ? 'Merge train · refreshing on the new base' : (Number(p.behind) > 0 ? 'Merge train · waiting behind #' + Number(p.behind) : 'Merge train · waiting; front not confirmed');
    }
    function stageTrackerPreparationAge(p, nowMs) {
      const since = Date.parse(p && p.since || '');
      if (!Number.isFinite(since) || since <= 0 || since > nowMs) return 'age unknown';
      const minutes = Math.floor((nowMs - since) / 60000);
      return minutes < 1 ? 'less than 1m' : minutes + 'm';
    }
    function stageTrackerPreparationChipHtml(item) {
      const p = item && item.preparation;
      if (!p || p.state === 'inactive') return '';
      if (typeof stageTrackerPreparationRepresented === 'function' && stageTrackerPreparationRepresented(item)) return '';
      const word = stageTrackerPreparationWord(p);
      const label = p.state === 'current' ? word : 'Base refresh · not yet confirmed';
      return `<span class="ham-badge" title="${esc(word + ' · ticket head ' + p.head_sha + ' · ' + stageTrackerPreparationAge(p, Date.now()) + '. The base refresh is not CI, review approval, or readiness.')}">${esc(label)}</span>`;
    }
    function stageTrackerPreparationPopHtml(queues, nowMs) {
      return (Array.isArray(queues) ? queues : []).map(q => {
        const recorded = (q.owner ? [q.owner] : []).concat(q.waiting || []);
        const members = recorded.filter(p => p.state !== 'inactive');
        const inactive = recorded.length - members.length;
        const heading = `<div class="ham-queue-train">Merge train · ${esc(q.repo || '')} → ${esc(q.base_ref || 'unknown base')}</div>`;
        if (q.state !== 'observed') return heading + `<div class="ham-empty">${esc(q.message || 'Merge train unknown')}</div>`;
        const rows = members.map(p => {
          const identity = 'Ticket head ' + (p.head_sha || 'unknown') + (p.current_head ? '; snapshot head ' + p.current_head : '');
          const meta = [stageTrackerPreparationWord(p), stageTrackerPreparationAge(p, nowMs), p.pipeline ? 'Pipeline snapshot: ' + p.pipeline : '', identity].filter(Boolean).join(' · ');
          return `<li><span class="ham-merged-num">#${Number(p.number) || 0}</span><span class="ham-merged-meta">${esc(meta)}</span></li>`;
        }).join('');
        const observed = Date.parse(q.observed_at || '');
        return heading + (rows ? `<ol class="ham-merged-list ham-queue-list ham-preparation-list">${rows}</ol>` : `<div class="ham-empty">${esc(q.message || 'No currently eligible merge-train tickets')}</div>`) + `<div class="ham-merged-pop-foot">Persisted FIFO tickets of one merge train, not GitHub native queue membership; ticket order is not guaranteed merge order. ${inactive ? esc(String(inactive)) + ' inactive tickets excluded. ' : ''}Front head changes are not yet confirmed here. Read ${esc(Number.isFinite(observed) ? new Date(observed).toISOString() : 'time unknown')}; CI / Review stages remain unchanged.</div>`;
      }).join('');
    }
    // Pure: the merge trains tested as a stack (hivecommons/hive#26342), one
    // block per base with the refs being tested and the running totals. The
    // totals name the two numbers the one-at-a-time refresh caps: members
    // merged per CI cycle (1 there) and heads per merged pull request (at
    // least one refresh head there, 0 here).
    function stageTrackerTrainStacksPopHtml(stacks) {
      return (Array.isArray(stacks) ? stacks : []).map(st => {
        const checks = (Array.isArray(st.required_checks) ? st.required_checks : []).join(', ');
        const heading = `<div class="ham-queue-train">${stageTrackerTrainIconHtml('ham-train-icon')} ${esc(String(st.repo || ''))} → ${esc(String(st.base_ref || 'base'))} · merge train stack${st.enabled ? '' : ' · stacking off'}${checks ? ' · checks: ' + esc(checks) : ''}${st.paused_why ? ' · paused: ' + esc(String(st.paused_why)) : ''}</div>`;
        const rows = (Array.isArray(st.slots) ? st.slots : []).map(s => {
          const state = s.proven ? 'required checks passed, merges when the ones ahead have merged' : (s.waiting ? 'waiting for required check ' + String(s.waiting) : 'required checks running');
          return `<li><span class="ham-merged-num">${esc(String(s.position || ''))}. #${esc(String(s.number || ''))}</span><span class="ham-merged-title" title="${esc(String(s.ref || ''))}">${esc(String(s.ref || ''))}</span><span class="ham-merged-meta">${esc(state)}</span></li>`;
        }).join('');
        const perCycle = Number(st.merges_per_cycle) || 0;
        const totals = `${esc(String(st.merged || 0))} members merged in ${esc(String(st.rounds || 0))} CI cycles (${esc(String(Math.round(perCycle * 10) / 10))} per cycle; one at a time: 1) · ${esc(String(st.refs_built || 0))} refs built · ${esc(String(st.refs_wasted || 0))} wasted · ${esc(String(st.ejected || 0))} members ejected · ${esc(String(st.heads_pushed || 0))} heads pushed to stacked pull requests (must stay 0; one at a time: at least one refresh head per merged pull request)`;
        return heading + (rows ? `<ol class="ham-merged-list ham-queue-list">${rows}</ol>` : '<div class="ham-empty">No ref being tested on this base right now</div>') + `<div class="ham-merged-pop-foot">${totals}</div>`;
      }).join('');
    }
    function stageTrackerQueuePopHtml(items, nowMs, preparation, stacks) {
      nowMs = typeof nowMs === 'number' ? nowMs : Date.now();
      const trains = stageTrackerQueueTrains(items);
      const prep = typeof stageTrackerPreparationPopHtml === 'function' ? stageTrackerPreparationPopHtml(preparation, nowMs) : '';
      const stackHtml = typeof stageTrackerTrainStacksPopHtml === 'function' ? stageTrackerTrainStacksPopHtml(stacks) : '';
      const head = `<div class="ham-merged-pop-head"><span>Merge queue</span><span class="ham-merged-pop-sum">${trains.length ? esc(String(trains.reduce((n, t) => n + t.members.length, 0))) + ' PRs in ' + esc(String(trains.length)) + (trains.length === 1 ? ' train' : ' trains') : 'no train right now'}</span></div>`;
      if (!trains.length) return head + prep + stackHtml + '<div class="ham-empty">No merge train right now. PRs that touch the same files queue here and merge one at a time, in order.</div>';
      const body = trains.map(t => {
        const place = stageTrackerTrainPlace(t.mt);
        const stalled = stageTrackerTrainStalledWord(t.mt);
        const base = String(t.mt.id || '').split('#')[0] || 'base';
        const title = `<div class="ham-queue-train${stalled ? ' ham-queue-stalled' : ''}">${stageTrackerTrainIconHtml('ham-train-icon')} ${esc(String(t.repo || ''))} → ${esc(base)} · ${esc(String(place.len))} PRs · head #${esc(String(place.head))}${stalled ? ' · ' + esc(stalled.replace(STAGE_TRACKER_TRAIN_STALLED_LEAD, 'stalled: ')) : ''}</div>`;
        const rows = t.members.map(it => {
          const mt = it.merge_train || {};
          const n = esc(String(it.number || ''));
          const num = it.url ? `<a href="${esc(it.url)}" target="_blank" rel="noopener">#${n}</a>` : `#${n}`;
          const etaAt = !mt.stalled ? stageTrackerTrainEtaAt(mt, nowMs) : 0;
          const eta = etaAt > 0 ? (mt.late ? 'running late' : 'ETA ' + stageTrackerTrainEtaDetail(etaAt, nowMs)) : '';
          const meta = [esc(stageTrackerQueueMemberState(it, nowMs)), esc(eta)].filter(Boolean).join(' · ');
          return `<li><span class="ham-merged-num">${esc(String(mt.position || ''))}. ${num}</span><span class="ham-merged-title" title="${esc(it.title || '')}">${esc(it.title || '')}</span><span class="ham-merged-meta">${meta}</span></li>`;
        }).join('');
        return title + `<ol class="ham-merged-list ham-queue-list">${rows}</ol>`;
      }).join('');
      const foot = '<div class="ham-merged-pop-foot">Hive merges one train member at a time, head first; the rest rebase or update and take the next turn. The ETA is an estimate: the head\u2019s remaining soak, one sweep per PR ahead without a clock, and the wait for the next sweep.</div>';
      return head + prep + stackHtml + body + foot;
    }
    var _stageTrackerQueueItems = [];
    var _stageTrackerPreparationQueues = [];
    var _stageTrackerMergeTrainStacks = [];
    function stageTrackerQueueChip() { return document.getElementById('activity-monitor-queue'); }
    // The visible preparation rail owns preparation context. Keep this
    // popover only for actual ready trains, with the old fallback off-rail.
    function stageTrackerQueueSync(items, nowMs, preparation, stacks) {
      _stageTrackerQueueItems = Array.isArray(items) ? items : [];
      const preparationRail = typeof stageTrackerPreparationInlineRows === 'function';
      _stageTrackerPreparationQueues = !preparationRail && Array.isArray(preparation) ? preparation : [];
      _stageTrackerMergeTrainStacks = Array.isArray(stacks) ? stacks : [];
      const chip = stageTrackerQueueChip();
      if (!chip) return;
      const trains = stageTrackerQueueTrains(_stageTrackerQueueItems);
      const n = trains.reduce((a, t) => a + t.members.length, 0);
      const stalled = trains.some(t => t.mt && t.mt.stalled);
      const prepOwners = _stageTrackerPreparationQueues.filter(q => q.owner && q.owner.state !== 'inactive').length;
      const prepWaiting = _stageTrackerPreparationQueues.reduce((n, q) => n + (q.waiting || []).filter(p => p.state === 'current').length, 0);
      const prepUnverified = _stageTrackerPreparationQueues.reduce((n, q) => n + (q.waiting || []).filter(p => p.state === 'unverified').length, 0);
      const prepSummary = prepOwners + ' front · ' + prepWaiting + ' waiting' + (prepUnverified ? ' · ' + prepUnverified + ' tickets not yet confirmed' : '');
      const prepUnknown = _stageTrackerPreparationQueues.some(q => q.state !== 'observed');
      const stackCount = _stageTrackerMergeTrainStacks.length;
      chip.hidden = !trains.length && !_stageTrackerPreparationQueues.length && !stackCount;
      if (chip.hidden && typeof hamQueueToggle === 'function') hamQueueToggle(false);
      const nEl = chip.querySelector('.ham-queue-n');
      let count = String(n);
      if (_stageTrackerPreparationQueues.length) count = n + ' train PRs · ' + (prepUnknown ? 'merge train unknown' : prepSummary);
      // The separator is unconditional: with no train PRs the count is the
      // bare "0", and dropping the separator there glued the stack count to
      // it ("01 stack").
      if (stackCount) count += ' · ' + stackCount + (stackCount === 1 ? ' stack' : ' stacks');
      if (nEl && nEl.textContent !== count) nEl.textContent = count;
      const title = (trains.length ? 'Merge queue: ' + n + ' PRs in ' + trains.length + (trains.length === 1 ? ' train' : ' trains') + (stalled ? ' · stalled' : '') : 'Merge queue: no ready train') + (_stageTrackerPreparationQueues.length ? ' · merge train: ' + (prepUnknown ? 'state unknown' : prepSummary + ' (not readiness; excludes inactive tickets)') : '') + (stackCount ? ' · ' + stackCount + (stackCount === 1 ? ' base tested as a stack' : ' bases tested as a stack') : '');
      if (chip.title !== title) chip.title = title;
      chip.classList.toggle('ham-queue-stalled', stalled);
      stageTrackerQueuePopDraw(nowMs);
    }
    function stageTrackerQueuePopDraw(nowMs) {
      const pop = document.getElementById('activity-monitor-queue-pop');
      if (!pop) return;
      const sheet = stageTrackerPopSheet('queue');
      if (pop.hidden && !sheet) return;
      const html = stageTrackerQueuePopHtml(_stageTrackerQueueItems, nowMs || Date.now(), _stageTrackerPreparationQueues, _stageTrackerMergeTrainStacks);
      if (sheet) { stageTrackerPopSheetDraw(sheet, html); return; }
      if (pop.innerHTML !== html) pop.innerHTML = html;
    }
    function hamQueueToggle(open) {
      const pop = document.getElementById('activity-monitor-queue-pop');
      const chip = stageTrackerQueueChip();
      if (!pop) return false;
      if (stageTrackerPopSheetPhone()) {
        const sheet = stageTrackerPopSheet('queue');
        const want = typeof open === 'boolean' ? open : !sheet;
        pop.hidden = true;
        if (want && !sheet) {
          if (chip) chip.setAttribute('aria-expanded', 'true');
          stageTrackerPopSheetOpen('queue', 'Merge queue', stageTrackerQueuePopHtml(_stageTrackerQueueItems, Date.now(), _stageTrackerPreparationQueues, _stageTrackerMergeTrainStacks), chip);
        } else if (!want && sheet && sheet.hiveDialogClose) sheet.hiveDialogClose();
        return want;
      }
      const want = typeof open === 'boolean' ? open : !!pop.hidden;
      pop.hidden = !want;
      if (chip) chip.setAttribute('aria-expanded', want ? 'true' : 'false');
      if (want) stageTrackerQueuePopDraw(Date.now());
      return want;
    }
    document.addEventListener('click', function(e) {
      const pop = document.getElementById('activity-monitor-queue-pop');
      if (!pop || pop.hidden) return;
      if (e.target && typeof e.target.closest === 'function' && e.target.closest('#activity-monitor-sticky')) return;
      hamQueueToggle(false);
    });
    document.addEventListener('keydown', function(e) {
      if (e.key !== 'Escape') return;
      const pop = document.getElementById('activity-monitor-queue-pop');
      if (pop && !pop.hidden) { e.preventDefault(); hamQueueToggle(false); const chip = stageTrackerQueueChip(); if (chip && chip.focus) chip.focus({ preventScroll: true }); }
    });
