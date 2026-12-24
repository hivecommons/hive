    /* ---- tracker-people: per-person clanker counts (hivecommons/hive#22383)
       Count-on-demand, never count-per-row: the counts ride the native
       hover tooltip of a person's icon (a PR's author icon, the Claimed
       chevron's holder icon) as an SVG <title>, so rows are unchanged and
       nothing shifts. The optional Group → Contributor view puts rows under
       one header per person carrying a single muted count chip; the same
       card is that header's hover. Data: the payload's `people` block
       (stage_tracker_people.go). Pure helpers; the harnesses lift them by
       name, so every caller guards with typeof. */
    const STAGE_TRACKER_PERSON_UNKNOWN = '(no contributor)';

    function stageTrackerPersonKey(login) {
      return String(login || '').trim().replace(/^@/, '').toLowerCase();
    }
    function stageTrackerPersonCountsText(c) {
      c = c || {};
      const n = (v, one, many) => (Number(v) || 0) + ' ' + ((Number(v) || 0) === 1 ? one : many);
      return [n(c.issues_filed, 'issue filed', 'issues filed'), n(c.prs_opened, 'PR opened', 'PRs opened'), n(c.prs_merged, 'merged', 'merged'), n(c.claims, 'claim', 'claims')].join(' · ');
    }
    // Pure: the hover card for one person. '' when the payload has no entry,
    // so a row without data keeps its old hover text exactly.
    function stageTrackerPersonCardText(login, person) {
      if (!person) return '';
      const name = '@' + (person.login || String(login || '').replace(/^@/, ''));
      const identity = [person.backend, person.model].filter(Boolean).join(' · ');
      const head = person.clanker
        ? name + "'s clanker" + (identity ? ' — ' + identity : '') + (person.agent ? ' (agent ' + person.agent + ')' : '')
        : name + ' — no registered clanker; their own counts';
      return head + '\nThis week: ' + stageTrackerPersonCountsText(person.week) + '\nAll on record: ' + stageTrackerPersonCountsText(person.all_time);
    }
    function stageTrackerPerson(login, data) {
      const d = data || (typeof _stageTracker !== 'undefined' ? _stageTracker : null);
      const people = d && d.people;
      const key = stageTrackerPersonKey(login);
      return key && people && people[key] ? people[key] : null;
    }
    // An icon's own <title> wins over its link's title= on hover, so the card
    // shows over the icon and the link keeps its reason tooltip.
    function stageTrackerWithPersonCard(svgHtml, login, data) {
      if (!svgHtml) return '';
      // ONE card for every face (actor-card.js): identity, stable id, kind
      // facts and stats. The #22383 per-person counts remain only as the
      // fallback when the card has nothing to say.
      if (typeof actorCardAttach === 'function' && typeof actorCardForLogin === 'function') {
        const actor = actorCardForLogin(login);
        if (typeof actorCardText === 'function' && actorCardText(actor)) return actorCardAttach(svgHtml, actor);
      }
      const card = stageTrackerPersonCardText(login, stageTrackerPerson(login, data));
      if (!card) return svgHtml;
      const html = String(svgHtml);
      // A clanker face (clankerFace) is an <img>, which cannot hold an SVG
      // <title>: the card replaces the face's own title attribute instead.
      if (/^<img\b/.test(html)) return html.replace(/^(<img\b[^>]*?\s)title="[^"]*"/, (m, head) => head + 'title="' + esc(card) + '"');
      return html.replace(/^(<svg\b[^>]*>)/, (m) => m + '<title>' + esc(card) + '</title>');
    }

    // Whose row it is for Group → Contributor: a PR's author; an issue's
    // covering PR author, else its claim holder, else its filer.
    function stageTrackerRowPerson(it) {
      if (!it) return '';
      if (it.kind === 'pr') return stageTrackerPersonKey(it.author);
      const lp = Array.isArray(it.linked_prs) && it.linked_prs.length ? it.linked_prs[0] : null;
      if (lp && lp.author) return stageTrackerPersonKey(lp.author);
      if (it.claimant && it.claimant.login) return stageTrackerPersonKey(it.claimant.login);
      return stageTrackerPersonKey(it.author);
    }
    // Rows grouped by person, in the shape stageTrackerGroupPage pages:
    // { repo, key, rows, count, collapsed, person }. `repo` is '@login' so
    // the collapsed set (keyed like a repo group) can never collide with an
    // owner/repo. Most rows first, then by login; no-contributor last.
    function stageTrackerPersonGroups(rows, opts) {
      opts = opts || {};
      const by = {};
      for (const it of rows || []) {
        const person = stageTrackerRowPerson(it);
        const id = '@' + person;
        if (!by[id]) by[id] = { repo: id, key: STAGE_TRACKER_GROUP_KEY_PREFIX + id, person, rows: [], count: 0, attention: 0, cols: [], collapsed: !!(opts.collapsed && opts.collapsed[id]) };
        by[id].rows.push(it);
        by[id].count += opts.membersOf ? opts.membersOf(it).length : 1;
      }
      return Object.keys(by).map(k => by[k]).sort((a, b) => ((a.person ? 0 : 1) - (b.person ? 0 : 1)) || (b.count - a.count) || a.person.localeCompare(b.person));
    }
    // Contributor group header: caret, name, one muted count chip. The
    // breakdown is the hover card on the name and the chip, never inline.
    function stageTrackerPersonGroupHeaderHtml(g, data) {
      const person = stageTrackerPerson(g.person, data);
      const name = g.person ? '@' + ((person && person.login) || g.person) : STAGE_TRACKER_PERSON_UNKNOWN;
      const card = g.person ? stageTrackerPersonCardText(g.person, person) : '';
      const tip = card || (g.count + (g.count === 1 ? ' row' : ' rows'));
      return `<div class="ham-group ham-group-person${g.collapsed ? ' ham-group-collapsed' : ''}" data-ham-person="${esc(g.person)}" role="row">
        <button type="button" class="ham-group-toggle" data-action="hamGroupToggle" data-arg0="${esc(g.repo)}" data-stop="1" aria-expanded="${g.collapsed ? 'false' : 'true'}" aria-label="${esc((g.collapsed ? 'Expand ' : 'Collapse ') + name)}"><span class="ham-group-caret" aria-hidden="true">${g.collapsed ? '▸' : '▾'}</span></button>
        <span class="ham-group-name" title="${esc(tip)}">${esc(name)}</span><span class="ham-badge ham-group-chip" title="${esc(tip)}">${Number(g.count) || 0}</span>
      </div>`;
    }
