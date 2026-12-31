    // ---- Hive News: the Feed (hivecommons/hive#28914) -------------------
    // The same news as one list of cards, newest first, across all days:
    // GET /api/news/feed gives a page, and "next" the one after it. Older
    // cards are added below what is on the page. Newer ones never push in:
    // they wait behind a bar that says how many there are, and the reader
    // clicks it.
    const HIVE_NEWS_VIEW_KEY = 'hive.dashboard.newsView';
    const HIVE_NEWS_FEED_POLL_MS = 60 * 1000;
    // How far below the screen the next page is asked for.
    const HIVE_NEWS_FEED_AHEAD_PX = 1200;
    // The card a reader was at, for the reload of a new version: this tab
    // only, and at most this many cards are loaded again to get there.
    const HIVE_NEWS_FEED_PLACE_KEY = 'hive.dashboard.newsFeedPlace';
    const HIVE_NEWS_FEED_PLACE_SAVE_MS = 400;
    const HIVE_NEWS_FEED_RETURN_CARDS = 600;
    const HIVE_NEWS_FEED_RETURN_PAGE = 50;
    const HIVE_NEWS_FEED_SAY = Object.freeze({
      loading: 'Loading older news…',
      end: 'That is all the news there is.',
      none: 'There is no news yet. Finished work and new issues show up here.',
      failed: 'Older news could not be loaded.',
    });
    // keys: the cards on the page. oldest: the time of the last one. tops:
    // where the reader left each view.
    var _hiveNewsFeed = { view: '', keys: new Set(), count: 0, oldest: '', next: '', open: false, busy: false, seq: 0, tops: {}, queued: false, back: false, timer: 0 };

    function hiveNewsFeedScroller() {
      const s = document.getElementById('hive-news-section');
      return s && s.scrollHeight > s.clientHeight + 1 && /auto|scroll/.test(getComputedStyle(s).overflowY) ? s : document.scrollingElement;
    }

    // Scrolls for the reader. The section holds its place against scrolling
    // nobody asked for (js/section-size.js), so it is told first.
    function hiveNewsFeedGo(top) {
      const s = hiveNewsFeedScroller();
      if (!(top > 0) && s.id === 'hive-news-section') { sectionToTop(s); return; }
      sectionScrollIntended();
      s.scrollTop = Math.max(0, top);
    }

    // Pure: one card. A story lists its items; a card about one item links it.
    function hiveNewsCardHTML(card, place) {
      const repos = card.repos || [], items = card.items || [], one = card.kind === 'item' && items.length === 1;
      const id = 'news-card-' + place;
      const link = one ? hiveNewsHref(items[0].url) : '';
      const name = one ? 'Open #' + items[0].number + ' in ' + hiveNewsShortRepo(items[0].repo) : '';
      return '<article class="news-story" tabindex="0" aria-posinset="' + place + '" aria-setsize="-1" aria-labelledby="' + id + '" data-news-card="' + esc(card.key) + '">'
        + '<div class="news-pic">' + (card.picture || '') + hiveNewsPhoto({ photo: card.photo }) + '</div>'
        + hiveNewsPhotoCredit({ photo: card.photo })
        + '<p class="news-kicker"><span>' + esc(card.theme_title) + '</span><span>' + esc(repos.length > 1 ? repos.length + ' projects' : hiveNewsShortRepo(repos[0])) + '</span>'
        + (card.private ? HIVE_NEWS_PRIVATE : '')
        + (card.written_by === 'model' ? HIVE_NEWS_MODEL : '')
        + (one ? '<span>' + esc(HIVE_NEWS_STATES[items[0].state] || items[0].state) + '</span>' : '')
        + '<time datetime="' + esc(card.at) + '">' + esc(formatDashboardDateTime(card.at)) + '</time></p>'
        + '<h4 class="news-headline" id="' + id + '">' + esc(card.headline) + '</h4>'
        + '<p class="news-text">' + esc(card.summary) + '</p>'
        + '<p class="news-why"><strong>Why it matters</strong> ' + esc(card.why) + '</p>'
        + (card.source ? '<p class="news-source"><strong>How we know</strong> ' + esc(card.source) + '</p>' : '')
        + (one ? (link ? '<p class="news-items"><a href="' + esc(link) + '" target="_blank" rel="noopener noreferrer">' + esc(name) + '</a></p>' : '')
          : hiveNewsItemsHTML({ id: card.key, repos, items }))
        + (typeof hiveNewsRFCControls === 'function' ? hiveNewsRFCControls(hiveNewsCardRef(card.key), card.headline) : '') + '</article>';
    }

    // Pure: how many cards of a fresh first page the reader has not got. Only
    // the stretch down to the oldest card on the page counts: below it is
    // older news that scrolling brings. more is true when the page ends
    // before that stretch does.
    function hiveNewsFeedFresh(cards, keys, oldest) {
      const until = Date.parse(oldest) || 0;
      const reach = cards.filter(function(c) { return !keys.has(c.key) && Date.parse(c.at) >= until; });
      return { n: reach.length, more: cards.length > 0 && reach.length === cards.length };
    }

    function hiveNewsFeedParts() {
      const host = document.getElementById('hive-news-feed');
      if (!host) return null;
      if (!host.firstElementChild) {
        host.innerHTML = '<a class="news-feed-skip" href="#hive-news-feed-end" data-ux-tier="beginner" data-action="hiveNewsFeedSkip" data-prevent="1">Skip past the news</a>'
          + '<div class="news-feed-bar" role="status"></div><div class="news-feed-list" role="feed" aria-label="Hive News, newest first" aria-busy="true"></div>'
          + '<p class="news-feed-end" id="hive-news-feed-end" tabindex="-1"></p>';
        host.addEventListener('keydown', hiveNewsFeedKey);
      }
      return { host, bar: host.querySelector('.news-feed-bar'), list: host.querySelector('.news-feed-list'), end: host.querySelector('.news-feed-end') };
    }

    function hiveNewsFeedSay(end, what) {
      end.innerHTML = esc(HIVE_NEWS_FEED_SAY[what])
        + (what === 'failed' ? ' <button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary btn-sm" data-action="hiveNewsFeedMore">Try again</button>' : '');
    }

    // The next page, added below. fresh starts again from the newest card.
    async function hiveNewsFeedMore(fresh, limit) {
      const f = _hiveNewsFeed, p = hiveNewsFeedParts();
      if (!p || (f.busy && fresh !== true) || (f.open && !f.next && fresh !== true)) return false;
      const seq = ++f.seq;
      f.busy = true;
      p.list.setAttribute('aria-busy', 'true');
      hiveNewsFeedSay(p.end, 'loading');
      let page;
      try {
        if (typeof hiveNewsRFCReady === 'function') await hiveNewsRFCReady();
        const ask = new URLSearchParams();
        if (fresh !== true && f.next) ask.set('after', f.next);
        if (typeof limit === 'number') ask.set('limit', limit);
        page = await hiveNewsFetch('/api/news/feed' + (String(ask) ? '?' + ask : ''));
      } catch (err) {
        if (seq === f.seq) { f.busy = false; p.list.setAttribute('aria-busy', 'false'); hiveNewsFeedSay(p.end, 'failed'); }
        return false;
      }
      if (seq !== f.seq) return false;
      if (fresh === true || !f.open) { f.keys = new Set(); f.count = 0; f.oldest = ''; p.list.innerHTML = ''; hiveNewsFeedBar(0); }
      const cards = (page.cards || []).filter(function(c) { return !f.keys.has(c.key); });
      p.list.insertAdjacentHTML('beforeend', cards.map(function(c) { f.keys.add(c.key); f.oldest = c.at; return hiveNewsCardHTML(c, ++f.count); }).join(''));
      f.open = true;
      f.next = page.next || '';
      f.busy = false;
      p.list.setAttribute('aria-busy', 'false');
      hiveNewsFeedSay(p.end, f.next ? 'loading' : f.count ? 'end' : 'none');
      hiveNewsFeedQueue();
      return true;
    }

    function hiveNewsFeedTop() {
      const s = hiveNewsFeedScroller();
      return s === document.scrollingElement ? 0 : s.getBoundingClientRect().top;
    }
    function hiveNewsFeedPlaceSave() {
      const f = _hiveNewsFeed, host = document.getElementById('hive-news-feed');
      f.timer = 0;
      if (f.view !== 'feed' || f.back || !host || !host.getClientRects().length) return;
      const edge = hiveNewsFeedTop();
      const card = Array.from(host.querySelectorAll('[data-news-card]')).find(function(c) { return c.getBoundingClientRect().bottom > edge; });
      const from = card && hiveNewsFeedScroller().scrollTop > 0 ? { key: card.getAttribute('data-news-card'), off: Math.round(card.getBoundingClientRect().top - edge) } : null;
      hivePrefs.session.set(HIVE_NEWS_FEED_PLACE_KEY, from);
    }
    // After a reload: load down to the card the reader was at and put it
    // where it was. A reader who scrolls meanwhile stays where they go.
    async function hiveNewsFeedReturn(place) {
      const f = _hiveNewsFeed, began = performance.now();
      f.back = true;
      try {
        let ok = await hiveNewsFeedMore(true, HIVE_NEWS_FEED_RETURN_PAGE);
        while (ok && !f.keys.has(place.key) && f.next && f.count < HIVE_NEWS_FEED_RETURN_CARDS) ok = await hiveNewsFeedMore(false, HIVE_NEWS_FEED_RETURN_PAGE);
        const card = Array.from(document.querySelectorAll('#hive-news-feed [data-news-card]')).find(function(c) { return c.getAttribute('data-news-card') === place.key; });
        if (card && f.view === 'feed' && card.getClientRects().length && !(sectionReaderScrolledAt() > began)) hiveNewsFeedGo(hiveNewsFeedScroller().scrollTop + card.getBoundingClientRect().top - hiveNewsFeedTop() - (Number(place.off) || 0));
      } finally { f.back = false; }
    }
    // The left menu opens a section at its top; the Feed, once read into,
    // comes back to its card (js/one-section.js).
    function hiveNewsFeedKeepsPlace(page) { return page === 'hive-news-section' && _hiveNewsFeed.view === 'feed' && _hiveNewsFeed.open; }

    // Load while the end of the list is near the screen and the Feed is seen.
    function hiveNewsFeedFill() {
      const f = _hiveNewsFeed, end = f.view === 'feed' && f.open && f.next && !f.busy && !f.back ? document.getElementById('hive-news-feed-end') : null;
      if (end && end.getClientRects().length && end.getBoundingClientRect().top < window.innerHeight + HIVE_NEWS_FEED_AHEAD_PX && !end.querySelector('button')) hiveNewsFeedMore();
    }
    function hiveNewsFeedQueue() {
      if (_hiveNewsFeed.queued || _hiveNewsFeed.view !== 'feed') return;
      if (!_hiveNewsFeed.timer) _hiveNewsFeed.timer = setTimeout(hiveNewsFeedPlaceSave, HIVE_NEWS_FEED_PLACE_SAVE_MS);
      _hiveNewsFeed.queued = true;
      requestAnimationFrame(function() { _hiveNewsFeed.queued = false; hiveNewsFeedFill(); });
    }

    function hiveNewsFeedBar(n, more) {
      const p = hiveNewsFeedParts();
      const html = n ? '<button type="button" data-ux-tier="beginner" class="news-feed-new" data-action="hiveNewsFeedNew">' + n + (more ? '+' : '') + ' new</button>' : '';
      if (p && p.bar.innerHTML !== html) p.bar.innerHTML = html;
    }

    // Looks for newer cards. They are counted, not drawn.
    async function hiveNewsFeedCheck() {
      const f = _hiveNewsFeed;
      if (f.view !== 'feed' || f.busy || f.back) return;
      if (!f.open || !f.count) { await hiveNewsFeedMore(true); return; }
      const seq = f.seq;
      let page;
      try { page = await hiveNewsFetch('/api/news/feed'); } catch (err) { return; }
      if (seq !== f.seq) return;
      const fresh = hiveNewsFeedFresh(page.cards || [], f.keys, f.oldest);
      hiveNewsFeedBar(fresh.n, fresh.more);
    }

    // The reader asked for the new cards: the Feed starts again at the top.
    async function hiveNewsFeedNew() {
      if (!await hiveNewsFeedMore(true)) return;
      const p = hiveNewsFeedParts(), first = p.list.firstElementChild;
      hiveNewsFeedGo(0);
      if (first) first.focus({ preventScroll: true });
    }

    function hiveNewsFeedFocus(el) {
      if (!el) return;
      el.focus({ preventScroll: true });
      el.scrollIntoView({ block: 'start' });
    }
    // Page Down and Page Up go from card to card, Control+End and
    // Control+Home leave the list below and above it.
    function hiveNewsFeedKey(ev) {
      const card = ev.target.closest('[data-news-card]');
      if (!card) return;
      let to = null;
      if (ev.key === 'PageDown') to = card.nextElementSibling || document.getElementById('hive-news-feed-end');
      else if (ev.key === 'PageUp') to = card.previousElementSibling || card;
      else if (ev.ctrlKey && ev.key === 'End') to = document.getElementById('hive-news-feed-end');
      else if (ev.ctrlKey && ev.key === 'Home') to = document.querySelector('.news-views [aria-pressed="true"]');
      if (!to) return;
      ev.preventDefault();
      hiveNewsFeedFocus(to);
    }
    function hiveNewsFeedSkip() {
      hiveNewsFeedFocus(document.getElementById('hive-news-feed-end'));
    }

    // Newspaper or Feed. Each view keeps its own place on the page. keep is
    // false when the page picks the view and not the reader.
    function hiveNewsView(view, keep) {
      const f = _hiveNewsFeed, to = view === 'feed' ? 'feed' : 'paper';
      const paper = document.getElementById('hive-news'), feed = document.getElementById('hive-news-feed');
      if (!paper || !feed || to === f.view) return;
      if (f.view) f.tops[f.view] = hiveNewsFeedScroller().scrollTop;
      f.view = to;
      paper.hidden = to !== 'paper';
      feed.hidden = to !== 'feed';
      document.querySelectorAll('.news-views button').forEach(function(b) { b.setAttribute('aria-pressed', String(b.getAttribute('data-arg0') === to)); });
      if (keep !== false) {
        hivePrefs.set(HIVE_NEWS_VIEW_KEY, to);
        hiveNewsFeedGo(f.tops[to] || 0);
      }
      const place = to === 'feed' && !f.open && keep === false ? hivePrefs.session.get(HIVE_NEWS_FEED_PLACE_KEY, null) : null;
      if (place && typeof place.key === 'string') hiveNewsFeedReturn(place);
      else if (to === 'feed' && !f.open) hiveNewsFeedMore(true); else hiveNewsFeedQueue();
    }

    document.addEventListener('scroll', hiveNewsFeedQueue, { capture: true, passive: true });
    window.addEventListener('resize', hiveNewsFeedQueue);
    dashboardScheduleWork('hive-news-feed', async function() {
      // The controls first: hiveNewsView sets the view switch's pressed
      // state, so the buttons have to be on the page before it runs.
      hiveNewsControls();
      hiveNewsView(hivePrefs.text(HIVE_NEWS_VIEW_KEY), false);
    }).catch(console.error);
    dashboardSetInterval('hive-news-feed', hiveNewsFeedCheck, HIVE_NEWS_FEED_POLL_MS);
    // ---- end Hive News: the Feed ----------------------------------------
