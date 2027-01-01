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
    const HIVE_NEWS_WINDOWS = Object.freeze([[6, 'Last 6 hours'], [24, 'Last 24 hours'], [168, 'Last 7 days']]);
    const HIVE_NEWS_STATES = Object.freeze({ merged: 'finished', open: 'being worked on', reported: 'reported' });
    const HIVE_NEWS_PRIVATE = '<span class="news-private" title="This story uses text from a private project. Do not share it outside your team.">🔒 private</span>';
    const HIVE_NEWS_MODEL = '<span class="news-model" title="The words of this story were written by an AI model from the items behind it.">written by an AI model</span>';
    // shown is the date on the page; follow is true while it is the newest.
    // edition and record are what is on the page; follow is false while the
    // reader is on a past day or a window of their own.
    var _hiveNews = { archive: [], shown: '', follow: true, seq: 0, nextAt: '', html: '', art: {}, edition: null, record: null, sections: { highlights: true, themes: true, projects: true } };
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
        + '<div id="hive-news-tools" class="news-tools"></div>'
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

    // A real picture sits over the drawn one in the same box, so a copy that
    // is missing or broken is removed and the drawn picture shows, with
    // nothing moving (hivecommons/hive#28915). The page only ever asks the
    // hive for its own copy.
    // The file and day patterns mirror hivenews.ImageFileName
    // (pkg/hivenews/images.go) and hivenews.DateLayout (pkg/hivenews/hivenews.go).
    // A photo names its own day when it is shown outside its edition.
    function hiveNewsPhoto(story) {
      const p = story.photo, day = (p && p.day) || _hiveNews.day;
      if (!p || !/^[0-9a-f]{32}\.(png|jpg|gif|webp)$/.test(p.file || '') || !/^\d{4}-\d{2}-\d{2}$/.test(day || '')) return '';
      let alt = p.alt || '';
      if (p.generated && !/machine/i.test(alt)) {
        alt = 'Picture made by a machine' + (p.model ? ' (' + p.model + ')' : '') + (alt ? ': ' + alt : '');
      }
      return '<img class="news-photo" src="/api/news/' + day.split('-').join('/') + '/image/' + p.file + '" alt="' + esc(alt) + '" loading="lazy" decoding="async">';
    }
    function hiveNewsPhotoCredit(story) {
      const p = story && story.photo;
      if (!p || !p.generated) return '';
      const by = p.model ? ' (' + esc(p.model) + ')' : '';
      return '<p class="news-pic-credit">Picture made by a machine' + by + '</p>';
    }
    document.addEventListener('error', function(ev) {
      const t = ev.target;
      if (t && t.classList && t.classList.contains('news-photo')) {
        const story = t.closest && t.closest('.news-story');
        t.remove();
        if (story) {
          const credit = story.querySelector('.news-pic-credit');
          if (credit) credit.remove();
        }
      }
    }, true);

    function hiveNewsStoryHTML(story, titles, place) {
      const repos = story.repos || [];
      const where = repos.length > 1 ? repos.length + ' projects' : hiveNewsShortRepo(repos[0]);
      const lock = story.private ? HIVE_NEWS_PRIVATE : '';
      const source = hiveNewsArt('sources', story.id);
      return '<article class="news-story' + (place ? ' news-' + place : '') + '" id="' + hiveNewsStoryDomId(story.id) + '" tabindex="-1">'
        + '<div class="news-pic">' + hiveNewsArt('pictures', story.id) + hiveNewsPhoto(story) + '</div>'
        + hiveNewsPhotoCredit(story)
        + '<p class="news-kicker"><span>' + esc(titles[story.theme] || 'News') + '</span><span>' + esc(where) + '</span>' + lock + (story.written_by === 'model' ? HIVE_NEWS_MODEL : '') + '</p>'
        + '<h4 class="news-headline">' + esc(story.headline) + '</h4>'
        + '<p class="news-text">' + esc(story.summary) + '</p>'
        + '<p class="news-why"><strong>Why it matters</strong> ' + esc(story.why) + '</p>'
        + (source ? '<p class="news-source"><strong>How we know</strong> ' + esc(source) + '</p>' : '')
        + hiveNewsItemsHTML(story)
        + (typeof hiveNewsRFCControls === 'function' && _hiveNews.edition ? hiveNewsRFCControls(hiveNewsStoryRef(_hiveNews.edition, story.id), story.headline) : '') + '</article>';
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

    function hiveNewsReposHTML(e, byId, onPage) {
      const busy = [], quiet = [];
      (e.repos || []).forEach(function(r) { (r.stories && r.stories.length ? busy : quiet).push(r); });
      if (!busy.length && !quiet.length) return '';
      const rows = busy.map(function(r) {
        const name = hiveNewsShortRepo(r.repo);
        const links = r.stories.filter(function(id) { return byId[id]; }).map(function(id) {
          if (!onPage(id)) return '<li>' + esc(hiveNewsUnder(name, byId[id].headline)) + '</li>';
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

    // The line that says a window starts before the merge record does.
    function hiveNewsRecordHTML(record) {
      if (!record || !record.record_short) return '';
      return '<p class="news-short" role="note">' + esc(record.record_since
        ? 'The merge record only goes back to ' + formatDashboardDateTime(record.record_since) + ', so changes finished before then are missing.'
        : 'There is no merge on record yet, so finished changes are missing.') + '</p>';
    }

    function hiveNewsHTML(e, archive, sections, record) {
      const byId = {}, titles = {}, front = {};
      _hiveNews.art = e.art || {};
      _hiveNews.day = e.date;
      (e.stories || []).forEach(function(s) { byId[s.id] = s; });
      (e.themes || []).forEach(function(t) { titles[t.theme] = t.title; });
      // Highlights that are not shown stay in their sections.
      [e.lead].concat(sections.highlights ? e.highlights || [] : []).forEach(function(id) { front[id] = true; });
      const at = archive.findIndex(function(l) { return l.date === e.date; });
      const step = function(i, label, name) {
        const to = at >= 0 && archive[i] ? archive[i].date : '';
        return '<button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary btn-sm" data-action="hiveNewsOpen" data-arg0="' + esc(to) + '" aria-label="' + name + '"' + (to ? '' : ' disabled') + '>' + label + '</button>';
      };
      const lead = byId[e.lead];
      const high = (sections.highlights && e.highlights || []).filter(function(id) { return byId[id]; });
      const onPage = function(id) { return sections.themes || id === e.lead || high.indexOf(id) >= 0; };
      return '<header class="news-masthead"><h3 class="news-title" id="news-title" tabindex="-1">' + esc(hiveNewsDate(e.date)) + '</h3>'
        + (e.on_demand
          ? '<p class="news-on-demand">On demand</p>'
          : '<nav class="news-nav" aria-label="Editions">' + step(at + 1, '← Day before', 'Open the edition before this one') + step(at - 1, 'Day after →', 'Open the edition after this one') + '</nav>')
        + '<p class="news-made">Generated from ' + hiveNewsPlural(e.generated_from || 0, 'item', 'items') + ' at ' + esc(formatDashboardDateTime(e.generated_at))
        + '. It covers ' + esc(formatDashboardDateTime(e.start)) + ' to ' + esc(formatDashboardDateTime(e.end)) + '.</p>'
        + hiveNewsRecordHTML(record) + '</header>'
        + '<div class="news-page"><div class="news-main">'
        + '<div class="news-overview"><p class="news-overview-head">' + esc(e.headline) + '</p><p class="news-text">' + esc(e.overview) + '</p></div>'
        + (lead ? hiveNewsStoryHTML(lead, titles, 'lead') : '')
        + (high.length ? '<section class="news-section"><h3 class="news-section-title">Highlights</h3><div class="news-grid">' + high.map(function(id) { return hiveNewsStoryHTML(byId[id], titles); }).join('') + '</div></section>' : '')
        + (sections.themes ? hiveNewsThemesHTML(e, byId, titles, front) : '') + (sections.projects ? hiveNewsReposHTML(e, byId, onPage) : '')
        + '</div><aside class="news-archive" aria-label="Past editions"><h3 class="news-section-title">Past editions</h3>' + hiveNewsArchiveHTML(archive, e.on_demand ? '' : e.date) + '</aside></div>';
    }

    function hiveNewsNote(text, role) { return '<p class="news-note" role="' + (role || 'status') + '">' + esc(text) + '</p>'; }

    // Text that is already on the page is not drawn again.
    function hiveNewsPut(host, html) {
      if (html === _hiveNews.html) return;
      _hiveNews.html = html;
      host.innerHTML = html;
    }

    function hiveNewsShow(e, record) {
      const host = document.getElementById('hive-news');
      if (!host) return;
      refreshSectionCardShell('hive-news-section');
      hiveNewsOwnerGear();
      _hiveNews.edition = e || null;
      _hiveNews.record = record || null;
      if (!e) {
        _hiveNews.shown = '';
        hiveNewsPut(host, hiveNewsNote('There is no edition yet. The first one comes out ' + (_hiveNews.nextAt ? 'at ' + formatDashboardDateTime(_hiveNews.nextAt) + ' or a few minutes after the hive has read your projects' : 'soon') + '.'));
        return;
      }
      _hiveNews.shown = e.on_demand ? '' : e.date;
      hiveNewsPut(host, hiveNewsHTML(e, _hiveNews.archive, _hiveNews.sections, record));
      setSectionSummary('hive-news-section', (e.on_demand ? 'On demand' : hiveNewsDate(e.date, { month: 'short', day: 'numeric' })) + ' · ' + e.headline);
    }

    function hiveNewsIsOwner() { return window._hiveRole === 'owner'; }

    // The settings button is the owner's: only they can save.
    function hiveNewsOwnerGear() {
      const gear = document.querySelector('#hive-news-section .section-settings-gear');
      if (gear) gear.hidden = !hiveNewsIsOwner();
    }

    // While Hive News is off only the owner still sees the section, so that
    // there is a place to turn it on again.
    function hiveNewsSetEnabled(on) {
      _hiveNews.enabled = on;
      const visible = on || hiveNewsIsOwner();
      const section = document.getElementById('hive-news-section');
      if (section) section.hidden = !visible;
      const nav = document.querySelector('.oc-nav-item[data-section="hive-news-section"]');
      if (nav) nav.hidden = !visible;
      const tools = document.getElementById('hive-news-tools');
      if (tools) tools.hidden = !on;
    }

    // The window picker. It is drawn once, outside the edition, so loading
    // one moves neither it nor the page; its status line keeps its height.
    function hiveNewsTools() {
      const host = document.getElementById('hive-news-tools');
      if (!host || host.firstChild) return;
      const button = function(action, arg, label) {
        return '<button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary btn-sm" data-action="' + action + '" data-arg0="' + arg + '" aria-pressed="' + (arg === '') + '">' + label + '</button>';
      };
      const date = function(id, label) { return '<label>' + label + ' <input type="date" data-ux-tier="beginner" id="' + id + '"></label>'; };
      host.innerHTML = '<div class="news-windows" role="group" aria-label="Time the page covers">' + button('hiveNewsLatest', '', 'Daily edition')
        + HIVE_NEWS_WINDOWS.map(function(w) { return button('hiveNewsHours', String(w[0]), w[1]); }).join('')
        + date('news-from', 'From') + date('news-to', 'To') + button('hiveNewsRange', 'range', 'Show') + '</div>'
        + '<p class="news-status" role="status"></p>';
    }

    function hiveNewsStatus(text) {
      const line = document.querySelector('#hive-news-tools .news-status');
      if (line) line.textContent = text;
    }

    function hiveNewsPressed(arg) {
      document.querySelectorAll('#hive-news-tools button').forEach(function(b) {
        b.setAttribute('aria-pressed', String(b.getAttribute('data-arg0') === arg));
      });
    }

    async function hiveNewsFetch(path, options) {
      const r = await fetch(path, options);
      const body = await r.json().catch(function() { return null; });
      if (!r.ok || !body) throw new Error((body && body.error) || 'HTTP ' + r.status);
      return body;
    }

    // The newest edition. A reader who opened a past day or a window of
    // their own keeps it.
    async function hiveNewsLoad() {
      hiveNewsControls();
      hiveNewsTools();
      if (typeof hiveNewsRFCReady === 'function') await hiveNewsRFCReady();
      const seq = _hiveNews.seq;
      let body;
      try { body = await hiveNewsFetch('/api/news'); } catch (err) {
        const host = document.getElementById('hive-news');
        if (host && !_hiveNews.edition) hiveNewsPut(host, hiveNewsNote('Hive News could not be opened. The page tries again in a few minutes.', 'alert'));
        return;
      }
      hiveNewsSetEnabled(body.enabled !== false);
      if (body.enabled === false) {
        const host = document.getElementById('hive-news');
        refreshSectionCardShell('hive-news-section');
        hiveNewsOwnerGear();
        _hiveNews.seq++;
        _hiveNews.shown = '';
        _hiveNews.edition = null;
        _hiveNews.follow = true;
        if (host) hiveNewsPut(host, hiveNewsNote('Hive News is off. Turn it on with the settings button above.'));
        return;
      }
      const sections = body.sections || _hiveNews.sections;
      if (JSON.stringify(sections) !== JSON.stringify(_hiveNews.sections)) {
        _hiveNews.sections = sections;
        if (_hiveNews.edition) hiveNewsShow(_hiveNews.edition, _hiveNews.record);
      }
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
        hiveNewsPressed(_hiveNews.follow ? '' : null);
        hiveNewsStatus('');
        hiveNewsShow(e);
        const title = document.getElementById('news-title');
        if (title) { title.focus({ preventScroll: true }); title.scrollIntoView({ block: 'nearest' }); }
      } catch (err) {
        if (seq === _hiveNews.seq && typeof showToast === 'function') showToast('That edition could not be opened: ' + err.message, 'error');
      }
    }

    // An edition for a picked window. What is on the page stays until the
    // new one is here.
    async function hiveNewsOnDemand(query, pressed) {
      const seq = ++_hiveNews.seq;
      // A picked window is drawn into the newspaper page; the Feed hides it.
      hiveNewsView('paper', false);
      // Keep what follow was before the first pick, so a second pick that
      // fails does not leave automatic refresh off.
      if (_hiveNews.resumeFollow === undefined) _hiveNews.resumeFollow = _hiveNews.follow;
      _hiveNews.follow = false;
      hiveNewsStatus('Loading…');
      try {
        const body = await hiveNewsFetch('/api/news/on-demand?' + query);
        if (seq !== _hiveNews.seq) return;
        _hiveNews.resumeFollow = undefined;
        hiveNewsPressed(pressed);
        hiveNewsStatus('');
        hiveNewsShow(body.edition, body);
      } catch (err) {
        if (seq !== _hiveNews.seq) return;
        _hiveNews.follow = _hiveNews.resumeFollow;
        _hiveNews.resumeFollow = undefined;
        hiveNewsStatus('That time could not be shown: ' + err.message);
      }
    }
    function hiveNewsHours(hours) { return hiveNewsOnDemand('hours=' + encodeURIComponent(hours), String(hours)); }
    function hiveNewsRange() {
      const from = document.getElementById('news-from'), to = document.getElementById('news-to');
      if (!from || !to || !from.value || !to.value) { hiveNewsStatus('Pick a from date and a to date.'); return; }
      return hiveNewsOnDemand('from=' + encodeURIComponent(from.value) + '&to=' + encodeURIComponent(to.value), 'range');
    }

    function hiveNewsLatest() {
      _hiveNews.seq++;
      _hiveNews.resumeFollow = undefined;
      hiveNewsView('paper', false);
      _hiveNews.follow = true;
      _hiveNews.shown = '';
      hiveNewsPressed('');
      hiveNewsStatus('');
      return hiveNewsLoad();
    }

    // The settings (dashboard.news in hive.yaml), in a dialog so that opening
    // them moves nothing. Owner only, like the route. The dialog is the shared
    // overlay (.hive-dialog-overlay), not a native <dialog> element: the
    // dashboard's modal machinery — Escape, focus restore, closing on
    // navigation — only knows overlays.
    function hiveNewsSettingsDialog() {
      const check = function(id, label) { return '<label><input type="checkbox" data-ux-tier="beginner" id="' + id + '"> ' + label + '</label>'; };
      const overlay = document.createElement('div');
      overlay.id = 'news-settings';
      overlay.className = 'hive-dialog-overlay';
      hiveRememberModalOpen(overlay);
      overlay.innerHTML = '<div class="hive-dialog news-settings" role="dialog" aria-modal="true" aria-labelledby="news-settings-title">'
        + '<h3 id="news-settings-title" class="hive-dialog-title">Hive News settings</h3>'
        + check('news-set-enabled', 'On (dashboard.news.enabled)')
        + '<label>Publishing time (dashboard.news.publish_at) <input type="time" data-ux-tier="beginner" id="news-set-publish" required></label>'
        + '<label>Hours an edition covers, 1 to 168 (dashboard.news.window_h) <input type="number" data-ux-tier="beginner" id="news-set-window" min="1" max="168" required></label>'
        + '<fieldset><legend>Sections to show</legend>'
        + check('news-set-highlights', 'Highlights (dashboard.news.show_highlights)')
        + check('news-set-themes', 'Themes (dashboard.news.show_themes)')
        + check('news-set-projects', 'Projects (dashboard.news.show_projects)')
        + '</fieldset>'
        + '<fieldset><legend>Pictures made by an image model</legend>'
        + check('news-set-image-enabled', 'Make pictures with an image model (dashboard.news.image_model_enabled)')
        + '<p id="news-set-image-disclosure" class="news-note news-image-disclosure"></p>'
        + '<label>Image model (dashboard.news.image_model) <input type="text" data-ux-tier="beginner" id="news-set-image-model"></label>'
        + '<label>Spending limit per edition in USD (dashboard.news.image_model_spend_limit_usd) <input type="number" data-ux-tier="beginner" id="news-set-image-limit" min="0.01" max="100" step="0.01" required></label>'
        + '</fieldset><p class="news-status" role="alert"></p>'
        + '<div class="hive-dialog-buttons"><button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary hive-dialog-btn cancel">Cancel</button>'
        + '<button type="button" data-ux-tier="beginner" class="hv-btn btn-primary hive-dialog-btn primary">Save</button></div></div>';
      document.body.appendChild(overlay);
      return overlay;
    }

    const HIVE_NEWS_CHECKS = Object.freeze({
      'news-set-enabled': 'enabled', 'news-set-highlights': 'showHighlights',
      'news-set-themes': 'showThemes', 'news-set-projects': 'showProjects',
      'news-set-image-enabled': 'imageModelEnabled',
    });

    async function hiveNewsOpenSettings() {
      if (!hiveNewsIsOwner()) return;
      if (document.getElementById('news-settings')) return;
      hiveNewsStyle();
      let cfg;
      try { cfg = await hiveNewsFetch('/api/config/news'); } catch (err) {
        if (typeof showToast === 'function') showToast('Hive News settings could not be opened: ' + err.message, 'error');
        return;
      }
      const overlay = hiveNewsSettingsDialog();
      Object.keys(HIVE_NEWS_CHECKS).forEach(function(id) { document.getElementById(id).checked = !!cfg[HIVE_NEWS_CHECKS[id]]; });
      document.getElementById('news-set-publish').value = cfg.publishAt;
      document.getElementById('news-set-window').value = cfg.windowH;
      document.getElementById('news-set-image-model').value = cfg.imageModel || 'gpt-image-1';
      document.getElementById('news-set-image-limit').value = cfg.imageModelSpendLimitUsd != null ? cfg.imageModelSpendLimitUsd : 0.5;
      const disc = document.getElementById('news-set-image-disclosure');
      if (disc) {
        const modelName = cfg.imageModel || 'gpt-image-1';
        const via = cfg.imageModelGateway ? ' via gateway ' + cfg.imageModelGateway : '';
        const costEach = typeof cfg.imageModelCostEach === 'number' ? cfg.imageModelCostEach.toFixed(2) : '0.04';
        const limit = typeof cfg.imageModelSpendLimitUsd === 'number' ? cfg.imageModelSpendLimitUsd.toFixed(2) : '0.50';
        disc.textContent = 'Sends only the headline and summary of public-repository stories without a real picture (never private repositories, customer records, or meetings) to ' + modelName + via + '. Estimated cost: ~$' + costEach + ' per picture, up to $' + limit + ' per edition.';
      }
      hiveWireDialog(overlay, function() {}, null, '.primary', '.cancel', async function(close) {
        const body = {
          publishAt: document.getElementById('news-set-publish').value,
          windowH: Number(document.getElementById('news-set-window').value),
          imageModel: document.getElementById('news-set-image-model').value,
          imageModelSpendLimitUsd: Number(document.getElementById('news-set-image-limit').value),
        };
        Object.keys(HIVE_NEWS_CHECKS).forEach(function(id) { body[HIVE_NEWS_CHECKS[id]] = document.getElementById(id).checked; });
        try {
          await hiveNewsFetch('/api/config/news', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
        } catch (err) {
          overlay.querySelector('.news-status').textContent = 'Not saved: ' + err.message;
          return;
        }
        close();
        if (typeof showToast === 'function') showToast('Hive News settings saved', 'success');
        return hiveNewsLoad();
      }, false);
    }

    // The role arrives after the first load: show or hide what is the owner's.
    function hiveNewsOnRoleReady() {
      hiveNewsOwnerGear();
      if (_hiveNews.enabled !== undefined) hiveNewsSetEnabled(_hiveNews.enabled);
    }
    (window._hiveRoleListeners = window._hiveRoleListeners || []).push(hiveNewsOnRoleReady);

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
      const seq = ++_hiveNewsSearchSeq; // an emptied box also drops the search in flight
      if (!q) { box.hidden = true; box.innerHTML = ''; count.textContent = ''; return; }
      const projectSel = document.getElementById('hive-news-project');
      const themeSel = document.getElementById('hive-news-theme');
      const project = projectSel ? projectSel.value : '';
      const theme = themeSel ? themeSel.value : '';
      let url = '/api/news/search?q=' + encodeURIComponent(q);
      if (project) url += '&project=' + encodeURIComponent(project);
      if (theme) url += '&theme=' + encodeURIComponent(theme);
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
