    /* ---- Clickable user avatars ---------------------------------------
       Every face on this dashboard links to that person's GitHub profile, so
       the avatar itself is the affordance rather than a separate glyph or a
       second anchor on the username beside it.

       ALWAYS github.com. Contributors, leaderboard entries and allowlisted
       users are identified by the github.com account that authenticated, even
       on a hive whose ORG lives on a GitHub Enterprise host — repo links are
       built from a host field, profile links are not.

       encodeURIComponent for the URL path segment; esc() for the quoted
       attribute values (this file's esc() does escape " ' and backtick, unlike
       the hub's, so it is safe in attributes here). */
    function ghProfileURL(username) {
      return `https://github.com/${encodeURIComponent(String(username || ''))}`;
    }

    /* Canonical avatar IMAGE url for a github.com login. The old form,
       github.com/<login>.png, answered with a 302 to
       avatars.githubusercontent.com — a cross-origin redirect Safari and
       Chrome refuse for image loads ("Origin ... is not allowed by
       Access-Control-Allow-Origin"), which broke every avatar — and for a
       login with no github.com account (probe or synthetic hive identities)
       it 404ed on every load. The CDN form serves the image directly, and
       serves a generated identicon rather than 404 for an unknown login.
       px, when given, requests a square render of that size (?s=). */
    function ghAvatarURL(username, px) {
      let u = `https://avatars.githubusercontent.com/${encodeURIComponent(String(username || ''))}`;
      if (px) u += `?s=${px}`;
      return u;
    }

    /* Wrap avatar markup in a profile anchor.

       display:inline-block with line-height:0 stops the anchor contributing a
       text baseline's worth of height to the table row or flex line that holds
       it; the avatars are 20-28px inline images that keep their own sizing.

       Returns the markup unwrapped when there is no username — an anchor to a
       profile that cannot exist is worse than no anchor at all. */
    function avatarProfileLink(username, label, avatarHTML) {
      const uname = String(username || '');
      if (!uname) return avatarHTML;
      const name = esc(label || uname);
      return `<a href="${esc(ghProfileURL(uname))}" target="_blank" rel="noopener noreferrer" ` +
        `title="${name}" aria-label="${name}" ` +
        `style="display:inline-block;line-height:0;text-decoration:none">${avatarHTML}</a>`;
    }

    /* Round avatar <img>, at the given rendered size in CSS pixels. src may be
       an explicit avatar_url from the API (GitHub's CDN URL, not derivable from
       the login) or, when that is absent, the canonical avatar CDN url
       (ghAvatarURL). onerror hides a failed load rather than leaving a
       broken-image glyph — which would read as a dead control now that the
       image is inside a link. */
    function avatarImg(src, px, extraStyle) {
      return `<img src="${esc(src)}" alt="" width="${px}" height="${px}" ` +
        `style="width:${px}px;height:${px}px;border-radius:50%;vertical-align:middle;` +
        `${extraStyle || ''}" data-error-action="gh19">`;
    }

    /* The common case: a linked, round avatar for a github.com login. avatarURL
       is optional and wins when present. */
    function linkedAvatar(username, px, label, avatarURL, extraStyle) {
      const src = avatarURL || ghAvatarURL(username);
      return avatarProfileLink(username, label, avatarImg(src, px, extraStyle));
    }

    /* A tracker row's clanker face: the contributor whose relay is running the
       agent, drawn in the slot the robot glyph used to occupy. The operator
       asked to see WHO is acting without hovering (#22383 extended).

       Deliberately NOT linked. The face sits inside the row's own link (the
       #number chip) or inside the chevron, and a second anchor inside those
       would nest one interactive element in another. The row's title already
       names the person; this only has to show the face.

       Only a login we actually HAVE is drawn. A contributor id (c-<hex>) is a
       relay identity, not a GitHub account, and there is no avatar URL to
       derive from it - so a row that knows only the id keeps the existing
       glyph. On a load error the image is swapped back to that same glyph by
       the hamFaceFallback handler (data-face-* carries what the fallback
       needs), never left as a hole or a broken-image icon. */
    const CLANKER_FACE_PX = 13;
    // anyKind draws a person's face too (the holder on a Claimed chevron).
    function clankerFace(kind, login, cls, label, px, anyKind) {
      const name = String(login || '').trim().replace(/^@/, '');
      const size = Number(px) || CLANKER_FACE_PX;
      const face = (anyKind || String(kind) === 'clanker') && name && typeof ghAvatarURL === 'function';
      if (!face) return typeof stageTrackerIcon === 'function' ? stageTrackerIcon(kind, cls, label) : '';
      const title = String(label || '') || `@${name}'s clanker`;
      // 2x requested: the rendered slot is 12-13px on a retina dashboard and a
      // 1x face is visibly soft beside the 1.5px-stroke glyphs around it.
      // The round crop and baseline nudge live in the .ham-face rule
      // (tracker.css), not inline: the style ratchet only goes down.
      return `<img class="${esc(cls || '')} ham-face" src="${esc(ghAvatarURL(name, size * 2))}" ` +
        `alt="" title="${esc(title)}" width="${size}" height="${size}" loading="lazy" decoding="async" ` +
        `referrerpolicy="no-referrer" data-error-action="hamFaceFallback" ` +
        `data-face-kind="${esc(String(kind))}" data-face-class="${esc(cls || '')}" ` +
        `data-face-label="${esc(title)}">`;
    }

    /* identityKeyProvider classifies a raw identity key by its prefix —
       "google:…" → google, "ibmid:…" → ibmid, "microsoft:…"/"ms:…" →
       microsoft, anything with no "provider:" prefix (a plain GitHub login,
       or legacy "github:<login>") → github. Mirrors the hub dashboard's
       identityProviderFromKey (pkg/hub/saas.go) so the two badges classify a
       given key identically; kept as a separate copy because this file and
       the hub dashboard are different bundles with no shared JS module. */
    function identityKeyProvider(key) {
      key = String(key || '');
      if (key.indexOf('github.com/') === 0 || key.indexOf('github:') === 0) return 'github';
      var m = key.match(/^([a-z][a-z0-9_-]*):/);
      if (!m) return 'github';
      return m[1] === 'ms' ? 'microsoft' : m[1];
    }

    /* accessRowAvatar renders the avatar for one authorized-users row. A
       GitHub identity keeps the existing linked github.com avatar + profile
       link. A non-GitHub identity (ibmid/google/microsoft) has no github.com
       profile to link to — linking one anyway 404s and points at someone
       else's account by coincidence of URL-shape — so it gets a plain,
       unlinked initials tile instead. displayName (may be '') seeds the
       initial; the raw key is the tooltip either way. */
    function accessRowAvatar(key, displayName, px) {
      var provider = identityKeyProvider(key);
      var title = String(key || '') + (displayName ? ' (' + displayName : '') + (displayName ? ')' : '');
      if (provider === 'github') return linkedAvatar(key, px, title, '', 'margin-right:6px');
      var initial = esc((displayName || key || '?').trim().charAt(0).toUpperCase() || '?');
      return '<span title="' + esc(title) + '" style="display:inline-flex;align-items:center;justify-content:center;' +
        'width:' + px + 'px;height:' + px + 'px;border-radius:50%;margin-right:var(--sp-3);flex:none;' +
        'background:var(--line);color:var(--muted);font-size:' + Math.max(10, Math.round(px * 0.5)) + 'px;font-weight:600">' +
        initial + '</span>';
    }

    /* Rendered avatar sizes, in CSS pixels. The contributor cards and the
       leaderboard rows share a size because they are the same kind of roster;
       the Security tab's Access subsection allowlist is a denser config list. */
    const CONTRIBUTOR_AVATAR_PX = 28;
    const ACCESS_LIST_AVATAR_PX = 20;

    // Active contributor filter set — empty means "all"
    let _contributorFilters = new Set();
    // Cache the last fetched contributor list for re-rendering on filter change
    let _cachedContributors = [];
    // Set once the roster has been read at least once; the left-menu
    // Contributors disclosure uses it to tell "never loaded" from "empty".
    let _contributorsLoaded = false;
    let _contributorFetchID = 0;
    // Clanker grant state for the contributor cards. The server sends this
    // block only to a verified owner; null means "no card control". The grant
    // list is flattened into a Map once per fetch so a card costs one lookup
    // however many grants the hive has.
    let _clankerAgent = null;
    let _clankerGrantsByLogin = new Map();
    // Per (login, role) runner cap from the server's grant_limits, and the
    // live runner count from its runners block. Both are nested Maps so a card
    // reads its own numbers without scanning the hive's whole grant list.
    let _clankerGrantLimits = new Map();
    let _clankerRunners = new Map();

    const CONTRIBUTOR_FILTER_ALL = 'all';
    const CONTRIBUTOR_FILTER_ACTIVE = 'active';
    const CONTRIBUTOR_FILTER_TIERS = ['newcomer', 'contributor', 'trusted', 'merger', 'advisor', 'revoked'];

    function renderContributorFilters(contributors) {
      const bar = document.getElementById('contributors-filters');
      if (!bar) return;
      // Count per category
      const activeCount = (contributors || []).filter(c => c.active).length;
      const tierCounts = {};
      for (const t of CONTRIBUTOR_FILTER_TIERS) tierCounts[t] = 0;
      for (const c of (contributors || [])) {
        if (tierCounts.hasOwnProperty(c.trust_tier)) tierCounts[c.trust_tier]++;
      }
      const totalCount = (contributors || []).length;

      const isAllActive = _contributorFilters.size === 0;

      function pill(key, label, count) {
        const active = key === CONTRIBUTOR_FILTER_ALL ? isAllActive : _contributorFilters.has(key);
        const bg = active ? 'var(--line)' : 'transparent';
        const fg = active ? 'var(--text)' : 'var(--muted)';
        const border = 'var(--line)';
        return `<button class="hv-btn btn-primary btn-sm" data-action="toggleContributorFilter" data-arg0="${key}" style="display:inline-flex;align-items:center;gap:var(--sp-2);padding:var(--sp-2) var(--sp-5);border-radius:var(--r-pill);font-size:0.72rem;font-weight:600;cursor:pointer;border:1px solid ${border};background:${bg};color:${fg};transition:all 0.15s">${esc(label)} <span style="opacity:0.8">${count}</span></button>`;
      }

      let html = pill(CONTRIBUTOR_FILTER_ALL, 'All', totalCount);
      html += pill(CONTRIBUTOR_FILTER_ACTIVE, 'Active', activeCount);
      for (const t of CONTRIBUTOR_FILTER_TIERS) {
        html += pill(t, t.charAt(0).toUpperCase() + t.slice(1), tierCounts[t]);
      }
      setIfChanged(bar, html);
    }

    // Exposed globally for onclick
    window.toggleContributorFilter = function(key) {
      if (key === CONTRIBUTOR_FILTER_ALL) {
        _contributorFilters.clear();
      } else {
        if (_contributorFilters.has(key)) {
          _contributorFilters.delete(key);
        } else {
          _contributorFilters.add(key);
        }
      }
      renderContributorFilters(_cachedContributors);
      renderContributors(_cachedContributors);
    };

    function matchesContributorFilter(c) {
      // "All" selected — include everyone (revoked will be split out in renderContributors)
      if (_contributorFilters.size === 0) return true;
      for (const f of _contributorFilters) {
        if (f === CONTRIBUTOR_FILTER_ACTIVE && c.active) return true;
        if (f === c.trust_tier) return true;
      }
      return false;
    }

    async function fetchContributors() {
      const requestID = ++_contributorFetchID;
      try {
        const res = await fetch('/api/contributors');
        if (!res.ok) throw new Error('HTTP ' + res.status);
        const data = await res.json();
        if (requestID !== _contributorFetchID) return;
        if (!Array.isArray(data.contributors)) throw new Error('Invalid contributor roster');
        const clankerStats = (data.clanker_stats && typeof data.clanker_stats === 'object') ? data.clanker_stats : {};
        data.contributors.forEach(c => { c.clanker_stats = clankerStats[String(c.github_username || '').toLowerCase()] || null; });
        _clankerAgent = (data.clanker_agent && typeof data.clanker_agent === 'object') ? data.clanker_agent : null;
        _clankerGrantsByLogin = new Map();
        _clankerGrantLimits = new Map();
        _clankerRunners = new Map();
        if (_clankerAgent) {
          const grants = (_clankerAgent.grants && typeof _clankerAgent.grants === 'object') ? _clankerAgent.grants : {};
          Object.keys(grants).forEach(login => {
            const roles = Array.isArray(grants[login]) ? grants[login] : [];
            _clankerGrantsByLogin.set(String(login).toLowerCase(), new Set(roles.map(r => String(r || '').toLowerCase())));
          });
          _clankerGrantLimits = contributorClankerNumberMap(_clankerAgent.grant_limits, true);
          _clankerRunners = contributorClankerNumberMap(_clankerAgent.runners, false);
        }
        _cachedContributors = data.contributors;
        _contributorsLoaded = true;
        const draw = () => { renderContributorFilters(_cachedContributors); renderContributors(_cachedContributors); };
        if (!(typeof oneSectionDefer === 'function' && oneSectionDefer('contributors-section', 'contributors', draw))) draw();
        updateContributorBadge(data.contributorPool);
      } catch (e) {
        if (requestID !== _contributorFetchID) return;
        console.warn('Failed to refresh contributors:', e);
        updateContributorBadge(null);
      }
    }

    const CONTRIB_TINT_CACHE_TTL_MS = 7 * 24 * 60 * 60 * 1000;
    const _contribTintMemory = new Map();

    function contribTintFallback(login) {
      const text = String(login || 'contributor');
      let hash = 0;
      for (let i = 0; i < text.length; i++) hash = ((hash << 5) - hash + text.charCodeAt(i)) | 0;
      const hue = Math.abs(hash) % 360;
      const hue2 = (hue + 38 + (Math.abs(hash >> 8) % 74)) % 360;
      return { accent: hslToHex(hue, 62, 58), accent2: hslToHex(hue2, 54, 48) };
    }

    function hslToHex(h, s, l) {
      s /= 100; l /= 100;
      const k = n => (n + h / 30) % 12;
      const a = s * Math.min(l, 1 - l);
      const f = n => l - a * Math.max(-1, Math.min(k(n) - 3, Math.min(9 - k(n), 1)));
      return '#' + [f(0), f(8), f(4)].map(v => Math.round(255 * v).toString(16).padStart(2, '0')).join('');
    }

    function rgbToHex(r, g, b) {
      return '#' + [r, g, b].map(v => {
        return Math.max(0, Math.min(255, Math.round(v))).toString(16).padStart(2, '0');
      }).join('');
    }

    function rgbSaturation(r, g, b) {
      const max = Math.max(r, g, b);
      const min = Math.min(r, g, b);
      return max === 0 ? 0 : (max - min) / max;
    }

    function contribTintFromPixels(pixels) {
      const buckets = new Map();
      for (let i = 0; i < pixels.length; i += 4) {
        const a = pixels[i + 3] == null ? 255 : pixels[i + 3];
        if (a < 180) continue;
        const r = pixels[i], g = pixels[i + 1], b = pixels[i + 2];
        const lum = 0.2126 * r + 0.7152 * g + 0.0722 * b;
        const sat = rgbSaturation(r, g, b);
        if (lum < 28 || lum > 236 || sat < 0.18) continue;
        const key = [r >> 4, g >> 4, b >> 4].join(',');
        const prev = buckets.get(key) || { count: 0, r: 0, g: 0, b: 0, score: 0 };
        prev.count++;
        prev.r += r; prev.g += g; prev.b += b;
        prev.score += 1 + sat * 2 + (lum > 48 && lum < 210 ? 0.5 : 0);
        buckets.set(key, prev);
      }
      const ranked = Array.from(buckets.values()).map(v => ({ count: v.count, r: v.r / v.count, g: v.g / v.count, b: v.b / v.count, score: v.score })).sort((a, b) => b.score - a.score);
      if (!ranked.length) return null;
      const primary = ranked[0];
      let secondary = ranked.find(c => Math.abs(c.r - primary.r) + Math.abs(c.g - primary.g) + Math.abs(c.b - primary.b) > 96) || ranked[1] || primary;
      return { accent: rgbToHex(primary.r, primary.g, primary.b), accent2: rgbToHex(secondary.r, secondary.g, secondary.b) };
    }

    function contribTintCacheKey(login) { return 'hive-contrib-tint:' + String(login || '').toLowerCase(); }

    function contribTintReadCache(login) {
      const key = contribTintCacheKey(login);
      if (_contribTintMemory.has(key)) return _contribTintMemory.get(key);
      let raw = null;
      try { raw = localStorage.getItem(key); } catch { return null; }
      const parsed = safeJsonParse(raw || '{}', {});
      if (!parsed || !parsed.accent || !parsed.accent2 || Date.now() - (parsed.ts || 0) > CONTRIB_TINT_CACHE_TTL_MS) return null;
      const tint = { accent: parsed.accent, accent2: parsed.accent2 };
      _contribTintMemory.set(key, tint);
      return tint;
    }

    function contribTintWriteCache(login, tint) {
      if (!tint) return;
      const key = contribTintCacheKey(login);
      _contribTintMemory.set(key, tint);
      try { localStorage.setItem(key, JSON.stringify({ accent: tint.accent, accent2: tint.accent2, ts: Date.now() })); } catch {}
    }

    function applyContributorTint(card, tint) {
      if (!card || !tint) return;
      card.style.setProperty('--contrib-accent', tint.accent);
      card.style.setProperty('--contrib-accent-2', tint.accent2);
      card.dataset.contribTintReady = '1';
    }

    function tintContributorCards() {
      document.querySelectorAll('.contrib-card[data-contrib-login]').forEach(card => {
        const login = card.dataset.contribLogin || '';
        const avatar = card.dataset.contribAvatar || '';
        const cached = contribTintReadCache(login);
        if (cached) { applyContributorTint(card, cached); return; }
        const fallback = contribTintFallback(login);
        applyContributorTint(card, fallback);
        if (!avatar) { contribTintWriteCache(login, fallback); return; }
        const img = new Image();
        img.crossOrigin = 'anonymous';
        img.onload = () => {
          try {
            const canvas = document.createElement('canvas');
            canvas.width = 16; canvas.height = 16;
            const ctx = canvas.getContext('2d', { willReadFrequently: true });
            if (!ctx) throw new Error('canvas unavailable');
            ctx.drawImage(img, 0, 0, 16, 16);
            const tint = contribTintFromPixels(ctx.getImageData(0, 0, 16, 16).data) || fallback;
            contribTintWriteCache(login, tint);
            applyContributorTint(card, tint);
          } catch { contribTintWriteCache(login, fallback); }
        };
        img.onerror = () => contribTintWriteCache(login, fallback);
        img.src = avatar;
      });
    }

    /* Clanker MTTR and rework (hivecommons/hive#20604): all-time and the last
       30 days, each with its sample size n. Under CLANKER_LOW_SAMPLE_N the
       value stays and gets a "low sample" hint. */
    const CLANKER_LOW_SAMPLE_N = 5;
    function clankerDuration(sec) {
      const m = Math.round((Number(sec) || 0) / 60);
      if (m < 60) return m + 'm';
      const h = m / 60;
      if (h < 48) return (Math.round(h * 10) / 10) + 'h';
      return (Math.round(h / 24 * 10) / 10) + 'd';
    }
    function clankerWindowText(w, kind) {
      if (!w) return 'n/a';
      const n = kind === 'mttr' ? (Number(w.n) || 0) : (Number(w.rework_n) || 0);
      if (!n) return 'n/a';
      const low = n < CLANKER_LOW_SAMPLE_N ? ' (low sample)' : '';
      if (kind === 'mttr') return `${clankerDuration(w.mttr_median_s)} n=${n}${low}`;
      return `mean ${Number(w.rework_mean) || 0} / median ${Number(w.rework_median) || 0} (CI ${Number(w.rework_ci) || 0}, review ${Number(w.rework_review) || 0}) n=${n}${low}`;
    }
    function clankerStatsCell(st, kind) {
      if (!st || !st.all_time) return '<span class="text-muted">n/a</span>';
      const all = clankerWindowText(st.all_time, kind);
      const recent = clankerWindowText(st.last_30d, kind);
      const since = (kind !== 'mttr' && st.rework_since) ? `\nRework tracked since ${st.rework_since}` : '';
      return `<span class="contrib-clanker-stat" title="${esc('All-time: ' + all + '\nLast 30 days: ' + recent + since)}">${esc(all)}<br><span class="text-muted">30d: ${esc(recent)}</span></span>`;
    }
    function contributorClankerStatsBadge(c) {
      const st = c && c.clanker_stats;
      if (!st || !st.all_time) return '';
      const prs = (Array.isArray(st.prs) ? st.prs : []).slice(0, 10)
        .map(r => `${r.repo}#${r.pr} ${r.state}${r.mttr_s ? ' in ' + clankerDuration(r.mttr_s) : ''} · rework CI ${r.rework_ci || 0}, review ${r.rework_review || 0}${r.rework_tracked ? '' : ' (not tracked)'}`)
        .join('\n');
      const closed = Number(st.all_time.closed) || 0;
      const tip = `MTTR all-time: ${clankerWindowText(st.all_time, 'mttr')}\nMTTR 30d: ${clankerWindowText(st.last_30d, 'mttr')}\nRework all-time: ${clankerWindowText(st.all_time, 'rework')}\nRework 30d: ${clankerWindowText(st.last_30d, 'rework')}\nClosed or abandoned: ${closed}${prs ? '\n\n' + prs : ''}`;
      return `<span class="contrib-clanker-stats" title="${esc(tip)}">MTTR ${esc(clankerWindowText(st.all_time, 'mttr'))} · Rework ${esc(st.all_time.rework_n ? String(Number(st.all_time.rework_mean) || 0) + '/PR' : 'n/a')}${closed ? ' · Closed ' + closed : ''}</span>`;
    }

    function contributorAbandonedBadge(c) {
      const count = Number(c.abandoned) || 0;
      if (count <= 0) return '';
      const recent = (Array.isArray(c.abandoned_prs) ? c.abandoned_prs : []).slice()
        .sort((a, b) => String(b.at || '').localeCompare(String(a.at || ''))).slice(0, 5);
      const tooltip = recent.map(r => `${r.repo}#${r.pr} → ${r.adopted_into_pr ? '#' + r.adopted_into_pr : 'in-place'} · ${r.reason || 'unknown'} · ${r.at || 'unknown time'}`).join('\n') || 'PRs adopted by the hive';
      return `<span class="contrib-abandoned" title="${esc(tooltip)}">Abandoned ${count}</span>`;
    }

    // The repositories this contributor is not offered tasks from right now,
    // because their agent could not push to their fork there (repo_push_holds
    // on GET /api/contributors). One row per hold; the reported reason and the
    // fix are in the tooltip.
    function contributorPushHolds(c) {
      const holds = Array.isArray(c.repo_push_holds) ? c.repo_push_holds : [];
      return holds.map(h => {
        const until = h.until ? formatDashboardDateTime(h.until, undefined, h.until) : 'it is lifted';
        const count = Number(h.count) || 0;
        const pr = Number(h.pr_number) || 0;
        const tooltip = (h.reason ? 'Reported: ' + h.reason + '\n' : '') + (pr > 0 ?
          'Rework on this PR is held until the hold ends. Check the contributor’s write access to the PR branch.' :
          'Not offered tasks from this repository until the hold ends: the agent could not push to the fork. ' +
          'The contributor fixes it by syncing the fork (Sync fork on the fork\'s GitHub page) or by giving the token the workflow scope: gh auth refresh -h github.com -s workflow');
        return `<div class="contrib-push-hold" title="${esc(tooltip)}">Push hold: ${esc(String(h.repo || ''))}${pr > 0 ? '#' + pr : ''} until ${esc(String(until))}${count > 1 ? ' (hold ' + count + ')' : ''}</div>`;
      }).join('');
    }

    // A live relay whose GitHub token lacks the workflow scope (#23930): it
    // cannot push a branch that carries upstream workflow changes, and the
    // hive cannot sync its fork when the fork is behind on one.
    function contributorWorkflowScope(c) {
      if (c.can_update_workflows !== false) return '';
      const tooltip = 'The relay reported at start that its GitHub token has no workflow scope. ' +
        'Pushes and fork syncs that touch .github/workflows/ are refused until the contributor runs: gh auth refresh -h github.com -s workflow';
      return `<div class="contrib-push-hold" title="${esc(tooltip)}">Token lacks the workflow scope</div>`;
    }

    // The holds that keep this contributor from being offered any task right
    // now because their provider account is out of quota (quota_holds on
    // GET /api/contributors), one row per relay session; the reported reason
    // is in the tooltip.
    function contributorQuotaHolds(c) {
      const holds = Array.isArray(c.quota_holds) ? c.quota_holds : [];
      return holds.map(h => {
        const until = h.until ? formatDashboardDateTime(h.until, undefined, h.until) : 'it is lifted';
        const count = Number(h.count) || 0;
        const tooltip = (h.reason ? 'Reported: ' + h.reason + '\n' : '') +
          'Not offered any task until then: the provider says the account is out of quota. ' +
          (h.reset_stated ? 'The time is the reset the provider gave. ' : 'The provider gave no reset time the hive could read, so this is when the hive tries again. ') +
          'A task that completes with something to show for it lifts the hold. Tasks that failed this way were not counted as failures of their issues.';
        return `<div class="contrib-quota-hold" title="${esc(tooltip)}">Out of provider quota until ${esc(String(until))}${count > 1 ? ' (hold ' + count + ')' : ''}${h.session ? ' · session ' + esc(String(h.session)) : ''}</div>`;
      }).join('');
    }

    /* ---- Clanker role grants on a contributor card -----------------------
       An owner grants a Clanker role to one identity here, without leaving
       the Contributors section. The data comes from the owner-only
       clanker_agent block of /api/contributors, and every write goes through
       the settings panel's own PUT /api/config/governor/hub, which is
       owner-only on the server. A role that hub.clanker_agent_roles does not
       permit is locked on purpose: permitting a role is a hive-wide decision
       made in Settings, never a side effect of a tick here. The row looks
       locked, and its tooltip and hint say where to turn the role on. The
       trust floor is stated up front: a tick
       for a below-floor identity saves (the grant is real) but admission
       still refuses the claim until the tier reaches the floor. */
    const CONTRIB_CLANKER_TIER_RANK = { newcomer: 0, advisor: 0, contributor: 1, trusted: 2, merger: 3 };

    // Where a role is permitted, in the words Settings uses for it, and the
    // link that opens Settings on that control (handleSettingHash).
    const CLANKER_ROLES_SETTING_PATH = 'Settings > Hub > ClankeR-run hive agent roles';
    const CLANKER_ROLES_SETTING_HREF = '#settings/hub.clanker_agent_roles';

    function contributorCanGrantClankerRole() {
      return _clankerAgent !== null &&
        typeof dashboardRoleAtLeast === 'function' &&
        dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
    }

    function contributorClankerGranted(login) {
      return _clankerGrantsByLogin.get(String(login || '').toLowerCase()) || new Set();
    }

    // contributorClankerNumberMap flattens the server's login -> role -> number
    // blocks (grant_limits, runners) into nested Maps. positiveOnly drops the
    // zero entries grant_limits omits anyway, so "no entry" reads as the
    // documented default: no cap.
    function contributorClankerNumberMap(block, positiveOnly) {
      const out = new Map();
      if (!block || typeof block !== 'object') return out;
      Object.keys(block).forEach(login => {
        const perRole = block[login];
        if (!perRole || typeof perRole !== 'object') return;
        const roles = new Map();
        Object.keys(perRole).forEach(role => {
          const n = Math.max(0, Math.floor(Number(perRole[role]) || 0));
          if (positiveOnly && n === 0) return;
          roles.set(String(role).toLowerCase(), n);
        });
        if (roles.size) out.set(String(login).toLowerCase(), roles);
      });
      return out;
    }

    function contributorClankerLimit(login, role) {
      const roles = _clankerGrantLimits.get(String(login || '').toLowerCase());
      return roles ? (roles.get(String(role || '').toLowerCase()) || 0) : 0;
    }

    function contributorClankerRunning(login, role) {
      const roles = _clankerRunners.get(String(login || '').toLowerCase());
      return roles ? (roles.get(String(role || '').toLowerCase()) || 0) : 0;
    }

    function contributorClankerSection(c, login) {
      if (!login || !contributorCanGrantClankerRole()) return '';
      const available = Array.isArray(_clankerAgent.roles_available) ? _clankerAgent.roles_available : [];
      const permitted = new Set((Array.isArray(_clankerAgent.roles_permitted) ? _clankerAgent.roles_permitted : [])
        .map(r => String(r || '').toLowerCase()));
      const floors = (_clankerAgent.role_floors && typeof _clankerAgent.role_floors === 'object') ? _clankerAgent.role_floors : {};
      const granted = contributorClankerGranted(login);
      // With no configured role and no grant there is nothing to show. A
      // stale grant for a role that is no longer available still renders, so
      // the owner can remove it from the card.
      if (!available.length && !granted.size) return '';
      const tier = String(c.trust_tier || '').toLowerCase();
      const tierRank = CONTRIB_CLANKER_TIER_RANK[tier] === undefined ? 0 : CONTRIB_CLANKER_TIER_RANK[tier];
      const rows = available.map(rawRole => {
        const role = String(rawRole || '').toLowerCase();
        if (!role) return '';
        const roleEsc = esc(role);
        const isPermitted = permitted.has(role);
        const isGranted = granted.has(role);
        const floor = String(floors[role] || 'trusted').toLowerCase();
        const belowFloor = tierRank < (CONTRIB_CLANKER_TIER_RANK[floor] === undefined ? 2 : CONTRIB_CLANKER_TIER_RANK[floor]);
        let note;
        if (!isPermitted) {
          note = 'Not permitted on this hive yet. Turn it on in <a href="' + CLANKER_ROLES_SETTING_HREF + '">' +
            esc(CLANKER_ROLES_SETTING_PATH) + '</a>.';
        } else if (belowFloor) {
          note = 'needs trust tier ' + esc(floor) + '; this identity is ' + esc(tier || 'newcomer') +
            ', so the grant is saved but admission refuses the claim until the tier reaches ' + esc(floor);
        } else {
          note = 'may run this role in a ClankeR';
        }
        const inputId = esc(contributorClankerInputID(login, role));
        const limit = contributorClankerLimit(login, role);
        const running = contributorClankerRunning(login, role);
        // The cap control exists only for a granted role: a cap on an
        // ungranted role would be inert, and the server drops such a grant
        // anyway. Blank means no cap, the default.
        const capControl = isGranted
          ? '<span class="clanker-runner-cap">max ' +
            '<input type="number" min="0" step="1" data-ux-tier="advanced" value="' + (limit > 0 ? limit : '') + '"' +
            ' placeholder="no cap" aria-label="Maximum runners of ' + roleEsc + ' for ' + esc(login) + '"' +
            ' data-change-action="setContributorClankerMaxRunners" data-arg0="' + esc(login) + '" data-arg1="' + roleEsc + '" data-arg-types="s,s,N">' +
            ' runners, running ' + running + '</span>'
          : '';
        // A locked row is one tooltip trigger, so the box, its label and the
        // hint all explain the lock. It takes focus itself because a disabled
        // checkbox cannot; title is the fallback for the shared tooltip.
        const lockTip = isPermitted ? '' : 'Not permitted on this hive yet. Turn it on in ' + CLANKER_ROLES_SETTING_PATH +
          (isGranted ? ' and save. The grant is already here.' : ', save, then tick it here.');
        return '<div class="clanker-role-option contrib-clanker-row' +
          (lockTip
            ? ' contrib-clanker-locked config-tip-host" role="group" tabindex="0" aria-label="' + roleEsc + ', not permitted"' +
              ' aria-describedby="' + inputId + '-note" title="' + esc(lockTip) + '">'
            : '">') +
          '<input type="checkbox" data-ux-tier="advanced" id="' + inputId + '"' +
          (isGranted ? ' checked' : '') +
          (isPermitted ? '' : ' disabled aria-disabled="true"') +
          ' data-change-action="setContributorClankerGrant" data-arg0="' + esc(login) + '" data-arg1="' + roleEsc + '" data-arg-types="s,s,c"' +
          ' aria-describedby="' + inputId + '-note">' +
          '<label for="' + inputId + '">' + roleEsc + '</label>' +
          '<span class="clanker-role-note" id="' + inputId + '-note">' + note + '</span>' +
          capControl +
          (lockTip ? '<span class="config-tooltip" role="tooltip">' + esc(lockTip) + '</span>' : '') +
          '</div>';
      }).join('');
      const chips = Array.from(granted).sort()
        .map(role => {
          const roleEsc = esc(role);
          return '<span class="clanker-grant-chip">' + roleEsc +
            '<button type="button" data-ux-tier="advanced" class="clanker-grant-remove" data-action="removeContributorClankerGrant"' +
            ' data-arg0="' + esc(login) + '" data-arg1="' + roleEsc + '" data-arg-types="s,s"' +
            ' aria-label="Remove grant for ' + esc(login) + ' to run ' + roleEsc + '">✕</button></span>';
        }).join('');
      // Collapsed on every first render (the open set is session-only, never
      // persisted), and kept open across the re-render a grant or revoke
      // triggers, so an edit does not eject the operator from the section.
      const bodyID = contributorClankerRolesBodyID(login);
      const open = _clankerRolesOpen.has(String(login || '').toLowerCase());
      // The summary is what a collapsed operator decides on: how many grants
      // exist out of how many roles, and any grant that is saved but cannot be
      // admitted yet, which must not read as "all fine".
      const notPermitted = Array.from(granted).filter(r => !permitted.has(r)).length;
      const summary = granted.size + ' granted of ' + available.length +
        (notPermitted ? ' · ' + notPermitted + ' not permitted yet' : '');
      return '<div class="contrib-clanker" data-contrib-clanker-login="' + esc(login) + '">' +
        '<button type="button" class="contrib-clanker-toggle" data-ux-tier="advanced"' +
        ' data-action="toggleContributorClankerRoles" data-arg0="' + esc(login) + '"' +
        ' aria-expanded="' + (open ? 'true' : 'false') + '" aria-controls="' + esc(bodyID) + '">' +
        '<span class="contrib-clanker-caret" aria-hidden="true">' + (open ? '▾' : '▸') + '</span>' +
        '<span class="contrib-clanker-title">ClankeR agent roles</span>' +
        '<span class="contrib-clanker-summary">' + esc(summary) + '</span>' +
        '</button>' +
        '<div class="contrib-clanker-body" id="' + esc(bodyID) + '"' + (open ? '' : ' hidden') + '>' +
        (chips
          ? '<div class="clanker-grants">' + chips + '</div>'
          : '<div class="clanker-help">No role granted. Ticking one lets this identity run that hive agent inside its ClankeR.</div>') +
        '<div class="clanker-settings">' + rows + '</div>' +
        '</div></div>';
    }

    // contributorClankerWrite PUTs the whole grant list through the settings
    // endpoint (there is no third endpoint). The list is rebuilt from the
    // server's flattened map, so a save never drops another identity's grant.
    async function contributorClankerWrite(login, role, granted, maxRunners) {
      login = String(login || '').trim().toLowerCase();
      role = String(role || '').trim().toLowerCase();
      if (!login || !role || !_clankerAgent) return;
      // A cap edit keeps the grant; a toggle keeps whatever cap it had. An
      // undefined maxRunners means "unchanged", so 0 is a real value here.
      const nextLimit = maxRunners === undefined ? contributorClankerLimit(login, role) : Math.max(0, Math.floor(Number(maxRunners) || 0));
      const grants = [];
      _clankerGrantsByLogin.forEach((roles, otherLogin) => {
        roles.forEach(r => {
          if (otherLogin === login && r === role) return;
          const limit = contributorClankerLimit(otherLogin, r);
          grants.push(limit > 0 ? { login: otherLogin, role: r, max_runners: limit } : { login: otherLogin, role: r });
        });
      });
      if (granted) {
        grants.push(nextLimit > 0 ? { login: login, role: role, max_runners: nextLimit } : { login: login, role: role });
      }
      grants.sort((a, b) => (a.role === b.role ? (a.login < b.login ? -1 : a.login > b.login ? 1 : 0) : (a.role < b.role ? -1 : 1)));
      try {
        const res = await fetch('/api/config/governor/hub', {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify({ clanker_agent_grants: grants }),
        });
        if (!res.ok) {
          const err = await res.json().catch(() => ({}));
          await hiveAlert('Failed to save the ClankeR grant: ' + (err.error || res.statusText));
          return;
        }
        const roles = _clankerGrantsByLogin.get(login) || new Set();
        if (granted) roles.add(role); else roles.delete(role);
        if (roles.size) _clankerGrantsByLogin.set(login, roles); else _clankerGrantsByLogin.delete(login);
        const limits = _clankerGrantLimits.get(login) || new Map();
        if (granted && nextLimit > 0) limits.set(role, nextLimit); else limits.delete(role);
        if (limits.size) _clankerGrantLimits.set(login, limits); else _clankerGrantLimits.delete(login);
        renderContributors(_cachedContributors);
        restoreContributorClankerFocus(login, role);
      } catch (e) {
        await hiveAlert('Error saving the ClankeR grant: ' + e.message);
      }
    }

    function setContributorClankerGrant(login, role, granted) {
      contributorClankerWrite(login, role, granted === true);
    }

    // setContributorClankerMaxRunners saves the cap for one granted role. 0 or
    // an empty input clears it back to "no cap".
    function setContributorClankerMaxRunners(login, role, raw) {
      contributorClankerWrite(login, role, true, Math.max(0, Math.floor(Number(raw) || 0)));
    }

    function removeContributorClankerGrant(login, role) {
      contributorClankerWrite(login, role, false);
    }

    // Which identities' role list the operator has opened in THIS page. It is
    // deliberately not persisted: a reload starts collapsed. It exists so the
    // re-render after a grant or revoke can keep the section open.
    const _clankerRolesOpen = new Set();

    function contributorClankerRolesBodyID(login) {
      return 'contrib-clanker-roles-' + String(login || '').toLowerCase();
    }

    // toggleContributorClankerRoles flips the disclosure. The button carries
    // aria-expanded and the body carries hidden, so a screen reader and the
    // keyboard get the same answer as the eye; Enter and Space work because it
    // is a real <button>.
    function toggleContributorClankerRoles(login) {
      login = String(login || '').trim().toLowerCase();
      if (!login) return;
      const bodyID = contributorClankerRolesBodyID(login);
      const body = document.getElementById(bodyID);
      const btn = document.querySelector('.contrib-clanker-toggle[aria-controls="' + bodyID + '"]');
      const open = !(btn && btn.getAttribute('aria-expanded') === 'true');
      if (btn) btn.setAttribute('aria-expanded', open ? 'true' : 'false');
      const caret = btn && btn.querySelector ? btn.querySelector('.contrib-clanker-caret') : null;
      if (caret) caret.textContent = open ? '▾' : '▸';
      if (body) body.hidden = !open;
      if (open) _clankerRolesOpen.add(login);
      else _clankerRolesOpen.delete(login);
    }

    // contributorClankerInputID names one role's checkbox. The id is derived
    // here and used both in the markup and in the focus restore, so the
    // restore never has to search the document by a quoted attribute.
    function contributorClankerInputID(login, role) {
      return 'contrib-clanker-' + String(login || '').toLowerCase() + '-' + String(role || '').toLowerCase();
    }

    // restoreContributorClankerFocus puts keyboard focus back on the role's
    // checkbox after the re-render (both a toggle and a removal re-render the
    // grid, and losing focus would send a keyboard user back to the top).
    function restoreContributorClankerFocus(login, role) {
      const el = document.getElementById(contributorClankerInputID(login, role));
      if (el && typeof el.focus === 'function') el.focus({ preventScroll: true });
    }

    function renderContributors(contributors) {
      refreshSectionCardShell('contributors-section');
      setSectionSummary('contributors-section', contributorsSectionSummary(contributors, null));
      const panel = document.getElementById('contributors-panel');
      if (!panel) return;
      if (!contributors.length) {
        const contributeUrl = window.location.origin + '/contribute';
        setIfChanged(panel,
          '<div style="color:var(--text);padding:var(--sp-8);background:var(--card-bg);border:1px solid var(--border);border-radius:var(--radius-lg);max-width:760px">' +
            '<div style="font-weight:600;font-size:var(--fs-md);margin-bottom:var(--sp-4)">\ud83e\udd1d Grow your hive with ClankeR</div>' +
            '<div style="color:var(--muted);font-size:var(--fs-base);line-height:1.6;margin-bottom:var(--sp-5)">' +
              'ClankeR \u2014 the contributor relay \u2014 lets anyone lend their own machine and AI subscription to this hive. ' +
              'Contributors register with their GitHub account, run a lightweight worker locally, and the hive ' +
              'relays tasks (issue fixes, reviews, docs) to their agents over a secure WebSocket \u2014 their compute, your backlog. ' +
              'Completed tasks build trust: contributors are promoted automatically from <strong>Newcomer</strong> to <strong>Contributor</strong>, then maintainers can grant <strong>Trusted</strong>, <strong>Merger</strong>, and <strong>Advisor</strong> tiers.' +
            '</div>' +
            '<div style="color:var(--muted);font-size:var(--fs-base);line-height:1.6;margin-bottom:var(--sp-5)">' +
              '<strong class="text-default">Invite people in three steps:</strong><br>' +
              '1. Share your contribute link: <a href="/contribute" target="_blank" style="color:var(--blue);font-weight:600">' + escapeHtml(contributeUrl) + '</a><br>' +
              '2. They sign in with GitHub and follow the one-command setup shown on that page.<br>' +
              '3. Their agents appear here and start picking up tasks \u2014 you approve what merges.' +
            '</div>' +
            '<div style="display:flex;gap:10px;justify-content:flex-start;flex-wrap:wrap">' +
              '<a href="/contribute" target="_blank" style="font-size:var(--fs-sm);padding:7px 16px;background:var(--amber);color:var(--bg);border-radius:var(--radius);text-decoration:none;font-weight:600">Open /contribute page \u2192</a>' +
              '<button class="hv-btn btn-primary" data-action="ghCopyInviteLink" data-arg0="' + esc(contributeUrl) + '">\ud83d\udccb Copy invite link</button>' +
            '</div>' +
            '<div style="color:var(--muted);font-size:var(--fs-sm);margin-top:10px">Tip: post the link in your project README, Discord, or a pinned GitHub issue to recruit contributors.</div>' +
          '</div>');
        return;
      }
      const filtered = contributors.filter(matchesContributorFilter);
      if (!filtered.length) {
        setIfChanged(panel, '<div style="color:var(--muted);padding:var(--sp-8);text-align:center;background:var(--card-bg);border:1px solid var(--border);border-radius:8px">No contributors match the selected filters.</div>');
        return;
      }

      // Split into active (non-revoked) and revoked lists
      const showingRevokedFilter = _contributorFilters.has('revoked');
      const nonRevoked = contributorsOnlineFirst(filtered.filter(c => c.trust_tier !== 'revoked'));
      const revoked = filtered.filter(c => c.trust_tier === 'revoked');

      // --- Card grid: only non-revoked contributors ---
      let html = '';
      if (nonRevoked.length > 0) {
        const cards = nonRevoked.map(c => {
          const dotClass = c.online ? 'online' : 'offline';
          const dotTitle = c.online ? 'Online — heartbeat within the presence window' : 'Offline — no heartbeat within the presence window';
          // The face is the profile link. The @username beside it used to be a
          // second anchor to that same profile; it stays as plain text so there
          // is one control per destination.
          const avatarHtml = linkedAvatar(c.github_username, CONTRIBUTOR_AVATAR_PX,
            `@${c.github_username}`, c.avatar_url, 'flex-shrink:0');
          const cliLine = c.cli_backend ? `${esc(c.cli_backend)}${c.model ? ' · ' + esc(c.model) : ''}` : '';
          const roleLine = c.preferred_role ? `role: ${esc(c.preferred_role)}` : '';
          const tierOptions = Object.keys(TRUST_TIER_COLORS).filter(t => t !== 'revoked').map(t =>
            `<option value="${t}"${t === c.trust_tier ? ' selected' : ''}>${t}</option>`
          ).join('');
          const trustedEligibleBadge = c.eligible_for_trusted
            ? '<span title="20+ PR tasks; use the tier dropdown to grant trusted" style="display:inline-block;padding:var(--sp-1) var(--sp-4);border-radius:var(--r-pill);font-size:var(--fs-xs);color:var(--yellow);border:1px solid color-mix(in srgb, var(--yellow) 45%, transparent);background:color-mix(in srgb, var(--yellow) 10%, transparent);flex-shrink:0">eligible for trusted</span>'
            : '';
          const login = c.github_username || '';
          const tierProv = tierProvenance(c);
          const initialTint = contribTintReadCache(login) || contribTintFallback(login);
          return `<div class="contrib-card" data-contrib-login="${esc(login)}" data-contrib-avatar="${esc(c.avatar_url || '')}" style="--contrib-accent:${esc(initialTint.accent)};--contrib-accent-2:${esc(initialTint.accent2)}">
            <div style="display:flex;align-items:center;gap:var(--sp-4);margin-bottom:var(--sp-4);flex-wrap:wrap">
              <span class="contrib-status-dot ${dotClass}" title="${dotTitle}"></span>
              ${avatarHtml}
              <span style="font-weight:600">@${esc(c.github_username)}</span>
              <span class="contrib-role-pill" style="flex-shrink:0"${tierProv ? ` title="${esc(tierProv)}"` : ''}>${trustTierBadge(c.trust_tier)}</span>
              ${trustedEligibleBadge}
            </div>
            ${tierProv ? `<div class="fs-sm text-muted mb-3 contrib-tier-provenance">${esc(tierProv)}</div>` : ''}
            ${cliLine ? `<div class="fs-sm text-muted mb-3">${cliLine}${roleLine ? ' · ' + roleLine : ''}</div>` : (roleLine ? `<div class="fs-sm text-muted mb-3">${roleLine}</div>` : '')}
            <div style="display:flex;flex-wrap:wrap;gap:var(--sp-6);margin-bottom:var(--sp-3);font-size:0.8rem;color:var(--muted)">
              <span>Completed: <strong class="text-default">${c.total_tasks_completed || 0}</strong></span>
              ${contributorAbandonedBadge(c)}
              ${contributorClankerStatsBadge(c)}
              <span>Failed: <strong style="color:${(c.total_tasks_failed || 0) > 0 ? 'var(--red)' : 'var(--fg)'}">${c.total_tasks_failed || 0}</strong></span>
            </div>
            ${contributorQuotaHolds(c)}
            ${contributorPushHolds(c)}
            ${contributorWorkflowScope(c)}
            ${(c.active_tasks && c.active_tasks.length > 0) ? '<div style="font-size:0.65rem;color:var(--muted);margin-bottom:var(--sp-1);font-weight:600">Current tasks</div>' + c.active_tasks.map(t => `<div style="font-size:var(--fs-sm);color:var(--muted);margin-bottom:var(--sp-2);padding:6px 10px;background:rgba(56,139,253,0.08);border:1px solid rgba(56,139,253,0.2);border-radius:var(--r-sm);word-wrap:break-word;overflow-wrap:break-word"><span class="text-info">${esc(t.kind)}</span> <a href="https://github.com/${esc(t.repo)}/issues/${t.number}" target="_blank" rel="noopener" style="color:var(--blue);text-decoration:underline;font-weight:600">${esc(t.repo)}#${t.number} ↗</a> — ${esc(t.title)}</div>`).join('') : (c.current_task ? `<div style="font-size:0.65rem;color:var(--muted);margin-bottom:var(--sp-1);font-weight:600">Current task</div><div style="font-size:var(--fs-sm);color:var(--muted);margin-bottom:10px;padding:8px 10px;background:rgba(56,139,253,0.08);border:1px solid rgba(56,139,253,0.2);border-radius:var(--r-sm);word-wrap:break-word;overflow-wrap:break-word"><span class="text-info">${esc(c.current_task.kind)}</span> <a href="https://github.com/${esc(c.current_task.repo)}/issues/${c.current_task.number}" target="_blank" rel="noopener" style="color:var(--blue);text-decoration:underline;font-weight:600">${esc(c.current_task.repo)}#${c.current_task.number} ↗</a> — ${esc(c.current_task.title)}</div>` : (c.last_completed_task ? `<div style="font-size:0.65rem;color:var(--muted);margin-bottom:var(--sp-1);font-weight:600">Last completed</div><div style="font-size:var(--fs-sm);color:var(--muted);margin-bottom:10px;padding:6px 10px;background:rgba(34,197,94,0.08);border:1px solid rgba(34,197,94,0.2);border-radius:var(--r-sm);word-wrap:break-word;overflow-wrap:break-word"><span class="text-success">${esc(c.last_completed_task.kind)}</span> <a href="https://github.com/${esc(c.last_completed_task.repo)}/issues/${c.last_completed_task.number}" target="_blank" rel="noopener" style="color:var(--green);text-decoration:underline">${esc(c.last_completed_task.repo)}#${c.last_completed_task.number} ↗</a> — ${esc(c.last_completed_task.title)}</div>` : (c.active ? '<div style="font-size:var(--fs-sm);color:var(--green);margin-bottom:10px">Idle — waiting for task</div>' : '')))}
            ${c.sessions > 1 ? `<div style="font-size:0.7rem;color:var(--muted);margin-bottom:var(--sp-3)">${c.sessions} active sessions</div>` : ''}
            <div style="display:flex;gap:var(--sp-4);align-items:center;font-size:var(--fs-sm)">
              <select data-change-action="changeContributorTier" data-arg0="${esc(c.contributor_id)}" data-arg-types="s,v" style="background:var(--card-bg);color:var(--fg);border:1px solid var(--border);border-radius:var(--r-sm);padding:var(--sp-1) var(--sp-3);font-size:var(--fs-sm)">${tierOptions}</select>
              <button class="hv-btn btn-danger btn-sm" data-action="revokeContributor" data-arg0="${esc(c.contributor_id)}">Revoke</button>
            </div>
            ${contributorClankerSection(c, login)}
          </div>`;
        }).join('');
        // min(500px,100%) so the track can collapse below 500px. Plain
        // auto-fill,minmax(500px,1fr) never goes under its floor, which forced a
        // 500px column into a ~355px phone viewport — clipped, not scrollable,
        // because body has overflow-x:hidden.
        html += `<div class="contributors-grid">${cards}</div>`;
      } else if (!revoked.length) {
        html += '<div style="color:var(--muted);padding:var(--sp-8);text-align:center;background:var(--card-bg);border:1px solid var(--border);border-radius:8px">No contributors match the selected filters.</div>';
      }

      // --- Revoked section: collapsible, shown when revoked contributors exist ---
      if (revoked.length > 0) {
        const revokedRows = revoked.map(c => {
          const ghLink = `https://github.com/${esc(c.github_username)}`;
          const revokedDate = c.last_heartbeat || c.registered_at || '';
          return `<tr style="border-bottom:1px solid var(--border)">
            <td style="padding:var(--sp-3) var(--sp-5)"><a href="${ghLink}" target="_blank" rel="noopener" style="color:var(--muted);text-decoration:none">@${esc(c.github_username)}</a></td>
            <td style="padding:var(--sp-3) var(--sp-5);color:var(--muted);font-size:var(--fs-sm)">${esc(revokedDate)}</td>
            <td style="padding:var(--sp-3) var(--sp-5);text-align:right">
              <button class="hv-btn btn-primary btn-sm" data-action="changeContributorTier" data-arg0="${esc(c.contributor_id)}" data-arg1="newcomer">Unrevoke</button>
              <button class="hv-btn btn-danger btn-sm" data-action="deleteContributor" data-arg0="${esc(c.contributor_id)}">Remove</button>
            </td>
          </tr>`;
        }).join('');

        // Expand by default when the Revoked filter pill is active
        const openAttr = showingRevokedFilter ? ' open' : '';
        html += `<details class="mt-6"${openAttr} data-keep="contributors:revoked">
          <summary style="cursor:pointer;color:var(--muted);font-size:0.8rem;font-weight:600;padding:var(--sp-4) var(--sp-0);user-select:none">Revoked (${revoked.length})</summary>
          <div style="background:var(--card-bg);border:1px solid var(--border);border-radius:8px;overflow:hidden;margin-top:var(--sp-4)">
            <table style="width:100%;border-collapse:collapse;font-size:0.78rem">
              <thead><tr style="background:var(--bg);border-bottom:1px solid var(--border)">
                <th style="padding:var(--sp-3) var(--sp-5);text-align:left;color:var(--muted);font-weight:600">User</th>
                <th style="padding:var(--sp-3) var(--sp-5);text-align:left;color:var(--muted);font-weight:600">Date</th>
                <th style="padding:var(--sp-3) var(--sp-5);text-align:right;color:var(--muted);font-weight:600">Actions</th>
              </tr></thead>
              <tbody>${revokedRows}</tbody>
            </table>
          </div>
        </details>`;
      }

      setIfChanged(panel, html);
      tintContributorCards();
    }

    async function deleteContributor(contributorId) {
      const ok = await hiveConfirm({ title: 'Remove this contributor for good?', message: 'Their record is deleted. You cannot undo this. They could sign up again: to keep them out, take away their access instead.', confirmLabel: 'Remove for good', danger: true });
      if (!ok) return;
      try {
        const res = await fetch('/api/contributors/' + contributorId, { method: 'DELETE' });
        if (!res.ok) { await hiveAlert('Failed to remove: ' + res.statusText); return; }
        fetchContributors();
        fetchLeaderboard();
      } catch (e) { await hiveAlert('Error: ' + e.message); }
    }

    async function fetchLeaderboard() {
      try {
        const res = await fetch('/api/leaderboard');
        if (!res.ok) return;
        const data = await res.json();
        renderLeaderboard(data.leaderboard || []);
      } catch (e) { /* silently retry on next poll */ }
    }

    // leaderboardStagesText renders stages_completed (#8349); the field is
    // absent only when the entry never carried it, which reads as unknown.
    function leaderboardStagesText(e) {
      if (e.stages_completed === null || e.stages_completed === undefined) return '<span style="color:var(--muted)">unknown</span>';
      return String(e.stages_completed);
    }
    function renderLeaderboard(entries) {
      const panel = document.getElementById('leaderboard-panel');
      if (!panel) return;
      if (!entries.length) {
        setIfChanged(panel, '<div style="color:var(--muted);padding:var(--sp-8);text-align:center;background:var(--card-bg);border:1px solid var(--border);border-radius:8px">No leaderboard data yet.</div>');
        return;
      }
      const rows = entries.map(e => {
        /* The face links to the profile; the @username beside it is plain text
           now that the avatar carries the same destination. An entry with no
           avatar_url still falls back to the canonical avatar CDN url, so the
           grey circle is only for entries with no username at all — and that
           one is deliberately NOT wrapped in an anchor, since there is no
           profile to point at. */
        const avatarHtml = e.github_username
          ? linkedAvatar(e.github_username, CONTRIBUTOR_AVATAR_PX, `@${e.github_username}`, e.avatar_url)
          : `<span style="display:inline-block;width:${CONTRIBUTOR_AVATAR_PX}px;height:${CONTRIBUTOR_AVATAR_PX}px;border-radius:50%;background:var(--border)"></span>`;
        return `<tr style="border-bottom:1px solid var(--border)">
          <td class="contrib-lb-rank">${e.rank}</td>
          <td>${avatarHtml}</td>
          <td>@${esc(e.github_username)}</td>
          <td>${trustTierBadge(e.trust_tier)}</td>
          <td class="contrib-lb-num">${e.tasks_completed || 0}</td>
          <td class="contrib-lb-num" title="Run stage completions credited to this contributor (#8349)">${leaderboardStagesText(e)}</td>
          <td class="contrib-lb-num contrib-lb-failed${(e.tasks_failed || 0) > 0 ? ' has-failures' : ''}">${e.tasks_failed || 0}</td>
          <td class="contrib-lb-num">${e.abandoned || 0}</td>
          <td class="contrib-lb-stat">${clankerStatsCell(e.clanker_stats, 'mttr')}</td>
          <td class="contrib-lb-stat">${clankerStatsCell(e.clanker_stats, 'rework')}</td>
        </tr>`;
      }).join('');
      setIfChanged(panel, `<div style="background:var(--card-bg);border:1px solid var(--border);border-radius:8px;overflow:hidden">
        <table class="contrib-lb-table" style="width:100%;border-collapse:collapse;font-size:0.8rem">
          <thead><tr style="background:var(--bg);border-bottom:1px solid var(--border)">
            <th>#</th>
            <th></th>
            <th>User</th>
            <th>Tier</th>
            <th class="contrib-lb-num">Completed</th>
            <th class="contrib-lb-num">Stages</th>
            <th class="contrib-lb-num">Failed</th>
            <th class="contrib-lb-num">Abandoned</th>
            <th title="Median time from grabbing an issue to the merge of its PR">MTTR</th>
            <th title="Pushes after a red CI or a review kickback, per merged PR">Rework</th>
          </tr></thead>
          <tbody>${rows}</tbody>
        </table>
      </div>`);
    }

    async function changeContributorTier(contributorId, tier) {
      try {
        const res = await fetch(`/api/contributors/${contributorId}/trust`, {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify({ tier: tier, reason: 'operator set tier from the Contributors view' }),
        });
        if (!res.ok) { const err = await res.json().catch(() => ({})); await hiveAlert('Failed to change tier: ' + (err.error || res.statusText)); return; }
        fetchContributors();
      } catch (e) { await hiveAlert('Error: ' + e.message); }
    }

    async function revokeContributor(contributorId) {
      const ok = await hiveConfirm({ title: 'Take away this contributor\'s access?', message: 'They can no longer take work from this hive. Their record stays.', confirmLabel: 'Take away access', danger: true });
      if (!ok) return;
      try {
        const res = await fetch(`/api/contributors/${contributorId}/revoke`, { method: 'POST' });
        if (!res.ok) { await hiveAlert('Failed to revoke: ' + res.statusText); return; }
        fetchContributors();
        fetchLeaderboard();
      } catch (e) { await hiveAlert('Error: ' + e.message); }
    }

    function updateContributorBadge(pool) {
      refreshSectionCardShell('contributors-section');
      const sidebarBadge = document.getElementById('contributors-sidebar-badge');
      const statusBadge = document.getElementById('contributors-status-badge');
      if (!pool || !Number.isSafeInteger(pool.online) || pool.online < 0 ||
          !Number.isSafeInteger(pool.registered) || pool.registered < 0) {
        navCountDelta(sidebarBadge, null, 'Contributor presence unavailable');
        const tooltip = sidebarBadge && sidebarBadge.querySelector('.contributor-online-tooltip');
        if (tooltip) tooltip.textContent = 'Contributor presence unavailable; showing the last loaded roster';
        if (tooltip && _configTooltipTrigger === sidebarBadge) positionConfigTooltip(sidebarBadge);
        if (statusBadge) statusBadge.title = 'Contributor presence unavailable; showing the last loaded roster';
        return;
      }
      const onlineCount = pool.online;
      const totalCount = pool.registered;
      const tip = contributorsOnlineTitle(onlineCount, totalCount, pool.presence_window);
      // Same two-part pill as Governor / Overview: "online/total".
      if (sidebarBadge) setSidebarPairBadge(sidebarBadge, onlineCount, totalCount);
      navCountDelta(sidebarBadge, onlineCount, 'Contributors: ' + tip);
      if (sidebarBadge) {
        // Reuse the tooltip node across refreshes so the pill does not grow
        // one hidden span per poll.
        let tooltip = sidebarBadge.querySelector('.contributor-online-tooltip');
        if (!tooltip) {
          tooltip = document.createElement('span');
          tooltip.className = 'config-tooltip contributor-online-tooltip';
          tooltip.hidden = true;
          sidebarBadge.appendChild(tooltip);
        }
        tooltip.innerHTML = contributorsOnlineTooltip(pool);
        if (_configTooltipTrigger === sidebarBadge) positionConfigTooltip(sidebarBadge);
      }
      setSectionSummary('contributors-section', contributorsSectionSummary(_cachedContributors || [], pool));
      if (statusBadge) {
        statusBadge.textContent = `${onlineCount} online / ${totalCount} registered`;
        statusBadge.title = tip;
        statusBadge.classList.toggle('is-online', onlineCount > 0);
      }
    }

    function contributorsOnlineTooltip(pool) {
      const online = Number(pool.online) || 0;
      const summary = esc(contributorsOnlineTitle(online, pool.registered, pool.presence_window));
      const logins = pool.online_logins;
      if (!Array.isArray(logins) || logins.length > online || (online > 0 && !logins.length) ||
          logins.some(login => typeof login !== 'string' || !login.trim())) {
        return summary + '<div>Online contributor names unavailable</div>';
      }
      if (!logins.length) return summary + '<div>No contributors online</div>';
      // Guarded: test harnesses lift this function by name without the row
      // renderer, and a plain login line is the correct degraded output.
      const row = typeof contributorsOnlineRow === 'function'
        ? (login) => contributorsOnlineRow(login, pool)
        : (login) => '<li>@' + esc(login) + '</li>';
      return summary + '<div>Online contributors</div><ul class="contributor-online-ids">' +
        logins.map(row).join('') + '</ul>';
    }

    // One online contributor in the left menu's hover: face, login, then the
    // two numbers the operator asked for - what they are working on right now
    // and how much they have completed. The relay id is a debugging key, not
    // something to read in the row, so it stays in the actor-card title only.
    // The counts come from the pool status map (api_contribute.go), so no
    // extra request is made.
    //
    // A count the server does not report is omitted rather than rendered as
    // 0: "unknown" and "none" are different answers, and a contributor who
    // has completed nothing is simply absent from completed_by_login.
    const CONTRIBUTORS_ONLINE_AVATAR_PX = 16;
    function contributorsOnlineRow(login, pool) {
      const key = String(login || '').toLowerCase();
      const pickInt = (field) => {
        const m = pool && pool[field];
        const v = m && typeof m === 'object' ? m[key] : undefined;
        const n = Number(v);
        return v !== undefined && v !== null && Number.isFinite(n) ? n : NaN;
      };
      const ids = pool && pool.id_by_login;
      const id = ids && typeof ids === 'object' && ids[key] ? String(ids[key]) : '';
      const work = pickInt('working_by_login');
      const done = pickInt('completed_by_login');
      // A login is always known here, so the CDN identicon is the fallback
      // rather than a missing URL: ghAvatarURL serves one for any login.
      const face = typeof avatarImg === 'function' && typeof ghAvatarURL === 'function'
        ? avatarImg(ghAvatarURL(key, CONTRIBUTORS_ONLINE_AVATAR_PX * 2), CONTRIBUTORS_ONLINE_AVATAR_PX, 'margin-right:var(--sp-1)')
        : '';
      const facts = [];
      if (Number.isFinite(work)) facts.push(work + ' working');
      if (Number.isFinite(done)) facts.push(done + ' completed');
      // The shared actor card (actor-card.js) rides the row as its hover:
      // id, tier and the person counts from the tracker's People block.
      const actor = typeof actorCardForLogin === 'function'
        ? actorCardForLogin(login, Object.assign({},
          id ? { id } : {},
          Number.isFinite(work) ? { working: work } : {},
          Number.isFinite(done) ? { completed: done } : {}))
        : null;
      const tip = actor && typeof actorCardText === 'function' ? actorCardText(actor) : '';
      return '<li' + (tip ? ' title="' + esc(tip) + '"' : '') + '>' + face +
        '<span class="contributor-online-login">@' + esc(login) + '</span>' +
        (facts.length ? ' <span class="contributor-online-counts">' + esc(facts.join(' · ')) + '</span>' : '') +
        '</li>';
    }

    // contributorsOnlineTitle is the presence summary: "3 online · 12 registered
    // (heartbeat within 15m)". The window is the hub's presence_window, the
    // same one the tracker's "(offline 13m)" caption is judged against.
    function contributorsOnlineTitle(online, total, window) {
      const o = Number(online) || 0;
      const t = Number(total) || 0;
      const w = window ? ` (heartbeat within ${window})` : '';
      return `${o} online · ${t} registered${w}`;
    }

    // contributorsOnlineFirst orders a contributor list online first, then by
    // login, so the people who can take work now sit at the top. Pure; does
    // not mutate its input.
    function contributorsOnlineFirst(list) {
      return (Array.isArray(list) ? list.slice() : []).sort((a, b) => {
        const ao = a && a.online ? 1 : 0;
        const bo = b && b.online ? 1 : 0;
        if (ao !== bo) return bo - ao;
        return String((a && a.github_username) || '').localeCompare(String((b && b.github_username) || ''));
      });
    }

    // fetchContributors() + fetchLeaderboard() — deferred to _deferredInit
