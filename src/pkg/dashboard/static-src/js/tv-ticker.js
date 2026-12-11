// ── TV ticker (RFC #22969 S-21) ──
// A bottom strip on the tv form factor fed by the live status stream: the
// headline readouts a person glance-reads from across the room (governor
// queue, agents, needs-human counts), newest last, each stamped with the
// time it arrived. sse-bootstrap.js calls window.hiveTVTickerFrame(data) on
// every frame; this module keeps the newest TICKER_MAX_ITEMS entries and
// re-renders the strip only when a line changed, so a 5-second poll does
// not repaint the DOM every frame.
//
// The strip exists only under <html data-ff="tv"> (css/form-factors.css);
// on every other form factor the frames are received and dropped.
(function(){
  var TICKER_ID = 'hive-tv-ticker';
  var TICKER_MAX_ITEMS = 6;
  // One line per source, refreshed in place: the newest frame's readouts
  // replace the previous line for that source.
  var SOURCES = ['governor', 'agents', 'waiting'];

  function isTV(){
    var root = document.documentElement;
    return !!(root && root.getAttribute('data-ff') === 'tv');
  }

  function tickerEl(){
    var el = document.getElementById(TICKER_ID);
    if (!el) {
      el = document.createElement('div');
      el.id = TICKER_ID;
      el.className = 'hive-tv-ticker';
      el.setAttribute('aria-live', 'off');
      el.setAttribute('aria-label', 'Hive activity ticker');
      document.body.appendChild(el);
    }
    return el;
  }

  function esc(s){
    return String(s).replace(/[&<>"']/g, function(c){
      return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
    });
  }

  // hiveTVTickerLines is the pure frame→lines mapping so the node tests can
  // drive it with fixture status payloads.
  window.hiveTVTickerLines = function(data){
    if (!data) return [];
    var lines = [];
    var gov = data.governor || {};
    if (gov.active !== undefined || gov.issues !== undefined || gov.prs !== undefined) {
      lines.push({
        source: 'governor',
        text: '🚦 ' + (gov.mode || 'idle') + ' · ' + (gov.issues || 0) + ' issues · ' + (gov.prs || 0) + ' PRs',
      });
    }
    var agents = data.agents || [];
    if (agents.length) {
      var running = 0;
      for (var i = 0; i < agents.length; i++) if (agents[i] && agents[i].state === 'running') running++;
      lines.push({ source: 'agents', text: '🐝 ' + agents.length + ' agents · ' + running + ' running' });
    }
    var yourTurn = data.yourTurn || data.your_turn;
    if (yourTurn && (yourTurn.issues || yourTurn.prs)) {
      lines.push({ source: 'waiting', text: '👤 your turn: ' + (yourTurn.issues || 0) + ' issues · ' + (yourTurn.prs || 0) + ' PRs' });
    }
    return lines;
  };

  var _lastHtml = '';
  function render(lines){
    var html = '';
    for (var i = 0; i < lines.length; i++) {
      html += '<span class="hive-tv-ticker-item">' + esc(lines[i].text) +
        '<span class="hive-tv-ticker-time">' + esc(lines[i].at || '') + '</span></span>';
    }
    if (html === _lastHtml) return;
    _lastHtml = html;
    tickerEl().innerHTML = html;
  }

  var _queue = [];
  function note(lines){
    // The shared dashboard timezone helpers (js/refresh.js) keep the ticker's
    // clock on the viewer's chosen zone and 12/24h preference.
    var stamp = formatDashboardTime(new Date(), { hour: 'numeric', minute: '2-digit' });
    var seen = {};
    for (var i = 0; i < lines.length; i++) {
      seen[lines[i].source] = true;
      lines[i].at = stamp;
      // Replace this source's previous line, keeping newest-last order.
      for (var j = _queue.length - 1; j >= 0; j--) {
        if (_queue[j].source === lines[i].source) _queue.splice(j, 1);
      }
      _queue.push(lines[i]);
    }
    // Drop lines whose source stopped reporting (a feature turned off).
    for (var k = _queue.length - 1; k >= 0; k--) {
      if (lines.length && !seen[_queue[k].source]) _queue.splice(k, 1);
    }
    while (_queue.length > TICKER_MAX_ITEMS) _queue.shift();
    render(_queue);
  }

  // sse-bootstrap.js calls this on every status frame.
  window.hiveTVTickerFrame = function(data){
    if (!isTV()) return;
    note(window.hiveTVTickerLines(data));
  };

  // A form-factor switch to tv mid-session (the ?ff= override, a pin)
  // rebuilds the strip from the last frame the stream already delivered.
  window.addEventListener('hive-ff-change', function(e){
    if (e && e.detail && e.detail.formFactor === 'tv') tickerEl();
  });
})();
