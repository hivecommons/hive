    // ── Hive News: the daily newspaper and search over every edition ──
    // GET /api/hive-news/editions carries today's on-demand front page and
    // the archive list; GET /api/hive-news/editions/{date} one published
    // edition; GET /api/hive-news/search?q= stories from every archived
    // edition (hivecommons/hive#28899, spec #28901). Everything renders
    // statically: no part of the page moves while it loads or refreshes
    // (#28901 rule 8).
    const HIVE_NEWS_SEARCH_DEBOUNCE_MS = 300;
    const HIVE_NEWS_HIGHLIGHTS = 4;
    // The section's stylesheet is an asset of its own, asked for here like the
    // Flow panel's (#28692), so the initial HTML shell stays under its 1 MiB
    // budget. Nothing of the section renders before this script runs, so the
    // request is already in flight by the time the first edition is drawn.
    (function () {
      const link = document.createElement('link');
      link.rel = 'stylesheet';
      link.href = '/hive-news.css';
      document.head.appendChild(link);
    })();
    let _hiveNewsData = null;   // {today, editions} from /api/hive-news/editions
    let _hiveNewsError = '';
    let _hiveNewsView = null;   // the edition on the page: today's, or an archived one
    let _hiveNewsViewDate = ''; // '' while today's on-demand page is shown
    let _hiveNewsSearchTimer = null;

    function hiveNewsCanView() {
      // Editions name private repositories, so like the portfolio search
      // the API answers only a merger or the owner.
      return typeof dashboardRoleAtLeast === 'function' ? dashboardRoleAtLeast(window._hiveRole || 'read', 'merger') : window._hiveRole === 'owner';
    }
    function hiveNewsRoleKnown() { return window._hiveRoleSettled === true || window._hiveRole !== undefined; }
    function hiveNewsOnRoleReady() { hiveNewsLoad().catch(console.error); }
    (window._hiveRoleListeners = window._hiveRoleListeners || []).push(hiveNewsOnRoleReady);

    async function hiveNewsLoad() {
      if (!hiveNewsRoleKnown()) return;
      if (!hiveNewsCanView()) { _hiveNewsData = null; renderHiveNews(); return; }
      try {
        const r = await fetch('/api/hive-news/editions');
        const data = await r.json().catch(() => ({}));
        if (!r.ok) { _hiveNewsData = null; _hiveNewsError = data.error || ('HTTP ' + r.status); }
        else {
          _hiveNewsData = data; _hiveNewsError = '';
          if (!_hiveNewsView) { _hiveNewsView = data.today; _hiveNewsViewDate = ''; }
        }
      } catch (e) {
        if (!_hiveNewsData) _hiveNewsError = 'Hive News is unreachable right now.';
      }
      renderHiveNews();
    }
    dashboardScheduleWork('hive-news', hiveNewsLoad).catch(console.error);

    function hiveNewsFormatTime(iso) {
      if (!iso) return '';
      const d = new Date(iso);
      if (isNaN(d.getTime())) return '';
      try { return new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' }).format(d); }
      catch (e) { return d.toISOString(); }
    }

    function hiveNewsItemLink(it) {
      const name = escapeHtml((it.repo || '?') + '#' + it.number);
      // The URL is whatever the hive's own records carried; when the code
      // host path is unknown the item is named without a link rather than
      // guessing one (#28901 rule 1).
      if (it.url) return '<a class="text-accent" href="' + escapeHtml(it.url) + '" target="_blank" rel="noopener">' + name + '</a>';
      return '<span>' + name + '</span>';
    }

    function hiveNewsStoryHtml(story, opts) {
      const links = (story.items || []).map(hiveNewsItemLink).join(' · ');
      const why = story.why_it_matters ? '<p class="hive-news-why">' + escapeHtml(story.why_it_matters) + '</p>' : '';
      return '<article class="hive-news-story' + (opts && opts.lead ? ' hive-news-story--lead' : '') + '" id="hive-news-story-' + escapeHtml(story.id) + '">' +
        '<h4 class="hive-news-headline">' + escapeHtml(story.headline) + '</h4>' +
        '<p class="hive-news-summary">' + escapeHtml(story.summary) + '</p>' + why +
        '<p class="hive-news-links">' + links + '</p>' +
        '</article>';
    }

    function hiveNewsLeadStory(edition) {
      if (!edition || !edition.stories || !edition.stories.length) return null;
      let lead = edition.stories[0];
      for (const s of edition.stories) if (s.items && s.items.length > (lead.items || []).length) lead = s;
      return lead;
    }

    function hiveNewsFrontHtml(edition) {
      if (!edition) {
        return '<p class="hive-news-empty">No edition yet. The first one is published after a day with merged work completes.</p>';
      }
      const onDemand = edition.on_demand ? ' <span class="hive-news-mark">On demand</span>' : '';
      const head = '<div class="hive-news-front-header">' +
        '<span class="hive-news-date">' + escapeHtml(edition.date) + onDemand + '</span>' +
        '<span class="hive-news-generated">Generated from ' + edition.generated_from + ' item' + (edition.generated_from === 1 ? '' : 's') +
        ' at ' + escapeHtml(hiveNewsFormatTime(edition.generated_at)) + '</span></div>';
      const lead = hiveNewsLeadStory(edition);
      const rest = edition.stories.filter(s => s !== lead);
      const highlights = rest.length
        ? '<div class="hive-news-highlights"><h3 class="hive-news-section-title">Highlights</h3>' +
          rest.slice(0, HIVE_NEWS_HIGHLIGHTS).map(s =>
            '<p class="hive-news-highlight"><button type="button" class="hive-news-highlight-link" data-ux-tier="beginner" data-action="hiveNewsScrollToStory" data-arg0="' + escapeHtml(s.id) + '">' +
            escapeHtml(s.headline) + '</button></p>').join('') + '</div>'
        : '';
      return head + (lead ? hiveNewsStoryHtml(lead, { lead: true }) : '') + highlights;
    }

    function hiveNewsSectionHtml(edition, section) {
      const stories = (section.story_ids || [])
        .map(id => edition.stories.find(s => s.id === id))
        .filter(Boolean);
      if (!stories.length) {
        // A repository nothing happened in is still named (#28901).
        if (section.kind === 'repository') {
          return '<div class="hive-news-repo-section"><h3 class="hive-news-section-title">' + escapeHtml(section.title) +
            '</h3><p class="hive-news-empty">Nothing happened here that day.</p></div>';
        }
        return '';
      }
      return '<div class="hive-news-repo-section"><h3 class="hive-news-section-title">' + escapeHtml(section.title) + '</h3>' +
        stories.map(s => hiveNewsStoryHtml(s)).join('') + '</div>';
    }

    function hiveNewsEditionHtml(edition) {
      const sections = (edition.sections || []).map(sec => hiveNewsSectionHtml(edition, sec)).join('');
      return hiveNewsFrontHtml(edition) + (sections ? '<h3 class="hive-news-group-title">Sections</h3>' + sections : '');
    }

    function hiveNewsArchiveHtml(data) {
      const editions = (data && data.editions) || [];
      if (!editions.length) return '';
      const rows = editions.map(e =>
        '<button type="button" class="hive-news-archive-row" data-ux-tier="beginner" data-action="hiveNewsOpenEdition" data-arg0="' + escapeHtml(e.date) + '">' +
        '<span class="hive-news-archive-date">' + escapeHtml(e.date) + '</span>' +
        '<span class="hive-news-archive-headline">' + escapeHtml(e.headline || '') + '</span>' +
        '<span class="hive-news-archive-count">' + e.generated_from + ' item' + (e.generated_from === 1 ? '' : 's') + ' · ' + e.story_count + ' story' + (e.story_count === 1 ? '' : 'ies') + '</span>' +
        '</button>').join('');
      return '<h3 class="hive-news-group-title">Archive</h3><div class="hive-news-archive-list" role="list">' + rows + '</div>';
    }

    function renderHiveNews() {
      const front = document.getElementById('hive-news-front');
      const archive = document.getElementById('hive-news-archive');
      if (!front || !archive) return;
      if (!hiveNewsRoleKnown()) { front.innerHTML = '<p class="hive-news-empty">Loading…</p>'; archive.innerHTML = ''; return; }
      if (!hiveNewsCanView()) {
        front.innerHTML = '<p class="hive-news-empty">Hive News names private projects, so it needs merger or owner access.</p>';
        archive.innerHTML = '';
        return;
      }
      if (_hiveNewsError && !_hiveNewsView) {
        front.innerHTML = '<p class="hive-news-empty">' + escapeHtml(_hiveNewsError) + '</p>';
        archive.innerHTML = '';
        return;
      }
      front.innerHTML = hiveNewsEditionHtml(_hiveNewsView);
      archive.innerHTML = hiveNewsArchiveHtml(_hiveNewsData);
    }

    // hiveNewsOpenEdition shows one published edition on the page.
    async function hiveNewsOpenEdition(date) {
      try {
        const r = await fetch('/api/hive-news/editions/' + encodeURIComponent(date));
        const data = await r.json().catch(() => ({}));
        if (!r.ok) return;
        _hiveNewsView = data; _hiveNewsViewDate = date;
        renderHiveNews();
        ocNavigate('hive-news-section');
        const section = document.getElementById('hive-news-section');
        if (section && typeof sectionToTop === 'function') sectionToTop(section);
      } catch (e) { /* the next load retries */ }
    }

    // hiveNewsScrollToStory jumps to a story on the page (highlight links
    // and search results).
    function hiveNewsScrollToStory(storyId) {
      const el = document.getElementById('hive-news-story-' + storyId);
      if (el) el.scrollIntoView({ block: 'start' });
    }

    // hiveNewsOpenStory opens the story in its edition: the search result's
    // whole point (#28899).
    async function hiveNewsOpenStory(date, storyId) {
      if (_hiveNewsViewDate !== date || !_hiveNewsView) {
        try {
          const r = await fetch('/api/hive-news/editions/' + encodeURIComponent(date));
          const data = await r.json().catch(() => ({}));
          if (!r.ok) return;
          _hiveNewsView = data; _hiveNewsViewDate = date;
          renderHiveNews();
        } catch (e) { return; }
      }
      ocNavigate('hive-news-section');
      // Let the section render and unfold before scrolling to the story.
      setTimeout(function() { hiveNewsScrollToStory(storyId); }, 50);
    }

    function hiveNewsResultHtml(r) {
      const names = (r.matched_names || []).map(escapeHtml).join(' · ');
      return '<button type="button" class="hive-news-result" data-ux-tier="beginner" data-action="hiveNewsOpenStory" data-arg0="' + escapeHtml(r.edition_date) + '" data-arg1="' + escapeHtml(r.story_id) + '">' +
        '<span class="hive-news-result-date">' + escapeHtml(r.edition_date) + '</span>' +
        '<span class="hive-news-result-body">' +
        '<span class="hive-news-result-headline">' + escapeHtml(r.headline) + '</span>' +
        '<span class="hive-news-result-snippet">' + escapeHtml(r.snippet) + '</span>' +
        (names ? '<span class="hive-news-result-names">' + names + '</span>' : '') +
        '</span></button>';
    }

    async function hiveNewsSearch() {
      const input = document.getElementById('hive-news-search');
      const box = document.getElementById('hive-news-results');
      const count = document.getElementById('hive-news-search-count');
      if (!input || !box || !count) return;
      const q = input.value.trim();
      if (!q) { box.hidden = true; box.innerHTML = ''; count.textContent = ''; return; }
      try {
        const r = await fetch('/api/hive-news/search?q=' + encodeURIComponent(q));
        const data = await r.json().catch(() => ({}));
        if (!r.ok) return;
        const results = data.results || [];
        box.innerHTML = results.map(hiveNewsResultHtml).join('') ||
          '<p class="hive-news-empty">No story in any edition matches.</p>';
        box.hidden = false;
        count.textContent = results.length ? results.length + ' stor' + (results.length === 1 ? 'y' : 'ies') : '';
      } catch (e) { /* retry on the next keystroke */ }
    }

    function hiveNewsSearchInput() {
      if (_hiveNewsSearchTimer) clearTimeout(_hiveNewsSearchTimer);
      _hiveNewsSearchTimer = setTimeout(hiveNewsSearch, HIVE_NEWS_SEARCH_DEBOUNCE_MS);
    }
