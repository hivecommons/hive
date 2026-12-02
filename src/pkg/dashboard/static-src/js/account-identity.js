    // Signed-in account identities (#20897): the GitHub account the agents act
    // as, plus each agent's CLI account or gateway route. Only write-access
    // viewers get these fields. The endpoint answers everyone else with an
    // empty object; read-only viewers don't poll it.
    const ACCOUNT_IDENTITY_POLL_MS = 5 * 60 * 1000;
    const ACCOUNT_IDENTITY_NAMES = {
      anthropic: 'Claude', github: 'Copilot', openai: 'Codex', google: 'Gemini', 'aws-kiro': 'Kiro', deepseek: 'DeepSeek',
      goose: 'Goose', bob: 'Bob', opencode: 'OpenCode', aider: 'Aider', pi: 'Pi', kilo: 'Kilo',
      muse: 'Muse', omp: 'Oh My Pi', openhands: 'OpenHands', omnigent: 'Omnigent', cline: 'Cline',
    };
    let _accountIdentityData = null;

    // accountIdentityClean keeps only the display fields of one identity.
    function accountIdentityClean(raw) {
      if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
      const login = typeof raw.login === 'string' ? raw.login.trim() : '';
      const id = typeof raw.id === 'string' ? raw.id.trim() : '';
      const method = raw.method === 'api-key' || raw.method === 'account-unavailable' ? raw.method : '';
      if (!login && !id && !method) return null;
      return { login: login, id: id, method: method };
    }

    // accountIdentityText: "owner@example.com (ID 8f3c...)", or "API key (no
    // account login)" for a key sign-in. '' when there is nothing to show.
    function accountIdentityText(raw) {
      const a = accountIdentityClean(raw);
      if (!a) return '';
      if (!a.login && !a.id) return a.method === 'api-key' ? 'API key (no account login)' : 'Account not available locally';
      if (!a.login) return 'ID ' + a.id;
      return a.login + (a.id ? ' (ID ' + a.id + ')' : '');
    }

    function accountIdentityViewer() {
      return typeof dashboardRoleAtLeast === 'function' && dashboardRoleAtLeast(window._hiveRole || 'read', 'read-write');
    }

    function accountIdentityRefresh() {
      if (!accountIdentityViewer()) {
        _accountIdentityData = null;
        dashboardClearInterval('account-identity');
        return;
      }
      if (!DASHBOARD_INTERVALS['account-identity']) {
        dashboardSetInterval('account-identity', accountIdentityFetch, ACCOUNT_IDENTITY_POLL_MS);
        accountIdentityFetch();
      }
    }

    async function accountIdentityFetch() {
      if (!accountIdentityViewer()) return;
      try {
        const res = await fetch('/api/agents/identity');
        if (!res.ok) return;
        const data = await res.json();
        _accountIdentityData = data && typeof data === 'object' && !Array.isArray(data) ? data : null;
      } catch (e) {
        return;
      }
    }

    // agentIdentityLineHtml is the agent card's identity line: the GitHub
    // account and the CLI account or gateway route this agent uses.
    function agentIdentityLineHtml(name, data) {
      const d = data === undefined ? _accountIdentityData : data;
      if (!d || !d.agents || typeof d.agents !== 'object') return '';
      const a = d.agents[name];
      if (!a || typeof a !== 'object') return '';
      const parts = [];
      const gh = accountIdentityText(a.github);
      if (gh) parts.push('GitHub: ' + gh);
      const acct = accountIdentityText(a.account);
      if (acct) {
        const label = Object.prototype.hasOwnProperty.call(ACCOUNT_IDENTITY_NAMES, a.provider)
          ? ACCOUNT_IDENTITY_NAMES[a.provider] : a.provider || 'Provider';
        parts.push(label + ': ' + acct);
      }
      const g = a.gateway;
      if (g && typeof g.name === 'string' && g.name) {
        const details = [];
        if (g.model) details.push(g.model);
        if (g.provider && (!g.model || !g.model.startsWith(g.provider + '/'))) details.push('Upstream: ' + g.provider);
        if (g.project_id) details.push('Project: ' + g.project_id);
        if (g.key_name) details.push('Key label: ' + g.key_name);
        if (g.method === 'api-key') details.push('API key (no account login)');
        parts.push('Gateway: ' + g.name + (details.length ? ' — ' + details.join(' · ') : ''));
      }
      if (!parts.length) return '';
      return '<div class="agent-identity" title="Signed-in accounts this agent uses (visible to write access and above)">' + parts.map((p) => '<span class="agent-identity__item">' + esc(p) + '</span>').join('') + '</div>';
    }
