    /* ---- The row behind a linked number (hivecommons/hive#29213) ----
       A row that waits says for what, with a link. Hovering that link, moving
       the keyboard to it or tapping it opens a small card with the linked
       item's own row, drawn by the board's row renderer. Everything comes from
       the payload the board already holds: opening a card asks for nothing.
       The card is appended to the body, never to the row: rows are drawn again
       on every refresh, and the card stays open through that and is painted
       again only when its row changed. Its few styles are mounted from here,
       because the served shell is capped (TestDashboardScriptRealIndexShellBudget). */
    const STAGE_TRACKER_PEEK_ID = 'ham-peek-pop';
    const STAGE_TRACKER_PEEK_OPEN_MS = 150;
    const STAGE_TRACKER_PEEK_LEAVE_MS = 250;
    const STAGE_TRACKER_PEEK_MARGIN = 8;
    const STAGE_TRACKER_PEEK_TITLES_MAX = 2000;
    const STAGE_TRACKER_PEEK_STYLE = '.ham-peek-pop { width: min(56em, calc(100vw - 16px)); }'
      + ' .ham-peek-pop .ham-row { padding: var(--sp-1) 0; }'
      + ' .ham-peek-pop .ham-row:hover { background: none; }'
      + ' .ham-peek-pop .ham-row-head { flex-wrap: wrap; } .ham-peek-pop .ham-row-head .ham-row-title { flex: 1 1 100%; }'
      + ' .ham-peek-note { margin: 0 0 var(--sp-1); font-size: var(--fs-xs); color: var(--muted); }'
      + ' a.ham-ref[data-ham-peek][aria-expanded="true"] { color: var(--text); text-decoration: underline; }';
    // What a preview leaves out: every control. It is a look, not a second row.
    const STAGE_TRACKER_PEEK_DROP = '.ham-row-tools, .ham-prov, .ham-simple-more, .ham-simple-act, .ham-lead-act, .ham-kebab, .ham-row-history, .ham-notes-btn, .ham-notes';

    // Pure: do two repository names mean the same one? The payload may leave
    // the owner out.
    function stageTrackerPeekSameRepo(a, b) {
      const x = String(a || '').toLowerCase(), y = String(b || '').toLowerCase();
      return x === y || (!!x && !!y && (x.endsWith('/' + y) || y.endsWith('/' + x)));
    }
    // Pure: { repo, number } of a link's key ("owner/repo#12"), null for none.
    function stageTrackerPeekParse(key) {
      const m = /^(.*)#(\d+)$/.exec(String(key || ''));
      return m ? { repo: m[1], number: Number(m[2]) } : null;
    }
    // Pure: the row that shows the item: { item, nested }. An item with a row
    // of its own is that row; one drawn inside another row (a pull request
    // under its issue, an issue its pull request closes) is the row it is in,
    // nested true. null when no row shows it.
    function stageTrackerPeekRow(items, repo, number) {
      const is = (r, n) => Number(n) === number && stageTrackerPeekSameRepo(r, repo);
      const hit = stageTrackerRowSet(items, 'all').find(r => r.members.some(m => is(m.repo, m.number)));
      if (hit) return { item: hit.item, nested: !is(hit.item.repo, hit.item.number) };
      const list = items || [];
      const own = list.find(it => it && is(it.repo, it.number));
      if (own) return { item: own, nested: false };
      const holds = (it, field) => (Array.isArray(it[field]) ? it[field] : []).some(x => x && is(it.repo, x.number));
      const host = list.find(it => it && (holds(it, 'linked_prs') || holds(it, 'linked_issues')));
      return host ? { item: host, nested: true } : null;
    }
    // Titles the board has shown since the page loaded, by "repo#number": an
    // item that closed has left the payload, and its title with it.
    const _stageTrackerPeekTitles = new Map();
    function stageTrackerPeekRemember(items) {
      const put = (repo, x) => { if (x && x.title && Number(x.number)) _stageTrackerPeekTitles.set(String(repo || '').toLowerCase() + '#' + Number(x.number), String(x.title)); };
      for (const it of items || []) {
        if (!it) continue;
        put(it.repo, it);
        for (const x of (it.linked_prs || []).concat(it.linked_issues || [])) put(it.repo, x);
      }
      for (const key of _stageTrackerPeekTitles.keys()) {
        if (_stageTrackerPeekTitles.size <= STAGE_TRACKER_PEEK_TITLES_MAX) break;
        _stageTrackerPeekTitles.delete(key);
      }
    }
    // Pure: { title, state } of an item with no row, as far as the board knows.
    function stageTrackerPeekFacts(d, repo, number, nowMs) {
      const is = e => e && Number(e.number) === number && stageTrackerPeekSameRepo(e.repo, repo);
      const ago = at => { const ms = Date.parse(at || ''); return ms ? ' ' + stageTrackerShortAgo(nowMs - ms) + ' ago' : ''; };
      let title = '';
      for (const [key, t] of _stageTrackerPeekTitles) { const k = stageTrackerPeekParse(key); if (is(k)) title = t; }
      const merged = (d.recently_merged || []).concat(d.merged_24h || []).find(is);
      const closed = (d.recently_closed || []).find(is);
      const named = (d.items || []).map(it => it && it.blocked_on_pr).find(is);
      const word = String((named && named.state) || '').toLowerCase();
      const state = merged ? 'Merged' + ago(merged.merged_at) + '.' : closed ? 'Closed' + ago(closed.closed_at) + '.'
        : word ? word.charAt(0).toUpperCase() + word.slice(1) + '. It has no row on this board.' : 'It has no row on this board: it is closed, or the hive does not track it.';
      return { title, state };
    }
    // The card's inside for a link's key; url is where the link goes.
    function stageTrackerPeekHtml(key, url, nowMs) {
      const at = stageTrackerPeekParse(key);
      const d = stageTrackerTerminalView(_stageTracker, nowMs);
      if (!at || !d || !Array.isArray(d.items)) return '';
      const row = stageTrackerPeekRow(d.items, at.repo, at.number);
      const link = `<a class="ham-ref" href="${esc(url)}" target="_blank" rel="noopener">#${at.number}</a>`;
      if (!row) {
        const f = stageTrackerPeekFacts(d, at.repo, at.number, nowMs);
        return `<p class="ham-peek-note">${link}${f.title ? ' ' + esc(f.title) : ''}</p><p class="ham-peek-note">${esc(f.state)}</p>`;
      }
      const ctx = Object.assign({}, _stageTrackerFilterCtx, { nowMs, items: d.items, moves: {}, shared: null, prevRow: null, nextRow: null, simpleTrain: '', peek: true });
      const html = (stageTrackerSimpleOn() ? stageTrackerSimpleRowHtml : stageTrackerRowHtml)(row.item, d.stages || [], ctx);
      return (row.nested ? `<p class="ham-peek-note">${link} is part of this row:</p>` : '') + html;
    }

    // ---- the card ----
    var _stageTrackerPeek = null;
    var _stageTrackerPeekQuiet = '';
    var _stageTrackerPeekWired = false;
    function stageTrackerPeekRowKey(link) {
      const row = link.closest('[data-ham-key]');
      return row ? row.dataset.hamKey : '';
    }
    // The open card's link as the page draws it now: a refresh replaces nodes.
    function stageTrackerPeekLink(p) {
      if (p.link.isConnected) return p.link;
      return Array.from(document.querySelectorAll('[data-ham-peek]')).find(a => a.dataset.hamPeek === p.key && stageTrackerPeekRowKey(a) === p.row) || null;
    }
    function stageTrackerPeekMark(link, open) {
      if (!link) return;
      link.setAttribute('aria-expanded', open ? 'true' : 'false');
      if (open) link.setAttribute('aria-describedby', STAGE_TRACKER_PEEK_ID); else link.removeAttribute('aria-describedby');
    }
    // Under the link, or over it when there is no room below, always inside
    // the window.
    function stageTrackerPeekPlace(p, link) {
      const r = link.getBoundingClientRect(), gap = STAGE_TRACKER_PEEK_MARGIN, h = p.el.offsetHeight;
      const left = Math.max(gap, Math.min(r.left, window.innerWidth - p.el.offsetWidth - gap));
      const below = r.bottom + gap / 2, above = r.top - h - gap / 2;
      const top = below + h + gap <= window.innerHeight ? below : above >= gap ? above : Math.max(gap, window.innerHeight - h - gap);
      p.el.style.setProperty('left', left + 'px');
      p.el.style.setProperty('top', top + 'px');
    }
    function stageTrackerPeekFill(p, html) {
      if (p.html === html) return false;
      p.html = html;
      p.el.innerHTML = html;
      p.el.querySelectorAll(STAGE_TRACKER_PEEK_DROP).forEach(n => n.remove());
      // A control whose words are part of the row keeps the words only.
      p.el.querySelectorAll('button').forEach(b => {
        const s = document.createElement('span');
        s.className = b.className;
        Array.from(b.childNodes).forEach(n => s.appendChild(n));
        b.parentNode.insertBefore(s, b);
        b.remove();
      });
      p.el.querySelectorAll('[id], [tabindex], [data-action], [data-ham-peek], [data-ham-prs]').forEach(n => ['id', 'tabindex', 'data-action', 'data-ham-peek', 'data-ham-prs'].forEach(a => n.removeAttribute(a)));
      return true;
    }
    function stageTrackerPeekClose(refocus) {
      const p = _stageTrackerPeek;
      if (!p) return;
      _stageTrackerPeek = null;
      clearTimeout(p.timer);
      const link = stageTrackerPeekLink(p);
      stageTrackerPeekMark(link, false);
      const inside = p.el.contains(document.activeElement);
      p.el.remove();
      if (refocus && inside && link) link.focus({ preventScroll: true });
    }
    // Hover opens the card unpinned; the keyboard or a tap pins it.
    function stageTrackerPeekOpen(link, pin) {
      const key = link.dataset.hamPeek, row = stageTrackerPeekRowKey(link);
      const was = _stageTrackerPeek;
      if (was && was.key === key && was.row === row) {
        if (pin) was.pinned = true;
        clearTimeout(was.timer);
        return;
      }
      stageTrackerPeekClose(false);
      const html = stageTrackerPeekHtml(key, link.getAttribute('href'), Date.now());
      if (!html) return;
      if (!document.getElementById(STAGE_TRACKER_PEEK_ID + '-style')) {
        const style = document.createElement('style');
        style.id = STAGE_TRACKER_PEEK_ID + '-style';
        style.textContent = STAGE_TRACKER_PEEK_STYLE;
        document.head.appendChild(style);
      }
      const el = document.createElement('div');
      el.id = STAGE_TRACKER_PEEK_ID;
      el.className = 'ham-train-pop ham-peek-pop'; // the train popover's box
      el.setAttribute('role', 'group');
      el.setAttribute('aria-label', 'The row of ' + key);
      document.body.appendChild(el);
      const p = _stageTrackerPeek = { el, key, row, link, url: link.getAttribute('href'), html: '', pinned: !!pin, timer: 0 };
      stageTrackerPeekFill(p, html);
      stageTrackerPeekMark(link, true);
      stageTrackerPeekPlace(p, link);
    }
    // After every drawing of the board: the same card, painted again only when
    // its row changed. A link that left the page takes its card along, unless
    // the reader is on the card.
    function stageTrackerPeekSync() {
      const p = _stageTrackerPeek;
      if (_stageTracker) stageTrackerPeekRemember(_stageTracker.items);
      if (!p) return;
      const link = stageTrackerPeekLink(p);
      const onCard = p.el.matches(':hover') || p.el.contains(document.activeElement);
      if (!link && !onCard) { stageTrackerPeekClose(false); return; }
      if (link) { p.link = link; stageTrackerPeekMark(link, true); }
      const html = stageTrackerPeekHtml(p.key, p.url, Date.now());
      if (html && !p.el.contains(document.activeElement)) stageTrackerPeekFill(p, html);
      if (link && !onCard) stageTrackerPeekPlace(p, link);
    }
    // The pointer left the link and the card: close after a beat, unless the
    // card is pinned or the pointer is back over either.
    function stageTrackerPeekLeave() {
      const p = _stageTrackerPeek;
      if (!p || p.pinned) return;
      clearTimeout(p.timer);
      p.timer = setTimeout(() => {
        if (_stageTrackerPeek !== p || p.pinned) return;
        const link = stageTrackerPeekLink(p);
        if (p.el.matches(':hover') || (link && link.matches(':hover'))) return;
        stageTrackerPeekClose(false);
      }, STAGE_TRACKER_PEEK_LEAVE_MS);
    }
    // One set of listeners for every link the board draws.
    function stageTrackerPeekWire() {
      if (_stageTrackerPeekWired || typeof document === 'undefined' || typeof document.addEventListener !== 'function' || typeof window === 'undefined' || typeof window.addEventListener !== 'function') return;
      _stageTrackerPeekWired = true;
      const linkOf = n => (n && n.closest ? n.closest('[data-ham-peek]') : null);
      let touch = false, waiting = 0;
      document.addEventListener('pointerover', e => {
        if (e.pointerType === 'touch') return;
        const a = linkOf(e.target), p = _stageTrackerPeek;
        clearTimeout(waiting);
        if (!a) {
          if (p && p.el.contains(e.target)) clearTimeout(p.timer); else { _stageTrackerPeekQuiet = ''; stageTrackerPeekLeave(); }
          return;
        }
        // Escape closed this one: it stays closed until the pointer moves on.
        if (_stageTrackerPeekQuiet === a.dataset.hamPeek) return;
        if (p && p.key === a.dataset.hamPeek && p.row === stageTrackerPeekRowKey(a)) { clearTimeout(p.timer); return; }
        stageTrackerPeekLeave();
        waiting = setTimeout(() => { if (a.isConnected) stageTrackerPeekOpen(a, false); }, STAGE_TRACKER_PEEK_OPEN_MS);
      });
      document.addEventListener('pointerout', e => { if (!e.relatedTarget) { clearTimeout(waiting); stageTrackerPeekLeave(); } });
      document.addEventListener('pointerdown', e => {
        touch = e.pointerType === 'touch';
        const p = _stageTrackerPeek, a = linkOf(e.target);
        if (p && !p.el.contains(e.target) && !(a && a.dataset.hamPeek === p.key && stageTrackerPeekRowKey(a) === p.row)) stageTrackerPeekClose(false);
      }, true);
      // A tap opens the card, a second one closes it; the link in the card
      // opens the item. With a mouse the link stays a link.
      document.addEventListener('click', e => {
        const a = linkOf(e.target);
        clearTimeout(waiting);
        if (!a || !touch) return;
        e.preventDefault();
        e.stopPropagation();
        const p = _stageTrackerPeek;
        if (p && p.link === a) stageTrackerPeekClose(false); else stageTrackerPeekOpen(a, true);
      }, true);
      // Keyboard focus only: a click focuses the link too, and coming back to
      // the window focuses it again.
      document.addEventListener('focusin', e => {
        const a = linkOf(e.target);
        if (!a) { if (!_stageTrackerPeek) _stageTrackerPeekQuiet = ''; return; }
        if (_stageTrackerPeekQuiet !== a.dataset.hamPeek && a.matches(':focus-visible')) stageTrackerPeekOpen(a, true);
      });
      // Focus moved on to something else. A refresh that replaces the row
      // names no new target, and leaves the card open.
      document.addEventListener('focusout', e => {
        const p = _stageTrackerPeek, to = e.relatedTarget;
        if (!p || !to || p.el.contains(to) || linkOf(to) === stageTrackerPeekLink(p)) return;
        if (linkOf(e.target) || p.el.contains(e.target)) stageTrackerPeekClose(false);
      });
      document.addEventListener('keydown', e => {
        touch = false;
        clearTimeout(waiting);
        if (e.key !== 'Escape' || !_stageTrackerPeek) return;
        e.preventDefault();
        e.stopPropagation();
        _stageTrackerPeekQuiet = _stageTrackerPeek.key;
        stageTrackerPeekClose(true);
      }, true);
      // The page moved under the card: it follows its link, and closes when
      // the link is out of sight. Its own list scrolls inside it.
      const moved = e => {
        const p = _stageTrackerPeek;
        if (!p || (e.target && e.target.nodeType === 1 && p.el.contains(e.target))) return;
        const link = stageTrackerPeekLink(p), r = link && link.getBoundingClientRect();
        if (!r || r.bottom < 0 || r.top > window.innerHeight) stageTrackerPeekClose(false); else stageTrackerPeekPlace(p, link);
      };
      window.addEventListener('resize', moved);
      window.addEventListener('scroll', moved, true);
    }
    stageTrackerPeekWire();
