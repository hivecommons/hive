    // ── Config-driven agent color/sort helpers ──────────────────────────────
    const _DEFAULT_AGENT_COLOR = 'var(--muted)';
    function _getAgentColor(name) {
      const agents = window._lastStatus?.agents || [];
      const agent = agents.find(a => a.name === name);
      return agent?.color || _DEFAULT_AGENT_COLOR;
    }
    function _getAgentSortOrder(name) {
      const agents = window._lastStatus?.agents || [];
      const agent = agents.find(a => a.name === name);
      return agent?.sortOrder ?? 100;
    }
    let _injectedAgentStyleEl = null;
    function injectAgentStyles(agents) {
      if (!_injectedAgentStyleEl) {
        _injectedAgentStyleEl = document.createElement('style');
        _injectedAgentStyleEl.id = 'agent-dynamic-styles';
        document.head.appendChild(_injectedAgentStyleEl);
      }
      const rules = agents
        .filter(a => a.color)
        .map(a => `.token-session-row .sagent.a-${CSS.escape(a.name)} { color: ${a.color}; }`)
        .join('\n');
      _injectedAgentStyleEl.textContent = rules;
    }

    // ── Sidebar layout: drag-and-drop + groups ──────────────────────────────
    let _sidebarLayout = null;
    let _sidebarLayoutLoaded = false;
    let _sidebarDragAgent = null;
    let _sidebarDragGroup = null;

    function _loadSidebarLayout() {
      if (_sidebarLayoutLoaded) return;
      _sidebarLayoutLoaded = true;
      fetch('/api/config/sidebar').then(r => r.json()).then(d => {
        if (d.sidebar && d.sidebar.groups) _sidebarLayout = d.sidebar;
        ocUpdateSidebarAgents();
      }).catch(() => {});
    }
    _loadSidebarLayout();

    function _saveSidebarLayout(groups) {
      _sidebarLayout = { groups };
      fetch('/api/config/sidebar', {
        method: 'PUT', headers: _inceptionAuthHeaders(),
        body: JSON.stringify({ groups })
      }).catch(() => {});
      const lastData = window._lastStatus || {};
      if (lastData.agents) {
        applyPinOverrides(lastData.agents);
        renderAgents(lastData.agents);
      }
      if (lastData.governor) {
        renderGovernor(lastData.governor, lastData.cadenceMatrix || [], lastData);
      }
      renderAdvisoryDigest(lastData.advisoryDigest || null);
      renderDebugSection();
      const _lvl2 = (lastData.acmmLevel != null) ? lastData.acmmLevel : 0;
      applyACMMVisibility(_lvl2, lastData.acmmPackAgents || null);
    }

    function _sidebarRenderAgent(a) {
      if (a.configDisabled === true) {
        const label = a.displayName || a.name;
        const ownerBits = [a.backendOwner && `backend: ${a.backendOwner}`, a.modelOwner && `model: ${a.modelOwner}`].filter(Boolean);
        const title = `Configured but disabled${ownerBits.length ? ' — ' + ownerBits.join(', ') : ''}`;
        const emojiHtml = a.emoji ? `<span class="oc-nav-emoji">${a.emoji}</span>` : '';
        // Mode badge on the disabled row too: the mode an agent WOULD run in is
        // exactly what you want to check before turning it on, and it is the one
        // field the enable dialog cannot show you from the sidebar.
        const modeHtml = (a.modeEmoji || a.mode) ? `<span class="oc-nav-mode" title="${esc(a.mode || '')}">${a.modeEmoji || modeEmoji(a.mode)}</span>` : '';
        // The gear matches the ⚙ on enabled rows on purpose. This button opens the
        // SAME agent config dialog they do — enabling is one field inside it, not a
        // one-click flip — and a bare "Enable…" read as a state toggle, so nobody
        // discovered that a disabled agent is fully configurable before it runs.
        return `<div class="oc-nav-item disabled-agent" data-agent-nav="${esc(a.name)}" title="${esc(title)}"><button type="button" class="oc-nav-drag-handle" draggable="true" data-nav-order-grip="agent" data-agent="${esc(a.name)}" data-stop="1" aria-label="Move ${esc(label)} agent" aria-pressed="false" title="Drag or focus and press Alt+↑/↓ to reorder">⠿</button><span class="oc-agent-dot off"></span>${emojiHtml}<span class="oc-nav-text">${esc(label)}</span>${queueEffectBadgeHTML(a)}${modeHtml}<button class="oc-enable-agent" data-action="openConfigDialog" data-config-type="agent" data-agent="${esc(a.name)}" data-tab="General" title="Configure ${esc(label)} — review its settings and enable it from the General tab">⚙ Enable…</button><span class="oc-nav-actions"><button class="oc-nav-delete" data-action="deleteAgentFromConfig" data-agent="${esc(a.name)}" title="Delete">✕</button></span></div>`;
      }
      const isOnDemand = a.onDemand === true;
      // Manual/persisted pause wins over offByCadence — see the agent-detail
      // renderer for the incident this ordering prevents.
      const isPaused = a.paused === true && !isOnDemand;
      const isOff = agentHeldByMode(a) && !isPaused && !isOnDemand;
      // Down = the PROCESS is not alive ('stopped', 'failed', or never
      // launched — anything but 'running'). The dot used to read only the
      // 'stopped' state, so a failed/crash-looping agent fell through to the
      // green 'idle' class while the deep "agents" health check reported it
      // down (#2465). Match the deep check: non-running + non-paused = down,
      // with paused/off/on-demand keeping their own styling.
      const isStarting = !!a.starting && a.state !== 'running' && !isPaused && !isOff;
      const isDown = agentSessionDown(a) && !isPaused && !isOff && !isOnDemand && !isStarting;
      // A down agent whose CLI is unauthenticated is not merely down — it can
      // never do work until someone logs it in. Same formula as the agent
      // panel's Login button; rendered amber with a "needs login" note. Only
      // applies when the agent is not running: a running authenticated agent
      // is green, a non-running authenticated agent is red (#2465).
      const needsLoginDown = _agentNeedsLogin(a, isDown);
      const isRunning = a.busy === 'working' && !isPaused && !isOff && !isDown;
      const isOnDemandIdle = isOnDemand && !isRunning;
      const dotCls = needsLoginDown ? 'needs-login' : isStarting ? 'starting' : isDown ? 'stopped' : isOnDemandIdle ? 'on-demand' : isPaused ? 'paused' : isOff ? 'off' : isRunning ? 'running' : 'idle';
      // Healthy-but-governor-paused → hollow green dot (see detail-header renderer).
      // isOff is only reached past the down / needs-login / on-demand / manual-paused
      // guards, so the agent is provably alive; render off-healthy instead of grey off.
      const dotState = isOff ? 'off-healthy' : dotCls;
      const isActive = _ocSelectedAgent === a.name ? ' active' : '';
      const baseDesc = a.description || AGENT_DESCRIPTIONS[a.name] || '';
      const agentDesc = needsLoginDown ? (baseDesc ? baseDesc + '\n' : '') + 'needs login — CLI unauthenticated, the agent cannot work until logged in' : baseDesc;
      const label = a.displayName || a.name;
      const emojiHtml = a.emoji ? `<span class="oc-nav-emoji">${a.emoji}</span>` : '';
      const modeHtml = (a.modeEmoji || a.mode) ? `<span class="oc-nav-mode" title="${esc(a.mode || '')}">${a.modeEmoji || modeEmoji(a.mode)}</span>` : '';
      // #22459 / #26131: a producer Drain mode is holding is dimmed and
      // carries a pause marker saying so and until when. The server's
      // pauseSource mark decides it (agent-queue-effect.js), so a producer
      // the operator paused by hand is not drawn as drained.
      const drainPaused = agentDrainPaused(a);
      return `<a class="oc-nav-item${isActive}${drainPaused ? ' drain-paused' : ''}" data-agent-nav="${esc(a.name)}" data-action="ocSelectAgent" data-agent="${esc(a.name)}" title="${esc(agentDesc)}"><button type="button" class="oc-nav-drag-handle" draggable="true" data-nav-order-grip="agent" data-agent="${esc(a.name)}" data-stop="1" aria-label="Move ${esc(label)} agent" aria-pressed="false" title="Drag or focus and press Alt+↑/↓ to reorder">⠿</button><span class="oc-agent-dot ${dotState}" data-status="${statusAttr(dotState)}"${isOff ? ` title="${esc(agentOffTitle(a))}"` : ''}></span>${emojiHtml}<span class="oc-nav-text">${esc(label)}</span>${needsLoginDown ? '<span class="oc-nav-key" title="CLI needs login">\uD83D\uDD11</span>' : ''}${a.sandboxed ? statusBadgeHTML('ready', 'S', 'Sandboxed', 'done') : ''}${queueEffectBadgeHTML(a)}${modeHtml}<span class="oc-nav-actions"><button class="hv-btn btn-secondary" data-action="openConfigDialog" data-config-type="agent" data-agent="${esc(a.name)}" title="Configure">⚙</button><button class="oc-nav-delete" data-action="deleteAgentFromConfig" data-agent="${esc(a.name)}" title="Delete">✕</button></span>${drainPauseMarkerHTML(a)}${typeof agentDoingLineHTML === 'function' ? agentDoingLineHTML(a) : ''}</a>`;
    }

    // variant 'stat' renders the tile as a Governor-section .gov-stat; the
    // default keeps the legacy .oc-gov-strip markup (that strip is hidden).
    function standbyPauseFactsHtml(gov, variant) {
      const lanes = Array.isArray(gov?.suppressed_lanes) ? gov.suppressed_lanes : [];
      if (lanes.length === 0) return '';
      const depths = gov.lane_queue_depths || {};
      const reasons = gov.lane_pause_reasons || {};
      const qualified = gov.qualified_standbys || {};
      const suspended = gov.suspended_standbys || {};
      const parts = lanes.map(lane => {
        const reason = reasons[lane] === 'budget_exhausted' ? 'out of budget' : (reasons[lane] || 'paused');
        const q = qualified[lane] || 0;
        const sus = suspended[lane] || 0;
        const suffix = sus > 0 ? `, ${sus} suspended (owner clear via standby-clear)` : '';
        const text = `${lane} paused, ${reason}, ${depths[lane] || 0} waiting, ${q} qualify${suffix}`;
        const btn = q > 0 ? ` <button class="pill" data-action="standbyDispatch" data-arg-types="t" data-standby-lane="${esc(lane)}" data-stop="1" data-prevent="1" title="Dispatch the next ready ${esc(lane)} item to standby">dispatch</button>` : '';
        return `${esc(text)}${btn}`;
      });
      const title = lanes.map(lane => `${lane}: ${depths[lane] || 0} waiting, ${qualified[lane] || 0} qualify, ${suspended[lane] || 0} suspended`).join('; ');
      if (variant === 'stat') return `<div class="gov-stat" id="gov-standby-tile" title="${esc(title)}"><div class="label">standby</div><div class="val starting">${parts.join('; ')}</div></div>`;
      return `<div class="gov-metric gm-alert" title="${esc(title)}"><span class="gm-label">standby</span><span class="gm-val">${parts.join('; ')}</span></div>`;
    }

    // Contributor-first lanes (agents.<name>.contributor_first): the governor
    // is withholding the resident agent's kicks because a connected
    // contributor relay is acting as that role, so no hive budget is spent on
    // a lane a contributor already covers. Renders nothing when no lane is
    // covered; sits next to the standby tile in both governor views.
    function contributorFirstFactsHtml(gov, variant) {
      const covered = gov && gov.covered_lanes && typeof gov.covered_lanes === 'object' ? gov.covered_lanes : {};
      const lanes = Object.keys(covered).sort();
      if (lanes.length === 0) return '';
      const parts = lanes.map(lane => {
        const cov = covered[lane] || {};
        const who = Array.isArray(cov.contributors) ? cov.contributors.filter(Boolean) : [];
        if (who.length > 0) return `${lane} covered by ${who.join(', ')}, resident kicks withheld`;
        const until = cov.grace_until ? Date.parse(cov.grace_until) : NaN;
        const mins = Number.isFinite(until) ? Math.max(0, Math.round((until - Date.now()) / 60000)) : null;
        return `${lane} cover ended, resident kicks resume ${mins === null ? 'after grace' : 'in ~' + mins + ' min'} unless a relay returns`;
      });
      const title = 'CONTRIBUTOR-FIRST — a contributor relay is the primary worker of these lanes.\n\nWHAT: agents.<name>.contributor_first is set and a connected contributor relay is acting as the role, so the governor withholds the resident agent\'s kicks and spends no hive budget on the lane.\n\nHOW: kicks resume on the normal cadence once no relay has covered the role for contributor_first_grace (default 10m). Budget pause and standby are unaffected.';
      if (variant === 'stat') return `<div class="gov-stat" id="gov-contributor-first-tile" title="${esc(title)}"><div class="label">contributor-first</div><div class="val starting">${esc(parts.join('; '))}</div></div>`;
      return `<div class="gov-metric" title="${esc(title)}"><span class="gm-label">contributor-first</span><span class="gm-val">${esc(parts.join('; '))}</span></div>`;
    }

    async function standbyDispatch(btn) {
      const lane = btn?.dataset?.standbyLane || '';
      const key = btn?.dataset?.standbyKey || '';
      if (!lane && !key) return;
      btn.disabled = true;
      try {
        const resp = await fetch('/api/contribute/standby/dispatch', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ lane, key })
        });
        if (!resp.ok) throw new Error(await resp.text());
        showToast('Standby dispatch queued', 'success');
        if (typeof fetchStatus === 'function') fetchStatus();
      } catch (e) {
        showToast('Standby dispatch failed: ' + (e && e.message ? e.message : e), 'error');
      } finally {
        btn.disabled = false;
      }
    }

    function _sidebarBuildGroups(agents) {
      let groups;
      if (!_sidebarLayout || !_sidebarLayout.groups) {
        const sorted = [...agents].sort((a, b) => {
          const disabled = (agentIsDisabled(a) ? 1 : 0) - (agentIsDisabled(b) ? 1 : 0);
          if (disabled !== 0) return disabled;
          return (a.sortOrder || 100) - (b.sortOrder || 100);
        });
        groups = [{ name: null, agents: sorted.map(a => a.name) }];
      } else {
        groups = _sidebarLayout.groups.map(g => ({ ...g }));
      }
      const assigned = new Set();
      groups.forEach(g => (g.agents || []).forEach(n => assigned.add(n)));
      const unassigned = agents.filter(a => !assigned.has(a.name)).map(a => a.name);
      if (unassigned.length > 0) {
        const ungrouped = groups.find(g => g.name === null || g.name === '');
        if (ungrouped) ungrouped.agents = [...(ungrouped.agents || []), ...unassigned];
        else groups.push({ name: null, agents: unassigned });
      }
      if (typeof agentCardLayoutNormalize === 'function') {
        const rank = {};
        agentCardLayoutNormalize(agents).order.forEach((n, i) => { rank[n] = i; });
        groups.forEach(g => { g.agents = [...(g.agents || [])].sort((a, b) => (rank[a] ?? 9999) - (rank[b] ?? 9999)); });
      }
      return groups;
    }

    function _sortAgentsBySidebar(agents) {
      const groups = _sidebarBuildGroups(agents);
      const order = [];
      for (const g of groups) {
        for (const n of (g.agents || [])) order.push(n);
      }
      const agentMap = {};
      agents.forEach(a => { agentMap[a.name] = a; });
      const sorted = [];
      for (const n of order) { if (agentMap[n]) sorted.push(agentMap[n]); }
      for (const a of agents) { if (!order.includes(a.name)) sorted.push(a); }
      return { sorted, groups };
    }

    function agentsFocusedFirst(agents) {
      const ordered = Array.isArray(agents) ? agents.slice() : [];
      if (!_ocSelectedAgent) return ordered;
      const idx = ordered.findIndex(a => a && a.name === _ocSelectedAgent);
      if (idx <= 0) return ordered;
      const focused = ordered.splice(idx, 1)[0];
      ordered.unshift(focused);
      return ordered;
    }


    const AGENT_CARD_LAYOUT_KEY_PREFIX = 'hive-agent-card-layout:';
    const AGENT_CARD_LAYOUT_VERSION = 1;
    const AGENT_CARD_MIN_H = 192;
    const AGENT_CARD_MAX_H = 900;
    let _agentOrderDrag = null;
    let _agentSpanDrag = null;

    function agentLayoutHiveKey() {
      return AGENT_CARD_LAYOUT_KEY_PREFIX + (((window._lastStatus || {}).hiveId) || 'default');
    }

    function agentLayoutName(name) {
      return String(name || '').trim();
    }
    function agentLayoutDefaultOrder(agents) {
      return (agents || []).map(a => agentLayoutName(a && a.name)).filter(Boolean);
    }

    function agentCardLayoutRead() {
      let raw = null;
      try { raw = localStorage.getItem(agentLayoutHiveKey()); } catch { return { v: AGENT_CARD_LAYOUT_VERSION, order: [], sizes: {} }; }
      const parsed = safeJsonParse(raw || '{}', {});
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return { v: AGENT_CARD_LAYOUT_VERSION, order: [], sizes: {} };
      return { v: AGENT_CARD_LAYOUT_VERSION, order: Array.isArray(parsed.order) ? parsed.order : [], sizes: (parsed.sizes && typeof parsed.sizes === 'object' && !Array.isArray(parsed.sizes)) ? parsed.sizes : {} };
    }

    function clampAgentCardSpan(span) {
      const n = Math.round(Number(span));
      if (!isFinite(n) || n <= 1) return 1;
      return Math.max(1, Math.min(3, n));
    }

    function clampAgentCardHeight(h) {
      const n = Math.round(Number(h));
      if (!isFinite(n) || n <= 0) return 0;
      return Math.max(AGENT_CARD_MIN_H, Math.min(AGENT_CARD_MAX_H, n));
    }

    function agentCardLayoutWrite(layout, defaultOrder) {
      const def = defaultOrder || [];
      const seen = new Set();
      const order = [];
      (layout.order || []).forEach(name => { const key = agentLayoutName(name); if (key && !seen.has(key)) { seen.add(key); order.push(key); } });
      const sizes = {};
      Object.keys(layout.sizes || {}).forEach(name => {
        const key = agentLayoutName(name);
        if (!key) return;
        const src = layout.sizes[name] || {};
        const span = clampAgentCardSpan(src.span);
        const height = clampAgentCardHeight(src.height);
        if (span > 1 || height) sizes[key] = { span: span, height: height };
      });
      let custom = Object.keys(sizes).length > 0 || order.length !== def.length;
      for (let i = 0; !custom && i < order.length; i++) custom = order[i] !== def[i];
      // Normalizing runs on every render; only touch storage when the
      // persisted layout actually changes.
      try {
        const key = agentLayoutHiveKey();
        const prev = localStorage.getItem(key);
        if (custom) {
          const next = JSON.stringify({ v: AGENT_CARD_LAYOUT_VERSION, order, sizes });
          if (prev !== next) localStorage.setItem(key, next);
        } else if (prev !== null) {
          localStorage.removeItem(key);
        }
      } catch {}
    }

    function agentCardLayoutSetOrder(order, agents) {
      agents = agents || ((window._lastStatus || {}).agents) || window._lastAgents || [];
      const def = agentLayoutDefaultOrder(agents);
      const valid = new Set(def);
      const seen = new Set();
      const next = [];
      (order || []).forEach(name => { const key = agentLayoutName(name); if (valid.has(key) && !seen.has(key)) { seen.add(key); next.push(key); } });
      def.forEach(name => { if (!seen.has(name)) next.push(name); });
      const layout = agentCardLayoutNormalize(agents);
      layout.order = next;
      agentCardLayoutWrite(layout, def);
      agentCardLayoutUpdateResetButton(agents);
    }

    function agentSidebarSaveOrderFromDom() {
      const tree = document.getElementById('oc-agent-tree');
      if (!tree) return;
      const order = Array.from(tree.querySelectorAll('.oc-nav-item[data-agent-nav]')).map(el => el.dataset.agentNav).filter(Boolean);
      const agents = ((window._lastStatus || {}).agents) || window._lastAgents || [];
      agentCardLayoutSetOrder(order, agents);
      if (window._lastAgents) renderAgents(window._lastAgents);
    }

    function agentCardLayoutNormalize(agents) {
      const def = agentLayoutDefaultOrder(agents);
      const valid = new Set(def);
      const stored = agentCardLayoutRead();
      const order = [];
      const seen = new Set();
      stored.order.forEach(name => { const key = agentLayoutName(name); if (valid.has(key) && !seen.has(key)) { seen.add(key); order.push(key); } });
      def.forEach(name => { if (!seen.has(name)) { seen.add(name); order.push(name); } });
      const sizes = {};
      Object.keys(stored.sizes || {}).forEach(name => {
        const key = agentLayoutName(name);
        if (!valid.has(key)) return;
        const src = stored.sizes[name] || {};
        const span = clampAgentCardSpan(src.span);
        const height = clampAgentCardHeight(src.height);
        if (span > 1 || height) sizes[key] = { span, height };
      });
      const normalized = { v: AGENT_CARD_LAYOUT_VERSION, order, sizes };
      agentCardLayoutWrite(normalized, def);
      return normalized;
    }

    function agentLayoutApplyOrder(agents) {
      agents = agents || [];
      const byName = new Map();
      agents.forEach(a => { const key = agentLayoutName(a && a.name); if (key && !byName.has(key)) byName.set(key, a); });
      const out = [];
      agentCardLayoutNormalize(agents).order.forEach(name => { if (byName.has(name)) out.push(byName.get(name)); });
      return out;
    }

    function agentCardLayoutSize(name, agents) {
      const layout = agentCardLayoutNormalize(agents || ((window._lastStatus || {}).agents) || []);
      const size = layout.sizes[agentLayoutName(name)] || {};
      return { span: clampAgentCardSpan(size.span), height: clampAgentCardHeight(size.height) };
    }

    function agentCardLayoutSetSize(name, patch) {
      const agents = ((window._lastStatus || {}).agents) || window._lastAgents || [];
      const layout = agentCardLayoutNormalize(agents);
      const key = agentLayoutName(name);
      if (!key) return;
      const prev = layout.sizes[key] || {};
      const next = { span: patch.span == null ? clampAgentCardSpan(prev.span) : clampAgentCardSpan(patch.span), height: patch.height == null ? clampAgentCardHeight(prev.height) : clampAgentCardHeight(patch.height) };
      if (next.span > 1 || next.height) layout.sizes[key] = next;
      else delete layout.sizes[key];
      agentCardLayoutWrite(layout, agentLayoutDefaultOrder(agents));
      agentCardLayoutUpdateResetButton(agents);
    }

    function agentCardLayoutHasCustom(agents) {
      const def = agentLayoutDefaultOrder(agents || []);
      const layout = agentCardLayoutNormalize(agents || []);
      if (Object.keys(layout.sizes || {}).length) return true;
      if (layout.order.length !== def.length) return true;
      for (let i = 0; i < layout.order.length; i++) if (layout.order[i] !== def[i]) return true;
      return false;
    }

    function agentCardLayoutUpdateResetButton(agents) {
      const btn = document.getElementById('agents-reset-layout-btn');
      if (btn) btn.hidden = !agentCardLayoutHasCustom(agents || window._lastAgents || []);
    }

    function resetAgentCardLayout() {
      try { localStorage.removeItem(agentLayoutHiveKey()); } catch {}
      if (window._lastAgents) renderAgents(window._lastAgents);
      ocUpdateSidebarAgents();
      dashboardUpdateLayoutMenuState();
      showToast('Agent card layout reset to the default', 'info');
    }

    function _sidebarReadLayout() {
      const tree = document.getElementById('oc-agent-tree');
      if (!tree) return null;
      const groups = [];
      tree.querySelectorAll('.oc-sidebar-group').forEach(g => {
        const name = g.dataset.groupName || null;
        const agentNames = [];
        const container = g.querySelector('.oc-sidebar-group-children') || g;
        container.querySelectorAll('.oc-nav-item[data-agent-nav]').forEach(el => {
          agentNames.push(el.dataset.agentNav);
        });
        groups.push({ name: name || null, agents: agentNames });
      });
      return groups;
    }

    function _sidebarAttachDragHandlers() {
      const tree = document.getElementById('oc-agent-tree');
      if (!tree) return;

      // --- Agent-level drag handlers ---
      tree.querySelectorAll('[data-nav-order-grip="agent"]').forEach(handle => {
        const el = handle.closest('.oc-nav-item[data-agent-nav]');
        if (!el) return;
        handle.addEventListener('click', e => { e.preventDefault(); e.stopPropagation(); });
        handle.addEventListener('dragstart', e => {
          _sidebarDragAgent = el.dataset.agentNav;
          _sidebarDragGroup = null;
          el.classList.add('dragging');
          handle.setAttribute('aria-pressed', 'true');
          e.dataTransfer.effectAllowed = 'move';
          e.dataTransfer.setData('text/plain', _sidebarDragAgent);
        });
        handle.addEventListener('dragend', () => {
          el.classList.remove('dragging');
          handle.setAttribute('aria-pressed', 'false');
          _sidebarDragAgent = null;
          _clearDragIndicators(tree);
        });
        handle.addEventListener('keydown', e => {
          if (!e.altKey || (e.key !== 'ArrowUp' && e.key !== 'ArrowDown')) return;
          e.preventDefault();
          if (e.key === 'ArrowUp') {
            const prev = el.previousElementSibling && el.previousElementSibling.matches('.oc-nav-item[data-agent-nav]') ? el.previousElementSibling : null;
            if (prev) prev.before(el);
          } else {
            const next = el.nextElementSibling && el.nextElementSibling.matches('.oc-nav-item[data-agent-nav]') ? el.nextElementSibling : null;
            if (next) next.after(el);
          }
          agentSidebarSaveOrderFromDom();
          handle.focus({ preventScroll: true });
        });
      });

      // --- Group-level drag handlers ---
      tree.querySelectorAll('.oc-sidebar-group-header[draggable="true"]').forEach(header => {
        header.addEventListener('dragstart', e => {
          const group = header.closest('.oc-sidebar-group');
          if (!group) return;
          _sidebarDragGroup = group.dataset.groupName;
          _sidebarDragAgent = null;
          group.classList.add('dragging-group');
          e.dataTransfer.effectAllowed = 'move';
          e.dataTransfer.setData('text/plain', 'group:' + _sidebarDragGroup);
          e.stopPropagation();
        });
        header.addEventListener('dragend', () => {
          const group = header.closest('.oc-sidebar-group');
          if (group) group.classList.remove('dragging-group');
          _sidebarDragGroup = null;
          _clearDragIndicators(tree);
        });
      });

      function _clearDragIndicators(container) {
        container.querySelectorAll('.oc-drop-indicator, .oc-group-drop-indicator').forEach(d => d.remove());
        container.querySelectorAll('.oc-sidebar-group.drag-over').forEach(g => g.classList.remove('drag-over'));
      }

      const getAgentDropTarget = (e) => {
        const items = [...tree.querySelectorAll('.oc-nav-item[data-agent-nav]')];
        let closest = null, closestDist = Infinity;
        for (const item of items) {
          if (item.dataset.agentNav === _sidebarDragAgent) continue;
          const rect = item.getBoundingClientRect();
          const mid = rect.top + rect.height / 2;
          const dist = Math.abs(e.clientY - mid);
          if (dist < closestDist) { closestDist = dist; closest = { el: item, after: e.clientY > mid }; }
        }
        tree.querySelectorAll('.oc-sidebar-group[data-group-name]').forEach(g => {
          const groupName = g.dataset.groupName;
          if (!groupName) return;
          const header = g.querySelector('.oc-sidebar-group-header');
          const children = g.querySelector('.oc-sidebar-group-children');
          if (!header || !children) return;
          const headerRect = header.getBoundingClientRect();
          const childRect = children.getBoundingClientRect();
          const inHeader = e.clientY >= headerRect.top && e.clientY <= headerRect.bottom;
          const inEmptyChildren = children.querySelectorAll('.oc-nav-item[data-agent-nav]').length === 0
            && e.clientY >= childRect.top && e.clientY <= childRect.bottom;
          if (inHeader || inEmptyChildren) {
            closest = { el: children, appendTo: true, group: g };
          }
        });
        return closest;
      };

      const getGroupDropTarget = (e) => {
        const groups = [...tree.querySelectorAll('.oc-sidebar-group[data-group-name]')];
        let closest = null, closestDist = Infinity;
        for (const g of groups) {
          if (g.dataset.groupName === _sidebarDragGroup) continue;
          const rect = g.getBoundingClientRect();
          const mid = rect.top + rect.height / 2;
          const dist = Math.abs(e.clientY - mid);
          if (dist < closestDist) { closestDist = dist; closest = { el: g, after: e.clientY > mid }; }
        }
        return closest;
      };

      // The tree element outlives its rows (they are redrawn on every roster
      // poll), so its own two listeners are added once: adding them on every
      // redraw left two more on the tree each time, for the life of the tab
      // (measured: about 24 a minute, hivecommons/hive#27640).
      if (tree.dataset.dragListeners === '1') return;
      tree.dataset.dragListeners = '1';
      tree.addEventListener('dragover', e => {
        if (!_sidebarDragAgent && !_sidebarDragGroup) return;
        e.preventDefault();
        e.dataTransfer.dropEffect = 'move';
        _clearDragIndicators(tree);

        if (_sidebarDragGroup) {
          const target = getGroupDropTarget(e);
          if (target) {
            const indicator = document.createElement('div');
            indicator.className = 'oc-group-drop-indicator';
            if (target.after) target.el.after(indicator);
            else target.el.before(indicator);
          }
        } else if (_sidebarDragAgent) {
          const target = getAgentDropTarget(e);
          if (target && target.appendTo && target.group) {
            target.group.classList.add('drag-over');
          } else if (target && !target.appendTo) {
            const indicator = document.createElement('div');
            indicator.className = 'oc-drop-indicator';
            if (target.after) target.el.after(indicator);
            else target.el.before(indicator);
          }
        }
      });

      tree.addEventListener('drop', e => {
        if (!_sidebarDragAgent && !_sidebarDragGroup) return;
        e.preventDefault();
        _clearDragIndicators(tree);

        if (_sidebarDragGroup) {
          const target = getGroupDropTarget(e);
          const dragEl = tree.querySelector(`.oc-sidebar-group[data-group-name="${_sidebarDragGroup}"]`);
          if (target && dragEl && target.el !== dragEl) {
            if (target.after) target.el.after(dragEl);
            else target.el.before(dragEl);
          }
          const groups = _sidebarReadLayout();
          if (groups) _saveSidebarLayout(groups);
          _sidebarDragGroup = null;
        } else if (_sidebarDragAgent) {
          const target = getAgentDropTarget(e);
          const dragEl = tree.querySelector(`.oc-nav-item[data-agent-nav="${_sidebarDragAgent}"]`);
          if (!target || !dragEl) return;
          if (target.appendTo) {
            target.el.appendChild(dragEl);
          } else if (target.el !== dragEl) {
            if (target.after) target.el.after(dragEl);
            else target.el.before(dragEl);
          }
          const groups = _sidebarReadLayout();
          if (groups) _saveSidebarLayout(groups);
          agentSidebarSaveOrderFromDom();
          _sidebarDragAgent = null;
        }
      });
    }

    async function ocAddSidebarGroup() {
      const name = await hivePrompt({title: 'Group name', label: 'Group name:'});
      if (!name || !name.trim()) return;
      const groups = _sidebarReadLayout() || [];
      groups.push({ name: name.trim(), agents: [] });
      _saveSidebarLayout(groups);
      ocUpdateSidebarAgents();
    }

    function ocRemoveSidebarGroup(groupName) {
      const groups = _sidebarReadLayout() || [];
      const group = groups.find(g => g.name === groupName);
      if (!group) return;
      const ungrouped = groups.find(g => g.name === null || g.name === '');
      if (ungrouped) ungrouped.agents = [...ungrouped.agents, ...(group.agents || [])];
      else groups.push({ name: null, agents: group.agents || [] });
      const filtered = groups.filter(g => g.name !== groupName);
      _saveSidebarLayout(filtered);
      ocUpdateSidebarAgents();
    }

    async function ocRenameSidebarGroup(oldName) {
      const newName = await hivePrompt({title: 'Rename group', label: 'Rename group:', defaultValue: oldName});
      if (!newName || !newName.trim() || newName.trim() === oldName) return;
      const groups = _sidebarReadLayout() || [];
      const group = groups.find(g => g.name === oldName);
      if (group) group.name = newName.trim();
      _saveSidebarLayout(groups);
      ocUpdateSidebarAgents();
    }

    function ocToggleSidebarGroup(header) {
      header.classList.toggle('collapsed');
      const children = header.nextElementSibling;
      if (children) children.classList.toggle('collapsed');
      const group = header.closest('.oc-sidebar-group');
      const name = group?.dataset?.groupName;
      if (name) {
        const collapsed = safeJsonParse(localStorage.getItem('hive-sidebar-collapsed') || '{}', {});
        collapsed[name] = header.classList.contains('collapsed');
        localStorage.setItem('hive-sidebar-collapsed', JSON.stringify(collapsed));
      }
    }

    // Rendered size of a Clanker row's contributor face, in CSS pixels. It
    // matches the 18px emoji slot the row used before, so swapping the glyph
    // for a face does not change the row height.
    const OC_NAV_AVATAR_PX = 18;

    // One Clanker row per PERSON + ROLE. A contributor running several relay
    // instances of the same role is one line with a "×N" suffix, not N
    // identical lines. Grouping is presentational only: the "All agents (n)"
    // count still sums the represented entries the way it always has, which
    // is by instance (agents.length + clankerAgents.length).
    function _clankerGroupKey(a) {
      // Missing fields are folded with String(), so a malformed entry groups
      // with its malformed peers instead of throwing during a render.
      // The key is (role, login) for BOTH transports: relay sockets and
      // external presence heartbeats of the same person+role are ONE group
      // whose child rows are the instances. Splitting external rows per
      // instance produced five top-level "reviewer @login" rows for a
      // five-worker farm while relay instances of the same role grouped
      // into one "×N" row; the items stay attached to their instance
      // because they ride the child rows, not the group key.
      return String((a && a.role) || '') + ':' + String((a && a.login) || '');
    }

    // One line per active item a group of runners reports. Empty when nobody
    // reported any, so a row with no known work says nothing rather than "0".
    function _clankerItemsText(group) {
      const seen = {};
      const parts = [];
      (Array.isArray(group) ? group : []).forEach(function(m) {
        ((m && m.items) || []).forEach(function(it) {
          if (it && it.kind === 'turn') {
            if (!seen.turn) parts.push('the role\'s own turn');
            seen.turn = true;
            return;
          }
          if (!it || !it.repo) return;
          const key = String(it.repo) + '#' + String(it.number || '') + ':' + String(it.kind || '');
          if (seen[key]) return;
          seen[key] = true;
          const kind = String(it.kind || '');
          parts.push(String(it.repo) + '#' + String(it.number || '') + (kind ? ' (' + kind + ')' : ''));
        });
      });
      return parts.length ? 'working on: ' + parts.join(', ') : '';
    }

    function _sidebarUnregisteredClankerRoles() {
      if (Array.isArray(window._lastUnregisteredClankerRoles)) return window._lastUnregisteredClankerRoles;
      const status = window._lastStatus || {};
      return Array.isArray(status.unregisteredClankerRoles) ? status.unregisteredClankerRoles : [];
    }

    // A relay's connection time, for "oldest first" hover ordering. A missing
    // or unparseable `since` sorts last, so an older payload without it keeps
    // the order the server sent.
    function _clankerSinceMs(a) {
      const t = Date.parse(String((a && a.since) || ''));
      return isNaN(t) ? Number.MAX_SAFE_INTEGER : t;
    }

    // Groups in first-appearance order; each group keeps its pairs of
    // instances so the caller can sort and describe them without the relay
    // information being lost.
    function _clankerRowGroups(list) {
      const order = [];
      const byKey = {};
      (Array.isArray(list) ? list : []).forEach(function(a) {
        const key = _clankerGroupKey(a);
        if (!byKey[key]) { byKey[key] = []; order.push(key); }
        byKey[key].push(a);
      });
      return order.map(function(key) { return byKey[key]; });
    }

    // The live roster reaches the menu through two channels: the status render
    // and the fast agent-status frame assign window._lastClankerAgents /
    // window._lastDoctors, and a full status snapshot (window._lastStatus)
    // carries the same server-stamped lists. Prefer the explicit assignment,
    // because an empty list there is the server saying "none" and stale rows
    // must clear; fall back to the snapshot only when nothing assigned it, so
    // the section still fills from a status payload the fast stream never
    // reached (hivecommons/hive#25349).
    //
    // The live roster poll (clankerRoster*, below) outranks both once it has
    // answered: it is read from the hub at request time on its own short
    // interval, while a status payload is only as new as the last status
    // answer this tab received (hivecommons/hive#26140). A hub without the
    // roster route leaves the two older channels in charge.
    // The task-driven sessions (connections that declared no role) travel the
    // same three channels as the role rows, in the same order of trust: the
    // live roster once it has answered WITH the list, then the explicit
    // assignment from a status render or the fast frame, then the snapshot.
    // A hub whose roster answer has no task list (an older hub) leaves the
    // status channels in charge (hivecommons/hive#27652).
    function _sidebarClankerTaskAgents() {
      const live = typeof clankerRosterTaskAgents === 'function' ? clankerRosterTaskAgents(_clankerRoster) : null;
      if (live) return live;
      if (Array.isArray(window._lastClankerTaskAgents)) return window._lastClankerTaskAgents;
      const status = window._lastStatus || {};
      return Array.isArray(status.clankerTaskAgents) ? status.clankerTaskAgents : [];
    }

    function _sidebarClankerAgents() {
      const live = typeof clankerRosterAgents === 'function' ? clankerRosterAgents(_clankerRoster) : null;
      if (live) return live;
      if (Array.isArray(window._lastClankerAgents)) return window._lastClankerAgents;
      const status = window._lastStatus || {};
      return Array.isArray(status.clankerAgents) ? status.clankerAgents : [];
    }

    // The governor's cadence decision per Clanker-run role
    // (hivecommons/hive#26195). Like the Clanker rows, the fast agent frame
    // carries it and the full status payload is the fallback.
    function _sidebarRoleCadences() {
      if (Array.isArray(window._lastClankerRoleCadences)) return window._lastClankerRoleCadences;
      const status = window._lastStatus || {};
      return Array.isArray(status.clankerRoleCadences) ? status.clankerRoleCadences : [];
    }

    function _sidebarDoctors() {
      if (Array.isArray(window._lastDoctors)) return window._lastDoctors;
      const status = window._lastStatus || {};
      return Array.isArray(status.doctors) ? status.doctors : [];
    }

    // ── Live roster: its own poll and its own freshness ────────────────────
    // "All agents" must be current with what the clankers are doing, and must
    // say so when it is not (hivecommons/hive#26140). The rows used to arrive
    // only inside /api/status, so a slow or failing status read left the last
    // rows on screen with no sign of their age. GET /api/clankers/roster is
    // the same rows read from the hub at request time (presence table, live
    // sockets, claim ledger) and is cheap enough to poll every few seconds.
    //
    // CLANKER_ROSTER_POLL_MS is the poll interval. One request may take up to
    // CLANKER_ROSTER_TIMEOUT_MS: a busy hive has been seen to need ten seconds,
    // and giving up earlier threw away answers that were on their way. The
    // rows count as old only after CLANKER_ROSTER_STALE_AFTER_MS without news
    // from any channel, one worker heartbeat; a single failed or slow poll
    // says nothing about the workers.
    const CLANKER_ROSTER_URL = '/api/clankers/roster';
    const CLANKER_ROSTER_POLL_MS = 5000;
    const CLANKER_ROSTER_TIMEOUT_MS = 20000;
    const CLANKER_ROSTER_STALE_AFTER_MS = 30000;
    const CLANKER_ROSTER_TICK_MS = 1000;
    const CLANKER_ROSTER_HTTP_NOT_FOUND = 404;
    // Characters of a head shown on a row; the hover carries the whole value.
    const CLANKER_ROSTER_HEAD_CHARS = 7;
    // agents is null until the first answer. receivedAtMs and failedAtMs are
    // this tab's clock; generatedAtMs is the hub's, and only ever compared
    // with the hub's own row times.
    const _clankerRoster = { agents: null, taskAgents: null, generatedAtMs: 0, receivedAtMs: 0, failedAtMs: 0, failure: '', unsupported: false, inFlight: false, shownStale: false };

    // The roster's rows, or null while the status channels are still the
    // source (no answer yet, or a hub that does not serve the route).
    function clankerRosterAgents(state) {
      if (!state || state.unsupported || !Array.isArray(state.agents)) return null;
      return state.agents;
    }

    // The roster's task-driven rows, or null when the roster is not their
    // source: no answer yet, or a hub whose answer does not carry the list.
    function clankerRosterTaskAgents(state) {
      if (!state || state.unsupported || !Array.isArray(state.agents) || !Array.isArray(state.taskAgents)) return null;
      return state.taskAgents;
    }

    function clankerRosterNoteSuccess(state, payload, nowMs) {
      state.agents = Array.isArray(payload && payload.agents) ? payload.agents : [];
      state.taskAgents = Array.isArray(payload && payload.task_agents) ? payload.task_agents : null;
      const generated = Date.parse(String((payload && payload.generated_at) || ''));
      state.generatedAtMs = isNaN(generated) ? nowMs : generated;
      state.receivedAtMs = nowMs;
      state.failure = '';
    }

    // A failed poll keeps the rows it had: dropping them would read as "no
    // clankers". The freshness line says how old they are.
    function clankerRosterNoteFailure(state, reason, nowMs) {
      state.failedAtMs = nowMs;
      state.failure = String(reason || 'the request failed');
    }

    // "Now" on the hub's clock, for ages of the hub's own timestamps (since,
    // last seen, claim expiry): the answer's generated_at plus the time this
    // tab has held it, up to the point where it counts as old: from then on the
    // ages stand still, because "seen 3m ago" would blame the worker for a
    // silence that is the page's own. A tab whose clock is minutes off still
    // prints the right ages. Without a roster answer the tab's clock is all there is.
    function clankerRosterNowMs(state, nowMs) {
      if (!state || !state.receivedAtMs || !state.generatedAtMs) return nowMs;
      return state.generatedAtMs + Math.min(CLANKER_ROSTER_STALE_AFTER_MS, Math.max(0, nowMs - state.receivedAtMs));
    }

    // A short age: 12s, 4m, 1h 5m. Never negative.
    function clankerRosterAge(ms) {
      const sec = Math.max(0, Math.floor((Number(ms) || 0) / 1000));
      if (sec < 60) return sec + 's';
      const min = Math.floor(sec / 60);
      if (min < 60) return min + 'm';
      const rest = min % 60;
      return Math.floor(min / 60) + 'h' + (rest ? ' ' + rest + 'm' : '');
    }

    // What the panel says about its own data. show is false while the roster
    // poll is not the source. stale is true when the newest news is older than
    // staleAfterMs; the text then says how old it is, once for all the rows.
    // The rows themselves are never dimmed: old news is not an idle worker.
    function clankerRosterFreshness(state, nowMs, staleAfterMs) {
      const out = { show: false, stale: false, failed: false, ageSec: 0, text: '' };
      if (!state || state.unsupported) return out;
      const got = Number(state.receivedAtMs) || 0;
      const failedAt = Number(state.failedAtMs) || 0;
      if (!got && !failedAt) return out;
      out.show = true;
      out.failed = failedAt > got;
      if (!got) {
        out.stale = true;
        out.text = 'live ClankeR status could not be read; the rows are from the last status update';
        return out;
      }
      const age = Math.max(0, nowMs - got);
      out.ageSec = Math.floor(age / 1000);
      out.stale = age > staleAfterMs;
      out.text = out.stale
        ? 'ClankeR status last updated ' + clankerRosterAge(age) + ' ago; the rows show that moment'
        : 'updated ' + out.ageSec + 's ago';
      return out;
    }

    // The hive pushes the same rows with every agent-status frame. While the
    // roster is the source, a frame is as good as an answer, so a slow or
    // failing poll alone does not leave the panel without news. The frame's own
    // timestamp is that of the agent snapshot, not of the rows, so the hub's
    // clock is carried on from the last answer.
    function clankerRosterNotePushed(state, payload, nowMs) {
      if (!clankerRosterAgents(state) || !payload) return;
      state.generatedAtMs += Math.max(0, nowMs - state.receivedAtMs);
      state.receivedAtMs = nowMs;
      state.agents = Array.isArray(payload.clankerAgents) ? payload.clankerAgents : [];
      if (Array.isArray(state.taskAgents)) state.taskAgents = Array.isArray(payload.clankerTaskAgents) ? payload.clankerTaskAgents : [];
    }

    // One poll. A request that fails or times out never throws: every
    // outcome is recorded on the state and the section is repainted from it. A 404 means this hub has no roster route
    // (an older hub): the poll stops and the status channels stay the source.
    async function ocPollClankerRoster() {
      const state = _clankerRoster;
      if (state.unsupported || state.inFlight) return;
      state.inFlight = true;
      const abort = typeof AbortController === 'function' ? new AbortController() : null;
      const timer = abort ? setTimeout(function() { abort.abort(); }, CLANKER_ROSTER_TIMEOUT_MS) : null;
      try {
        const resp = await fetch(CLANKER_ROSTER_URL, abort ? { cache: 'no-store', signal: abort.signal } : { cache: 'no-store' });
        if (resp.status === CLANKER_ROSTER_HTTP_NOT_FOUND) {
          state.unsupported = true;
        } else if (!resp.ok) {
          clankerRosterNoteFailure(state, 'HTTP ' + resp.status, Date.now());
        } else {
          clankerRosterNoteSuccess(state, await resp.json(), Date.now());
        }
      } catch (err) {
        clankerRosterNoteFailure(state, err && err.name === 'AbortError' ? 'no answer in ' + clankerRosterAge(CLANKER_ROSTER_TIMEOUT_MS) : (err && err.message) || err, Date.now());
      } finally {
        if (timer) clearTimeout(timer);
        state.inFlight = false;
      }
      ocUpdateSidebarAgents();
    }

    // Once a second: keep "updated Ns ago" counting, and repaint the section
    // the moment the rows cross into (or out of) stale, without waiting for
    // the next poll, which may never answer.
    function ocTickClankerRosterFreshness() {
      const fresh = clankerRosterFreshness(_clankerRoster, Date.now(), CLANKER_ROSTER_STALE_AFTER_MS);
      if (!fresh.show) return;
      if (fresh.stale !== _clankerRoster.shownStale) { ocUpdateSidebarAgents(); return; }
      const el = document.getElementById('oc-clanker-freshness');
      if (el && el.textContent !== fresh.text) el.textContent = fresh.text;
    }

    // Started once from the page bootstrap. A hidden tab does not poll; it
    // asks again the moment it is shown, so the first thing an operator sees
    // on returning is a fresh roster or an honest stale line.
    function ocStartClankerRosterPoll() {
      // Keyed timers, so a second start replaces the first instead of
      // stacking a second poller.
      const every = dashboardSetInterval;
      const visible = function() { return typeof document === 'undefined' || document.visibilityState !== 'hidden'; };
      ocPollClankerRoster();
      every('clanker-roster-poll', function() { if (visible()) ocPollClankerRoster(); }, CLANKER_ROSTER_POLL_MS);
      every('clanker-roster-freshness', ocTickClankerRosterFreshness, CLANKER_ROSTER_TICK_MS);
      if (typeof document !== 'undefined' && typeof document.addEventListener === 'function') {
        document.addEventListener('visibilitychange', function() { if (visible()) ocPollClankerRoster(); });
      }
    }

    // ── Scale sparklines: how each Clanker agent got to its ×N ───────────
    // (hivecommons/hive#28700). The roster says how many instances an agent
    // holds NOW; GET /api/clankers/scale-history serves the hub's recorded
    // 24-hour steps per person+role group (instances, busy instances),
    // sampled every half minute and persisted across restarts. This poll is
    // slow (a minute) on purpose: the rows keep their own fast roster poll,
    // and a refresh here repaints ONLY the sparklines — rows are not
    // rebuilt, expanded rows stay expanded, focus and layout stay put.
    const CLANKER_SCALE_URL = '/api/clankers/scale-history';
    const CLANKER_SCALE_POLL_MS = 60000;
    const CLANKER_SCALE_WINDOW_MS = 24 * 60 * 60 * 1000;
    const CLANKER_SPARK_W = 56;
    const CLANKER_SPARK_H = 14;
    // groups is null until the first answer. version bumps on every answer,
    // so the paint pass can skip sparklines it already painted.
    const _clankerScale = { groups: null, version: 0, inFlight: false };

    // The server's series key: role + NUL + lowercased login. The rows carry
    // role and login as data attributes (an attribute value cannot hold the
    // NUL — the HTML parser rewrites it), so the key is rebuilt here.
    function clankerScaleKey(role, login) {
      return String(role == null ? '' : role) + '\u0000' + String(login == null ? '' : login).toLowerCase();
    }

    // The served points as {ms, n, b} oldest first, with the live current
    // count as a final step so the line ends at now. A group whose current
    // count moved since the last sample gets its step at now: the sampler
    // records the exact time within half a minute.
    function clankerSparklineSteps(hist, nowMs) {
      const raw = Array.isArray(hist && hist.points) ? hist.points : [];
      const pts = [];
      raw.forEach(function(p) {
        const ms = Date.parse(String((p && p.t) || ''));
        if (!isNaN(ms)) pts.push({ ms: ms, n: Number(p && p.n) || 0, b: Number(p && p.b) || 0 });
      });
      if (!pts.length) return pts;
      const cur = Number(hist.current);
      if (Number.isFinite(cur) && pts[pts.length - 1].n !== cur) {
        pts.push({ ms: nowMs, n: cur, b: pts[pts.length - 1].b });
      }
      return pts;
    }

    // The sparkline SVG: a step line of the instance count over the last 24
    // hours, ending at now on the right, scaled to the group's own maximum
    // so a ×2 and a ×30 agent are both readable, with the busy instances
    // shaded under the line. A group that never moved draws one flat step.
    // The markup itself is the charts builder's (hiveStepSpark, js/charts.js):
    // chart SVG belongs there, not in the sidebar (TestSVGRatchet).
    function clankerSparklineSVG(hist, nowMs) {
      const pts = clankerSparklineSteps(hist, nowMs);
      if (!pts.length || typeof window.hiveStepSpark !== 'function') return '';
      return window.hiveStepSpark(pts, {
        width: CLANKER_SPARK_W,
        height: CLANKER_SPARK_H,
        windowMs: CLANKER_SCALE_WINDOW_MS,
        endMs: nowMs,
        max: Math.max(Number(hist.max) || 0, Number(hist.current) || 0),
        ariaLabel: 'instances over the past 24 hours',
      });
    }

    // The hover: the current count, the 24-hour minimum and maximum, and
    // the time and size of the last change — the numbers a 56-pixel line
    // cannot say out loud.
    function clankerSparklineTitle(hist, nowMs) {
      const parts = ['now ×' + (Number(hist.current) || 0),
        '24h min ×' + (Number(hist.min) || 0) + ', max ×' + (Number(hist.max) || 0)];
      const ch = hist && hist.last_change;
      if (ch && Number(ch.to) !== Number(ch.from)) {
        const at = Date.parse(String(ch.at || ''));
        const when = isNaN(at) ? '' : ' ' + clankerRosterAge(nowMs - at) + ' ago';
        parts.push('last change' + when + ': ×' + (Number(ch.from) || 0) + ' → ×' + (Number(ch.to) || 0));
      }
      return parts.join('\n');
    }

    // Repaints every sparkline the tree holds whose data version moved, and
    // nothing else: the rows, their expansion, the focus and the layout are
    // the tree patcher's, and this pass touches only the spark containers'
    // contents. A row the patcher rebuilt arrives with no version and is
    // repainted; a row that stayed is skipped.
    function ocPaintClankerSparklines() {
      const tree = typeof document !== 'undefined' && typeof document.getElementById === 'function'
        ? document.getElementById('oc-agent-tree') : null;
      if (!tree || typeof tree.querySelectorAll !== 'function') return;
      tree.querySelectorAll('.oc-clanker-spark').forEach(function(el) {
        if (el._ocSparkVersion === _clankerScale.version) return;
        el._ocSparkVersion = _clankerScale.version;
        const hist = _clankerScale.groups
          ? _clankerScale.groups[clankerScaleKey(el.getAttribute('data-spark-role'), el.getAttribute('data-spark-login'))] : null;
        if (!hist) {
          // No history yet (a hub younger than the feature, or a group the
          // sampler has not seen): the space stays empty but keeps its
          // width, so the rows line up.
          el.innerHTML = '';
          el.removeAttribute('title');
          return;
        }
        el.innerHTML = clankerSparklineSVG(hist, Date.now());
        el.setAttribute('title', clankerSparklineTitle(hist, Date.now()));
      });
    }

    // One poll. A failed request keeps the last history: an unreadable
    // series is better drawn stale than dropped, and the sparkline is
    // history, not live state. Never throws.
    async function ocPollClankerScale() {
      const state = _clankerScale;
      if (state.inFlight) return;
      state.inFlight = true;
      try {
        const resp = await fetch(CLANKER_SCALE_URL, { cache: 'no-store' });
        if (resp.ok) {
          const payload = await resp.json();
          state.groups = payload && payload.groups && typeof payload.groups === 'object' ? payload.groups : {};
          state.version++;
          ocPaintClankerSparklines();
        }
      } catch (_) { /* the next poll retries */ }
      finally { state.inFlight = false; }
    }

    // Started once from the page bootstrap, beside the roster poll. A hidden
    // tab does not poll; it asks again the moment it is shown.
    function ocStartClankerScalePoll() {
      const every = dashboardSetInterval;
      const visible = function() { return typeof document === 'undefined' || document.visibilityState !== 'hidden'; };
      ocPollClankerScale();
      every('clanker-scale-poll', function() { if (visible()) ocPollClankerScale(); }, CLANKER_SCALE_POLL_MS);
    }

    // The detail behind one held item: the head it is at, how long the
    // instance has had it, and the state of the claim behind it. Each part
    // appears only when the hub sent it, so a row from an older hub is
    // unchanged. nowMs is the hub's clock (clankerRosterNowMs).
    function _clankerItemMetaHTML(item, nowMs) {
      const parts = [];
      const head = String((item && item.headSha) || '');
      if (head) {
        parts.push('<span class="oc-clanker-item-head" title="' + esc('head ' + head) + '">@' + esc(head.slice(0, CLANKER_ROSTER_HEAD_CHARS)) + '</span>');
      }
      const since = Date.parse(String((item && item.since) || ''));
      if (!isNaN(since)) {
        parts.push('<span class="oc-clanker-item-since" title="' + esc('since ' + item.since) + '">for ' + esc(clankerRosterAge(nowMs - since)) + '</span>');
      }
      const claimState = String((item && item.claimState) || '');
      const expires = Date.parse(String((item && item.claimExpiresAt) || ''));
      if (claimState === 'live' && !isNaN(expires)) {
        const left = expires - nowMs;
        parts.push('<span class="oc-clanker-item-claim" title="' + esc('claim held by ' + String(item.claimHolder || 'this instance') + ', expires ' + item.claimExpiresAt) + '">' +
          (left > 0 ? 'claim ' + esc(clankerRosterAge(left)) + ' left' : 'claim expiring') + '</span>');
      } else if (claimState === 'none') {
        const holder = String((item && item.claimHolder) || '');
        parts.push('<span class="oc-clanker-item-claim oc-clanker-item-unclaimed" title="' +
          esc(holder ? 'the claim ledger says ' + holder + ' holds this item' : 'no live claim in the ledger backs this item') + '">' +
          (holder ? 'claimed by another' : 'no live claim') + '</span>');
      }
      return parts.length ? ' ' + parts.join(' ') : '';
    }

    // The instance-level detail: when it was last heard from, and the flag
    // for a heartbeat and a claim ledger that disagree (the hub's own
    // sentence rides the hover).
    function _clankerInstanceMetaHTML(instance, nowMs) {
      let html = '';
      const seen = Date.parse(String((instance && instance.lastSeen) || ''));
      if (!isNaN(seen)) {
        html += '<span class="oc-clanker-seen" title="' + esc('last heard from ' + instance.lastSeen) + '">seen ' + esc(clankerRosterAge(nowMs - seen)) + ' ago</span>';
      }
      const mismatch = String((instance && instance.mismatch) || '');
      if (mismatch) {
        html += '<span class="oc-clanker-mismatch" role="img" aria-label="Heartbeat and claim ledger disagree" title="' + esc(mismatch) + '">mismatch</span>';
      }
      return html;
    }

    // ── Clanker instances (expandable rows) ────────────────────────────────
    // The aggregated row is one person+role. Expanding it shows one row per
    // live instance, and under each instance the items it holds RIGHT NOW.
    // Collapsed by default; the expanded state persists through the same
    // hive-sidebar-collapsed object the sidebar's other collapsible sections
    // use, keyed by a clanker-specific name so it can never collide with a
    // user's group name.
    function _clankerPersistKey(role, login) {
      return 'clanker:' + String(role || '') + ':' + String(login || '');
    }

    function _clankerDomKey(role, login) {
      return ('oc-clanker-instances-' + String(role || '') + '-' + String(login || ''))
        .replace(/[^A-Za-z0-9_-]/g, '_');
    }

    // Only an absolute http(s) URL is followed. Everything else renders as
    // plain text, so a task URL can never smuggle a javascript: link in.
    function _clankerSafeURL(raw) {
      const url = String(raw || '');
      return /^https?:\/\//i.test(url) ? url : '';
    }

    // The server owns the link (it knows the task's forge); the client never
    // guesses a host. An item with no URL renders as plain text.
    function _clankerActiveItemURL(item) {
      return _clankerSafeURL(item && item.url);
    }

    // The role line's own answer to "what is it doing": one worker says it in
    // full ("reviewing widgets#42 · 1m"), several are counted by state
    // ("12 reviewing · 8 idle"), busiest first and idle last. The words are the
    // hub's row states; a row from an older hub has none and is read from its
    // items. nowMs is the hub's clock.
    function _clankerRowStateWord(a) {
      const held = Array.isArray(a && a.items) ? a.items[0] : null;
      return String((a && a.state) || '') || (held ? String(held.state || '') || 'working' : 'idle');
    }
    // " on widgets" for a role's own turn whose worker named the repository it
    // focuses on. A lane turn's reserved repository name is no repository.
    function _clankerTurnFocus(item) {
      const parts = String((item && item.repo) || '').split('/');
      return parts.length === 2 ? ' on ' + parts[1] : '';
    }
    function _clankerGroupStateText(group, nowMs) {
      if (group.length === 1) {
        const word = _clankerRowStateWord(group[0]);
        const item = ((group[0] && group[0].items) || [])[0];
        if (!item || word === 'idle') return word;
        const ref = item.kind === 'turn' ? _clankerTurnFocus(item)
          : (item.repo ? ' ' + String(item.repo).split('/').pop() + (item.number ? '#' + item.number : '') : '');
        const since = Date.parse(String(item.since || ''));
        return word + ref + (isNaN(since) ? '' : ' · ' + clankerRosterAge(nowMs - since));
      }
      const counts = {};
      group.forEach(function(a) {
        const word = _clankerRowStateWord(a);
        counts[word] = (counts[word] || 0) + 1;
      });
      return Object.keys(counts).sort(function(x, y) {
        return (x === 'idle') - (y === 'idle') || counts[y] - counts[x] || (x < y ? -1 : 1);
      }).map(function(word) { return counts[word] + ' ' + word; }).join(' · ');
    }
    // The same line with the dot an in-pod agent row carries: running when any
    // of the group's workers is busy, idle otherwise.
    function _clankerGroupStateHTML(group, nowMs) {
      const text = _clankerGroupStateText(group, nowMs);
      const dot = group.some(function(a) { return _clankerRowStateWord(a) !== 'idle'; }) ? 'running' : 'idle';
      return '<span class="oc-nav-role-cadence oc-nav-clanker-state" data-clanker-doing="' + dot + '">' +
        '<span class="oc-agent-dot ' + dot + '"' + (typeof statusAttr === 'function' ? ' data-status="' + esc(statusAttr(dot)) + '"' : '') + ' aria-hidden="true"></span>' +
        '<span class="oc-nav-role-cadence-text">' + esc(text) + '</span></span>';
    }

    // One active item: repo#number, title and the state word. Titles and refs
    // are escaped exactly like the neighbouring rows; no innerHTML of server
    // text. Inline markup: it shares the instance row's line.
    function _clankerActiveItemHTML(item) {
      const repo = String((item && item.repo) || '');
      const number = Number((item && item.number) || 0) || 0;
      const ref = repo ? repo + (number ? '#' + number : '') : (number ? '#' + number : 'item');
      const title = String((item && item.title) || '');
      const state = String((item && item.state) || '');
      const meta = typeof _clankerItemMetaHTML === 'function'
        ? _clankerItemMetaHTML(item, typeof clankerRosterNowMs === 'function' ? clankerRosterNowMs(_clankerRoster, Date.now()) : Date.now())
        : '';
      // A role's own turn is not an item on any repository: its state word is
      // all there is to say.
      if (String((item && item.kind) || '') === 'turn') {
        return '<span class="oc-clanker-active-item"><span class="oc-clanker-item-state">' + esc((state || 'producing') + _clankerTurnFocus(item)) + '</span>' + meta + '</span>';
      }
      const inner = '<span class="oc-clanker-item-ref">' + esc(ref) + '</span>' +
        (title ? ' <span class="oc-clanker-item-title">' + esc(title) + '</span>' : '') +
        (state ? ' <span class="oc-clanker-item-state">' + esc(state) + '</span>' : '') + meta;
      const url = _clankerActiveItemURL(item);
      if (!url) return '<span class="oc-clanker-active-item">' + inner + '</span>';
      return '<a class="oc-clanker-active-item" href="' + esc(url) + '" target="_blank" rel="noopener noreferrer"' +
        ' title="' + esc((title ? title + ' - ' : '') + ref) + '">' + inner + '</a>';
    }

    // One instance row, ONE line: the instance id and the work it holds right
    // now sit together ("c-…-1 · acme/widgets#42 working", "c-…-2 · idle"),
    // indented under the role row that expands. Its id (contributor id +
    // ordinal) is what tells two instances of the same role+person apart.
    // Active items only: a relay's completed work is never stored on the
    // connection and an external announcement carries only what the worker
    // holds now, so there is no history to filter out. External presence
    // announcements render identically apart from an honest transport marker.
    function _clankerInstanceHTML(instance, index) {
      const id = String((instance && instance.instanceId) || (instance && instance.instance) || '') || ('instance ' + (index + 1));
      const since = String((instance && instance.since) || '');
      const transport = String((instance && instance.transport) || 'relay');
      // The client behind a task-driven session, when the hub named it: the
      // CLI the relay drives and the relay's own release.
      const cliBackend = String((instance && instance.cliBackend) || '');
      const relayVersion = String((instance && instance.relayVersion) || '');
      const client = (cliBackend ? ' · ' + cliBackend : '') + (relayVersion ? ' · relay ' + relayVersion : '');
      const rawItems = Array.isArray(instance && instance.items) ? instance.items : [];
      // The hub's one word for the instance (reviewing, delivering, claiming,
      // connecting, ...) is what the row prints. With a single item it
      // replaces the item's own word, which for a farm worker is always
      // "working"; with none it replaces a bare "idle".
      const rowState = String((instance && instance.state) || '');
      const items = rowState && rawItems.length === 1
        ? [Object.assign({}, rawItems[0], { state: rowState })]
        : rawItems;
      const rowMeta = typeof _clankerInstanceMetaHTML === 'function'
        ? _clankerInstanceMetaHTML(instance, typeof clankerRosterNowMs === 'function' ? clankerRosterNowMs(_clankerRoster, Date.now()) : Date.now())
        : '';
      // A scheduled run opens no socket and sends no heartbeat: it is listed
      // from the hive's own record of the turn it was given.
      const scheduledRun = rawItems.some(function(it) { return it && it.source === 'turn'; });
      const transportBadge = scheduledRun
        ? (id === 'scheduled run' ? '' : '<span class="oc-clanker-transport" title="A short-lived worker; listed from the turn the hive gave it, for as long as that turn runs">scheduled run</span>')
        : transport && transport !== 'relay'
        ? '<span class="oc-clanker-transport" title="Announced over the display-only presence channel; not a live relay">' + esc(transport) + '</span>'
        : '';
      // The hub's own refusal word for this runner, verbatim: it names the
      // missing gate (grant, allow-list, trust floor) instead of the UI
      // guessing. Only a not-authorized runner carries one.
      const unauthReason = String((instance && instance.authorizationReason) || '');
      const unauthBadge = instance && instance.notAuthorized
        ? '<span class="oc-clanker-instance-unauth" title="' + esc(unauthReason || 'the hub will not admit this runner for this role') + '">not authorized</span>'
        : '';
      const body = items.length
        ? items.map(_clankerActiveItemHTML).join('<span class="oc-clanker-instance-sep" aria-hidden="true">,</span> ')
        : (rowState && rowState !== 'idle'
          ? '<span class="oc-clanker-idle">' + esc(rowState) + '</span>'
          : '<span class="oc-clanker-idle">idle</span>');
      return (rowState
        ? '<div class="oc-clanker-instance" data-clanker-state="' + esc(rowState) + '">'
        : '<div class="oc-clanker-instance">') +
        '<span class="oc-clanker-instance-id" title="' + esc(id + (since ? ' · connected ' + since : '') + client) + '">' + esc(id) + '</span>' +
        transportBadge +
        unauthBadge +
        '<span class="oc-clanker-instance-sep" aria-hidden="true">·</span>' +
        body + rowMeta + '</div>';
    }

    // Toggle one aggregated row, persist the choice and keep aria-expanded in
    // step. A <button> already gives keyboard activation (Enter/Space).
    function ocToggleClankerInstances(el) {
      if (!el) return;
      const body = document.getElementById(el.getAttribute('aria-controls') || '');
      el.classList.toggle('collapsed');
      if (body) body.classList.toggle('collapsed');
      const collapsed = el.classList.contains('collapsed');
      el.setAttribute('aria-expanded', collapsed ? 'false' : 'true');
      const key = String(el.dataset.clankerGroup || '');
      if (key) {
        const saved = safeJsonParse(localStorage.getItem('hive-sidebar-collapsed') || '{}', {});
        saved[key] = collapsed;
        try { localStorage.setItem('hive-sidebar-collapsed', JSON.stringify(saved)); } catch (_) {}
      }
    }

    // Owner actions on a not-authorized Clanker row: Authorize writes the
    // missing grant through the hub's config path, Block revokes it and
    // refuses the live runner. Both POST /api/contribute/clanker-grant
    // (owner-gated server side) and then ask for a full status refresh, so
    // the row re-renders from what the hub now says rather than from an
    // optimistic flip. A failure re-syncs the same way: the buttons carry no
    // local state of their own.
    async function ocClankerRunnerAuthAction(el, action) {
      const key = String((el && el.dataset && el.dataset.clankerAgent) || '');
      const split = key.indexOf(':');
      if (split <= 0) return;
      const role = key.slice(0, split);
      const login = key.slice(split + 1);
      if (el) el.disabled = true;
      try {
        const resp = await fetch('/api/contribute/clanker-grant', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ login: login, role: role, action: action })
        });
        if (!resp.ok) throw new Error(await resp.text());
        if (typeof showToast === 'function') {
          showToast(action === 'authorize'
            ? 'Grant written for ' + role + ' — refreshing from the hub'
            : 'Runner refused for ' + role + ' — refreshing from the hub', 'success');
        }
      } catch (err) {
        if (typeof showToast === 'function') {
          showToast('Clanker grant action failed: ' + (err && err.message ? err.message : err), 'error');
        }
      } finally {
        if (el) el.disabled = false;
        if (typeof refreshStatus === 'function') refreshStatus();
      }
    }

    function ocClankerAuthorize(el) { return ocClankerRunnerAuthAction(el, 'authorize'); }

    function ocClankerBlock(el) { return ocClankerRunnerAuthAction(el, 'block'); }

    // agent tree helpers begin
    // ── "All agents" as a tree (hivecommons/hive#27652) ────────────────────
    // All agents (total)
    //   Hive agents (n)          the hive's own agents, rows as before
    //   ClankeRs as agents (n)   instances that declared a role
    //     <face> login (n)       one heading per person, rows as before
    //   ClankeRs with tasks (n)  sessions that declared no role
    //     <face> login (n)       one heading per person, the same row
    //
    // Every heading is a disclosure button (aria-expanded, aria-controls),
    // like the person+role rows it now sits above. What is folded is saved
    // through agentTreeFoldsRead / agentTreeFoldSave below. A
    // folded person contributes no row markup, so a person running dozens of
    // instances costs one heading until somebody opens it. Under an open
    // person the rows are exactly the rows the flat list had.
    const AGENT_TREE_SECTION_HIVE = 'hive';
    const AGENT_TREE_SECTION_ROLE = 'role';
    const AGENT_TREE_SECTION_TASK = 'task';
    const AGENT_TREE_SECTION_LABELS = { hive: 'Hive agents', role: 'ClankeRs as agents', task: 'ClankeRs with tasks' };
    // A person with more live instances than this starts folded.
    const AGENT_TREE_USER_FOLD_OVER = 12;
    const AGENT_TREE_PERSIST_PREFIX = 'agent-tree:';
    // The view level every heading and row of the tree is tagged with: the
    // lowest, so the tree can be read and opened at every level.
    const AGENT_TREE_HEADING_TIER = 'beginner';
    // What a task-driven session shows where a role row shows its role.
    const CLANKER_TASK_ROLE = 'task';
    // A task-driven session takes queued work and finishes it, so the
    // Drainers chip keeps it and the Producers and Checkers chips hide it.
    // Drain mode holds producers only, so the Paused chip never lists one.
    const CLANKER_TASK_QUEUE_EFFECT = 'resolves';
    // The patch path of the hive rows, whose elements carry drag handlers.
    const AGENT_TREE_HIVE_ROWS_PATH = 's:hive/body/rows';
    const AGENT_TREE_HEADER_SELECTOR = '.oc-agent-section-header, .oc-agent-user-header, .oc-clanker-group-header';
    const AGENT_TREE_FOCUS_ATTRS = ['data-agent-tree-node', 'data-clanker-group'];

    // A task-driven row's own keys. CLANKER_TASK_ROLE is only the word shown
    // where a role row shows its role: a hive may well have a real role
    // named "task", and "task:<login>" would then name both that person's
    // role row and their task sessions (one saved fold, one element id and
    // one data key for two rows). So a task row is never keyed by that word:
    // its saved fold, its element id and its data attribute each have a
    // name of their own that no (role, login) pair can produce, whatever the
    // role is called.
    const CLANKER_TASK_PERSIST_PREFIX = 'clanker-task:';
    const CLANKER_TASK_DOM_PREFIX = 'oc-clanker-task-instances-';
    const CLANKER_TASK_DATA_ATTR = 'data-clanker-task';
    function clankerTaskPersistKey(login) {
      return CLANKER_TASK_PERSIST_PREFIX + String(login || '');
    }
    function clankerTaskDomKey(login) {
      return CLANKER_TASK_DOM_PREFIX + String(login || '').replace(/[^A-Za-z0-9_-]/g, '_');
    }

    // Task-driven sessions as the role row reads them: the hub sends an empty
    // role, the row shows CLANKER_TASK_ROLE in that slot.
    function agentTreeTaskRows(list) {
      return (Array.isArray(list) ? list : []).map(function(a) {
        return Object.assign({}, a, { role: CLANKER_TASK_ROLE, taskDriven: true, effect: CLANKER_TASK_QUEUE_EFFECT });
      });
    }

    // One entry per person: the hive owner first, then the most instances,
    // then the login. Logins differing only in case are one person.
    function agentTreeUsers(rows, ownerLogin) {
      const byKey = {};
      const order = [];
      (Array.isArray(rows) ? rows : []).forEach(function(a) {
        const login = String((a && a.login) || '');
        const key = login.toLowerCase();
        if (!byKey[key]) { byKey[key] = { login: login, key: key, count: 0, rows: [] }; order.push(key); }
        byKey[key].rows.push(a);
        byKey[key].count++;
      });
      const owner = String(ownerLogin || '').toLowerCase();
      return order.map(function(key) { return byKey[key]; }).sort(function(x, y) {
        const xo = owner && x.key === owner ? 0 : 1;
        const yo = owner && y.key === owner ? 0 : 1;
        if (xo !== yo) return xo - yo;
        if (x.count !== y.count) return y.count - x.count;
        return x.key < y.key ? -1 : (x.key > y.key ? 1 : 0);
      });
    }

    function agentTreeSectionKey(section) {
      return AGENT_TREE_PERSIST_PREFIX + 'section:' + String(section || '');
    }

    function agentTreeUserKey(section, login) {
      return AGENT_TREE_PERSIST_PREFIX + 'user:' + String(section || '') + ':' + String(login || '').toLowerCase();
    }

    // ── Fold persistence: the ONE place the tree's folded state is stored ──
    // Two functions and one key. The state is a dashboard preference of this
    // browser, kept through hivePrefs (js/dashboard-prefs.js) beside the
    // section sizes, so it survives reloads and hive restarts on this browser
    // profile and storage that is denied or full never throws. To keep it
    // somewhere else (a per-user store on the hive), replace the bodies of
    // these two functions and nothing else.
    const AGENT_TREE_FOLDS_STORAGE_KEY = 'hive.dashboard.agentTreeFolds';
    const AGENT_TREE_FOLDS_VERSION = 1;
    // Where the first build of the tree kept its folds: inside the object the
    // menu's other folds use. Read for one release so nobody's tree springs
    // back open on the upgrade, never written; the first fold saved after the
    // upgrade carries the old choices into the new key.
    const AGENT_TREE_FOLDS_LEGACY_KEY = 'hive-sidebar-collapsed';

    // Every saved fold: { "<node key>": true when folded, false when open }.
    // A choice in the new key wins over the same heading in the old one.
    function agentTreeFoldsRead() {
      const folds = {};
      const take = from => {
        if (!from || typeof from !== 'object') return;
        Object.keys(from).forEach(key => {
          if (key.indexOf(AGENT_TREE_PERSIST_PREFIX) === 0) folds[key] = from[key] === true;
        });
      };
      take(hivePrefs.get(AGENT_TREE_FOLDS_LEGACY_KEY, null));
      const stored = hivePrefs.get(AGENT_TREE_FOLDS_STORAGE_KEY, null);
      if (stored && typeof stored === 'object' && stored.v === AGENT_TREE_FOLDS_VERSION) take(stored.folds);
      return folds;
    }

    // Saves one heading's state and returns every saved fold.
    function agentTreeFoldSave(key, collapsed) {
      const folds = agentTreeFoldsRead();
      folds[String(key)] = !!collapsed;
      hivePrefs.set(AGENT_TREE_FOLDS_STORAGE_KEY, { v: AGENT_TREE_FOLDS_VERSION, folds: folds });
      return folds;
    }

    // A saved choice wins; without one the heading takes its default.
    function agentTreeNodeCollapsed(saved, key, byDefault) {
      if (saved && typeof saved === 'object' && key in saved) return saved[key] === true;
      return !!byDefault;
    }

    // The tree as data: counts, order and what is folded. input.matches is
    // the active chip filter as a predicate (null when no chip is on); a
    // heading then reports how many of its rows the chip keeps, and a person
    // with none is left out. Counts are instances, never people.
    function agentTreeModel(input) {
      const saved = (input && input.saved) || {};
      const matches = input && typeof input.matches === 'function' ? input.matches : null;
      const agents = Array.isArray(input && input.agents) ? input.agents : [];
      const hiveKey = agentTreeSectionKey(AGENT_TREE_SECTION_HIVE);
      const sections = [{
        id: AGENT_TREE_SECTION_HIVE, label: AGENT_TREE_SECTION_LABELS.hive,
        count: agents.length, shown: matches ? agents.filter(matches).length : agents.length,
        filtered: !!matches, people: 0, persistKey: hiveKey,
        collapsed: agentTreeNodeCollapsed(saved, hiveKey, false), users: [],
      }];
      let total = agents.length;
      [[AGENT_TREE_SECTION_ROLE, input && input.roleRows], [AGENT_TREE_SECTION_TASK, input && input.taskRows]].forEach(function(pair) {
        const id = pair[0];
        const rows = Array.isArray(pair[1]) ? pair[1] : [];
        const everyone = agentTreeUsers(rows, input && input.ownerLogin);
        let shown = 0;
        const users = [];
        everyone.forEach(function(u) {
          const kept = matches ? u.rows.filter(matches) : u.rows;
          if (matches && !kept.length) return;
          shown += kept.length;
          const persistKey = agentTreeUserKey(id, u.login);
          users.push({
            login: u.login, key: u.key, count: u.count, shown: kept.length, filtered: !!matches, rows: kept,
            persistKey: persistKey,
            collapsed: agentTreeNodeCollapsed(saved, persistKey, u.count > AGENT_TREE_USER_FOLD_OVER),
          });
        });
        const sectionKey = agentTreeSectionKey(id);
        sections.push({
          id: id, label: AGENT_TREE_SECTION_LABELS[id], count: rows.length, shown: shown, filtered: !!matches,
          people: everyone.length, persistKey: sectionKey,
          collapsed: agentTreeNodeCollapsed(saved, sectionKey, false), users: users,
        });
        total += rows.length;
      });
      return { total: total, sections: sections };
    }

    // "51", or "30 of 51" while a chip is hiding some of the rows.
    function agentTreeCountText(node) {
      const count = Number((node && node.count) || 0);
      const shown = Number((node && node.shown) || 0);
      return node && node.filtered && shown !== count ? shown + ' of ' + count : String(count);
    }

    // What each section's number counts, said on its hover, with the pool's
    // own figure beside it where the two are counted differently.
    function agentTreeSectionTip(section, pool) {
      const n = Number((section && section.count) || 0);
      const people = Number((section && section.people) || 0);
      const from = ' from ' + people + (people === 1 ? ' person' : ' people');
      if (!section || section.id === AGENT_TREE_SECTION_HIVE) {
        return n + (n === 1 ? ' agent' : ' agents') + ' the hive runs itself, including configured agents that are turned off.';
      }
      if (section.id === AGENT_TREE_SECTION_ROLE) {
        return n + ' live ' + (n === 1 ? 'instance' : 'instances') + from + ' that connected with a role.' +
          '\nLive means a relay whose heartbeat is current, or an external worker whose presence heartbeat has not lapsed.' +
          '\nThe contributor pool counts relay connections only, and keeps counting one after its heartbeat stops, so its per-role figures can differ.';
      }
      const byRole = (pool && pool.by_role) || {};
      const poolCount = byRole['task-driven'];
      return n + ' live ' + (n === 1 ? 'session' : 'sessions') + from + ' that connected without a role and take whatever task the hive offers.' +
        '\nLive means a signed-in relay whose heartbeat is current.' +
        (typeof poolCount === 'number'
          ? '\nThe contributor pool counts ' + poolCount + ' task-driven ' + (poolCount === 1 ? 'connection' : 'connections') +
            ': every connection with no role, including one whose heartbeat has stopped or that has not signed in.'
          : '');
    }

    // The total's hover: the three parts, and how it differs from the
    // "contributors active" figure, which counts people.
    function agentTreeTotalTip(hive, role, task, pool) {
      const active = pool && typeof pool.active === 'number' ? pool.active : null;
      const window_ = pool && pool.presence_window ? String(pool.presence_window) : '';
      return hive + ' hive agents + ' + role + ' ClankeR role instances + ' + task + ' ClankeR task sessions.' +
        '\nThese are instances, not people.' +
        (active === null ? '' : ' "Contributors active" (' + active + ') counts people seen' + (window_ ? ' in the last ' + window_ : ' recently') + '.');
    }

    function _agentTreeDisclosure(cls, persistKey, collapsed, bodyId, tip, tier, inner) {
      return '<button type="button" class="' + cls + (collapsed ? ' collapsed' : '') + '"' +
        ' data-action="ocToggleAgentTreeNode"' +
        ' data-agent-tree-node="' + esc(persistKey) + '"' +
        ' data-ux-tier="' + esc(tier) + '"' +
        ' aria-expanded="' + (collapsed ? 'false' : 'true') + '"' +
        ' aria-controls="' + esc(bodyId) + '"' +
        ' title="' + esc(tip) + '">' +
        '<span class="oc-clanker-arrow" aria-hidden="true">▼</span>' + inner + '</button>';
    }

    // One section as patch nodes: its heading and its body. A folded section
    // builds no body rows unless keepBuilt says its rows must stay in the
    // DOM (the hive rows: drag ordering and the agent selection read them).
    function agentTreeSectionNode(section, bodyNodes, tip, keepBuilt) {
      const bodyId = 'oc-agent-section-' + section.id;
      const collapsed = !!section.collapsed;
      return {
        key: 's:' + section.id,
        open: '<div class="oc-agent-section" data-agent-section="' + esc(section.id) + '">',
        close: '</div>',
        children: [
          {
            key: 'head',
            html: _agentTreeDisclosure('oc-agent-section-header', section.persistKey, collapsed, bodyId, tip, 'beginner',
              '<span class="oc-nav-text">' + esc(section.label) + '</span>' +
              '<span class="oc-tree-count">(' + esc(agentTreeCountText(section)) + ')</span>'),
          },
          {
            key: 'body',
            open: '<div class="oc-agent-section-body' + (collapsed ? ' collapsed' : '') + '" id="' + esc(bodyId) + '"' +
              ' role="group" aria-label="' + esc(section.label) + '">',
            close: '</div>',
            children: collapsed && !keepBuilt ? [] : (bodyNodes || []),
          },
        ],
      };
    }

    // What a folded person heading says on hover, so the fold loses nothing
    // an operator needs at a glance: the roles and how many of each, or how
    // many of the sessions hold an item.
    function agentTreeUserTip(section, user) {
      const n = Number(user.count || 0);
      const login = user.login || 'unknown';
      if (section.id === AGENT_TREE_SECTION_TASK) {
        const busy = (user.rows || []).filter(function(a) { return a && Array.isArray(a.items) && a.items.length > 0; }).length;
        return login + ': ' + n + ' live ' + (n === 1 ? 'session' : 'sessions') + ' with no role, ' + busy + ' holding an item now.';
      }
      const byRole = {};
      const order = [];
      (user.rows || []).forEach(function(a) {
        const role = String((a && a.role) || '');
        if (!byRole[role]) { byRole[role] = 0; order.push(role); }
        byRole[role]++;
      });
      order.sort(function(x, y) { return byRole[y] - byRole[x] || (x < y ? -1 : (x > y ? 1 : 0)); });
      return login + ': ' + n + ' live ' + (n === 1 ? 'instance' : 'instances') + '.' +
        (order.length ? '\n' + order.map(function(role) { return role + (byRole[role] > 1 ? ' ×' + byRole[role] : ''); }).join(', ') : '');
    }

    // One person as patch nodes: the heading (face, login, count) and the
    // rows under it. rowNodes is empty for a folded person.
    function agentTreeUserNode(section, user, rowNodes) {
      const login = String(user.login || '');
      const bodyId = ('oc-agent-user-' + section.id + '-' + user.key).replace(/[^A-Za-z0-9_-]/g, '_');
      const collapsed = !!user.collapsed;
      // The same face the rows use: the GitHub avatar of the login through
      // the shared helpers, the robot glyph when there is no login.
      const face = login && typeof avatarImg === 'function' && typeof ghAvatarURL === 'function'
        ? avatarImg(ghAvatarURL(login, OC_NAV_AVATAR_PX * 2), OC_NAV_AVATAR_PX, 'margin-right:var(--sp-1);flex:0 0 auto')
        : '<span class="oc-nav-emoji" aria-hidden="true">🤖</span>';
      return {
        key: 'u:' + user.key,
        open: '<div class="oc-agent-user" data-agent-user="' + esc(login) + '">',
        close: '</div>',
        children: [
          {
            key: 'head',
            html: _agentTreeDisclosure('oc-nav-item oc-agent-user-header', user.persistKey, collapsed, bodyId,
              // Beginner, like the section headings: a heading hidden at
              // the beginner view left "ClankeRs as agents (45)" with nothing
              // under it and no way to open it (hivecommons/hive#27779).
              agentTreeUserTip(section, user), AGENT_TREE_HEADING_TIER,
              face + '<span class="oc-nav-text">' + esc(login || 'unknown') + '</span>' +
              '<span class="oc-tree-count">(' + esc(agentTreeCountText(user)) + ')</span>'),
          },
          {
            key: 'body',
            open: '<div class="oc-agent-user-body' + (collapsed ? ' collapsed' : '') + '" id="' + esc(bodyId) + '"' +
              ' role="group" aria-label="' + esc((login || 'unknown') + ', ' + section.label) + '">',
            close: '</div>',
            children: collapsed ? [] : (rowNodes || []),
          },
        ],
      };
    }

    // ── Applying the tree without rebuilding it ────────────────────────────
    // A patch node is a leaf { key, html } (one whole element) or a branch
    // { key, open, close, children }. Each poll the menu is described again
    // as such nodes and laid over the elements already there: an element
    // whose markup did not change is left alone, so a row keeps its hover,
    // its focus and its place, and the menu's scroll position is never
    // reset. Only what changed is replaced, added or removed.
    function agentTreeNodeHTML(node) {
      if (!node) return '';
      return Array.isArray(node.children)
        ? node.open + node.children.map(agentTreeNodeHTML).join('') + node.close
        : String(node.html || '');
    }

    function _agentTreeElement(html) {
      const tpl = document.createElement('template');
      tpl.innerHTML = html;
      return tpl.content.firstElementChild;
    }

    function _agentTreePatch(parent, nodes, path, stats) {
      const have = {};
      Array.prototype.slice.call(parent.children).forEach(function(el) {
        // Anything the tree did not put there (or a duplicate) goes.
        if (typeof el._ocKey === 'string' && !have[el._ocKey]) have[el._ocKey] = el;
        else parent.removeChild(el);
      });
      let cursor = parent.firstElementChild;
      (nodes || []).forEach(function(node) {
        if (!node) return;
        const branch = Array.isArray(node.children);
        const src = branch ? node.open + node.close : String(node.html || '');
        const at = path ? path + '/' + node.key : String(node.key);
        let el = have[node.key];
        delete have[node.key];
        if (!el) {
          el = _agentTreeElement(src);
          if (!el) return;
          stats.created++;
          stats.touched.push(at);
        } else if (el._ocSrc !== src) {
          const next = _agentTreeElement(src);
          if (!next) return;
          // A branch whose own tag changed keeps its children: they are
          // patched below, not rebuilt.
          if (branch && el._ocBranch) { while (el.firstChild) next.appendChild(el.firstChild); }
          else stats.touched.push(at);
          if (el === cursor) cursor = next;
          parent.replaceChild(next, el);
          el = next;
          stats.replaced++;
        } else {
          stats.kept++;
        }
        el._ocKey = String(node.key);
        el._ocSrc = src;
        el._ocBranch = branch;
        if (el !== cursor) parent.insertBefore(el, cursor || null);
        else cursor = cursor.nextElementSibling;
        if (branch) _agentTreePatch(el, node.children, at, stats);
      });
      Object.keys(have).forEach(function(key) {
        parent.removeChild(have[key]);
        stats.removed++;
      });
    }

    // The heading that has the keyboard focus, named by the attribute that
    // survives a replaced element.
    function _agentTreeFocusKey(tree) {
      const active = typeof document !== 'undefined' ? document.activeElement : null;
      if (!active || typeof active.getAttribute !== 'function' || typeof tree.contains !== 'function' || !tree.contains(active)) return null;
      for (const attr of AGENT_TREE_FOCUS_ATTRS) {
        const value = active.getAttribute(attr);
        if (value) return { attr: attr, value: value };
      }
      return null;
    }

    function _agentTreeRestoreFocus(tree, focusKey) {
      const active = document.activeElement;
      if (active && active !== document.body && tree.contains(active)) return;
      const candidates = tree.querySelectorAll('[' + focusKey.attr + ']');
      for (const el of candidates) {
        if (el.getAttribute(focusKey.attr) !== focusKey.value) continue;
        // preventScroll: giving the focus back must never move the page.
        try { el.focus({ preventScroll: true }); } catch (_) { el.focus({ preventScroll: true }); }
        return;
      }
    }

    // Lays nodes over the tree's current elements. Returns what it did:
    // touched lists the patch paths of leaves that were built or rebuilt.
    // Without a DOM to patch (no template element) the markup is written
    // whole, which is also what a first paint amounts to.
    function agentTreeApply(tree, nodes) {
      const stats = { whole: false, created: 0, replaced: 0, kept: 0, removed: 0, touched: [] };
      if (typeof document === 'undefined' || typeof document.createElement !== 'function' || typeof tree.insertBefore !== 'function') {
        tree.innerHTML = (nodes || []).map(agentTreeNodeHTML).join('');
        stats.whole = true;
        return stats;
      }
      const focusKey = _agentTreeFocusKey(tree);
      _agentTreePatch(tree, nodes, '', stats);
      if (focusKey) _agentTreeRestoreFocus(tree, focusKey);
      return stats;
    }

    // Fold or open one heading of the tree and remember the choice. The new
    // state is the opposite of what the heading shows, whatever its default
    // was, so the saved value is always explicit.
    function ocToggleAgentTreeNode(el) {
      if (!el) return;
      const key = String((el.dataset && el.dataset.agentTreeNode) || '');
      if (!key) return;
      agentTreeFoldSave(key, el.getAttribute('aria-expanded') === 'true');
      if (typeof ocUpdateSidebarAgents === 'function') ocUpdateSidebarAgents();
    }

    // The heading one level up: a person for a role row, a section for a
    // person.
    function _agentTreeParentHeader(el) {
      if (!el || typeof el.closest !== 'function') return null;
      if (el.matches('.oc-clanker-group-header')) {
        const user = el.closest('.oc-agent-user');
        return user ? user.querySelector('.oc-agent-user-header') : null;
      }
      if (el.matches('.oc-agent-user-header')) {
        const section = el.closest('.oc-agent-section');
        return section ? section.querySelector('.oc-agent-section-header') : null;
      }
      return null;
    }

    // Arrow keys on a heading: up and down move between the visible
    // headings, right opens (or steps in), left folds (or steps out), Home
    // and End go to the first and last. Enter and Space already toggle,
    // because every heading is a button.
    function agentTreeKeydown(tree, e) {
      const target = e && e.target;
      if (!target || typeof target.matches !== 'function' || !target.matches(AGENT_TREE_HEADER_SELECTOR)) return;
      if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
      const headers = Array.prototype.filter.call(tree.querySelectorAll(AGENT_TREE_HEADER_SELECTOR), function(el) {
        return el.offsetParent !== null;
      });
      const at = headers.indexOf(target);
      const open = target.getAttribute('aria-expanded') === 'true';
      let to = null;
      if (e.key === 'ArrowDown') to = headers[at + 1] || null;
      else if (e.key === 'ArrowUp') to = at > 0 ? headers[at - 1] : null;
      else if (e.key === 'Home') to = headers[0] || null;
      else if (e.key === 'End') to = headers[headers.length - 1] || null;
      else if (e.key === 'ArrowRight') { if (open) to = headers[at + 1] || null; else target.click(); }
      else if (e.key === 'ArrowLeft') { if (open) target.click(); else to = _agentTreeParentHeader(target); }
      else return;
      e.preventDefault();
      e.stopPropagation();
      if (to && to !== target) to.focus({ preventScroll: true });
    }

    // Bound once per tree element: the listeners sit on the tree, not on
    // rows, so rows can come and go without leaving handlers behind.
    function agentTreeBindKeys(tree) {
      if (!tree || tree._ocTreeKeysBound || typeof tree.addEventListener !== 'function') return;
      tree._ocTreeKeysBound = true;
      tree.addEventListener('keydown', function(e) { agentTreeKeydown(tree, e); });
      // A drag moves hive rows by hand. If the saved layout then turns out
      // unchanged the markup is unchanged too, so mark the rows for a
      // rebuild; the next render puts them back where the layout says.
      const rebuildHiveRows = function() {
        const rows = tree.querySelector('.oc-agent-hive-rows');
        if (rows) rows._ocSrc = null;
      };
      tree.addEventListener('drop', rebuildHiveRows);
      tree.addEventListener('dragend', rebuildHiveRows);
    }
    // agent tree helpers end

    function ocUpdateSidebarAgents() {
      const tree = document.getElementById('oc-agent-tree');
      if (!tree) return;
      const agents = _sidebarAgents();
      // "All agents (n)": the live count beside the collapsible agent list.
      // A doctor is listed in its own section below, so it is not repeated
      // among the Clanker-run agent rows.
      const doctorKeys = new Set(_sidebarDoctors().map(function(d) { return String((d && d.role) || '') + ':' + String((d && d.login) || ''); }));
      const clankerAgents = _sidebarClankerAgents()
        .filter(function(a) { return !doctorKeys.has(String((a && a.role) || '') + ':' + String((a && a.login) || '')); });
      // Task-driven sessions declared no role, so they are never doctors. Each
      // is drawn with the role row, with CLANKER_TASK_ROLE where the role goes.
      const taskAgents = agentTreeTaskRows(_sidebarClankerTaskAgents());
      const count = document.getElementById('oc-agent-tree-count');
      if (count) {
        count.textContent = '(' + (agents.length + clankerAgents.length + taskAgents.length) + ')';
        count.title = agentTreeTotalTip(agents.length, clankerAgents.length, taskAgents.length, (window._lastStatus || {}).contributorPool);
      }
      const agentMap = {};
      agents.forEach(a => { agentMap[a.name] = a; });
      const groups = _sidebarBuildGroups(agents);

      let html = '';
      for (const g of groups) {
        const validAgents = (g.agents || []).filter(n => agentMap[n]);
        if (g.name) {
          const esc = escapeHtml(g.name);
          html += `<div class="oc-sidebar-group" data-group-name="${esc}">`;
          html += `<div class="oc-sidebar-group-header" draggable="true" data-action="ocToggleSidebarGroup">`;
          html += `<span class="oc-group-arrow">▼</span> ${esc}`;
          html += `<span class="oc-group-actions" data-action="gh3">`;
          html += `<button class="hv-btn btn-secondary" data-action="ocRenameSidebarGroup" data-group="${esc}" title="Rename">✏</button>`;
          html += `<button class="hv-btn btn-danger" data-action="ocRemoveSidebarGroup" data-group="${esc}" title="Remove group">✕</button>`;
          html += `</span></div>`;
          html += `<div class="oc-sidebar-group-children">`;
          html += validAgents.map(n => _sidebarRenderAgent(agentMap[n])).join('');
          html += `</div></div>`;
        } else {
          html += `<div class="oc-sidebar-group" data-group-name="">`;
          html += validAgents.map(n => _sidebarRenderAgent(agentMap[n])).join('');
          html += `</div>`;
        }
      }

      // Clanker-run agents are their own rows, keyed by person and role, never
      // a relabel of the hive's in-process agent of that role. One row per
      // person+role: several instances of the same role collapse into a single
      // line with a "×N" suffix. The row is a disclosure (a real <button>, so
      // Enter/Space work): expanding it lists each instance and, under it, the
      // items that instance holds right now. Collapsed by default.
      // Doctors get their own section below, so a live doctor row is not
      // repeated here.
      const clankerCollapsed = safeJsonParse(localStorage.getItem('hive-sidebar-collapsed') || '{}', {});
      // Before rows were grouped per person+role, an external row was keyed
      // per instance (clanker:role:login:instance). Carry an expanded choice
      // saved under such a legacy key over to its group key, unless the group
      // key already holds a choice of its own, so an upgrade does not
      // silently collapse a row the operator had opened.
      Object.keys(clankerCollapsed).forEach(function(k) {
        const m = /^clanker:([^:]*):([^:]*):.+$/.exec(k);
        if (!m || clankerCollapsed[k] !== false) return;
        const groupKey = _clankerPersistKey(m[1], m[2]);
        if (!Object.prototype.hasOwnProperty.call(clankerCollapsed, groupKey)) clankerCollapsed[groupKey] = false;
      });
      const roleCadences = _sidebarRoleCadences();
      // The section's own freshness: "updated Ns ago", or, when no news has
      // come for too long, how long ago it last did. Old rows are never shown
      // as if they were live, and never drawn as if the workers had stopped.
      const rosterFresh = typeof clankerRosterFreshness === 'function'
        ? clankerRosterFreshness(_clankerRoster, Date.now(), CLANKER_ROSTER_STALE_AFTER_MS)
        : null;
      if (rosterFresh) _clankerRoster.shownStale = rosterFresh.stale;
      let freshnessHtml = '';
      if (rosterFresh && rosterFresh.show && (clankerAgents.length || taskAgents.length || rosterFresh.stale)) {
        freshnessHtml = '<div class="oc-clanker-freshness' + (rosterFresh.stale ? ' oc-clanker-freshness-stale' : '') + '" id="oc-clanker-freshness" role="status"' +
          ' title="' + esc(rosterFresh.stale
            ? 'The rows below are the last ones the hive sent' + (_clankerRoster.failure ? ' (' + _clankerRoster.failure + ')' : '') + '. The page has had no newer news from the hive; this says nothing about the workers.'
            : 'Read from the hive\'s live connections, presence heartbeats and claim ledger.') + '">' +
          esc(rosterFresh.text) + '</div>';
      }
      // A task-driven row is open by default: its person heading is already
      // the fold, and the row under it is the only one that person has. A
      // saved choice still wins.
      agentTreeUsers(taskAgents, '').forEach(function(u) {
        const key = clankerTaskPersistKey(u.login);
        if (!Object.prototype.hasOwnProperty.call(clankerCollapsed, key)) clankerCollapsed[key] = false;
      });
      const clankerGroupHTML = function(group) {
            const first = group[0] || {};
            const login = String((first && first.login) || '');
            const role = String((first && first.role) || '');
            // A task-driven group: sessions that declared no role. It is the
            // same row; only the sentences that speak of a role claim, a
            // grant or a role cadence do not apply to it.
            const isTask = !!(first && first.taskDriven);
            // The count is the number of live instances in the group, relay
            // sockets and presence heartbeats together.
            const n = group.length;
            // The contributor id is a relay identity (c-<hex>) with no avatar
            // of its own; the face is drawn from the login, and the id rides
            // the hover so the operator can tie the row to its relay. A group
            // has many ids, so it carries none of its own: the hover lists
            // them instead.
            const cid = n === 1 ? String((first && first.contributorId) || '') : '';
            // A group may mix transports: relay sockets and presence
            // heartbeats of the same person+role are one row. The row badge
            // says "external" only when EVERY instance arrived through the
            // heartbeat channel; a mixed group keeps the ClankeR badge and
            // each child instance carries its own transport marker.
            const externalCount = group.filter(function(m) { return m && m.transport === 'external'; }).length;
            const external = externalCount === n;
            // LIVE BUT NOT AUTHORIZED: the hub would refuse this person's
            // role claim today (revoked grant, missing allow-list entry,
            // trust floor). Distinct from "no runner registered", which
            // means nothing is connected at all. The server stamps each row
            // with its refusal reason; the pill's hover and the group's own
            // hover carry it verbatim so the owner can see WHICH gate is
            // missing without a second round trip.
            const unauthorizedCount = group.filter(function(m) { return m && m.notAuthorized; }).length;
            const unauthorizedReasons = [];
            group.forEach(function(m) {
              if (!m || !m.notAuthorized) return;
              const reason = String(m.authorizationReason || 'the hub will not admit this runner for this role');
              if (unauthorizedReasons.indexOf(reason) === -1) unauthorizedReasons.push(reason);
            });
            const instance = n === 1 ? String((first && first.instance) || '') : '';
            // Drain mode holds a producer role, so it holds every instance
            // of the group; the first marked one carries the deadline.
            const drainHeld = group.filter(agentDrainPaused)[0] || null;
            // The governor's cadence for the role (hivecommons/hive#26195).
            // Drain mode's answer wins, so a drained row shows only that.
            const roleCadence = drainHeld || isTask ? null : roleCadenceFor(roleCadences, role);
            const itemsText = _clankerItemsText(group);
            // The shared actor card when it is on the page; the row's own
            // sentence otherwise. A run is admitted unless the server said not;
            // for a group, any ordinary relay claim makes the caveat apply.
            // Only relay members count: a presence heartbeat always arrives
            // with admitted:false (the field has no omitempty and the presence
            // builder never sets it), and it is display only, not a relay role
            // claim, so it must not flip a mixed group's admitted status.
            const unadmitted = group.filter(function(m) { return m && m.transport !== 'external' && m.admitted === false; }).length;
            const admitted = isTask || unadmitted === 0;
            const cardActor = !isTask && typeof actorCardForLogin === 'function' && typeof actorCardText === 'function'
              ? actorCardForLogin(login, Object.assign({ kind: 'clanker', role, admitted }, cid ? { id: cid } : {}))
              : null;
            const cardText = cardActor ? actorCardText(cardActor) : '';
            const relayCount = n - externalCount;
            const caveat = admitted
              ? ''
              : (relayCount > 1 && unadmitted < relayCount
                ? '\n' + unadmitted + ' of ' + relayCount + ' relay runs are ordinary role claims, not a granted agent'
                : '\nan ordinary relay role claim, not a granted agent');
            let tip = cardText
              ? cardText + caveat
              : n === 1 && ((first && first.items) || []).some(function(it) { return it && it.source === 'turn'; })
                ? role + ' is running a scheduled turn for ' + login
              : (external
                ? role + ' is running as ' + (n === 1 ? 'an external worker' : 'external workers') + ' for ' + login +
                  (instance ? ' (instance ' + instance + ')' : '') +
                  ' - presence heartbeat only, display only'
                : role + ' is running in ' + login + "'s ClankeR" + (cid ? ' (' + cid + ')' : '') +
                  (admitted ? '' : ' - an ordinary relay role claim, not a granted agent'));
            if (isTask) {
              tip = login + "'s ClankeR, connected without a role: it takes whatever task the hive offers" + (cid ? ' (' + cid + ')' : '');
            }
            if (!external && externalCount > 0) {
              tip += '\n' + externalCount + ' of ' + n + ' instances are presence heartbeats, display only';
            }
            if (itemsText) tip += '\n' + itemsText;
            if (drainHeld) tip += '\n' + drainPauseLabel(drainHeld) + ' - the hive hands this role no new work until Drain mode ends';
            if (roleCadence) tip += '\n' + roleCadenceTip(roleCadence);
            if (unauthorizedCount > 0) {
              tip += '\n' + (unauthorizedCount === n ? 'not authorized' : unauthorizedCount + ' of ' + n + ' instances are not authorized') +
                ' - the hub would refuse this role claim today:' +
                unauthorizedReasons.map(function(reason) { return '\n  ' + reason; }).join('');
            }
            if (n > 1) {
              // Oldest first: the payload arrives in server order, so the
              // connection time (not the array position) orders the ids. An
              // external instance has no contributor id; its worker name is
              // its id.
              const ids = group.slice().sort(function(x, y) { return _clankerSinceMs(x) - _clankerSinceMs(y); })
                .map(function(m) { return String((m && m.contributorId) || (m && m.instance) || '') || '(relay id unavailable)'; });
              tip += '\n' + n + ' instances, oldest first: ' + ids.join(', ');
            }
            tip += '\nExpand to see each instance and the items it is working on now.';
            // The face is drawn from the login through the shared avatar
            // helpers, so it is escaped, sized and error-handled like every
            // other avatar on the dashboard. No login -> the robot glyph.
            const face = login && typeof avatarImg === 'function' && typeof ghAvatarURL === 'function'
              ? avatarImg(ghAvatarURL(login, OC_NAV_AVATAR_PX * 2), OC_NAV_AVATAR_PX, 'margin-right:var(--sp-1);flex:0 0 auto')
              : '<span class="oc-nav-emoji" aria-hidden="true">🤖</span>';
            const badge = external
              ? '<span class="oc-runner-badge" role="img" aria-label="External worker (presence heartbeat)">external</span>'
              : '<span class="oc-runner-badge" role="img" aria-label="Runs in a ClankeR">ClankeR</span>';
            const unauthTitle = unauthorizedReasons.length
              ? unauthorizedReasons.join('\n')
              : 'the hub will not admit this runner for this role';
            const unauthPill = unauthorizedCount > 0
              ? '<span class="oc-clanker-unauthorized" role="img" aria-label="Live but not authorized: the hub will refuse this role claim" title="' + esc(unauthTitle) + '">🔒 ' +
                (unauthorizedCount === n ? 'not authorized' : esc(String(unauthorizedCount)) + ' not authorized') + '</span>'
              : '';
            // Owner actions for a not-authorized row. They sit OUTSIDE the
            // disclosure button (buttons cannot nest) as a sibling bar the
            // owner can reach without expanding; a non-owner sees the state
            // and no actions. Both buttons end in a hub refresh, never an
            // optimistic flip of the row.
            const authRow = unauthorizedCount > 0 && window._hiveRole === 'owner'
              ? '<div class="oc-clanker-auth-row">' +
                '<span class="oc-clanker-auth-reason" title="' + esc(unauthTitle) + '">' + esc(unauthTitle) + '</span>' +
                '<span class="oc-clanker-auth-actions">' +
                '<button type="button" class="hv-btn btn-secondary" data-ux-tier="advanced" data-action="ocClankerAuthorize" data-clanker-agent="' + esc(role + ':' + login) + '" data-stop="1" data-prevent="1" title="Write the missing grant so ' + esc(login) + ' may run ' + esc(role) + '">Authorize</button>' +
                '<button type="button" class="hv-btn btn-danger" data-ux-tier="advanced" data-action="ocClankerBlock" data-clanker-agent="' + esc(role + ':' + login) + '" data-stop="1" data-prevent="1" title="Revoke ' + esc(login) + '\'s grant and refuse the runner">Block</button>' +
                '</span></div>'
              : '';
            // One DOM/persistence key per person+role: a group is the group,
            // whatever mix of transports its instances arrived by.
            // A task-driven row has keys of its own (clankerTaskPersistKey).
            const domKey = isTask ? clankerTaskDomKey(login) : _clankerDomKey(role, login);
            const persistKey = isTask ? clankerTaskPersistKey(login) : _clankerPersistKey(role, login);
            // Absent means collapsed: an expanded row is an explicit choice.
            const isCollapsed = clankerCollapsed[persistKey] !== false;
            const instances = group.slice().sort(function(x, y) { return _clankerSinceMs(x) - _clankerSinceMs(y); })
              .map(_clankerInstanceHTML).join('') + (isTask ? '' : roleLastTurnItemsHTML(roleCadenceFor(roleCadences, role)));
            return '<div class="oc-clanker-group"' + (unauthorizedCount > 0 ? ' data-clanker-unauthorized="' + esc(role + ':' + login) + '"' : '') + '>' +
              '<button type="button" class="oc-nav-item oc-clanker-agent oc-clanker-group-header' + (isCollapsed ? ' collapsed' : '') + (drainHeld ? ' drain-paused' : '') + (roleCadenceMarkerHTML(roleCadence) ? ' has-role-cadence' : '') + '"' +
              (isTask ? ' ' + CLANKER_TASK_DATA_ATTR + '="' + esc(login) + '"' : ' data-clanker-agent="' + esc(role + ':' + login) + '"') +
              ' data-clanker-transport="' + esc(external ? 'external' : 'relay') + '"' +
              (external && instance ? ' data-clanker-instance="' + esc(instance) + '"' : '') +
              ' data-clanker-group="' + esc(persistKey) + '"' +
              // The rows are the tree's content: shown at every view level,
              // like the headings above them. Owner actions stay advanced.
              ' data-ux-tier="' + AGENT_TREE_HEADING_TIER + '"' +
              ' data-action="ocToggleClankerInstances"' +
              ' aria-expanded="' + (isCollapsed ? 'false' : 'true') + '"' +
              ' aria-controls="' + esc(domKey) + '"' +
              (cid ? ' data-clanker-contributor="' + esc(cid) + '"' : '') +
              (n > 1 ? ' data-clanker-count="' + esc(String(n)) + '"' : '') +
              ' title="' + esc(tip) + '">' +
              '<span class="oc-clanker-arrow" aria-hidden="true">▼</span>' +
              face +
              '<span class="oc-nav-text">' + esc(role) + ' <span class="oc-clanker-owner">@' + esc(login) + '</span></span>' +
              // The 24-hour scale sparkline (hivecommons/hive#28700): a fixed
              // slot on the row's line, before the ×N count, painted in place
              // by ocPaintClankerSparklines() so a history refresh never
              // rebuilds the row. A task-driven group's series is keyed by
              // the empty role the server sees, not the row's 'task' label.
              '<span class="oc-clanker-spark" data-spark-role="' + esc(isTask ? '' : role) + '" data-spark-login="' + esc(login) + '"></span>' +
              (n > 1 ? '<span class="oc-clanker-count">×' + esc(String(n)) + '</span>' : '') +
              (isTask ? '' : _clankerGroupStateHTML(group, clankerRosterNowMs(_clankerRoster, Date.now()))) +
              drainPauseMarkerHTML(drainHeld) +
              roleCadenceMarkerHTML(roleCadence) +
              (isTask ? '' : roleLastTurnHTML(roleCadenceFor(roleCadences, role))) +
              badge + unauthPill + '</button>' +
              authRow +
              '<div class="oc-clanker-instances' + (isCollapsed ? ' collapsed' : '') + '" id="' + esc(domKey) + '"' +
              ' role="group" aria-label="' + esc(role + ' instances for ' + login) + '">' + instances + '</div>' +
              '</div>';
      };

      // Granted Clanker roles nobody is running: the invariant the operator
      // asked for is that nothing a Clanker may run is silently invisible.
      // These rows are WARNINGS, not agents: they carry no login, no count,
      // and never add to "All agents (n)".
      const unregistered = _sidebarUnregisteredClankerRoles();
      let unregisteredHtml = '';
      if (unregistered.length) {
        unregisteredHtml = '<div class="oc-clanker-agent-list oc-clanker-unregistered" role="group" aria-label="Granted Clanker roles with no registered runner">' +
          unregistered.map(function(u) {
            const role = String((u && u.role) || '');
            const logins = Array.isArray(u && u.grantedLogins) ? u.grantedLogins : [];
            const reason = String((u && u.reason) || 'no live relay and no presence heartbeat');
            // A role run as scheduled one-shot turns holds no connection and
            // sends no heartbeat, so it lands here. When the hive has heard
            // from it (a turn, or a recent ask) the row says so and carries
            // the governor's cadence instead of reading as nobody running it
            // (hivecommons/hive#26195).
            const roleCadence = roleCadenceFor(roleCadences, role);
            const scheduled = !!(roleCadence && (roleCadence.last_turn || roleCadence.last_asked_at));
            const tip = role + ': ' + (scheduled ? 'runs as scheduled one-shot turns; no relay or heartbeat is connected between turns' : reason) +
              (logins.length ? '\nGranted to: ' + logins.join(', ') : '') +
              (roleCadence ? '\n' + roleCadenceTip(roleCadence) : '');
            return '<div class="oc-nav-item oc-clanker-agent ' + (scheduled ? 'oc-clanker-scheduled' : 'oc-clanker-missing') + (roleCadenceMarkerHTML(roleCadence) || roleLastTurnHTML(roleCadence) ? ' has-role-cadence' : '') + '" data-clanker-unregistered="' + esc(role) + '"' +
              (scheduled ? ' data-clanker-scheduled="1"' : '') +
              ' title="' + esc(tip) + '">' +
              '<span class="oc-nav-emoji" aria-hidden="true">' + (scheduled ? '🗓️' : '⚠️') + '</span>' +
              '<span class="oc-nav-text">' + esc(role) + ' <span class="oc-clanker-owner">' + (scheduled ? 'scheduled turns' : 'no runner registered') + '</span></span>' +
              roleCadenceMarkerHTML(roleCadence) + roleLastTurnHTML(roleCadence) + '</div>';
          }).join('') + '</div>';
      }
      // The tree: three folding sections, a heading per person under the two
      // ClankeR sections, and the rows above under each heading
      // (hivecommons/hive#27652). The model decides counts, order and what is
      // folded; a folded person contributes no row markup at all.
      const treeSaved = agentTreeFoldsRead();
      const filter = typeof agentQueueEffectActiveFilter === 'function' ? agentQueueEffectActiveFilter() : '';
      const model = agentTreeModel({
        agents: agents, roleRows: clankerAgents, taskRows: taskAgents, saved: treeSaved,
        ownerLogin: window._hiveRole === 'owner' ? String(window._hiveUser || '') : '',
        matches: filter ? function(a) { return agentQueueEffectMatches(a, filter); } : null,
      });
      const pool = (window._lastStatus || {}).contributorPool;
      const nodes = [];
      model.sections.forEach(function(section) {
        if (section.id === AGENT_TREE_SECTION_HIVE) {
          nodes.push(agentTreeSectionNode(section, [{ key: 'rows', html: '<div class="oc-agent-hive-rows">' + html + '</div>' }], agentTreeSectionTip(section, pool), true));
          if (freshnessHtml) nodes.push({ key: 'freshness', html: freshnessHtml });
          return;
        }
        const users = section.users.map(function(user) {
          const rowNodes = user.collapsed ? [] : _clankerRowGroups(user.rows).map(function(group) {
            const first = group[0] || {};
            return { key: 'g:' + _clankerGroupKey(first), html: clankerGroupHTML(group) };
          });
          return agentTreeUserNode(section, user, rowNodes);
        });
        const body = [];
        if (users.length) {
          body.push({
            key: 'list',
            open: '<div class="oc-clanker-agent-list" role="group" aria-label="' +
              esc(section.id === AGENT_TREE_SECTION_TASK ? 'ClankeR sessions that take tasks' : 'Hive agents a ClankeR runs') + '">',
            close: '</div>',
            children: users,
          });
        }
        if (section.id === AGENT_TREE_SECTION_ROLE && unregisteredHtml) body.push({ key: 'unregistered', html: unregisteredHtml });
        nodes.push(agentTreeSectionNode(section, body, agentTreeSectionTip(section, pool), false));
      });
      const applied = agentTreeApply(tree, nodes);
      // Queue-effect chips (Producers / Drainers / Checkers / Paused) filter
      // the rows in place; hidden rows keep their DOM for drag ordering.
      agentQueueEffectRenderChips(agents, clankerAgents);
      agentQueueEffectApplyFilter(tree, agentMap);
      const collapsed = safeJsonParse(localStorage.getItem('hive-sidebar-collapsed') || '{}', {});
      tree.querySelectorAll('.oc-sidebar-group[data-group-name]').forEach(g => {
        const name = g.dataset.groupName;
        if (name && collapsed[name]) {
          const header = g.querySelector('.oc-sidebar-group-header');
          const children = g.querySelector('.oc-sidebar-group-children');
          if (header) header.classList.add('collapsed');
          if (children) children.classList.add('collapsed');
        }
      });
      // Drag handlers belong to the hive rows' own elements: attach them only
      // when those rows were (re)built, never again to elements that stayed.
      if (applied.whole || applied.touched.indexOf(AGENT_TREE_HIVE_ROWS_PATH) !== -1) _sidebarAttachDragHandlers();
      agentTreeBindKeys(tree);
      // Refresh Drain mode state (throttled) so an automatic expiry release is
      // reflected here without its own poller. When the rows' own drain marks
      // appear or disappear (engaged elsewhere, released, or the timer ran
      // out) the control is re-read at once, so the checkbox and the reason
      // follow the rows without a reload (hivecommons/hive#26131). It is
      // forced once per change, never per render.
      const rowsDrained = agents.some(agentDrainPaused) || clankerAgents.some(agentDrainPaused);
      const drainRowsChanged = rowsDrained !== _drainRowsDrained;
      _drainRowsDrained = rowsDrained;
      ocRefreshDrainState(drainRowsChanged);
      // Rows the patcher rebuilt (a count moved, a row came or went) arrive
      // with unpainted sparklines; the version check makes this a no-op for
      // every row that stayed.
      ocPaintClankerSparklines();
      ocUpdateSidebarDoctors();
      if (typeof navGroupsRefresh === 'function') navGroupsRefresh();
    }

    // ── Hive Doctors (hivecommons/hive#24939) ──────────────────────────────
    // A doctor is a PERSON running a Clanker as the hive-doctor role, so the
    // row's text is their login, not a synthetic agent name. The section
    // reuses the All agents collapsible mechanics and persists its own state
    // under a separate key. Opening a row (click or keyboard on the real
    // button, or hover) shows the same self-report identity rows the hive
    // files; they are fetched once, lazily, and never block the sidebar.
    let _doctorIdentityRows = null;
    // Detail panels the reader PINNED open by click. The agent-status frame
    // re-renders this list every few seconds, so an open panel has to be
    // restored or it would slam shut while being read.
    const _doctorOpen = new Set();

    function _doctorKey(login) {
      return String(login || '').replace(/[^A-Za-z0-9_-]/g, '_');
    }

    function _doctorDetailHtml(rows) {
      if (!rows || !rows.length) return '<div class="oc-doctor-empty">identity unavailable</div>';
      return '<dl class="oc-doctor-identity">' + rows.map(function(r) {
        return '<dt>' + esc(String((r && r.label) || '')) + '</dt><dd>' + esc(String((r && r.value) || '')) + '</dd>';
      }).join('') + '</dl>';
    }

    async function _doctorIdentityRowsOnce() {
      if (_doctorIdentityRows) return _doctorIdentityRows;
      _doctorIdentityRows = fetch('/api/doctors/identity', { headers: { 'Accept': 'application/json' } })
        .then(function(r) { return r.ok ? r.json() : { rows: [] }; })
        .then(function(d) { return (d && d.rows) || []; })
        .catch(function() { return []; });
      return _doctorIdentityRows;
    }

    async function ocShowDoctorDetail(login, pin) {
      if (pin) _doctorOpen.add(login);
      const el = document.getElementById('oc-doctor-detail-' + _doctorKey(login));
      if (!el) return;
      el.hidden = false;
      const btn = el.previousElementSibling;
      if (btn && btn.getAttribute) btn.setAttribute('aria-expanded', 'true');
      if (el.dataset.loaded === '1') return;
      el.textContent = 'Loading…';
      const rows = await _doctorIdentityRowsOnce();
      el.innerHTML = _doctorDetailHtml(rows);
      el.dataset.loaded = '1';
    }

    function ocToggleDoctorDetail(login) {
      const el = document.getElementById('oc-doctor-detail-' + _doctorKey(login));
      if (!el) return;
      if (el.hidden) { ocShowDoctorDetail(login, true); return; }
      _doctorOpen.delete(login);
      el.hidden = true;
      const btn = el.previousElementSibling;
      if (btn && btn.getAttribute) btn.setAttribute('aria-expanded', 'false');
    }

    function ocToggleDoctorTree(el) {
      el.classList.toggle('collapsed');
      const children = el.nextElementSibling;
      if (children) children.classList.toggle('collapsed');
      try { localStorage.setItem('hive-doctor-tree-collapsed', el.classList.contains('collapsed') ? '1' : '0'); } catch (_) {}
    }

    function ocUpdateSidebarDoctors() {
      const tree = document.getElementById('oc-doctor-tree');
      if (!tree) return;
      const doctors = _sidebarDoctors();
      const count = document.getElementById('oc-doctor-tree-count');
      if (count) count.textContent = '(' + doctors.length + ')';
      const toggle = document.getElementById('oc-doctor-tree-toggle');
      if (toggle) toggle.classList.toggle('oc-doctor-idle', doctors.length === 0);
      if (!doctors.length) {
        // Empty is empty: the header and its (0) count say so. No placeholder
        // row, so a live update that empties the list cannot flash a sentence
        // back in either.
        tree.innerHTML = '';
        return;
      }
      tree.innerHTML = doctors.map(function(d) {
        const login = String((d && d.login) || '');
        const role = String((d && d.role) || '');
        const key = _doctorKey(login);
        const open = _doctorOpen.has(login);
        return '<button type="button" class="oc-nav-item oc-doctor-row" data-ux-tier="advanced" data-doctor="' + esc(login) + '" data-action="ocToggleDoctorDetail" data-arg0="' + esc(login) + '" aria-expanded="' + (open ? 'true' : 'false') + '" aria-controls="oc-doctor-detail-' + key + '" title="' + esc(login + ' — hive doctor' + (role ? ' (' + role + ')' : '') + ' running in a ClankeR. Open for this hive\'s self-report identity.') + '">' +
          '<span class="oc-nav-emoji" aria-hidden="true">🩺</span><span class="oc-nav-text">' + esc(login) + '</span>' +
          '<span class="oc-runner-badge" role="img" aria-label="Runs in a ClankeR">ClankeR</span></button>' +
          '<div class="oc-doctor-detail" id="oc-doctor-detail-' + key + '"' + (open ? '' : ' hidden') + '></div>';
      }).join('');
      tree.querySelectorAll('.oc-doctor-row').forEach(function(btn) {
        // Hover reveals without pinning; click (or Enter/Space on the button)
        // pins it open across re-renders.
        btn.addEventListener('mouseenter', function() { ocShowDoctorDetail(btn.dataset.doctor, false); });
      });
      _doctorOpen.forEach(function(login) {
        if (doctors.some(function(d) { return String((d && d.login) || '') === login; })) ocShowDoctorDetail(login, false);
        else _doctorOpen.delete(login);
      });
    }

    (function() {
      try {
        if (localStorage.getItem('hive-doctor-tree-collapsed') === '1') {
          const t = document.getElementById('oc-doctor-tree-toggle');
          if (t) { t.classList.add('collapsed'); const c = t.nextElementSibling; if (c) c.classList.add('collapsed'); }
        }
      } catch (_) {}
    })();

    // ── Drain mode (#22459) ────────────────────────────────────────────────
    let _drainStateFetchedAt = 0;
    // Whether the last roster render carried any row marked paused by drain.
    let _drainRowsDrained = false;

    // Every .oc-drain root (left menu and Settings → Agents header) is painted
    // from the server state in window._drainState, never from the click.
    function ocDrainRender() {
      const roots = document.querySelectorAll('.oc-drain');
      const st = window._drainState || {};
      const engaged = st.engaged === true;
      roots.forEach(el => {
        const toggle = el.querySelector('.oc-drain-toggle input');
        if (!toggle) return;
        toggle.checked = engaged;
        el.classList.toggle('drain-engaged', engaged);
        const until = el.querySelector('.oc-drain-until');
        if (until) {
          if (engaged) {
            until.hidden = false;
            until.textContent = st.until ? ('until ' + ocDrainFormatUntil(st.until)) : 'until off';
          } else {
            until.hidden = true;
            until.textContent = '';
          }
        }
      });
    }

    // The same control for the Settings → Agents header (no ids, so the
    // sidebar copy keeps its own).
    function drainControlHtml() {
      const st = window._drainState || {};
      const on = st.engaged === true;
      const until = on ? (st.until ? 'until ' + ocDrainFormatUntil(st.until) : 'until off') : '';
      return `<div class="oc-drain oc-drain-settings${on ? ' drain-engaged' : ''}" data-drain-settings="1">
        <label class="oc-drain-toggle" title="Drain mode pauses every producing agent in every governor mode. Resume restores their saved cadences.">
          <input type="checkbox"${on ? ' checked' : ''} data-change-action="toggleDrainMode" data-arg-types="t" data-stop="1" aria-label="Drain mode: pause every producing agent">
          <span class="oc-drain-text">Drain mode</span>
          <span class="oc-drain-until"${on ? '' : ' hidden'}>${esc(until)}</span>
        </label>
        <div class="oc-drain-controls">
          <select title="How long producers stay paused" aria-label="Drain duration"><option value="7200">2h</option><option value="28800">8h</option><option value="0">until off</option></select>
          <input type="text" placeholder="reason (optional)" aria-label="Drain reason" maxlength="200" />
        </div>
      </div>`;
    }

    function ocDrainFormatUntil(iso) {
      const d = new Date(iso);
      if (isNaN(d.getTime())) return iso;
      return formatDashboardDateTime(d, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }, iso);
    }

    async function ocRefreshDrainState(force) {
      const now = Date.now();
      if (!force && now - _drainStateFetchedAt < 60000) return;
      _drainStateFetchedAt = now;
      try {
        window._drainState = await (await fetch('/api/producers/hold')).json();
      } catch (_) {
        return;
      }
      ocDrainRender();
      if (window._lastAgents) ocUpdateSidebarAgents();
    }

    async function toggleDrainMode(el) {
      const engaged = el.checked;
      const root = (el.closest && el.closest('.oc-drain')) || document;
      const durationEl = root.querySelector('select');
      const reasonEl = root.querySelector('input[type="text"]');
      let body;
      if (engaged) {
        body = { action: 'hold' };
        const forS = parseInt((durationEl && durationEl.value) || '0', 10);
        if (forS > 0) body.for_s = forS;
        const reason = ((reasonEl && reasonEl.value) || '').trim();
        if (reason) body.reason = reason;
      } else {
        body = { action: 'release' };
      }
      el.disabled = true;
      try {
        const resp = await fetch('/api/producers/hold', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(body)
        });
        if (!resp.ok) throw new Error(await resp.text());
        window._drainState = await resp.json();
        showToast(engaged ? 'Drain mode engaged — producers paused' : 'Drain mode released — producers resumed', 'success');
        if (typeof refreshStatus === 'function') refreshStatus();
      } catch (err) {
        showToast('Drain mode failed: ' + (err && err.message ? err.message : err), 'error');
        // Re-sync the checkbox to the server's truth rather than the click.
        await ocRefreshDrainState(true);
        return;
      } finally {
        el.disabled = false;
        ocDrainRender();
        if (window._lastAgents) ocUpdateSidebarAgents();
      }
    }

    function _sidebarAgents() {
      const runtime = [...(window._lastAgents || [])];
      const runtimeNames = new Set(runtime.map(a => a.name));
      for (const configured of (window._configuredAgents || [])) {
        if (!configured.enabled && !runtimeNames.has(configured.name)) {
          runtime.push({ ...configured, enabled: false, configDisabled: true, state: 'stopped', busy: 'idle' });
        }
      }
      return runtime;
    }

    applyLayout(getLayout());
    // Paint Drain mode's persisted state on first load.
    ocRefreshDrainState(true);

    // ── Expandable sidebar rows ──────────────────────────────────────────
    // Six left-menu rows carry a disclosure button that reveals that
    // section's children: Inbox folders, upcoming meetings, customers,
    // Inception session names, projects and contributors. Each row is
    // collapsed on first render; the expanded state is deliberately not
    // persisted (unlike the agent/doctor trees). Children are read from the
    // state the section already keeps, so expanding adds no request until a
    // section has never loaded, and then only that one section's own fetch.
    var NAV_CHILD_LIMIT_DEFAULT = 8;
    var NAV_CALENDAR_UPCOMING_CAP = 5;
    // The left menu's person tile. 1.75rem is the Customers row's
    // `.customers-avatar` box, so a contributor and a customer face read as
    // the same size; the fetch is 2x for a retina dashboard. The box size
    // comes from CSS, never from an inline width, so a density change scales
    // the background and the picture together.
    var NAV_CHILD_AVATAR_PX = 28;
    var NAV_CHILD_AVATAR_FETCH_PX = 56;
    // One entry per expandable section: the load function fetches only when
    // the renderer reports no data yet (null), never on page load.
    var OC_NAV_CHILDREN = {
      'inbox-section': {
        load: function() { return fetchInbox(); },
        render: function() { return ocNavInboxFoldersRows(); },
      },
      'calendar-section': {
        load: function() { return fetchCalendar(); },
        render: function() { return ocNavCalendarRows(); },
      },
      'customers-section': {
        load: function() { return fetchCustomers(); },
        render: function() { return ocNavCustomersRows(); },
      },
      'sessions-section': {
        load: function() { return loadSessions(); },
        render: function() { return ocNavSessionsRows(); },
      },
      'repos-section': {
        load: function() { return ocNavLoadStatus(); },
        render: function() { return ocNavProjectsRows(); },
      },
      'contributors-section': {
        load: function() { return fetchContributors(); },
        render: function() { return ocNavContributorsRows(); },
      },
    };
    var _navChildrenState = {};

    function ocNavChildrenEl(section) {
      return document.getElementById('oc-nav-children-' + section);
    }

    function ocNavChildText(text) {
      return '<span class="oc-nav-child-text">' + escapeHtml(String(text == null ? '' : text)) + '</span>';
    }

    function ocNavChildEmpty(text) {
      return '<div class="oc-nav-child-empty" role="note">' + escapeHtml(text) + '</div>';
    }

    function ocNavChildErrorHtml(text) {
      return '<div class="oc-nav-child-error" role="alert">' + escapeHtml(text || 'Could not load this list.') + '</div>';
    }

    function ocNavChildRow(action, arg, inner, title) {
      return '<button type="button" class="oc-nav-child" data-ux-tier="intermediate" data-action="' + escapeHtml(action) +
        '" data-arg0="' + escapeHtml(String(arg == null ? '' : arg)) + '"' +
        (title ? ' title="' + escapeHtml(title) + '"' : '') + '>' + inner + '</button>';
    }

    function ocNavViewAllRow(section, label) {
      return '<button type="button" class="oc-nav-child oc-nav-children-viewall" data-ux-tier="intermediate" data-action="ocNavigate" data-arg0="' +
        escapeHtml(section) + '">' + ocNavChildText(label) + '</button>';
    }

    // One child's lazy load + render, isolated. The loader runs only when
    // the renderer says there is nothing in memory; a rejection or an empty
    // result after a successful load writes a compact error into THIS
    // section's body and returns false, so a sibling section is unaffected.
    async function ocNavLoadSection(spec, write, markError) {
      try {
        let rows = spec.render();
        if (rows === null) {
          await spec.load();
          rows = spec.render();
        }
        if (rows === null) {
          markError('This list is unavailable right now.');
          return false;
        }
        write(rows);
        return true;
      } catch (e) {
        markError(String((e && e.message) || e || '') || 'Could not load this list.');
        return false;
      }
    }

    function ocNavApplyDisclosure(btn, panel, expanded) {
      if (!btn || !panel) return;
      btn.setAttribute('aria-expanded', expanded ? 'true' : 'false');
      panel.classList.toggle('collapsed', !expanded);
      panel.hidden = !expanded;
      var label = btn.getAttribute('data-nav-label') || 'more';
      btn.setAttribute('aria-label', (expanded ? 'Hide ' : 'Show ') + label);
      btn.title = (expanded ? 'Hide ' : 'Show ') + label;
    }

    function ocToggleNavSection(btn) {
      if (!btn) return;
      var section = btn.getAttribute('data-arg0') || '';
      var panel = ocNavChildrenEl(section);
      if (!panel) return;
      var expanded = btn.getAttribute('aria-expanded') !== 'true';
      ocNavApplyDisclosure(btn, panel, expanded);
      if (expanded) {
        ocNavStartChildrenRefresh();
        ocNavRenderChildren(section);
      }
    }

    async function ocNavRenderChildren(section) {
      var panel = ocNavChildrenEl(section);
      var spec = OC_NAV_CHILDREN[section];
      if (!panel || !spec) return;
      var state = _navChildrenState[section] || (_navChildrenState[section] = { error: '', loading: false });
      if (state.loading) return;
      state.loading = true;
      state.error = '';
      panel.innerHTML = ocNavChildEmpty('Loading…');
      await ocNavLoadSection(spec, function(rows) {
        panel.innerHTML = rows;
        state.error = '';
      }, function(message) {
        state.error = message;
        panel.innerHTML = ocNavChildErrorHtml(message);
      });
      state.loading = false;
    }

    // An open panel is rebuilt from memory whenever the caches behind it
    // move (`_inboxCache`, `_calendarData`, `_cachedContributors`, ...), so
    // its children track the same polls the row badges do instead of going
    // stale until the next collapse/expand. Memory only: a section with
    // nothing cached yet, or one still loading, is left alone, the panel is
    // rewritten only when the markup actually changed, and a panel that
    // holds the focused element is skipped so a keyboard user tabbing
    // through the children is not dropped by a tick; the next tick after
    // focus leaves catches it up.
    function ocNavPanelHasFocus(panel) {
      var active = typeof document !== 'undefined' ? document.activeElement : null;
      return !!(active && panel && typeof panel.contains === 'function' && panel.contains(active));
    }

    function ocNavRefreshOpenChildren() {
      Object.keys(OC_NAV_CHILDREN).forEach(function(section) {
        var panel = ocNavChildrenEl(section);
        if (!panel || panel.hidden) return;
        var state = _navChildrenState[section];
        if (!state || state.loading) return;
        if (ocNavPanelHasFocus(panel)) return;
        var rows;
        try { rows = OC_NAV_CHILDREN[section].render(); } catch (e) { return; }
        if (rows === null || rows === panel.innerHTML) return;
        panel.innerHTML = rows;
        state.error = '';
      });
    }
    var OC_NAV_CHILDREN_REFRESH_MS = 15000;
    // Registered through the shared helper so the tick pauses in hidden tabs
    // and is tracked in DASHBOARD_INTERVALS like every other dashboard poll.
    // Registration is deferred to the first expand: this file is concatenated
    // ahead of history-sparklines.js, whose `const DASHBOARD_INTERVALS` is
    // still in its temporal dead zone while this file's top level evaluates,
    // and a tick is pointless until some panel is open anyway.
    var _navChildrenRefreshStarted = false;
    function ocNavStartChildrenRefresh() {
      if (_navChildrenRefreshStarted || typeof dashboardSetInterval !== 'function') return;
      _navChildrenRefreshStarted = true;
      dashboardSetInterval('oc-nav-children', ocNavRefreshOpenChildren, OC_NAV_CHILDREN_REFRESH_MS);
    }

    function ocNavLoadStatus() {
      if (window._lastStatus) return Promise.resolve();
      return fetch('/api/status', { headers: { 'Accept': 'application/json' } })
        .then(function(r) { if (!r.ok) throw new Error('HTTP ' + r.status); return r.json(); })
        .then(function(data) { window._lastStatus = data; });
    }

    // Inbox: folders from GET /api/inbox, the same source the mailboxes rail
    // uses. '' is the implicit Inbox row; custom folders follow; Archive and
    // Trash appear only when the server's system_folders list says this
    // viewer may see them.
    function ocNavInboxFoldersRows() {
      if (typeof _inboxCache === 'undefined' || !_inboxCache) return null;
      if (!Array.isArray(_inboxCache.folders)) return null;
      var counts = typeof inboxFolderCounts === 'function' ? inboxFolderCounts() : {};
      var systems = _inboxCache.system_folders;
      var visible = function(kind) {
        return Array.isArray(systems) ? systems.some(function(f) { return f && f.kind === kind; }) : true;
      };
      var mailbox = {};
      (_inboxCache.items || []).forEach(function(it) { var m = it.mailbox || ''; mailbox[m] = (mailbox[m] || 0) + 1; });
      var rows = [];
      var countText = function(c) {
        if (!c || (!c.total && !c.unread)) return '';
        return '<span class="oc-nav-child-count" aria-label="' + c.total + ' items' + (c.unread ? ', ' + c.unread + ' unread' : '') + '">' +
          (c.unread ? c.unread + '/' : '') + c.total + '</span>';
      };
      var folderRow = function(id, icon, name, count) {
        return ocNavChildRow('ocNavOpenInboxFolder', id,
          '<span class="oc-nav-child-icon" aria-hidden="true">' + icon + '</span>' + ocNavChildText(name) + count, name);
      };
      if (visible('root')) rows.push(folderRow('', '📥', 'Inbox', countText(counts[''])));
      (_inboxCache.folders || []).forEach(function(f) {
        rows.push(folderRow(f.id, '📁', f.name, countText(counts[f.id])));
      });
      var mailRow = function(view, icon, label) {
        var n = mailbox[view] || 0;
        return ocNavChildRow('ocNavOpenInboxMail', view,
          '<span class="oc-nav-child-icon" aria-hidden="true">' + icon + '</span>' + ocNavChildText(label) +
          '<span class="oc-nav-child-count" aria-label="' + n + ' items">' + n + '</span>', label);
      };
      if (visible('archive')) rows.push(mailRow('archive', '📦', 'Archive'));
      if (visible('trash')) rows.push(mailRow('trash', '🗑', 'Trash'));
      if (!rows.length) return ocNavChildEmpty('No folders are visible to you.');
      return rows.join('');
    }

    // Calendar: the server sorts upcoming by start; keep that order and cap.
    function ocNavCalendarRows() {
      if (typeof _calendarData === 'undefined' || !_calendarData) return null;
      var upcoming = Array.isArray(_calendarData.upcoming) ? _calendarData.upcoming : [];
      if (!upcoming.length) return ocNavChildEmpty('Nothing scheduled.');
      var shown = upcoming.slice(0, NAV_CALENDAR_UPCOMING_CAP);
      var rows = shown.map(function(e) {
        var when = '';
        if (typeof calendarFormatTime === 'function') when = calendarFormatTime(e.start);
        else if (e.start) when = String(e.start);
        var title = e.summary || e.title || 'Untitled meeting';
        return ocNavChildRow('ocNavigate', 'calendar-section',
          '<span class="oc-nav-child-when">' + escapeHtml(when) + '</span>' + ocNavChildText(title),
          when + ' · ' + title);
      });
      if (upcoming.length > shown.length) rows.push(ocNavViewAllRow('calendar-section', 'View all upcoming meetings'));
      return rows.join('');
    }

    // Customers: the same people list and avatar helper the Customers card
    // uses. The id is in the hover and repeated as a muted meta line; a
    // person without a confirmed GitHub login keeps the initials tile.
    function ocNavCustomersRows() {
      if (typeof _customersData === 'undefined' || !_customersData) return null;
      var people = Array.isArray(_customersData.people) ? _customersData.people.slice() : [];
      if (!people.length) return ocNavChildEmpty('No customers yet.');
      people.sort(function(a, b) {
        return String((a && a.name) || '').localeCompare(String((b && b.name) || ''));
      });
      var shown = people.slice(0, NAV_CHILD_LIMIT_DEFAULT);
      var rows = shown.map(function(p) {
        var id = String((p && p.id) || '');
        var name = String((p && p.name) || id || 'Customer');
        var login = typeof customersGithubLogin === 'function' ? customersGithubLogin(p) : '';
        var avatar = typeof customersAvatarHtml === 'function' ? customersAvatarHtml(name, login, '', id) : '';
        // What kind of customer this is, not their internal id: the same
        // confirmed tag pills the section list uses. A customer with no tag
        // gets no pill at all rather than a fabricated one; the id stays in
        // the hover for debugging.
        var pills = typeof customersTagPills === 'function' ? customersTagPills(p) : '';
        return ocNavChildRow('ocNavOpenCustomer', id,
          avatar + ocNavChildText(name) +
          (pills ? '<span class="oc-nav-child-meta oc-nav-child-pills">' + pills + '</span>' : ''),
          name + (id ? ' · ' + id : ''));
      });
      if (people.length > shown.length) rows.push(ocNavViewAllRow('customers-section', 'View all customers'));
      return rows.join('');
    }

    // Inception: session names, most recent first. The server returns them
    // oldest first, so the sidebar sorts its own copy by created_at.
    // `_sessionsData` starts as an empty record, so the "never loaded" case
    // is read from `_sessionsLoaded`; without it the first expand would show
    // the empty state and never run the fetch.
    function ocNavSessionsRows() {
      if (typeof _sessionsData === 'undefined' || !_sessionsData) return null;
      if (typeof _sessionsLoaded !== 'undefined' && !_sessionsLoaded) return null;
      var list = Array.isArray(_sessionsData.sessions) ? _sessionsData.sessions.filter(Boolean).slice() : [];
      if (!list.length) return ocNavChildEmpty('No Inception sessions yet.');
      list.sort(function(a, b) {
        var ak = String(a.created_at || '');
        var bk = String(b.created_at || '');
        if (ak !== bk) return bk.localeCompare(ak);
        return String(b.id || '').localeCompare(String(a.id || ''));
      });
      var shown = list.slice(0, NAV_CHILD_LIMIT_DEFAULT);
      var rows = shown.map(function(s) {
        var name = String(s.name || s.id || 'Session');
        return ocNavChildRow('ocNavOpenSession', String(s.id || ''), ocNavChildText(name), name);
      });
      if (list.length > shown.length) rows.push(ocNavViewAllRow('sessions-section', 'View all sessions'));
      return rows.join('');
    }

    // Projects: owner/repo from the status payload the page already polls.
    // Each entry is a FrontendRepo, whose handle is `full` (falling back to
    // `name`), the same way the repo cards build theirs.
    function ocNavProjectsRows() {
      var repos = (window._lastStatus && Array.isArray(window._lastStatus.repos)) ? window._lastStatus.repos : null;
      if (!repos) return null;
      if (!repos.length) return ocNavChildEmpty('No projects yet.');
      var shown = repos.slice(0, NAV_CHILD_LIMIT_DEFAULT);
      var rows = shown.map(function(p) {
        var full = String((p && (p.full || p.name)) || '');
        if (!full) return '';
        return ocNavChildRow('ocNavigate', 'repos-section', ocNavChildText(full), full);
      });
      if (repos.length > shown.length) rows.push(ocNavViewAllRow('repos-section', 'View all projects'));
      return rows.join('');
    }

    // ocNavAvatarHtml is the nav-sized avatar: the initials tile sits behind
    // the round image, so a failed load (hidden by the shared gh19 handler)
    // leaves the initial rather than a broken image. It deliberately does not
    // wrap the picture in a profile anchor: the whole line is a navigation
    // button, and an anchor inside a button is neither valid nor clickable.
    function ocNavAvatarHtml(login, avatarURL, name) {
      var text = String(name || login || '?').trim();
      var initial = (text.charAt(0) || '?').toUpperCase();
      var src = login && typeof ghAvatarURL === 'function' ? (avatarURL || ghAvatarURL(login, NAV_CHILD_AVATAR_FETCH_PX)) : '';
      // The picture must fill the tile exactly, like `.customers-avatar-img`:
      // sizing is left to CSS (`width/height: 100%` on a 1.75rem box), so the
      // two boxes cannot drift apart when a density rescales the spacing
      // ladder. The width/height attributes are only the pre-CSS fallback;
      // no inline width/height is written, because an inline px would beat
      // the CSS percentage and leave the background showing around the face.
      var img = src ? '<img class="oc-nav-child-avatar-img" src="' + escapeHtml(src) +
        '" alt="" width="' + NAV_CHILD_AVATAR_PX + '" height="' + NAV_CHILD_AVATAR_PX +
        '" loading="lazy" decoding="async" referrerpolicy="no-referrer" data-error-action="gh19">' : '';
      return '<span class="oc-nav-child-avatar" title="' + escapeHtml(String(login || '')) + '">' +
        '<span class="oc-nav-child-initial" aria-hidden="true">' + escapeHtml(initial) + '</span>' + img + '</span>';
    }

    // One contributor line: id, avatar and the card's own stats (working,
    // completed, tier, role where the roster carries one).
    function ocNavContributorStats(c) {
      var working = c && c.active ? (Array.isArray(c.active_tasks) ? c.active_tasks.length : 1) : 0;
      var parts = ['working ' + working, 'completed ' + (Number(c && c.total_tasks_completed) || 0)];
      if (c && c.trust_tier) parts.push(String(c.trust_tier));
      if (c && c.preferred_role) parts.push(String(c.preferred_role));
      return parts.join(' · ');
    }

    // ocNavContributorActiveLogins reduces the status payload's
    // contributorPool to the logins that count as "active right now": inside
    // the presence window (online_logins) or holding at least one item
    // (working_by_login > 0), both keyed canonical-lowercase. It returns null
    // when the pool is absent so the caller can fall back to the unfiltered
    // roster instead of hiding everyone on a missing poll.
    function ocNavContributorActiveLogins(pool) {
      if (!pool || typeof pool !== 'object') return null;
      var active = {};
      var online = Array.isArray(pool.online_logins) ? pool.online_logins : [];
      for (var i = 0; i < online.length; i++) {
        var l = String(online[i] || '').trim().toLowerCase();
        if (l) active[l] = true;
      }
      var working = pool.working_by_login;
      if (working && typeof working === 'object') {
        Object.keys(working).forEach(function(login) {
          if (Number(working[login]) > 0) active[String(login || '').trim().toLowerCase()] = true;
        });
      }
      return active;
    }

    // `_cachedContributors` starts as `[]`, so an unfilled roster is told
    // apart from an empty one by `_contributorsLoaded`; otherwise the first
    // expand would report "No contributors" without ever fetching.
    //
    // The list is "active now" only: online inside the presence window or
    // working an item. Everyone else sits behind the View all link (which
    // navigates to the Contributors section), so the menu answers "who can
    // take work right now" instead of repeating the whole roster. When the
    // status payload carries no pool, the full roster is shown unchanged.
    function ocNavContributorsRows() {
      if (typeof _cachedContributors === 'undefined' || !Array.isArray(_cachedContributors)) return null;
      if (typeof _contributorsLoaded !== 'undefined' && !_contributorsLoaded) return null;
      var list = _cachedContributors.slice();
      if (!list.length) return ocNavChildEmpty('No contributors registered yet.');
      var total = list.length;
      var pool = window._lastStatus && window._lastStatus.contributorPool;
      var active = ocNavContributorActiveLogins(pool);
      if (active) {
        list = list.filter(function(c) {
          var login = String((c && c.github_username) || '').trim().toLowerCase();
          return !!login && active[login] === true;
        });
        if (!list.length) {
          return ocNavChildEmpty('No contributors active right now.') +
            ocNavViewAllRow('contributors-section', 'View all contributors');
        }
      }
      list.sort(function(a, b) {
        var ao = a && a.online ? 0 : 1;
        var bo = b && b.online ? 0 : 1;
        if (ao !== bo) return ao - bo;
        return String((a && a.github_username) || '').localeCompare(String((b && b.github_username) || ''));
      });
      var shown = list.slice(0, NAV_CHILD_LIMIT_DEFAULT);
      var rows = shown.map(function(c) {
        var login = String((c && c.github_username) || '');
        var id = String((c && c.contributor_id) || '');
        var stats = ocNavContributorStats(c);
        var avatar = ocNavAvatarHtml(login, (c && c.avatar_url) || '', login);
        // The login is the name a person reads; the relay id is a debugging
        // key, so it rides the hover only. A profile with no login still shows
        // its id rather than an empty row.
        var label = login ? '@' + login : (id || 'unknown');
        return ocNavChildRow('ocNavigate', 'contributors-section',
          avatar + ocNavChildText(label) +
          '<span class="oc-nav-child-meta">' + escapeHtml(stats) + '</span>',
          label + (id && id !== label ? ' · ' + id : '') + ' · ' + stats);
      });
      if (total > shown.length) rows.push(ocNavViewAllRow('contributors-section', 'View all contributors'));
      return rows.join('');
    }

    // Child selection keeps the flat row's routing: the same section, then
    // the child's context applied by the section's own selector.
    function ocNavOpenInboxFolder(id) {
      if (typeof ocNavigate === 'function') ocNavigate('inbox-section');
      if (typeof inboxFolderSelect === 'function') inboxFolderSelect(id || '');
    }

    function ocNavOpenInboxMail(view) {
      if (typeof ocNavigate === 'function') ocNavigate('inbox-section');
      if (typeof inboxMailSelectView === 'function') inboxMailSelectView(view);
    }

    function ocNavOpenSession(id) {
      if (typeof ocNavigate === 'function') ocNavigate('sessions-section');
      if (id && typeof sessionsSelect === 'function') sessionsSelect(id);
    }

    function ocNavOpenCustomer(id) {
      if (typeof ocNavigate === 'function') ocNavigate('customers-section');
      if (id && typeof customersOpen === 'function') {
        var p = customersOpen(id);
        if (p && typeof p.catch === 'function') p.catch(function() {});
      }
    }
