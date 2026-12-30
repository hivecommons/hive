    // ── Hive News (hivecommons/hive#28901) ─────────────────────────────
    // A daily newspaper of what happened across the projects: today's front
    // page (GET /api/hive-news), the archive of published editions
    // (GET /api/hive-news/archive) and one day's edition
    // (GET /api/hive-news/edition/YYYY-MM-DD), rendered once on load. The
    // page holds still by design (issue rule 8): nothing here polls, so no
    // part of it moves when data refreshes — a reader who wants the latest
    // reloads.
    var HIVE_NEWS_KIND_ICONS = { feature: '✨', fix: '🐛', security: '🔒', docs: '📖', upkeep: '🌱' };
    var _hiveNews = { edition: null, archive: null, day: null, dayEdition: null, error: '' };

    async function fetchHiveNews() {
      try {
        const [today, archive] = await Promise.all([fetch('/api/hive-news'), fetch('/api/hive-news/archive')]);
        if (today.ok) _hiveNews.edition = await today.json();
        else _hiveNews.error = 'Hive News is unavailable right now (HTTP ' + today.status + ').';
        if (archive.ok) _hiveNews.archive = await archive.json();
      } catch (e) {
        _hiveNews.error = 'Hive News could not be loaded; try again with a reload.';
      }
      renderHiveNews();
    }

    function hiveNewsStoryByID(ed, id) {
      if (!ed || !ed.stories) return null;
      return ed.stories.find(function(s) { return s.id === id; }) || null;
    }

    function hiveNewsItemLink(ref) {
      const label = (ref.repo || '') + '#' + (ref.number || '?');
      if (!ref.url) return '<span class="hive-news-item-ref">' + esc(label) + '</span>';
      return '<a href="' + esc(ref.url) + '" target="_blank" rel="noopener noreferrer">' + esc(label) + '</a>';
    }

    function hiveNewsStoryHTML(ed, story, lead) {
      if (!story) return '';
      const icon = HIVE_NEWS_KIND_ICONS[story.kind] || '🌱';
      const state = story.merged > 0 ? 'merged' : 'in-progress';
      let html = '<article class="hive-news-story' + (lead ? ' hive-news-story--lead' : '') + '" data-hive-news-kind="' + esc(story.kind || '') + '" data-hive-news-state="' + state + '">';
      html += '<h4 class="hive-news-headline"><span class="hive-news-kind-icon" aria-hidden="true">' + icon + '</span>' + esc(story.headline || '') + '</h4>';
      html += '<p class="hive-news-summary">' + esc(story.summary || '') + '</p>';
      if (story.why_it_matters) html += '<p class="hive-news-why"><span class="hive-news-why-label">Why it matters:</span> ' + esc(story.why_it_matters) + '</p>';
      const items = story.items || [];
      if (items.length) {
        html += '<ul class="hive-news-items">';
        for (const ref of items) {
          html += '<li>' + hiveNewsItemLink(ref) + (ref.title ? ' <span class="hive-news-item-title">' + esc(ref.title) + '</span>' : '') + ' <span class="hive-news-item-state hive-news-item-state--' + esc(ref.state || '') + '">' + esc(ref.state === 'merged' ? 'merged' : 'open') + (ref.kind === 'issue' ? ' issue' : '') + '</span></li>';
        }
        html += '</ul>';
      }
      html += '</article>';
      return html;
    }

    function hiveNewsGeneratedLine(ed) {
      if (!ed) return '';
      let line = 'Generated from ' + (Number(ed.generated_from) || 0) + ' item' + ((Number(ed.generated_from) || 0) === 1 ? '' : 's') + ' at ' + esc(formatDashboardDateTime(ed.generated_at)) + ', covering ' + esc(formatDashboardDateTime(ed.window_start)) + ' to ' + esc(formatDashboardDateTime(ed.window_end)) + '.';
      if (ed.live) line += ' Live edition: today so far; it is published to the archive when the day ends.';
      if (ed.late) line += ' Published late from the merge record: it does not show what was still being worked on.';
      return line;
    }

    function hiveNewsFrontPageHTML(ed) {
      if (!ed) return '';
      let html = '<div class="hive-news-meta" role="note">' + hiveNewsGeneratedLine(ed) + '</div>';
      const lead = hiveNewsStoryByID(ed, ed.lead);
      if (lead) html += hiveNewsStoryHTML(ed, lead, true);
      const highlights = (ed.highlights || []).map(function(id) { return hiveNewsStoryByID(ed, id); }).filter(Boolean);
      if (highlights.length) {
        html += '<div class="hive-news-highlights">';
        for (const story of highlights) html += hiveNewsStoryHTML(ed, story, false);
        html += '</div>';
      }
      const sections = ed.sections || [];
      for (const sec of sections) {
        html += '<section class="hive-news-theme" data-hive-news-section="' + esc(sec.slug || '') + '">';
        html += '<h3 class="hive-news-theme-title">' + esc(sec.title || '') + '</h3>';
        for (const id of sec.stories || []) html += hiveNewsStoryHTML(ed, hiveNewsStoryByID(ed, id), false);
        html += '</section>';
      }
      // One row per repository the hive manages, also the quiet ones.
      html += '<section class="hive-news-repos"><h3 class="hive-news-theme-title">By project</h3><ul class="hive-news-repo-list">';
      for (const repo of ed.repos || []) {
        html += '<li class="hive-news-repo' + (repo.quiet ? ' hive-news-repo--quiet' : '') + '">';
        html += '<span class="hive-news-repo-name">' + esc(repo.repo || '') + (repo.private ? ' <span class="hive-news-private" title="Text from a private repository never leaves this hive.">private</span>' : '') + '</span>';
        if (repo.quiet) {
          html += '<span class="hive-news-repo-counts">nothing happened in this window</span>';
        } else {
          const counts = [];
          if (repo.merged) counts.push(repo.merged + ' merged');
          if (repo.open_prs) counts.push(repo.open_prs + ' open pull requests');
          if (repo.issues_opened) counts.push(repo.issues_opened + ' new issues');
          if (repo.open_issues) counts.push(repo.open_issues + ' open issues');
          html += '<span class="hive-news-repo-counts">' + esc(counts.join(' · ')) + '</span>';
        }
        html += '</li>';
      }
      html += '</ul></section>';
      return html;
    }

    function hiveNewsEmptyHTML(message) {
      return '<div class="muted-note" role="note">' + esc(message) + '</div>';
    }

    function hiveNewsArchiveMonthLabel(year, month) {
      const names = ['January', 'February', 'March', 'April', 'May', 'June', 'July', 'August', 'September', 'October', 'November', 'December'];
      const idx = parseInt(month, 10) - 1;
      return (names[idx] || month) + ' ' + year;
    }

    function hiveNewsArchiveHTML(archive) {
      const days = (archive && archive.days) || [];
      if (!days.length) return hiveNewsEmptyHTML('No editions are published yet. The first one lands in the archive when a day ends.');
      let html = '<section class="hive-news-archive"><h3 class="hive-news-theme-title">Archive</h3>';
      let monthKey = '';
      html += '<ul class="hive-news-archive-list">';
      for (const day of days) {
        const key = day.date.slice(0, 7);
        if (key !== monthKey) {
          monthKey = key;
          html += '<li class="hive-news-archive-month" role="presentation">' + esc(hiveNewsArchiveMonthLabel(day.date.slice(0, 4), day.date.slice(5, 7))) + '</li>';
        }
        const counts = [];
        if (day.merged) counts.push(day.merged + ' merged');
        if (day.open) counts.push(day.open + ' open');
        counts.push(day.stories + (day.stories === 1 ? ' story' : ' stories'));
        html += '<li><button type="button" class="hive-news-archive-day" data-ux-tier="intermediate" data-action="hiveNewsOpenDay" data-arg0="' + esc(day.date) + '" data-stop="1" title="Open the edition of ' + esc(day.date) + ' exactly as it was published">';
        html += '<span class="hive-news-archive-date">' + esc(day.date) + '</span>';
        html += '<span class="hive-news-archive-headline">' + esc(day.headline || '') + (day.late ? ' <span class="hive-news-late" title="Published late from the merge record.">late</span>' : '') + '</span>';
        html += '<span class="hive-news-archive-counts">' + esc(counts.join(' · ')) + '</span>';
        html += '</button></li>';
      }
      html += '</ul></section>';
      return html;
    }

    function renderHiveNews() {
      refreshSectionCardShell('hive-news-section');
      const panel = document.getElementById('hive-news-panel');
      if (!panel) return;
      if (_hiveNews.error && !_hiveNews.edition) {
        panel.innerHTML = hiveNewsEmptyHTML(_hiveNews.error);
        setSectionSummary('hive-news-section', 'unavailable');
        return;
      }
      if (!_hiveNews.edition) {
        setSectionSummary('hive-news-section', 'loading');
        return;
      }
      const ed = _hiveNews.edition;
      let html = '';
      if (_hiveNews.dayEdition) {
        html += '<div class="hive-news-dayview"><button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="intermediate" data-action="hiveNewsBackToToday" data-stop="1">← Back to today</button></div>';
        html += hiveNewsFrontPageHTML(_hiveNews.dayEdition);
      } else {
        html += hiveNewsFrontPageHTML(ed);
      }
      html += hiveNewsArchiveHTML(_hiveNews.archive);
      panel.innerHTML = html;
      const stories = (ed.stories || []).length;
      setSectionSummary('hive-news-section', ed.date + ' · ' + stories + (stories === 1 ? ' story' : ' stories'));
    }

    // Opening an archive day shows that day's front page exactly as it was
    // published; today's date serves the live front page.
    async function hiveNewsOpenDay(date) {
      let r;
      try {
        r = await fetch('/api/hive-news/edition/' + encodeURIComponent(date));
      } catch (e) {
        showToast('Hive News: could not load ' + date, 'error');
        return;
      }
      if (!r.ok) {
        showToast('Hive News: no edition for ' + date, 'error');
        return;
      }
      _hiveNews.dayEdition = await r.json();
      renderHiveNews();
      const section = document.getElementById('hive-news-section');
      if (section && section.scrollIntoView) section.scrollIntoView();
    }

    function hiveNewsBackToToday() {
      _hiveNews.dayEdition = null;
      renderHiveNews();
    }

    dashboardScheduleWork('hive-news', fetchHiveNews).catch(console.error);
