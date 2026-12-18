    // Signed-in account identities (#20897): the GitHub account the agents act
    // as and, per AI provider, the account the hive is signed in with (login
    // and stable id, or "API key"). The server sends them only to viewers with
    // write access or higher (GET /api/agents/identity answers everyone else
    // with an empty object), so this file never fetches for a read-only
    // viewer and renders nothing when no identity arrived.
    const ACCOUNT_IDENTITY_POLL_MS = 5 * 60 * 1000;
    let _accountIdentityData = null;

    // accountIdentityClean keeps only the display fields of one identity.
    function accountIdentityClean(raw) {
      if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
      const login = typeof raw.login === 'string' ? raw.login.trim() : '';
      const id = typeof raw.id === 'string' ? raw.id.trim() : '';
      const method = raw.method === 'api-key' || raw.method === 'auth-broker' ? raw.method : '';
      const broker = method === 'auth-broker' && typeof raw.broker === 'string' ? raw.broker.trim() : '';
      if (!login && !id && !method) return null;
      return { login: login, id: id, method: method, broker: broker };
    }

    // accountIdentityText: "owner@example.com (ID 8f3c...)", "API key (no
    // account login)" for a key sign-in, or "account held by the auth broker
    // at broker.example:8765" when a credential broker holds the sign-in. ''
    // when there is nothing to show.
    function accountIdentityText(raw) {
      const a = accountIdentityClean(raw);
      if (!a) return '';
      if (!a.login && !a.id) {
        if (a.method === 'auth-broker') return 'account held by the auth broker' + (a.broker ? ' at ' + a.broker : '');
        return 'API key (no account login)';
      }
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

    // gatewayIdentityText (#20967): a gateway agent's route, "corp (openrouter),
    // model anthropic/claude-sonnet-4 at openrouter.ai, key Team key, project
    // p-1". Only the known display fields are used; '' when there is no name.
    function gatewayIdentityText(raw) {
      if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return '';
      const field = (k) => (typeof raw[k] === 'string' ? raw[k].trim() : '');
      const name = field('name');
      if (!name) return '';
      const kind = field('kind');
      let text = name + (kind && kind.toLowerCase() !== name.toLowerCase() ? ' (' + kind + ')' : '');
      if (field('model')) text += ', model ' + field('model');
      if (field('host')) text += ' at ' + field('host');
      if (field('label')) text += ', key ' + field('label');
      if (field('project')) text += ', project ' + field('project');
      return text;
    }

    // agentIdentityLineHtml is the agent card's identity line: the GitHub
    // account and the provider account this agent's backend spends.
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
        const NAMES = {
          anthropic: 'Claude', github: 'Copilot', openai: 'Codex', google: 'Gemini', 'aws-kiro': 'Kiro', deepseek: 'DeepSeek',
          goose: 'Goose', bob: 'Bob', opencode: 'OpenCode', aider: 'Aider', pi: 'Pi', kilo: 'Kilo', openhands: 'OpenHands', cline: 'Cline',
          muse: 'Muse', omp: 'OMP',
        };
        parts.push((NAMES[a.provider] || a.provider || 'Provider') + ': ' + acct);
      }
      const gw = gatewayIdentityText(a.gateway);
      if (gw) parts.push('Gateway: ' + gw);
      if (!parts.length) return '';
      return '<div class="agent-identity" title="Signed-in accounts this agent uses (visible to write access and above)">' + parts.map((p) => '<span class="agent-identity__item">' + esc(p) + '</span>').join('') + '</div>';
    }
