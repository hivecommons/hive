    /* ---- Provenance: where an item came from (hivecommons/hive#27916) ----
       One small icon, the first thing on the left of every row's head, and
       the card it opens: who opened the item, then who has been on it, newest
       first. The facts are the "Let hive decide" dialog's own: the server
       fills both from itemProvenanceFor (api_repo_item_provenance.go), and
       both draw the opening with stageTrackerProvenanceOpenedHtml and read
       the people with stageTrackerPlanClankers, so they cannot disagree.
       The row carries only the icon. The card is asked for on the first
       hover, focus or tap and kept for a short while. It is appended to the
       body, never to the row: rows are drawn again on every refresh, and the
       card stays open and in place through that. */
    const STAGE_TRACKER_PROVENANCE_ID = 'ham-prov-pop';
    const STAGE_TRACKER_PROVENANCE_FRESH_MS = 30000;
    const STAGE_TRACKER_PROVENANCE_CACHE_MAX = 200;
    const STAGE_TRACKER_PROVENANCE_OPEN_MS = 150;
    const STAGE_TRACKER_PROVENANCE_LEAVE_MS = 250;
    const STAGE_TRACKER_PROVENANCE_PRESS_FOCUS_MS = 1500;
    const STAGE_TRACKER_PROVENANCE_MARGIN = 8;
    const STAGE_TRACKER_PROVENANCE_LOADING = 'Loading…';
    const STAGE_TRACKER_PROVENANCE_FAILED = 'Could not load this. Close it and open it again to retry.';
    const STAGE_TRACKER_PROVENANCE_NONE = 'Nothing is recorded for this item yet.';
    // What a review looked at, in words. A perspective not listed here is
    // left out of the sentence rather than shown as its code.
    const STAGE_TRACKER_PROVENANCE_REVIEWED = {
      correctness: 'for correctness', security: 'for security', style: 'for style',
      'intent-alignment': 'against what was asked', 'docs-currency': 'for docs that need updating',
      plan_match: 'against the plan', final_review: 'in the final review',
    };
    // A claim-ledger record is one of these when a pipeline role made it.
    const STAGE_TRACKER_PROVENANCE_TRAIL = {
      decomposer: 'split it out of a larger issue', spektacular: 'filed it from a design', consolidator: 'grouped it with related issues',
    };

    // Pure: the items a row stands for, each "kind:number": the item itself,
    // and an issue's open pull requests, which are what the dialog decides.
    function stageTrackerProvenanceKey(item, alone) {
      const own = (item.kind === 'pr' ? 'pr' : 'issue') + ':' + (Number(item.number) || 0);
      const prs = alone || typeof stageTrackerNestedOpenPRs !== 'function' ? [] : stageTrackerNestedOpenPRs(item);
      return (item.repo || '') + ' ' + [own].concat(prs.map(pr => 'pr:' + Number(pr.number))).join(',');
    }
    // Pure: the row's icon. alone leaves an issue's pull requests out, where
    // they have an icon of their own.
    function stageTrackerProvenanceIconHtml(item, alone) {
      if (!item || !item.repo || !Number(item.number)) return '';
      return `<button type="button" class="ham-prov" data-ux-tier="beginner" data-ham-prov="${esc(stageTrackerProvenanceKey(item, alone))}" aria-expanded="false" aria-label="${esc('Where ' + item.repo + '#' + Number(item.number) + ' came from')}">${stageTrackerIcon('provenance', 'ham-kind-ico')}</button>`;
    }

    // Pure: " 3 h ago (10:05)" as a time element; '' without a time.
    function stageTrackerProvenanceWhenHtml(at, nowMs) {
      const ms = Date.parse(at || '');
      if (!Number.isFinite(ms)) return '';
      return ` <time class="ham-prov-when" datetime="${esc(new Date(ms).toISOString())}">${esc(stageTrackerRowHistoryAgo(nowMs - ms))} (${esc(stageTrackerRowHistoryClock(ms, nowMs))})</time>`;
    }
    function stageTrackerProvenanceName(login) { return String(login || '').trim().replace(/^@+/, ''); }
    // Pure: who opened the item, as one sentence; '' when it is not known.
    function stageTrackerProvenanceOpenedHtml(opened, nowMs) {
      if (!opened || typeof opened !== 'object') return '';
      const by = stageTrackerProvenanceName(opened.by), agent = stageTrackerProvenanceName(opened.agent);
      let who = by;
      if (opened.kind === 'clanker' && by) who = by + "'s agent";
      else if (agent) who = "the hive's " + agent + ' agent';
      else if (opened.kind === 'hive') who = 'the hive';
      if (!who) return '';
      const model = String(opened.model || '').trim();
      return `<p class="ham-prov-opened">Opened by ${esc(who)}${model ? ', using ' + esc(model) + (opened.at ? ',' : '') : ''}${stageTrackerProvenanceWhenHtml(opened.at, nowMs)}.</p>`;
    }
    // Pure: what one person or agent last did, in words.
    function stageTrackerProvenanceDid(a) {
      if (a.action === 'reviewed') {
        const what = STAGE_TRACKER_PROVENANCE_REVIEWED[a.role];
        return 'reviewed it' + (what ? ' ' + what : '');
      }
      if (a.action === 'fixed') return 'worked on a fix';
      if (a.action === 'claimed') return STAGE_TRACKER_PROVENANCE_TRAIL[a.role] || 'claimed it';
      return '';
    }
    // Pure: one line of the list. Always past tense with its time, so an old
    // fact is never read as what is happening now.
    function stageTrackerProvenanceActorHtml(a, nowMs) {
      const who = stageTrackerProvenanceName(a.login || a.initials);
      const did = stageTrackerProvenanceDid(a);
      const more = (a.head ? ' Commit ' + a.head + '.' : '') + (a.count > 1 ? ' ' + a.count + ' actions in all.' : '');
      return `<li>${stageTrackerPlanActorFace(a, esc)}<span><b>${esc(who)}</b>${did ? ' ' + esc(did) : ' worked on it'}${stageTrackerProvenanceWhenHtml(a.at, nowMs)}.${esc(more)}</span></li>`;
    }
    // Pure: the workers' turns on a pull request, newest first, each with how it
    // ended (hivecommons/hive#28269); '' without any.
    function stageTrackerProvenanceAttemptsHtml(data, nowMs) {
      const list = (data && Array.isArray(data.attempts) ? data.attempts : []).filter(a => a && a.outcome);
      if (!list.length) return '';
      return `<div class="ham-train-pop-length">Attempts to fix it (${list.length})</div><ul>${list.map(a => `<li><span><b>${esc(stageTrackerProvenanceName(a.login) || 'a worker')}</b>${a.model ? ' with ' + esc(a.model) : ''}: ${esc(a.outcome)}${stageTrackerProvenanceWhenHtml(a.at, nowMs)}.</span></li>`).join('')}</ul>`;
    }
    // Pure: one item's provenance; '' when the hive knows nothing about it.
    function stageTrackerProvenanceBodyHtml(data, nowMs) {
      const actors = stageTrackerPlanClankers(data);
      return stageTrackerProvenanceOpenedHtml(data && data.opened, nowMs)
        + (actors.length ? `<div class="ham-train-pop-length">Who has been on this</div><ul>${actors.map(a => stageTrackerProvenanceActorHtml(a, nowMs)).join('')}</ul>` : '')
        + stageTrackerProvenanceAttemptsHtml(data, nowMs);
    }
    // Pure: { repo, items: [{ kind, number }] } of an icon's key.
    function stageTrackerProvenanceParse(key) {
      const cut = String(key || '').lastIndexOf(' ');
      const items = String(key || '').slice(cut + 1).split(',').map(p => { const [kind, n] = p.split(':'); return { kind, number: Number(n) || 0 }; }).filter(it => it.number > 0);
      return { repo: String(key || '').slice(0, Math.max(0, cut)), items };
    }
    // Pure: the card's inside. answers[i] belongs to items[i]: undefined while
    // it loads, { error } when it failed, else the server's answer.
    function stageTrackerProvenanceCardHtml(key, answers, nowMs) {
      const { repo, items } = stageTrackerProvenanceParse(key);
      return items.map((it, i) => {
        const a = answers[i];
        const body = a === undefined ? '' : a.error ? '' : stageTrackerProvenanceBodyHtml(a, nowMs);
        const note = a === undefined ? STAGE_TRACKER_PROVENANCE_LOADING : a.error ? STAGE_TRACKER_PROVENANCE_FAILED : STAGE_TRACKER_PROVENANCE_NONE;
        return `<section><div class="ham-train-pop-head">${it.kind === 'pr' ? 'Pull request' : 'Issue'} ${esc(repo)}#${it.number}</div>${body || `<p class="ham-prov-note">${note}</p>`}</section>`;
      }).join('');
    }

    // ---- the answers ----
    // url → { at, promise, value }. A failure is not kept: the next open asks again.
    const _stageTrackerProvenance = new Map();
    function stageTrackerProvenanceLoad(repo, number, nowMs) {
      const url = '/api/repos/' + repo.split('/').map(encodeURIComponent).join('/') + '/items/' + number + '/provenance';
      const hit = _stageTrackerProvenance.get(url);
      if (hit && nowMs - hit.at < STAGE_TRACKER_PROVENANCE_FRESH_MS) return hit;
      const entry = { at: nowMs, value: undefined, promise: null };
      entry.promise = (async () => {
        try {
          const r = await fetch(url);
          if (!r.ok) throw new Error('HTTP ' + r.status);
          entry.value = await r.json() || {};
        } catch (e) {
          entry.value = { error: true };
          if (_stageTrackerProvenance.get(url) === entry) _stageTrackerProvenance.delete(url);
        }
        return entry.value;
      })();
      _stageTrackerProvenance.delete(url);
      _stageTrackerProvenance.set(url, entry);
      while (_stageTrackerProvenance.size > STAGE_TRACKER_PROVENANCE_CACHE_MAX) _stageTrackerProvenance.delete(_stageTrackerProvenance.keys().next().value);
      return entry;
    }

    // ---- the card ----
    var _stageTrackerProvPop = null;
    var _stageTrackerProvWired = false;
    // Every icon with this key now on the page: an expanded Simple row draws
    // its item twice, and a refresh replaces the nodes.
    function stageTrackerProvenanceTriggers(key) {
      return Array.from(document.querySelectorAll('.ham-prov')).filter(b => b.dataset.hamProv === key);
    }
    function stageTrackerProvenanceMark(p, open) {
      stageTrackerProvenanceTriggers(p.key).forEach(b => {
        b.setAttribute('aria-expanded', open ? 'true' : 'false');
        if (open) b.setAttribute('aria-describedby', STAGE_TRACKER_PROVENANCE_ID); else b.removeAttribute('aria-describedby');
      });
    }
    function stageTrackerProvenanceClose(refocus) {
      const p = _stageTrackerProvPop;
      if (!p) return;
      _stageTrackerProvPop = null;
      clearTimeout(p.timer);
      document.removeEventListener('pointerdown', p.onAway, true);
      document.removeEventListener('keydown', p.onKey, true);
      window.removeEventListener('resize', p.onAway);
      window.removeEventListener('scroll', p.onAway, true);
      p.el.remove();
      stageTrackerProvenanceMark(p, false);
      const trig = refocus ? (p.trigger.isConnected ? p.trigger : stageTrackerProvenanceTriggers(p.key)[0]) : null;
      if (trig) {
        trig._hamProvRefocus = true;
        try { trig.focus({ preventScroll: true }); } finally { trig._hamProvRefocus = false; }
      }
    }
    // Under the icon, or over it when there is no room below. The place is the
    // icon's when the card opened, so a refresh of the list never moves it.
    function stageTrackerProvenancePlace(p) {
      const r = p.rect, gap = STAGE_TRACKER_PROVENANCE_MARGIN;
      const left = Math.max(gap, Math.min(r.left, window.innerWidth - p.el.offsetWidth - gap));
      const below = r.bottom + gap / 2, fits = below + p.el.offsetHeight + gap <= window.innerHeight;
      p.el.style.setProperty('left', left + 'px');
      p.el.style.setProperty('top', Math.max(gap, fits ? below : r.top - p.el.offsetHeight - gap / 2) + 'px');
    }
    function stageTrackerProvenanceFill(p) {
      p.el.innerHTML = stageTrackerProvenanceCardHtml(p.key, p.entries.map(e => e.value), Date.now());
      stageTrackerProvenancePlace(p);
    }
    // Hover opens the card unpinned; focus or a tap pins it.
    function stageTrackerProvenanceOpen(trigger, pin) {
      const key = trigger && trigger.dataset ? trigger.dataset.hamProv : '';
      if (!key) return;
      if (_stageTrackerProvPop && _stageTrackerProvPop.key === key) {
        if (pin) _stageTrackerProvPop.pinned = true;
        clearTimeout(_stageTrackerProvPop.timer);
        return;
      }
      stageTrackerProvenanceClose(false);
      const el = document.createElement('div');
      el.id = STAGE_TRACKER_PROVENANCE_ID;
      el.className = 'ham-train-pop ham-prov-pop'; // the train popover's box
      el.setAttribute('role', 'tooltip');
      el.setAttribute('aria-live', 'polite');
      document.body.appendChild(el);
      const { repo, items } = stageTrackerProvenanceParse(key), now = Date.now();
      const p = { el, key, trigger, rect: trigger.getBoundingClientRect(), pinned: !!pin, timer: 0, entries: items.map(it => stageTrackerProvenanceLoad(repo, it.number, now)) };
      p.onAway = e => {
        const node = e.target && e.target.nodeType === 1 ? e.target : null;
        if (node && el.contains(node)) return; // a long list scrolls inside it
        if (e.type === 'pointerdown' && node && node.closest('.ham-prov') && node.closest('.ham-prov').dataset.hamProv === key) return;
        // The view pin's own correction keeps the rows where they were.
        if (e.type === 'scroll' && typeof hamViewPinSelfScrolling === 'function' && hamViewPinSelfScrolling()) return;
        stageTrackerProvenanceClose(false);
      };
      p.onKey = e => { if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); stageTrackerProvenanceClose(true); } };
      document.addEventListener('pointerdown', p.onAway, true);
      document.addEventListener('keydown', p.onKey, true);
      window.addEventListener('resize', p.onAway);
      window.addEventListener('scroll', p.onAway, true);
      _stageTrackerProvPop = p;
      stageTrackerProvenanceMark(p, true);
      stageTrackerProvenanceFill(p);
      p.entries.forEach(e => { if (e.value === undefined) e.promise.then(() => { if (_stageTrackerProvPop === p) stageTrackerProvenanceFill(p); }); });
    }
    // The pointer left the icon and the card: close after a beat, unless the
    // card is pinned or the pointer is back over either.
    function stageTrackerProvenanceLeave() {
      const p = _stageTrackerProvPop;
      if (!p || p.pinned) return;
      clearTimeout(p.timer);
      p.timer = setTimeout(() => {
        if (_stageTrackerProvPop !== p || p.pinned) return;
        if (p.el.matches(':hover') || stageTrackerProvenanceTriggers(p.key).some(b => b.matches(':hover'))) return;
        stageTrackerProvenanceClose(false);
      }, STAGE_TRACKER_PROVENANCE_LEAVE_MS);
    }
    // One set of listeners for every icon the page draws. A press focuses the
    // icon before its click lands; that focus leaves the opening to the click,
    // so a tap does not open and close in one gesture.
    function stageTrackerProvenanceWire() {
      if (_stageTrackerProvWired || typeof document === 'undefined' || typeof document.addEventListener !== 'function') return;
      _stageTrackerProvWired = true;
      const icon = n => (n && n.closest ? n.closest('.ham-prov') : null);
      let pressed = null, waiting = 0;
      document.addEventListener('pointerover', e => {
        if (e.pointerType === 'touch') return;
        const b = icon(e.target), p = _stageTrackerProvPop;
        clearTimeout(waiting);
        if (b) {
          if (p && p.key === b.dataset.hamProv) stageTrackerProvenanceOpen(b, false);
          else if (!p || !p.pinned) waiting = setTimeout(() => { if (b.isConnected) stageTrackerProvenanceOpen(b, false); }, STAGE_TRACKER_PROVENANCE_OPEN_MS);
        } else if (p && p.el.contains(e.target)) clearTimeout(p.timer);
        else stageTrackerProvenanceLeave();
      });
      document.addEventListener('pointerout', e => { if (!e.relatedTarget) { clearTimeout(waiting); stageTrackerProvenanceLeave(); } });
      document.addEventListener('pointerdown', e => { const b = icon(e.target); pressed = b ? { b, at: Date.now() } : null; });
      document.addEventListener('focusin', e => {
        const b = icon(e.target);
        if (!b || b._hamProvRefocus) return;
        if (pressed && pressed.b === b && Date.now() - pressed.at < STAGE_TRACKER_PROVENANCE_PRESS_FOCUS_MS) return;
        stageTrackerProvenanceOpen(b, true);
      });
      // Focus moved on to something else. A refresh that replaces the row
      // names no new target, and leaves the card open.
      document.addEventListener('focusout', e => {
        const p = _stageTrackerProvPop, to = icon(e.relatedTarget);
        if (p && icon(e.target) && e.relatedTarget && !(to && to.dataset.hamProv === p.key) && !p.el.contains(e.relatedTarget)) stageTrackerProvenanceClose(false);
      });
      document.addEventListener('click', e => {
        const b = icon(e.target), p = _stageTrackerProvPop;
        pressed = null;
        if (!b) return;
        e.preventDefault();
        clearTimeout(waiting);
        if (p && p.key === b.dataset.hamProv && p.pinned) stageTrackerProvenanceClose(false);
        else stageTrackerProvenanceOpen(b, true);
      });
    }
    stageTrackerProvenanceWire();
