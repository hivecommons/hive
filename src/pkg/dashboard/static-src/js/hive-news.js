    // ---- Hive News (hivecommons/hive#28901) -----------------------------
    // The daily newspaper: GET /api/news gives the newest edition and the
    // archive, GET /api/news/YYYY/MM/DD one past day, and
    // GET /api/news/search?q=&project=&theme= searches every stored edition (#28899). An
    // edition never changes once it is published, so the page is only drawn
    // again when a newer one is out and the reader is on the front page: a
    // refresh moves nothing.
    const HIVE_NEWS_POLL_MS = 10 * 60 * 1000;
    // Stories of a theme shown before "Show more".
    const HIVE_NEWS_THEME_STORIES = 6;
    const HIVE_NEWS_STATES = Object.freeze({ merged: 'finished', open: 'being worked on', reported: 'reported' });
    const HIVE_NEWS_PRIVATE = '<span class="news-private" title="This story uses text from a private project. Do not share it outside your team.">🔒 private</span>';
    // shown is the date on the page; follow is true while it is the newest.
    var _hiveNews = { archive: [], shown: '', follow: true, seq: 0, nextAt: '', html: '', art: {} };
    // The stylesheet is a served file of its own, like the Flow panel's
    // (#28792): the 1 MiB initial-HTML budget (#23619) has no room for a
    // section's CSS inline, so the sheet is added when the news first loads.
    const HIVE_NEWS_STYLE = '/hive-news.css';
    var _hiveNewsStyleAsked = false;
    function hiveNewsStyle() {
      if (_hiveNewsStyleAsked) return;
      _hiveNewsStyleAsked = true;
      const link = document.createElement('link');
      link.rel = 'stylesheet';
      link.href = HIVE_NEWS_STYLE;
      document.head.appendChild(link);
    }

    // The controls above the paper — how to read the news, the search box
    // and the narrowing lists (#28978) — are drawn here, not served in the
    // initial HTML: they work only once this script runs, and the 1 MiB
    // budget that HTML is capped at (#23619) has no room for them, the same
    // trade the stylesheet makes above. The markup is what the static page
    // carried, ids, classes and actions included, so the sheet and the
    // action delegation see the same elements either way, and it is drawn
    // once, before the results box it stands above.
    function hiveNewsControls() {
      hiveNewsStyle();
      const anchor = document.getElementById('hive-news-results');
      if (!anchor || typeof anchor.insertAdjacentHTML !== 'function' || document.getElementById('hive-news-search')) return;
      anchor.insertAdjacentHTML('beforebegin',
        '<div class="news-views" role="group" aria-label="How to read the news">'
        + '<button type="button" data-ux-tier="beginner" data-action="hiveNewsView" data-arg0="paper" aria-pressed="true">Newspaper</button>'
        + '<button type="button" data-ux-tier="beginner" data-action="hiveNewsView" data-arg0="feed" aria-pressed="false">Feed</button></div>'
        + '<div class="hive-news-search-row">'
        + '<label for="hive-news-search" class="hive-news-search-label">Search</label>'
        + '<input id="hive-news-search" class="hive-news-search" type="search" placeholder="Search every edition…" autocomplete="off" data-ux-tier="beginner" data-input-action="hiveNewsSearchInput" aria-controls="hive-news-results">'
        + '<span id="hive-news-search-count" class="hive-news-search-count" aria-live="polite"></span></div>'
        + '<div id="hive-news-narrow" class="hive-news-narrow" role="group" aria-label="Narrow the results" hidden>'
        + '<label for="hive-news-project" class="hive-news-search-label">Project</label>'
        + '<select id="hive-news-project" class="hive-news-select" data-ux-tier="beginner" data-change-action="hiveNewsSearchInput"><option value="">All projects</option></select>'
        + '<button type="button" id="hive-news-project-clear" class="hive-news-clear" data-ux-tier="beginner" data-action="hiveNewsClearNarrow" data-arg0="project" hidden>Clear project</button>'
        + '<label for="hive-news-theme" class="hive-news-search-label">Theme</label>'
        + '<select id="hive-news-theme" class="hive-news-select" data-ux-tier="beginner" data-change-action="hiveNewsSearchInput"><option value="">All themes</option></select>'
        + '<button type="button" id="hive-news-theme-clear" class="hive-news-clear" data-ux-tier="beginner" data-action="hiveNewsClearNarrow" data-arg0="theme" hidden>Clear theme</button></div>');
    }

    function hiveNewsPlural(n, one, many) { return n + ' ' + (n === 1 ? one : many); }
    // Noon, so that no time zone turns the edition's date into the day before.
    // Dates go through the shared dashboard timezone helper so an edition
    // follows the display timezone the reader picked, like every other date.
    function hiveNewsDate(date, options) {
      return formatDashboardDateTime(date + 'T12:00:00', options || { weekday: 'long', year: 'numeric', month: 'long', day: 'numeric' });
    }
    function hiveNewsShortRepo(repo) { return String(repo || '').split('/').pop(); }
    function hiveNewsHref(url) { return /^https?:\/\//i.test(String(url || '')) ? String(url) : ''; }
    function hiveNewsStoryDomId(id) { return 'news-story-' + String(id || '').replace(/[^a-z0-9-]/g, ''); }

    function hiveNewsItemsHTML(story) {
      const many = (story.repos || []).length > 1;
      const rows = (story.items || []).map(function(it) {
        const href = hiveNewsHref(it.url);
        const text = esc((many ? hiveNewsShortRepo(it.repo) + ' ' : '') + '#' + it.number + ' ' + it.title);
        return '<li>' + (href ? '<a href="' + esc(href) + '" target="_blank" rel="noopener noreferrer">' + text + '</a>' : text)
          + ' <span class="news-state">' + esc(HIVE_NEWS_STATES[it.state] || it.state) + '</span></li>';
      });
      return '<details class="news-items" data-keep="news:items:' + esc(story.id) + '"><summary>Read the ' + (rows.length === 1 ? 'item' : rows.length + ' items') + ' behind this story</summary><ul>' + rows.join('') + '</ul></details>';
    }

    // Pictures, section signs and "How we know" lines come drawn and escaped
    // from the hive (pkg/hivenews/picture.go, hivecommons/hive#28912).
    function hiveNewsArt(kind, key) {
      const set = _hiveNews.art[kind] || {};
      return Object.prototype.hasOwnProperty.call(set, key) ? set[key] : '';
    }

    function hiveNewsStoryHTML(story, titles, place) {
      const repos = story.repos || [];
      const where = repos.length > 1 ? repos.length + ' projects' : hiveNewsShortRepo(repos[0]);
      const lock = story.private ? HIVE_NEWS_PRIVATE : '';
      const source = hiveNewsArt('sources', story.id);
      return '<article class="news-story' + (place ? ' news-' + place : '') + '" id="' + hiveNewsStoryDomId(story.id) + '" tabindex="-1">'
        + hiveNewsArt('pictures', story.id)
        + '<p class="news-kicker"><span>' + esc(titles[story.theme] || 'News') + '</span><span>' + esc(where) + '</span>' + lock + '</p>'
        + '<h4 class="news-headline">' + esc(story.headline) + '</h4>'
        + '<p class="news-text">' + esc(story.summary) + '</p>'
        + '<p class="news-why"><strong>Why it matters</strong> ' + esc(story.why) + '</p>'
        + (source ? '<p class="news-source"><strong>How we know</strong> ' + esc(source) + '</p>' : '')
        + hiveNewsItemsHTML(story) + '</article>';
    }

    function hiveNewsThemesHTML(e, byId, titles, front) {
      return (e.themes || []).map(function(t) {
        const ids = (t.stories || []).filter(function(id) { return byId[id] && !front[id]; });
        if (!ids.length) return '';
        const cards = function(list) { return '<div class="news-grid">' + list.map(function(id) { return hiveNewsStoryHTML(byId[id], titles); }).join('') + '</div>'; };
        const rest = ids.slice(HIVE_NEWS_THEME_STORIES);
        return '<section class="news-section"><h3 class="news-section-title">' + hiveNewsArt('signs', t.theme) + esc(t.title) + '</h3>' + cards(ids.slice(0, HIVE_NEWS_THEME_STORIES))
          + (rest.length ? '<details class="news-more" data-keep="news:more:' + esc(t.theme) + '"><summary>Show ' + hiveNewsPlural(rest.length, 'more story', 'more stories') + '</summary>' + cards(rest) + '</details>' : '') + '</section>';
      }).join('');
    }

    function hiveNewsCountsText(c, late) {
      c = c || {};
      const parts = [hiveNewsPlural(c.merged || 0, 'change finished', 'changes finished')];
      if (!late) parts.push((c.open || 0) + ' being worked on', hiveNewsPlural(c.reported || 0, 'new issue', 'new issues'));
      return parts.join(' · ');
    }

    // Under a project's own name a headline does not repeat it.
    function hiveNewsUnder(name, headline) {
      return headline.indexOf(name + ': ') === 0 ? headline.slice(name.length + 2) : headline;
    }

    function hiveNewsReposHTML(e, byId) {
      const busy = [], quiet = [];
      (e.repos || []).forEach(function(r) { (r.stories && r.stories.length ? busy : quiet).push(r); });
      if (!busy.length && !quiet.length) return '';
      const rows = busy.map(function(r) {
        const name = hiveNewsShortRepo(r.repo);
        const links = r.stories.filter(function(id) { return byId[id]; }).map(function(id) {
          return '<li><button type="button" data-ux-tier="beginner" class="news-jump" data-action="hiveNewsJump" data-arg0="' + esc(id) + '">' + esc(hiveNewsUnder(name, byId[id].headline)) + '</button></li>';
        }).join('');
        return '<section class="news-repo"><h4 class="news-repo-name">' + esc(name) + (r.private ? ' <span class="news-private">🔒 private</span>' : '') + '</h4>'
          + '<p class="news-repo-counts">' + esc(hiveNewsCountsText(r.counts, e.late)) + '</p><ul>' + links + '</ul></section>';
      }).join('');
      const none = quiet.length ? '<p class="news-note">No news from: ' + quiet.map(function(r) { return esc(hiveNewsShortRepo(r.repo)); }).join(', ') + '.</p>' : '';
      return '<section class="news-section"><h3 class="news-section-title">Project by project</h3><div class="news-repos">' + rows + '</div>' + none + '</section>';
    }

    // Year, then month, then day; the period on the page is open.
    function hiveNewsArchiveHTML(archive, shown) {
      const years = [];
      (archive || []).forEach(function(line) {
        const y = line.date.slice(0, 4), m = line.date.slice(0, 7);
        let year = years.find(function(v) { return v.key === y; });
        if (!year) years.push(year = { key: y, months: [] });
        let month = year.months.find(function(v) { return v.key === m; });
        if (!month) year.months.push(month = { key: m, days: [] });
        month.days.push(line);
      });
      const open = function(key) { return shown.indexOf(key) === 0 ? ' open' : ''; };
      const day = function(line) {
        const on = line.date === shown;
        return '<li><button type="button" data-ux-tier="beginner" class="news-day" data-action="hiveNewsOpen" data-arg0="' + esc(line.date) + '"' + (on ? ' aria-current="date"' : '') + '>'
          + '<span class="news-day-date">' + esc(hiveNewsDate(line.date, { weekday: 'short', day: 'numeric' })) + '</span><span class="news-day-head">' + esc(line.headline) + '</span></button></li>';
      };
      return years.map(function(y) {
        return '<details data-keep="news:archive:' + y.key + '"' + open(y.key) + '><summary>' + esc(y.key) + '</summary>' + y.months.map(function(m) {
          return '<details class="news-month" data-keep="news:archive:' + m.key + '"' + open(m.key) + '><summary>' + esc(hiveNewsDate(m.key + '-01', { month: 'long' })) + '</summary><ul>' + m.days.map(day).join('') + '</ul></details>';
        }).join('') + '</details>';
      }).join('');
    }

    function hiveNewsHTML(e, archive) {
      const byId = {}, titles = {}, front = {};
      _hiveNews.art = e.art || {};
      (e.stories || []).forEach(function(s) { byId[s.id] = s; });
      (e.themes || []).forEach(function(t) { titles[t.theme] = t.title; });
      [e.lead].concat(e.highlights || []).forEach(function(id) { front[id] = true; });
      const at = archive.findIndex(function(l) { return l.date === e.date; });
      const step = function(i, label, name) {
        const to = at >= 0 && archive[i] ? archive[i].date : '';
        return '<button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary btn-sm" data-action="hiveNewsOpen" data-arg0="' + esc(to) + '" aria-label="' + name + '"' + (to ? '' : ' disabled') + '>' + label + '</button>';
      };
      const lead = byId[e.lead];
      const high = (e.highlights || []).filter(function(id) { return byId[id]; });
      return '<header class="news-masthead"><h3 class="news-title" id="news-title" tabindex="-1">' + esc(hiveNewsDate(e.date)) + '</h3>'
        + '<nav class="news-nav" aria-label="Editions">' + step(at + 1, '← Day before', 'Open the edition before this one') + step(at - 1, 'Day after →', 'Open the edition after this one') + '</nav>'
        + '<p class="news-made">Generated from ' + hiveNewsPlural(e.generated_from || 0, 'item', 'items') + ' at ' + esc(formatDashboardDateTime(e.generated_at))
        + '. It covers ' + esc(formatDashboardDateTime(e.start)) + ' to ' + esc(formatDashboardDateTime(e.end)) + '.</p></header>'
        + '<div class="news-page"><div class="news-main">'
        + '<div class="news-overview"><p class="news-overview-head">' + esc(e.headline) + '</p><p class="news-text">' + esc(e.overview) + '</p></div>'
        + (lead ? hiveNewsStoryHTML(lead, titles, 'lead') : '')
        + (high.length ? '<section class="news-section"><h3 class="news-section-title">Highlights</h3><div class="news-grid">' + high.map(function(id) { return hiveNewsStoryHTML(byId[id], titles); }).join('') + '</div></section>' : '')
        + hiveNewsThemesHTML(e, byId, titles, front) + hiveNewsReposHTML(e, byId)
        + '</div><aside class="news-archive" aria-label="Past editions"><h3 class="news-section-title">Past editions</h3>' + hiveNewsArchiveHTML(archive, e.date) + '</aside></div>';
    }

    function hiveNewsNote(text, role) { return '<p class="news-note" role="' + (role || 'status') + '">' + esc(text) + '</p>'; }

    // Text that is already on the page is not drawn again.
    function hiveNewsPut(host, html) {
      if (html === _hiveNews.html) return;
      _hiveNews.html = html;
      host.innerHTML = html;
    }

    function hiveNewsShow(e) {
      const host = document.getElementById('hive-news');
      if (!host) return;
      refreshSectionCardShell('hive-news-section');
      if (!e) {
        _hiveNews.shown = '';
        hiveNewsPut(host, hiveNewsNote('There is no edition yet. The first one comes out ' + (_hiveNews.nextAt ? 'at ' + formatDashboardDateTime(_hiveNews.nextAt) + ' or a few minutes after the hive has read your projects' : 'soon') + '.'));
        return;
      }
      _hiveNews.shown = e.date;
      hiveNewsPut(host, hiveNewsHTML(e, _hiveNews.archive));
      setSectionSummary('hive-news-section', hiveNewsDate(e.date, { month: 'short', day: 'numeric' }) + ' · ' + e.headline);
    }

    function hiveNewsSetEnabled(on) {
      const section = document.getElementById('hive-news-section');
      if (section) section.hidden = !on;
      const nav = document.querySelector('.oc-nav-item[data-section="hive-news-section"]');
      if (nav) nav.hidden = !on;
    }

    async function hiveNewsFetch(path) {
      const r = await fetch(path);
      const body = await r.json().catch(function() { return null; });
      if (!r.ok || !body) throw new Error((body && body.error) || 'HTTP ' + r.status);
      return body;
    }

    // The newest edition. A reader who opened a past day keeps it.
    async function hiveNewsLoad() {
      hiveNewsControls();
      const seq = _hiveNews.seq;
      let body;
      try { body = await hiveNewsFetch('/api/news'); } catch (err) {
        const host = document.getElementById('hive-news');
        if (host && !_hiveNews.shown) hiveNewsPut(host, hiveNewsNote('Hive News could not be opened. The page tries again in a few minutes.', 'alert'));
        return;
      }
      hiveNewsSetEnabled(body.enabled !== false);
      _hiveNews.archive = body.archive || [];
      _hiveNews.nextAt = body.next_at || '';
      if (seq !== _hiveNews.seq || !_hiveNews.follow) return;
      if (body.edition && body.edition.date === _hiveNews.shown) return;
      hiveNewsShow(body.edition);
    }

    async function hiveNewsOpen(date) {
      if (!/^\d{4}-\d{2}-\d{2}$/.test(String(date || ''))) return;
      const seq = ++_hiveNews.seq;
      try {
        const e = await hiveNewsFetch('/api/news/' + date.replace(/-/g, '/'));
        if (seq !== _hiveNews.seq) return;
        _hiveNews.follow = !_hiveNews.archive.length || _hiveNews.archive[0].date === date;
        hiveNewsView('paper', false);
        hiveNewsShow(e);
        const title = document.getElementById('news-title');
        if (title) { title.focus({ preventScroll: true }); title.scrollIntoView({ block: 'nearest' }); }
      } catch (err) {
        if (seq === _hiveNews.seq && typeof showToast === 'function') showToast('That edition could not be opened: ' + err.message, 'error');
      }
    }

    // From a project's list to the story, opening the fold it is in.
    function hiveNewsJump(id) {
      const story = document.getElementById(hiveNewsStoryDomId(id));
      if (!story) return;
      const fold = story.closest('details');
      if (fold) fold.open = true;
      story.scrollIntoView({ block: 'start' });
      story.focus({ preventScroll: true });
    }

    // ---- search over every edition (#28899) ------------------------------
    const HIVE_NEWS_SEARCH_DEBOUNCE_MS = 300;
    let _hiveNewsSearchTimer = null;

    // hiveNewsResultHtml is one row of the results: the date, the headline,
    // the summary and the items that matched, as a button that opens the
    // story in its edition.
    function hiveNewsResultHtml(r) {
      const names = (r.matched_names || []).map(esc).join(' · ');
      return '<button type="button" class="hive-news-result" data-ux-tier="beginner" data-action="hiveNewsOpenStory" data-arg0="' + esc(r.edition_date) + '" data-arg1="' + esc(r.story_id) + '">' +
        '<span class="hive-news-result-date">' + esc(hiveNewsDate(r.edition_date, { month: 'short', day: 'numeric', year: 'numeric' })) + '</span>' +
        '<span class="hive-news-result-body">' +
        '<span class="hive-news-result-headline">' + esc(r.headline) + '</span>' +
        '<span class="hive-news-result-snippet">' + esc(r.snippet) + '</span>' +
        (names ? '<span class="hive-news-result-names">' + names + '</span>' : '') +
        '</span></button>';
    }

    // hiveNewsFillChoices fills one narrowing list with the values the
    // archive holds (#28978), keeping the reader's pick while it still
    // exists, and shows its Clear button only while a pick is set.
    function hiveNewsFillChoices(selectId, clearId, choices, all, picked) {
      const sel = document.getElementById(selectId);
      const clear = document.getElementById(clearId);
      if (!sel) return;
      const list = choices || [];
      const keep = list.some(function(c) { return c.value === picked; }) ? picked : '';
      sel.innerHTML = '<option value="">' + esc(all) + '</option>' + list.map(function(c) {
        return '<option value="' + esc(c.value) + '">' + esc(c.title) + '</option>';
      }).join('');
      sel.value = keep;
      if (clear) clear.hidden = !keep;
    }

    // hiveNewsSearch asks the server to search every stored edition,
    // narrowed by the project and theme picked, if any: both go to the API
    // as parameters, so the same query and narrowing give the same results.
    // The results are drawn above the page; the page itself is not redrawn,
    // so a reader keeps the day they are on.
    let _hiveNewsSearchSeq = 0;
    async function hiveNewsSearch() {
      const input = document.getElementById('hive-news-search');
      const box = document.getElementById('hive-news-results');
      const count = document.getElementById('hive-news-search-count');
      if (!input || !box || !count) return;
      const q = input.value.trim();
      if (!q) { box.hidden = true; box.innerHTML = ''; count.textContent = ''; return; }
      const projectSel = document.getElementById('hive-news-project');
      const themeSel = document.getElementById('hive-news-theme');
      const project = projectSel ? projectSel.value : '';
      const theme = themeSel ? themeSel.value : '';
      let url = '/api/news/search?q=' + encodeURIComponent(q);
      if (project) url += '&project=' + encodeURIComponent(project);
      if (theme) url += '&theme=' + encodeURIComponent(theme);
      const seq = ++_hiveNewsSearchSeq;
      try {
        const data = await hiveNewsFetch(url);
        if (seq !== _hiveNewsSearchSeq) return; // a newer search is in flight
        const results = data.results || [];
        const narrowed = !!(project || theme);
        box.innerHTML = results.map(hiveNewsResultHtml).join('') ||
          '<p class="news-note">' + (narrowed ? 'No story matches in this project and theme.' : 'No story in any edition matches.') + '</p>';
        box.hidden = false;
        count.textContent = results.length ? hiveNewsPlural(results.length, 'story', 'stories') : '';
        if (data.choices) {
          hiveNewsFillChoices('hive-news-project', 'hive-news-project-clear', data.choices.projects, 'All projects', project);
          hiveNewsFillChoices('hive-news-theme', 'hive-news-theme-clear', data.choices.themes, 'All themes', theme);
          const narrow = document.getElementById('hive-news-narrow');
          if (narrow) narrow.hidden = false;
        }
      } catch (err) { /* retry on the next keystroke */ }
    }

    // hiveNewsClearNarrow clears one narrowing choice on its own and
    // searches again, so the results update where they are.
    function hiveNewsClearNarrow(which) {
      const sel = document.getElementById(which === 'theme' ? 'hive-news-theme' : 'hive-news-project');
      if (sel) sel.value = '';
      const clear = document.getElementById(which === 'theme' ? 'hive-news-theme-clear' : 'hive-news-project-clear');
      if (clear) clear.hidden = true;
      return hiveNewsSearch();
    }

    function hiveNewsSearchInput() {
      if (_hiveNewsSearchTimer) clearTimeout(_hiveNewsSearchTimer);
      _hiveNewsSearchTimer = setTimeout(hiveNewsSearch, HIVE_NEWS_SEARCH_DEBOUNCE_MS);
    }

    // hiveNewsOpenStory opens the story in its edition: the search result's
    // whole point (#28899). The day is shown with hiveNewsOpen and the story
    // jumped to with the same fold-opening jump the project lists use.
    async function hiveNewsOpenStory(date, storyId) {
      if (_hiveNews.shown !== date) await hiveNewsOpen(date);
      else hiveNewsView('paper', false); // the search box is above the Feed too
      setTimeout(function() { hiveNewsJump(storyId); }, 50);
    }

    hiveNewsControls();
    dashboardScheduleWork('hive-news', hiveNewsLoad).catch(console.error);
    dashboardSetInterval('hive-news', hiveNewsLoad, HIVE_NEWS_POLL_MS);
    // ---- end Hive News --------------------------------------------------
