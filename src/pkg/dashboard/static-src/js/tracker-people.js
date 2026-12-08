    /* ---- tracker-people (JS): per-person clanker counts ----------------
       See the CSS block of the same name. Pure helpers, run under node by
       stage_tracker_people_ui_test.go. The payload's people[] (one entry
       per login the feed names) backs a deliberately quiet display
       (hivecommons/hive#22383): rows are unchanged, and hovering a
       person's avatar / name opens the shared config-tooltip portal with
       the clanker's worked counts (issues filed, PRs opened, PRs merged,
       claims; all-time and this week) plus its agent identity (backend,
       model). A person without a registered clanker gets the same tallies
       under their own login - the plain human counts. */
    // people[] keyed by lowercased login; {} when the payload predates the
    // field or names nobody.
    function stageTrackerPeopleMap(d) {
      const out = {};
      const list = d && Array.isArray(d.people) ? d.people : [];
      for (const p of list) {
        if (p && typeof p === 'object' && p.login) out[String(p.login).trim().toLowerCase()] = p;
      }
      return out;
    }
    function stageTrackerPeopleFind(people, login) {
      const key = String(login || '').trim().toLowerCase();
      return (people && key && people[key]) || null;
    }
    // The popover's name for a person: the claimant vocabulary, so
    // "@bob's clanker" here reads exactly as the lit chevron spells it.
    function stageTrackerPersonTitle(p) {
      if (!p) return '';
      return '@' + String(p.login || '') + (p.clanker ? "'s clanker" : '');
    }
    // The tooltip body: one title line, the agent identity when known,
    // then one row per count with its all-time figure and this week's.
    function stageTrackerPersonTipHtml(p) {
      if (!p) return '';
      const n = v => String(Number(v) || 0);
      const rows = [
        ['Issues filed', p.issues_filed, p.issues_filed_week],
        ['PRs opened', p.prs_opened, p.prs_opened_week],
        ['PRs merged', p.prs_merged, p.prs_merged_week],
        ['Claims', p.claims, p.claims_week],
      ].map(r => `<div class="ham-person-row"><span class="ham-person-k">${esc(r[0])}</span><span class="ham-person-n">${esc(n(r[1]))}</span><span class="ham-person-wk">${esc(n(r[2]))} this week</span></div>`).join('');
      const identity = [p.backend, p.model].filter(Boolean).map(v => String(v).trim()).filter(Boolean);
      const idHtml = p.clanker && identity.length ? `<div class="ham-person-id">${esc(identity.join(' · '))}</div>` : '';
      return `<div class="ham-person-title">${esc(stageTrackerPersonTitle(p))}</div>${idHtml}<div class="ham-person-counts">${rows}</div>`;
    }
    // Wraps a person's existing inline markup (an author icon, a holder
    // name) in the shared hover-tooltip trigger. Rows are unchanged: the
    // trigger is display:inline and the tip is the portal's, so nothing
    // shifts. Returns the markup untouched when the login has no people
    // entry (an older payload, a hive or bot author).
    function stageTrackerPersonWrap(html, login, people) {
      const p = stageTrackerPeopleFind(people, login);
      if (!html || !p) return html || '';
      // title="" suppresses the native tooltip of whatever the trigger sits
      // inside (a chevron's seg, a PR ref's link): the portal is the one
      // hover text over the person, the same contract ham-chevron-info uses.
      return `<span class="ham-person-trigger config-info" tabindex="0" title="" aria-label="${esc(stageTrackerPersonTitle(p) + ': worked counts')}">${html}<span class="config-tooltip ham-person-tip" role="tooltip">${stageTrackerPersonTipHtml(p)}</span></span>`;
    }
    // The group-by-contributor header's one muted count chip: the
    // person's all-time merged figure, nothing more - the popover carries
    // the breakdown. '' when the payload names no entry.
    function stageTrackerPersonChipHtml(p) {
      if (!p) return '';
      const n = String(Number(p.prs_merged) || 0);
      return `<span class="ham-badge ham-person-chip" title="${esc('PRs merged all time by ' + stageTrackerPersonTitle(p) + '; hover the name for the full counts')}">${esc(n)} merged</span>`;
    }
    // A row's person for grouping and the popover: the claimant when a
    // person or clanker holds it, else the item's author. Via-PR issue
    // rows keep their own author: the claimant (who is working it now)
    // outranks whoever filed it.
    function stageTrackerPersonLogin(item) {
      if (!item) return '';
      const c = typeof stageTrackerClaimant === 'function' ? stageTrackerClaimant(item) : null;
      if (c && (c.kind === 'clanker' || c.kind === 'person') && c.login) return String(c.login).replace(/^@/, '').trim();
      return String(item.author || '').replace(/^@/, '').trim();
    }
