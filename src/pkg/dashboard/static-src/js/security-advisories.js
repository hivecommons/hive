    // ── Security advisory count (#24076) ────────────────────────────────
    // The account menu's Activity group shows how many repository security
    // advisories are open (triage + draft), linked to GitHub's advisories
    // page. GET /api/security-advisories returns counts only, so nothing here
    // can show a title or reporter; details stay behind GitHub's permissions.
    // Unknown is never 0: when the hive cannot see every advisory the reading
    // is "—" with the reason in the tooltip, and the link stays.
    const SECURITY_ADVISORIES_POLL_MS = 5 * 60 * 1000;

    function securityAdvisoriesHref(base, repo) {
      return String(base || 'https://github.com').replace(/\/+$/, '') + '/' + repo + '/security/advisories';
    }
    function securityAdvisoriesStates(c) {
      const parts = [`${Number(c.open) || 0} open (${Number(c.triage) || 0} in triage, ${Number(c.draft) || 0} draft)`];
      parts.push(`${Number(c.closed) || 0} closed`, `${Number(c.published) || 0} published`);
      return parts.join(' · ');
    }
    // securityAdvisoriesModel turns the payload into one link per repo plus
    // the total line. data null (not read yet) or no repos hides the item.
    function securityAdvisoriesModel(data, base) {
      const repos = data && Array.isArray(data.repos) ? data.repos : [];
      if (!data || repos.length === 0) return { hidden: true, label: '', title: '', links: [] };
      const reading = c => (c.known ? `${Number(c.open) || 0} open` : '—');
      const detail = c => (c.known ? securityAdvisoriesStates(c) : 'Unknown: ' + (c.reason || 'the hive could not read the advisories'));
      const opens = "Opens GitHub's advisories page in a new tab; GitHub decides who sees the details.";
      const label = `Security advisories: ${reading(data)}`;
      // One repo: its own reason is the specific one. Several: the total,
      // then each repo's reading.
      const title = repos.length === 1 ? detail(repos[0])
        : detail(data) + '\n' + repos.map(r => `${r.repo}: ${detail(r)}`).join('\n');
      const links = repos.map(r => ({
        repo: r.repo,
        href: securityAdvisoriesHref(base, r.repo),
        label: repos.length > 1 ? `${r.repo}: ${reading(r)}` : label,
        title: repos.length > 1 ? `${r.repo}: ${detail(r)}\n${opens}` : `${title}\n${opens}`,
      }));
      const status = !data.known ? 'unknown' : (Number(data.open) > 0 ? 'open' : 'clear');
      return { hidden: false, status, label, title, links };
    }
    function securityAdvisoryLink(link) {
      const a = document.createElement('a');
      a.className = 'avatar-menu-item security-advisories-link';
      a.setAttribute('role', 'menuitem');
      a.href = link.href;
      a.target = '_blank';
      a.rel = 'noopener noreferrer';
      a.title = link.title;
      const icon = document.createElement('span');
      icon.className = 'nav-chip__icon';
      icon.setAttribute('aria-hidden', 'true');
      icon.textContent = '🛡';
      a.append(icon, document.createTextNode(link.label + ' ↗'));
      return a;
    }
    function renderSecurityAdvisories(data) {
      const wrap = document.getElementById('oc-security-advisories');
      if (!wrap) return;
      const m = securityAdvisoriesModel(data, window._githubBaseUrl);
      wrap.hidden = m.hidden;
      if (m.hidden) { wrap.replaceChildren(); return; }
      wrap.dataset.status = m.status;
      const nodes = [];
      if (m.links.length > 1) {
        const total = document.createElement('div');
        total.className = 'avatar-menu-caption security-advisories-total';
        total.title = m.title;
        total.textContent = m.label;
        nodes.push(total);
      }
      for (const link of m.links) nodes.push(securityAdvisoryLink(link));
      wrap.replaceChildren(...nodes);
    }
    async function refreshSecurityAdvisories() {
      let data = null;
      try {
        const res = await fetch('/api/security-advisories', { cache: 'no-store' });
        if (res.ok) data = await res.json();
      } catch (_) {
        // Leave the last reading; the next poll retries.
        return;
      }
      if (data) renderSecurityAdvisories(data);
    }
    dashboardScheduleWork('security-advisories', refreshSecurityAdvisories).catch(console.error);
    dashboardSetInterval('security-advisories', refreshSecurityAdvisories, SECURITY_ADVISORIES_POLL_MS);
