// Spike D agent card renderer and pause/resume patch. Markup and the
// toggleAgent hook mirror static-src/js/agent-cards.js (agent-name, state dot,
// hv-btn btn-toggle running/paused) and the optimistic in-place patch mirrors
// static-src/js/plan-agent-controls.js toggleAgent(): the button's class,
// label and data-paused flip without a re-render, so the data-action contract
// a strangler-pattern island would keep is exercised here too.
(function () {
  var H = window.SPIKE_HELPERS;
  var esc = H.esc;

  function agentCardHtml(agent) {
    var stateBadge = agent.paused
      ? '<span class="badge-status" data-status="error">Paused</span>'
      : agent.busy === 'working'
        ? '<span class="badge-status" data-status="attention">Working</span>'
        : '<span class="badge-status" data-status="ok">Idle</span>';
    var toggleBtn = agent.paused
      ? '<button type="button" class="hv-btn btn-danger btn-sm btn-toggle paused" data-action="toggleAgent" data-agent="' + esc(agent.name) + '" data-paused="true" title="Resume ' + esc(agent.displayName || agent.name) + ' — mocked in this spike, nothing is sent">▶ resume</button>'
      : '<button type="button" class="hv-btn btn-secondary btn-sm btn-toggle running" data-action="toggleAgent" data-agent="' + esc(agent.name) + '" data-paused="false" title="Pause ' + esc(agent.displayName || agent.name) + ' — mocked in this spike, nothing is sent">⏸ pause</button>';
    return '<article class="spike-agent-card" id="agent-card-' + esc(agent.name) + '">'
      + '<div class="spike-agent-head">'
      + '<span class="spike-agent-id"><span class="spike-dot" data-status="' + (agent.paused ? 'paused' : agent.busy) + '" aria-hidden="true"></span><span class="spike-agent-name">' + (agent.emoji ? esc(agent.emoji) + ' ' : '') + esc(agent.displayName || agent.name) + '</span></span>'
      + stateBadge
      + '</div>'
      + '<div class="spike-agent-fields">'
      + '<div class="spike-agent-field"><p class="spike-agent-field-label">CLI / model</p><p class="spike-agent-field-value">' + esc(agent.cli) + ' · ' + esc(agent.model) + '</p></div>'
      + '<div class="spike-agent-field"><p class="spike-agent-field-label">Next kick</p><p class="spike-agent-field-value">' + (agent.paused ? 'paused' : esc(agent.nextKick) + ' (' + esc(agent.interval) + ')') + '</p></div>'
      + '<div class="spike-agent-field"><p class="spike-agent-field-label">Restarts</p><p class="spike-agent-field-value">' + esc(agent.restarts) + '</p></div>'
      + '</div>'
      + '<p class="spike-agent-last">Last: ' + esc(agent.lastAction) + ' · ' + esc(agent.lastActionAt) + '</p>'
      + '<div class="spike-agent-actions">' + toggleBtn + '</div>'
      + '</article>';
  }

  function renderAgents() {
    document.getElementById('spike-agent-cards').innerHTML = agentCardHtml(window.SPIKE_STATE.agent);
  }

  // Mocked pause/resume: flip the state, patch the card in place (button,
  // dot, badges, fields), same optimistic discipline as the production
  // toggleAgent. No fetch, no API call.
  function toggleAgent(agentName) {
    var agent = window.SPIKE_STATE.agent;
    if (!agent || agent.name !== agentName) return;
    agent.paused = !agent.paused;
    agent.state = agent.paused ? 'paused' : 'running';
    agent.lastAction = agent.paused ? 'Paused from the dashboard (mock)' : 'Resumed from the dashboard (mock)';
    agent.lastActionAt = 'just now';
    renderAgents();
    window.SPIKE_STATE.lastAction = agent.paused
      ? 'Mocked pause on ' + agentName
      : 'Mocked resume on ' + agentName;
  }

  window.SPIKE_AGENT = {
    renderAgents: renderAgents,
    toggleAgent: toggleAgent
  };
})();
