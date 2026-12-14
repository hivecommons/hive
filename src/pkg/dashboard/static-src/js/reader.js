// Code activity reader (#16475): changed regions as readable paragraphs on
// the kiosk. Opt-in like Matrix and fed by the same authorized pull endpoint
// (the shared SSE stream only nudges). Code is always set with textContent.
(function(){
  'use strict';
  var pull = function(){};
  window.hiveReaderAttach = function(source){
    if (!window.HIVE_READER) return;
    source.addEventListener('code-lines', function(){ pull(); });
    source.addEventListener('open', function(){ pull(); });
  };
  window.hiveReaderStart = function(){
    if (!window.HIVE_READER || document.getElementById('hive-reader')) return;
    // Cards kept on screen, regions waiting to be read, and how long one
    // paragraph stays in focus before the next arrives.
    var MAX_CARDS = 32, MAX_LINES = 1200, MAX_BYTES = 256 * 1024, BASE_DWELL = 5000, LINE_DWELL = 600, MAX_DWELL = 30000;
    var NAV_KEYS = ['ArrowUp', 'ArrowDown', 'PageUp', 'PageDown', 'Home', 'End'];
    var root = document.createElement('main');
    root.id = 'hive-reader';
    root.setAttribute('aria-label', 'Code activity reader');
    document.body.appendChild(root);
    function element(tag, className, text, parent){
      var el = document.createElement(tag);
      el.className = className;
      if (text) el.textContent = text;
      (parent || root).appendChild(el);
      return el;
    }
    var bar = element('div', 'reader-bar');
    element('span', 'reader-source', 'Source: changes pushed by hive · public allowlisted repos', bar);
    var status = element('span', 'reader-status', 'Waiting for pushed changes…', bar);
    status.setAttribute('role', 'status');
    // Close button: tries window.close(), falls back to navigating to the dashboard root
    var closeBtn = element('button', 'reader-close', 'Close', bar);
    closeBtn.setAttribute('type', 'button');
    closeBtn.setAttribute('title', 'Close code activity and return to the dashboard');
    closeBtn.setAttribute('aria-label', 'Close code activity');
    closeBtn.addEventListener('click', function(){
      try { window.close(); } catch {}
      if (!window.closed) {
        try {
          var url = new URL(window.location.href);
          url.searchParams.delete('kiosk');
          url.searchParams.delete('view');
          window.location.assign(url.toString());
        } catch (e) {
          window.location.href = '/';
        }
      }
    });
    var button = element('button', 'reader-pause', 'Pause', bar);
    button.setAttribute('type', 'button');
    button.setAttribute('aria-pressed', 'false');
    button.setAttribute('title', 'Pause or resume (P / Space)');
    var replay = element('button', 'reader-pause reader-replay', 'Replay buffered snapshot', bar);
    replay.setAttribute('type', 'button');
    replay.setAttribute('title', 'Explicit replay of retained changes; off by default');
    var freshness = element('span', 'reader-freshness', 'Source has not completed an ingest pass', bar);
    var scroller = element('div', 'reader-scroll');
    scroller.setAttribute('tabindex', '0');
    var feed = element('div', 'reader-feed', '', scroller);
    var motion = window.matchMedia('(prefers-reduced-motion: reduce)');
    var pending = [], current = null, readUntil = 0, timer = 0, lastSeq = 0;
    var retained = [], retainedLines = 0, retainedBytes = 0, epoch = '', snapshotThrough = null, contentGeneration = 0;
    var enabled = false, manualPause = false, loading = false, again = false, problem = '';
    function paused(){ return manualPause || document.hidden; }
    // The source supplies indivisible regions. Never infer a paragraph from
    // neighbouring sequence numbers or merge across context/page boundaries.
    function group(regions){
      regions.forEach(function(region){
        if (!region || !Array.isArray(region.lines) || !region.lines.length) return;
        if (!region.lines.every(function(line){ return line && typeof line.line === 'string' && (line.op === '+' || line.op === '-' || line.op === ' '); })) return;
        var size = region.lines.reduce(function(n, line){ return n + line.line.length * 2; }, 0);
        if (region.lines.length > MAX_LINES || size > MAX_BYTES) return;
        var item = {repo: region.repo, pr: region.pr, path: region.path, prURL: region.pr_url,
          stage: 'Pushed PR', at: region.at, lines: region.lines, size: size,
          delivery: Number(region.seq) <= snapshotThrough ? 'Buffered snapshot' : 'Newly received checkpoint'};
        retained.push(item); pending.push(item);
        retainedLines += item.lines.length; retainedBytes += size;
        while (retainedLines > MAX_LINES || retainedBytes > MAX_BYTES) {
          var victim = retained.findIndex(function(r){ return r !== current; });
          var old = retained.splice(victim, 1)[0];
          retainedLines -= old.lines.length; retainedBytes -= old.size;
          pending = pending.filter(function(r){ return r !== old; });
          if (old.node) { feed.removeChild(old.node); old.node = null; }
          if (current === old) current = null;
        }
      });
    }
    function prLink(region){
      var url = typeof region.prURL === 'string' ? region.prURL : '';
      if (/^https:\/\/[^\s"'<>]+\/pull\/\d+$/.test(url)) return url;
      if (/^[\w.-]+\/[\w.-]+$/.test(region.repo || '') && region.pr > 0) {
        return 'https://github.com/' + region.repo + '/pull/' + region.pr;
      }
      return '';
    }
    function observed(at){
      var ms = Date.parse(at);
      if (!Number.isFinite(ms)) return {iso: '', text: 'observed time unknown'};
      var d = new Date(ms);
      // The shared helper honours the dashboard time-zone preference.
      var shown = typeof formatDashboardDateTime === 'function' ? formatDashboardDateTime(d) : d.toISOString();
      return {iso: d.toISOString(), text: 'observed ' + shown};
    }
    function card(region){
      var article = document.createElement('article');
      article.className = 'reader-card';
      var meta = element('header', 'reader-meta', '', article);
      var href = prLink(region);
      var repo = element(href ? 'a' : 'span', 'reader-repo', region.repo + (region.pr > 0 ? ' #' + region.pr : ''), meta);
      if (href) {
        repo.href = href;
        repo.setAttribute('target', '_blank');
        repo.setAttribute('rel', 'noopener noreferrer');
      }
      element('span', 'reader-file', region.path, meta);
      element('span', 'reader-stage', region.stage, meta);
      element('span', 'reader-delivery', region.delivery, meta);
      var when = observed(region.at);
      var time = element('time', 'reader-time', when.text, meta);
      if (when.iso) time.setAttribute('datetime', when.iso);
      var diff = element('pre', 'reader-diff', '', article);
      region.lines.forEach(function(line){
        var removed = line.op === '-', context = line.op === ' ';
        var row = element('span', 'reader-line ' + (removed ? 'reader-del' : context ? 'reader-context' : 'reader-add'), '', diff);
        row.textContent = (removed ? '\u2212 ' : context ? '  ' : '+ ') + line.line + '\n';
      });
      return article;
    }
    function dwell(region){ return Math.min(MAX_DWELL, BASE_DWELL + region.lines.length * LINE_DWELL); }
    // Drop the oldest cards and keep the visible text where it was.
    function trim(){
      while (feed.children.length > MAX_CARDS) {
        var first = feed.children[0], height = first.offsetHeight || 0;
        feed.removeChild(first);
        retained.forEach(function(r){ if (r.node === first) r.node = null; });
        scroller.scrollTop = Math.max(0, (scroller.scrollTop || 0) - height);
      }
    }
    function reveal(region, scroll){
      region.node = card(region);
      feed.appendChild(region.node);
      trim();
      current = region;
      readUntil = Date.now() + dwell(region);
      if (scroll && region.node.scrollIntoView) region.node.scrollIntoView({block: 'start', behavior: motion.matches ? 'auto' : 'smooth'});
    }
    function updateStatus(){
      var text = problem;
      if (!text && enabled) {
        if (pending.length) text = pending.length + (pending.length === 1 ? ' change' : ' changes') + ' waiting';
        else text = current ? 'Caught up with available checkpoints · holding' : 'No buffered checkpoints · source may still be warming or filtering';
      }
      if (paused()) text = 'paused' + (text ? ' · ' + text : '');
      status.textContent = text;
      button.textContent = manualPause ? 'Resume' : 'Pause';
      button.setAttribute('aria-pressed', manualPause ? 'true' : 'false');
    }
    function stop(){ clearTimeout(timer); timer = 0; }
    function advance(){
      timer = 0;
      if (!enabled || paused() || motion.matches) return;
      // Quiet hold when caught up: no replay, no filler, nothing scheduled.
      if (pending.length) {
        reveal(pending.shift(), true);
        timer = setTimeout(advance, dwell(current));
      }
      updateStatus();
    }
    // Starts the next reveal once the current paragraph's dwell ends; never
    // restarts a running dwell, so incoming work cannot interrupt reading.
    function schedule(fresh){
      if (timer || !enabled || paused()) { updateStatus(); return; }
      if (motion.matches) {
        // Static and scrollable: everything is shown, nothing scrolls by itself.
        while (pending.length) reveal(pending.shift(), false);
        updateStatus();
        return;
      }
      if (fresh && current) {
        readUntil = Date.now() + dwell(current);
        if (current.node && current.node.scrollIntoView) current.node.scrollIntoView({block: 'start', behavior: 'smooth'});
      }
      var wait = readUntil - Date.now();
      if (pending.length && wait <= 0) { advance(); return; }
      if (pending.length) timer = setTimeout(advance, wait);
      updateStatus();
    }
    function setPaused(value){
      if (manualPause === value) return;
      manualPause = value;
      stop();
      if (!manualPause) schedule(true);
      updateStatus();
    }
    function inspect(){ setPaused(true); }
    function clearContent(message){
      contentGeneration++;
      stop();
      enabled = false; pending = []; retained = []; retainedLines = 0; retainedBytes = 0;
      current = null; lastSeq = 0; snapshotThrough = null; problem = message;
      feed.replaceChildren();
      updateStatus();
    }
    pull = function(){
      if (document.hidden) return;
      if (loading) { again = true; return; }
      loading = true; again = false;
      var requestGeneration = contentGeneration;
      fetch('/api/matrix/lines?since=' + lastSeq + '&format=regions', {cache: 'no-store', credentials: 'same-origin'})
        .then(function(response){
          if (requestGeneration !== contentGeneration || document.hidden) return null;
          if (response.status === 404) { clearContent('The code activity reader is not enabled on this hive'); return null; }
          if (response.status === 401 || response.status === 403) { clearContent('Sign in with permission to read code activity'); return null; }
          if (!response.ok) throw new Error('reader pull failed');
          return response.json();
        }).then(function(data){
          if (!data || requestGeneration !== contentGeneration || document.hidden) return;
          var seq = Number(data.seq) || 0;
          if (data.epoch !== epoch || seq < lastSeq) {
            clearContent(''); epoch = data.epoch;
          }
          if (snapshotThrough === null) snapshotThrough = Number(data.latest) || 0;
          group(Array.isArray(data.regions) ? data.regions : []);
          freshness.textContent = data.last_ingest_at
            ? 'Last source pass: ' + data.last_ingest_at + ' · next expected in ' + (data.next_ingest_in_s || 0) + 's'
            : 'Source has not completed an ingest pass · empty does not mean no work';
          if (seq < Number(data.latest)) again = true;
          lastSeq = seq;
          enabled = true; problem = '';
          schedule(false);
        }).catch(function(){ clearContent('Code activity unavailable · retrying'); })
        .finally(function(){ loading = false; if (again) pull(); });
    };
    replay.addEventListener('click', function(){
      if (!enabled || !retained.length) return;
      stop(); feed.replaceChildren(); current = null; readUntil = 0;
      retained.forEach(function(r){ r.node = null; r.delivery = 'Replay · buffered snapshot'; });
      pending = retained.slice(); schedule(false);
    });
    button.addEventListener('click', function(){ setPaused(!manualPause); });
    scroller.addEventListener('wheel', inspect, {passive: true});
    scroller.addEventListener('touchstart', inspect, {passive: true});
    document.addEventListener('visibilitychange', function(){
      if (document.hidden) { clearContent('Hidden · buffered code cleared'); return; }
      pull();
    });
    document.addEventListener('keydown', function(event){
      var target = event.target || {};
      if (event.ctrlKey || event.metaKey || event.altKey ||
          /INPUT|TEXTAREA|SELECT/.test(target.tagName) || target.isContentEditable) return;
      if (NAV_KEYS.indexOf(event.key) >= 0) { inspect(); return; }
      if (event.repeat) return;
      if (event.key === 'p' || event.key === 'P' || (event.code === 'Space' && target.tagName !== 'BUTTON')) {
        event.preventDefault(); setPaused(!manualPause);
      }
    });
    motion.addEventListener('change', function(){ stop(); schedule(false); });
    updateStatus(); pull();
    // Recover from missed nudges, endpoint activation and transient failures.
    if (typeof dashboardSetInterval === 'function') {
      dashboardSetInterval('reader-poll', function(){ if (!document.hidden) pull(); }, 30000);
    }
  };
})();
