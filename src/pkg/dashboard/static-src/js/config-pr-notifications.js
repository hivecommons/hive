    // ── Settings → Notifications → Operator PR notices (hivecommons/hive#25218) ──
    //
    // The settings surface for operator PR notices (#25209). It has four parts:
    //
    //   1. the owner-only hive-wide block (notifications.pr_events): on/off,
    //      the settle window, the burst threshold and period, and the channel
    //      allowlist, PUT /api/notifications/pr-events;
    //   2. "My PR notifications": one row per event, each with its own channel
    //      checkboxes, repo/stage/author/author-kind filters, an "email digest"
    //      opt-in and "Copy to all events", PUT /api/notifications/pr-prefs,
    //      which is the caller's own record only;
    //   3. the caller's watched PRs with Unwatch, GET/POST /api/pr-follow;
    //   4. recent notices read from /api/audit?action=notify_pr_*, so an
    //      operator can see what was sent and why anything was suppressed.
    //
    // Every value the server validates is offered from the vocabulary it
    // returns (options.allowedChannels, options.stages, options.authorKinds,
    // options.repos), so the panel cannot offer a choice that a save rejects.
    // The pure builders below (prnEventsBody, prnPrefsBody, prnCollectEvent,
    // prnParseAuditDetail) are unit-tested without a browser; the loaders only
    // fetch, render and save.

    const PRN_EVENTS = [
      ['merged', 'PR merged', 'The pull request was merged.'],
      ['closed', 'PR closed without merging', 'The pull request was closed and not merged.'],
      ['sent_back', 'PR sent back', 'The pull request was sent back to its author.'],
      ['stalled', 'PR stalled', 'The pull request stalled: no activity for its stage.'],
      ['needs_decision', 'PR needs a decision', 'The pull request is parked for a person to decide.'],
      ['ready_for_human_merge', 'PR ready for a human merge', 'The pull request is ready for a person to merge.']
    ];
    const PRN_CHANNELS = [
      ['ntfy', 'ntfy'],
      ['slack', 'Slack'],
      ['discord', 'Discord'],
      ['push', 'Escalation push'],
      ['email_digest', 'Email digest']
    ];
    const PRN_AUTHOR_KINDS = [
      ['person', 'Person'],
      ['clanker', 'Clanker'],
      ['hive', 'Hive']
    ];
    // How far back the recent-notices list reaches, and how many rows it keeps.
    // A week is enough to explain a notice an operator missed; the audit API
    // caps its own page and the list is display-only.
    const PRN_RECENT_SINCE = '7d';
    const PRN_RECENT_LIMIT = 50;
    const PRN_NO_FILTERS_HINT = 'No filters = only PRs I watch.';
    // Shown by every role-gated block until /api/role settles. Guessing 'read'
    // here would tell an owner "Read-write role required" (#25307).
    const PRN_ROLE_PENDING_HINT = 'Checking your role…';
    const PRN_SENT_ACTION = 'notify_pr_sent';
    const PRN_SUPPRESSED_ACTION = 'notify_pr_suppressed';

    // Panel state lives here so a re-render after a save or an Unwatch keeps
    // the last payload the server answered.
    const _prn = { owner: null, prefs: null, watches: null, recent: null };

    // ── Vocabulary helpers ──

    function prnRoleAtLeast(tier) {
      return typeof dashboardRoleAtLeast === 'function' && dashboardRoleAtLeast(window._hiveRole || 'read', tier);
    }

    // prnRoleKnown is true once /api/role answered, or gave up trying: the
    // settled flag covers both, and a role that is already set is known even
    // before the flag lands. Until then every gate below stays neutral instead
    // of falling back to 'read' (#25307).
    function prnRoleKnown() { return window._hiveRoleSettled === true || window._hiveRole !== undefined; }

    function prnChannelLabel(kind) {
      const hit = PRN_CHANNELS.find(c => c[0] === kind);
      return hit ? hit[1] : kind;
    }

    function prnEventLabel(name) {
      const hit = PRN_EVENTS.find(e => e[0] === name);
      return hit ? hit[1] : name;
    }

    // prnList turns a text field into the canonical list the server expects:
    // commas and newlines both separate, blanks are dropped, duplicates are
    // removed in first-seen order.
    function prnList(value) {
      const out = [];
      const seen = new Set();
      String(value === undefined || value === null ? '' : value).split(/\r?\n|,/).forEach(raw => {
        const item = raw.trim();
        if (!item || seen.has(item)) return;
        seen.add(item);
        out.push(item);
      });
      return out;
    }

    function prnUniq(values) {
      const out = [];
      const seen = new Set();
      (values || []).forEach(raw => {
        const item = String(raw === undefined || raw === null ? '' : raw).trim();
        if (!item || seen.has(item)) return;
        seen.add(item);
        out.push(item);
      });
      return out;
    }

    // prnOptionalNumber reads a numeric field that may be left empty. An empty
    // box means "leave it unchanged", which the API expresses by omitting the
    // key; a filled box is sent as a number so the server's range check sees a
    // number, not a string.
    function prnOptionalNumber(raw) {
      const text = String(raw === undefined || raw === null ? '' : raw).trim();
      if (text === '') return undefined;
      const n = Number(text);
      return Number.isFinite(n) ? n : undefined;
    }

    function prnAllowedChannels(options) {
      if (!options) return [];
      const allowed = Array.isArray(options.allowedChannels) ? options.allowedChannels : [];
      if (allowed.length) return allowed;
      return Array.isArray(options.channels) ? options.channels : [];
    }

    // ── Form state ↔ request bodies ──

    function prnEmptyDraft() {
      return { enabled: false, digest: false, channels: [], repos: [], stages: [], authors: [], authorKinds: [] };
    }

    // prnNormalizeDraft accepts one event as the API renders it (channels are
    // {kind,name} objects) or as the form holds it (channel kinds), and returns
    // the same shape either way.
    function prnNormalizeDraft(pref) {
      const p = pref || {};
      const channels = (Array.isArray(p.channels) ? p.channels : []).map(c => {
        if (typeof c === 'string') return c;
        return c && c.kind ? c.kind : '';
      });
      return {
        enabled: !!p.enabled,
        digest: !!p.digest,
        channels: prnUniq(channels),
        repos: prnList(Array.isArray(p.repos) ? p.repos.join(',') : p.repos),
        stages: prnList(Array.isArray(p.stages) ? p.stages.join(',') : p.stages),
        authors: prnList(Array.isArray(p.authors) ? p.authors.join(',') : p.authors),
        authorKinds: prnUniq(Array.isArray(p.authorKinds) ? p.authorKinds : [])
      };
    }

    // prnDraftFromPrefs turns the GET /api/notifications/pr-prefs payload into
    // one draft per event. Every known event is present, so saving a payload
    // the server just answered rebuilds exactly the same preferences.
    function prnDraftFromPrefs(prefs) {
      const events = (prefs && prefs.events) || {};
      const out = {};
      PRN_EVENTS.forEach(([name]) => { out[name] = prnNormalizeDraft(events[name]); });
      return out;
    }

    // prnPrefsBody is the PUT /api/notifications/pr-prefs body. The user is
    // never part of it: the server takes the identity from the request.
    function prnPrefsBody(draft) {
      const events = {};
      PRN_EVENTS.forEach(([name]) => {
        const d = prnNormalizeDraft((draft || {})[name]);
        events[name] = {
          enabled: d.enabled,
          digest: d.digest,
          channels: d.channels.map(kind => ({ kind })),
          repos: d.repos,
          stages: d.stages,
          authors: d.authors,
          authorKinds: d.authorKinds
        };
      });
      return { events };
    }

    // prnEventsBody is the PUT /api/notifications/pr-events body. allowedChannels
    // is always sent because "none checked" is meaningful: it means every
    // configured channel is allowed.
    function prnEventsBody(values) {
      const v = values || {};
      const body = { enabled: !!v.enabled, allowedChannels: prnUniq(v.allowedChannels) };
      const settle = prnOptionalNumber(v.settleWindowSeconds);
      if (settle !== undefined) body.settleWindowSeconds = settle;
      const threshold = prnOptionalNumber(v.burstThreshold);
      if (threshold !== undefined) body.burstThreshold = threshold;
      const period = prnOptionalNumber(v.burstPeriodSeconds);
      if (period !== undefined) body.burstPeriodSeconds = period;
      return body;
    }

    // prnCollectEvent reads one rendered event row back into a draft. It uses
    // data-prn-field markers so the shape does not depend on DOM position.
    function prnCollectEvent(row) {
      if (!row || typeof row.querySelectorAll !== 'function') return prnEmptyDraft();
      const field = sel => {
        const el = typeof row.querySelector === 'function' ? row.querySelector('[data-prn-field="' + sel + '"]') : null;
        return el ? el.value : '';
      };
      const flag = sel => {
        const el = typeof row.querySelector === 'function' ? row.querySelector('[data-prn-field="' + sel + '"]') : null;
        return !!(el && el.checked);
      };
      const checked = sel => Array.from(row.querySelectorAll('[data-prn-field="' + sel + '"]'))
        .filter(el => el.checked)
        .map(el => el.getAttribute('data-value') || el.value || '');
      return {
        enabled: flag('enabled'),
        digest: flag('digest'),
        channels: prnUniq(checked('channel')),
        repos: prnList(field('repos')),
        stages: prnList(field('stages')),
        authors: prnList(field('authors')),
        authorKinds: prnUniq(checked('author-kind'))
      };
    }

    // prnCollectEvents reads every rendered row keyed by its data-event.
    function prnCollectEvents(rows) {
      const out = {};
      Array.from(rows || []).forEach(row => {
        const name = row && typeof row.getAttribute === 'function' ? row.getAttribute('data-event') : '';
        if (!name) return;
        out[name] = prnCollectEvent(row);
      });
      return out;
    }

    function prnOwnerFormValues() {
      const checkedKeys = Array.from(document.querySelectorAll('[data-prn-field="owner-channel"]'))
        .filter(el => el.checked)
        .map(el => el.getAttribute('data-value') || '');
      const enabledEl = document.getElementById('prn-owner-enabled');
      return {
        enabled: !!(enabledEl && enabledEl.checked),
        settleWindowSeconds: (document.getElementById('prn-owner-settle') || {}).value,
        burstThreshold: (document.getElementById('prn-owner-burst') || {}).value,
        burstPeriodSeconds: (document.getElementById('prn-owner-burst-period') || {}).value,
        allowedChannels: checkedKeys
      };
    }

    // ── Rendering ──

    function prnChannelChips(selected, allowed, field) {
      const chosen = new Set(selected || []);
      return allowed.map(kind => `<label class="extension-chip"><input type="checkbox" data-prn-field="${field}" data-value="${esc(kind)}" ${chosen.has(kind) ? 'checked' : ''}> ${esc(prnChannelLabel(kind))}</label>`).join('');
    }

    function prnAuthorKindChips(selected) {
      const chosen = new Set(selected || []);
      return PRN_AUTHOR_KINDS.map(([kind, label]) => `<label class="extension-chip"><input type="checkbox" data-prn-field="author-kind" data-value="${esc(kind)}" ${chosen.has(kind) ? 'checked' : ''}> ${esc(label)}</label>`).join('');
    }

    function prnOwnerBlockHtml(pe, owner) {
      if (!owner) {
        return '<div class="config-help">Only the hive owner can change the hive-wide PR event settings: whether notices are on, how long a stage must hold before a notice goes out, the burst limits and which channels may carry a notice.</div>';
      }
      if (!pe) return '<div class="config-help">Loading the hive-wide PR event settings…</div>';
      const known = Array.isArray(pe.knownChannels) && pe.knownChannels.length ? pe.knownChannels : PRN_CHANNELS.map(c => c[0]);
      const num = v => (v === undefined || v === null ? '' : String(v));
      const suffix = s => (s < 0 ? ' - disabled' : '');
      return `
        <div class="config-field">
          <label><input type="checkbox" id="prn-owner-enabled" ${pe.enabled ? 'checked' : ''}> Enable operator PR notices</label>
          <div class="config-help">Off by default. While off, no PR notice reaches any operator, whatever their own preferences say.</div>
        </div>
        <div class="config-field-row4">
          <div class="config-field">
            <label>Settle window (seconds)</label>
            <input type="number" id="prn-owner-settle" min="-1" value="${esc(num(pe.settleWindowSeconds))}" placeholder="300">
            <div class="config-help">A stage must hold this long before its notice goes out${suffix(Number(pe.settleWindowSeconds))}. −1 sends immediately.</div>
          </div>
          <div class="config-field">
            <label>Burst threshold</label>
            <input type="number" id="prn-owner-burst" min="-1" value="${esc(num(pe.burstThreshold))}" placeholder="5">
            <div class="config-help">Notices one channel may receive inside a burst period before the rest are summarised${suffix(Number(pe.burstThreshold))}.</div>
          </div>
          <div class="config-field">
            <label>Burst period (seconds)</label>
            <input type="number" id="prn-owner-burst-period" min="-1" value="${esc(num(pe.burstPeriodSeconds))}" placeholder="120">
            <div class="config-help">The coalescing window. Leave a box empty to keep the stored value.</div>
          </div>
        </div>
        <div class="config-field">
          <label>Allowed channels</label>
          <div class="extension-chip-row">${prnChannelChips(pe.allowedChannels || [], known, 'owner-channel')}</div>
          <div class="config-help">Operators can only choose from these channels. No channels checked allows every configured channel.</div>
        </div>
        <button type="button" class="hv-btn btn-primary btn-sm" data-ux-tier="advanced" data-action="prnSaveOwner">Save hive-wide settings</button>`;
    }

    function prnEventRowHtml(name, label, draft, allowed, canWrite) {
      const d = prnNormalizeDraft(draft);
      const dis = canWrite ? '' : ' disabled';
      const filters = canWrite
        ? `<div class="config-field-row4 prn-event-filters">
            <div class="config-field">
              <label>Repos</label>
              <input type="text" data-prn-field="repos" value="${esc(d.repos.join(', '))}" placeholder="owner/repo, …">
            </div>
            <div class="config-field">
              <label>Stages</label>
              <input type="text" data-prn-field="stages" value="${esc(d.stages.join(', '))}" placeholder="needs-decision, …">
            </div>
            <div class="config-field">
              <label>Authors</label>
              <input type="text" data-prn-field="authors" value="${esc(d.authors.join(', '))}" placeholder="github logins">
            </div>
            <div class="config-field">
              <label>Author kinds</label>
              <div class="extension-chip-row">${prnAuthorKindChips(d.authorKinds)}</div>
            </div>
          </div>`
        : '';
      return `
        <div class="config-list-item config-repo-row prn-event-row" data-event="${esc(name)}">
          <span class="config-repo-name">
            <label><input type="checkbox" data-prn-field="enabled" ${d.enabled ? 'checked' : ''}${dis}> ${esc(label)}</label>
          </span>
          <div class="extension-chip-row">${prnChannelChips(d.channels, allowed, 'channel')}</div>
          <label class="extension-chip"><input type="checkbox" data-prn-field="digest" ${d.digest ? 'checked' : ''}${dis}> email digest</label>
          ${filters}
          ${canWrite ? `<button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="advanced" data-action="prnCopyEvent" data-arg0="${esc(name)}" data-arg-types="s">Copy to all events</button>` : ''}
        </div>`;
    }

    function prnEventRowsHtml(draft, options, canWrite) {
      const allowed = prnAllowedChannels(options);
      return PRN_EVENTS.map(([name, label]) => prnEventRowHtml(name, label, ((draft || {})[name]) || prnEmptyDraft(), allowed, canWrite)).join('');
    }

    function prnMineBlockHtml(prefs, canWrite) {
      if (!canWrite) {
        return '<div class="config-help">Read-write role required to choose your own PR notifications. A watched PR still notifies you for the events an operator enabled for you.</div>';
      }
      if (!prefs) return '<div class="config-help">Loading your PR notification settings…</div>';
      const options = prefs.options || {};
      return `
        <div class="config-help">${esc(PRN_NO_FILTERS_HINT)} A watched PR always notifies you for the events you tick; an unwatched PR notifies you only when it matches one of your repo, stage, author or author-kind filters.</div>
        <div id="prn-events-rows">${prnEventRowsHtml(prnDraftFromPrefs(prefs), options, canWrite)}</div>
        <button type="button" class="hv-btn btn-primary btn-sm" data-ux-tier="advanced" data-action="prnSavePrefs">Save my PR notifications</button>`;
    }

    function prnWatchedBlockHtml(watches, canWrite) {
      if (!watches) return '<div class="config-help">Loading watched PRs…</div>';
      if (!watches.length) {
        return '<div class="config-help">You do not watch any PRs. Watch one from its tracker row to be told about it even when it matches no filter.</div>';
      }
      const rows = watches.map(w => `<div class="config-list-item">
          <span class="config-repo-name">${esc(w)}</span>
          ${canWrite
            ? `<button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="advanced" data-action="prnUnwatch" data-arg0="${esc(w)}" data-arg-types="s">Unwatch</button>`
            : '<span class="config-help">Read-write role required to unwatch.</span>'}
        </div>`).join('');
      return rows;
    }

    // prnParseAuditDetail reads the audit row's detail column back into fields.
    // The formatter writes comma-joined key=value pairs (agentaudit.FormatAuditDetail),
    // and a free-text detail may itself contain a comma, so a value ends only
    // at a comma that is followed by another key= pair.
    function prnParseAuditDetail(detail) {
      const out = {};
      const text = String(detail || '');
      let i = 0;
      while (i < text.length) {
        const eq = text.indexOf('=', i);
        if (eq < 0) break;
        const key = text.slice(i, eq).replace(/^[,\s]+/, '').trim();
        let end = text.length;
        let next = -1;
        let at = text.indexOf(', ', eq + 1);
        while (at >= 0) {
          if (/^[A-Za-z_][A-Za-z0-9_]*=/.test(text.slice(at + 2))) { next = at; end = at; break; }
          at = text.indexOf(', ', at + 2);
        }
        if (key) out[key] = text.slice(eq + 1, end).trim();
        if (next < 0) break;
        i = next + 2;
      }
      return out;
    }

    function prnNoticeRows(entries) {
      const rows = [];
      (entries || []).forEach(e => {
        if (!e || (e.action !== PRN_SENT_ACTION && e.action !== PRN_SUPPRESSED_ACTION)) return;
        const detail = prnParseAuditDetail(e.detail);
        const repo = detail.repo || e.repo || '';
        const number = detail.number || e.target || '';
        rows.push({
          at: e.ts || '',
          action: e.action,
          sent: e.action === PRN_SENT_ACTION,
          reason: detail.reason || '',
          repo: repo,
          number: number,
          event: detail.event || '',
          channel: detail.channel || '',
          user: detail.user || e.user || '',
          pr: repo && number ? repo + '#' + number : repo || (number ? '#' + number : ''),
          transition: detail.transition || ''
        });
      });
      return rows.slice(0, PRN_RECENT_LIMIT);
    }

    function prnNoticeOutcome(row) {
      if (row.sent) return 'sent';
      return row.reason ? 'suppressed · ' + row.reason : 'suppressed';
    }

    function prnRecentBlockHtml(recent, canWrite) {
      if (!canWrite) {
        return '<div class="config-help">Read-write role required: the recent-notice list reads the audit log.</div>';
      }
      if (!recent) return '<div class="config-help">Loading recent PR notices…</div>';
      const rows = prnNoticeRows(recent);
      if (!rows.length) return `<div class="config-help">No PR notices in the last ${esc(PRN_RECENT_SINCE)}.</div>`;
      return rows.map(row => `<div class="config-list-item">
          <span class="config-repo-name">${esc(row.pr || '-')}${row.event ? ' · ' + esc(prnEventLabel(row.event)) : ''}</span>
          <span>${esc(row.channel ? prnChannelLabel(row.channel) : '-')}</span>
          <span>${row.sent ? 'sent' : 'not sent: ' + esc(prnNoticeOutcome(row))}</span>
          <span class="config-help">${esc(formatDashboardDateTime(row.at, undefined, row.at))}${row.transition ? ' · ' + esc(row.transition) : ''}</span>
        </div>`).join('');
    }

    // ── Role-gated shells ──
    //
    // Each block renders from the settled role alone. While the role is still
    // unknown they show PRN_ROLE_PENDING_HINT rather than the read-only form,
    // and prnOnRoleReady re-renders them the moment hiveRoleSettled fires
    // (#25307). The loaded payloads live in _prn, so a re-render never loses
    // what the server already answered.

    function prnPendingHtml() {
      return '<div class="config-help prn-role-pending">' + PRN_ROLE_PENDING_HINT + '</div>';
    }

    function prnOwnerShellHtml() {
      if (!prnRoleKnown()) return prnPendingHtml();
      return prnOwnerBlockHtml(_prn.owner, prnRoleAtLeast('owner'));
    }

    function prnMineShellHtml() {
      if (!prnRoleKnown()) return prnPendingHtml();
      return prnMineBlockHtml(_prn.prefs, prnRoleAtLeast('read-write'));
    }

    function prnWatchedShellHtml() {
      if (!prnRoleKnown()) return prnPendingHtml();
      return prnWatchedBlockHtml(_prn.watches, prnRoleAtLeast('read-write'));
    }

    function prnRecentShellHtml() {
      if (!prnRoleKnown()) return prnPendingHtml();
      return prnRecentBlockHtml(_prn.recent, prnRoleAtLeast('read-write'));
    }

    // renderPRNotificationsPanel is the shell renderGovNotifications appends.
    // It renders synchronously from the role alone; prnInitPanel fills the
    // blocks from their endpoints once the tab is in the DOM.
    function renderPRNotificationsPanel() {
      return `
        <div class="config-subgroup">Operator PR notices ${settingHelpMark('settings', 'notifications', 'Operator PR notices', `Turn on notices about pull request progress, choose per event which channels and which PRs notify you, and review what was sent or suppressed and why. Every send and every suppression is recorded in the audit log as notify_pr_sent or notify_pr_suppressed.`)}</div>
        <div class="config-help">A notice is sent to one operator when a PR they watch (or a PR that matches their filters) merges, closes, is sent back, stalls, needs a decision or is ready to merge.</div>
        <div id="prn-owner-block">${prnOwnerShellHtml()}</div>
        <div id="prn-mine-block">${prnMineShellHtml()}</div>
        <div class="config-subgroup">Watched PRs</div>
        <div id="prn-watched-block">${prnWatchedShellHtml()}</div>
        <div class="config-subgroup">Recent PR notices</div>
        <div id="prn-recent-block">${prnRecentShellHtml()}</div>`;
    }

    // ── Loaders and actions ──

    function prnSetHtml(id, html) {
      const el = document.getElementById(id);
      if (el) el.innerHTML = html;
    }

    async function prnFetchJSON(url, options) {
      const r = await fetch(url, options || {});
      let payload = null;
      try { payload = await r.json(); } catch (e) { payload = null; }
      if (!r.ok) {
        const message = (payload && (payload.error || payload.message)) || ('HTTP ' + r.status);
        throw new Error(message);
      }
      return payload;
    }

    async function prnLoadOwner() {
      if (!prnRoleAtLeast('owner')) return;
      try {
        _prn.owner = await prnFetchJSON('/api/notifications/pr-events');
        prnSetHtml('prn-owner-block', prnOwnerBlockHtml(_prn.owner, true));
      } catch (e) {
        prnSetHtml('prn-owner-block', `<div class="config-help">Could not load the hive-wide PR event settings: ${esc(e.message)}</div>`);
      }
    }

    async function prnLoadPrefs() {
      if (!prnRoleAtLeast('read-write')) return;
      try {
        _prn.prefs = await prnFetchJSON('/api/notifications/pr-prefs');
        prnSetHtml('prn-mine-block', prnMineBlockHtml(_prn.prefs, true));
      } catch (e) {
        prnSetHtml('prn-mine-block', `<div class="config-help">Could not load your PR notification settings: ${esc(e.message)}</div>`);
      }
    }

    async function prnLoadWatches() {
      try {
        const payload = await prnFetchJSON('/api/pr-follow');
        _prn.watches = Array.isArray(payload && payload.watches) ? payload.watches : [];
        prnSetHtml('prn-watched-block', prnWatchedBlockHtml(_prn.watches, prnRoleAtLeast('read-write')));
      } catch (e) {
        prnSetHtml('prn-watched-block', `<div class="config-help">Could not load watched PRs: ${esc(e.message)}</div>`);
      }
    }

    async function prnLoadRecent() {
      if (!prnRoleAtLeast('read-write')) return;
      try {
        const url = '/api/audit?action=notify_pr_*&since=' + encodeURIComponent(PRN_RECENT_SINCE);
        const payload = await prnFetchJSON(url);
        _prn.recent = Array.isArray(payload && payload.entries) ? payload.entries : [];
        prnSetHtml('prn-recent-block', prnRecentBlockHtml(_prn.recent, true));
      } catch (e) {
        prnSetHtml('prn-recent-block', `<div class="config-help">Could not load recent PR notices: ${esc(e.message)}</div>`);
      }
    }

    function prnRenderGatedBlocks() {
      prnSetHtml('prn-owner-block', prnOwnerShellHtml());
      prnSetHtml('prn-mine-block', prnMineShellHtml());
      prnSetHtml('prn-watched-block', prnWatchedShellHtml());
      prnSetHtml('prn-recent-block', prnRecentShellHtml());
    }

    // prnOnRoleReady re-renders the gated blocks and runs the loaders once the
    // role settles. It is registered once, at load, so a tab opened before
    // /api/role answers updates by itself instead of staying read-only until
    // Settings is reopened (#25307).
    function prnOnRoleReady() {
      if (typeof document === 'undefined' || !document.getElementById('prn-owner-block')) return;
      prnInitPanel();
    }
    (window._hiveRoleListeners = window._hiveRoleListeners || []).push(prnOnRoleReady);

    // prnInitPanel runs after the Notifications tab renders its shell. It
    // renders the neutral state first; the loaders only run once the role is
    // known, since every gate below would otherwise fall back to 'read'.
    function prnInitPanel() {
      prnRenderGatedBlocks();
      if (!prnRoleKnown()) return;
      prnLoadOwner();
      prnLoadPrefs();
      prnLoadWatches();
      prnLoadRecent();
    }

    async function prnSaveOwner() {
      if (!prnRoleAtLeast('owner')) {
        showToast('Owner role is required to change the hive-wide PR event settings.', 'error');
        return;
      }
      const body = prnEventsBody(prnOwnerFormValues());
      try {
        const payload = await prnFetchJSON('/api/notifications/pr-events', {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify(body)
        });
        _prn.owner = (payload && payload.prEvents) || _prn.owner;
        prnSetHtml('prn-owner-block', prnOwnerBlockHtml(_prn.owner, true));
        showToast('PR event settings saved.', 'success');
      } catch (e) {
        showToast('Could not save the PR event settings: ' + e.message, 'error');
      }
    }

    async function prnSavePrefs() {
      if (!prnRoleAtLeast('read-write')) {
        showToast('Read-write role is required to change your PR notifications.', 'error');
        return;
      }
      const rows = document.querySelectorAll('#prn-events-rows .prn-event-row');
      const body = prnPrefsBody(prnCollectEvents(rows));
      try {
        const payload = await prnFetchJSON('/api/notifications/pr-prefs', {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify(body)
        });
        _prn.prefs = (payload && payload.prefs) || _prn.prefs;
        prnSetHtml('prn-mine-block', prnMineBlockHtml(_prn.prefs, true));
        showToast('Your PR notification settings were saved.', 'success');
      } catch (e) {
        showToast('Could not save your PR notifications: ' + e.message, 'error');
      }
    }

    // prnCopyEvent copies one event's channels, filters and digest opt-in to
    // every other event. The enable checkbox is deliberately not copied: an
    // operator may want the same filters while only one event is on.
    function prnCopyEvent(name) {
      if (!prnRoleAtLeast('read-write')) return;
      const rows = document.querySelectorAll('#prn-events-rows .prn-event-row');
      const drafts = prnCollectEvents(rows);
      const source = drafts[name];
      if (!source) return;
      Object.keys(drafts).forEach(other => {
        if (other === name) return;
        drafts[other] = Object.assign({}, source, { enabled: drafts[other].enabled });
      });
      const options = (_prn.prefs && _prn.prefs.options) || null;
      prnSetHtml('prn-events-rows', prnEventRowsHtml(drafts, options, true));
      showToast('Copied ' + prnEventLabel(name) + ' settings to all events. Save to apply.', 'success');
    }

    async function prnUnwatch(pr) {
      if (!prnRoleAtLeast('read-write')) {
        showToast('Read-write role is required to change your watched PRs.', 'error');
        return;
      }
      try {
        await prnFetchJSON('/api/pr-follow', {
          method: 'POST',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify({ pr: pr, watching: false })
        });
        await prnLoadWatches();
        showToast('Stopped watching ' + pr + '.', 'success');
      } catch (e) {
        showToast('Could not unwatch ' + pr + ': ' + e.message, 'error');
      }
    }
