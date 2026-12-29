package webstatic

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"sync"
)

const (
	dashboardMainScriptMarker = "<script>\n    // Wrap fetch to inject auth token for mutation requests (PUT/POST/PATCH/DELETE)"
	dashboardScriptCache      = "private, max-age=31536000, immutable"
)

// This trusted inline listener is hashed with the served shell by the CSP
// layer. It must precede the external script and work without application code.
//
// It acts only when the main script does not load, as in a restart or a rollout
// where the pod asked for the script does not answer or has another build (the
// script URL is the hash of its bytes). The shell stays on screen, the header
// says the hive is restarting, and the page asks until one address serves both
// a page and the script that page names. Then it reloads. The block with the
// button is for a failure that lasts longer than giveUpMs, or a script that
// threw twice while loading. State is kept across the reloads of one failure,
// at most maxReloads of them, and forgotten once the script has loaded.
//
// The load event of an element does not reach window, only document. Listening
// on window kept onError armed for the life of the page, and any later error in
// a working dashboard replaced it with the block (hivecommons/hive#28278).
//
// hiveReconnectLine and hiveServedScript are also used by the main script while
// the page runs (js/sse-bootstrap.js, js/version.js).
const dashboardScriptBootstrap = `<script>
(function () {
  var scriptID = 'hive-dashboard-main-script', key = 'hive-load-state';
  var giveUpMs = 300000, maxReloads = 10, maxWaitMs = 15000, askLimitMs = 10000;
  function shown(el) { return !!el && el.getClientRects().length > 0; }
  // The one small line in the header; 0 takes it away.
  window.hiveReconnectLine = function (attempt) {
    var line = document.getElementById('hive-reconnect');
    if (!attempt) { if (line) line.remove(); return; }
    if (!line) {
      line = document.createElement('span');
      line.id = 'hive-reconnect';
      line.className = 'nav-chip hive-reconnect';
      line.setAttribute('role', 'status');
      var bar = document.getElementById('oc-topbar');
      (shown(bar) ? bar : document.body).appendChild(line);
    }
    line.textContent = 'Hive is restarting, reconnecting… (attempt ' + attempt + ')';
  };
  // Resolves to the script of the page served now, once that script is served
  // too; rejects while the two are not there together.
  window.hiveServedScript = function () {
    function ask(url, method) {
      return fetch(url, { method: method, cache: 'no-store', signal: AbortSignal.timeout(askLimitMs) }).then(function (r) { if (!r.ok) throw r; return r; });
    }
    return ask('/', 'GET').then(function (r) { return r.text(); }).then(function (page) {
      var path = /src="(\/assets\/dashboard-main\.[^"]+)"/.exec(page)[1];
      return ask(path, 'HEAD').then(function () { return path; });
    });
  };
  function isMain(event) { return event.target && event.target.id === scriptID; }
  function stopListening() {
    window.removeEventListener('error', onError, true);
    document.removeEventListener('load', onLoad, true);
  }
  function onLoad(event) {
    if (!isMain(event)) return;
    stopListening();
    try { sessionStorage.removeItem(key); } catch (e) {}
  }
  function block() {
    var id = 'hive-dashboard-load-error';
    if (document.getElementById(id)) return;
    var dialog = document.createElement('dialog');
    dialog.id = id;
    dialog.setAttribute('role', 'alertdialog');
    dialog.setAttribute('aria-labelledby', id + '-title');
    dialog.setAttribute('aria-describedby', id + '-detail');
    var title = document.createElement('h2');
    title.id = id + '-title';
    title.textContent = 'Dashboard could not finish loading';
    var detail = document.createElement('p');
    detail.id = id + '-detail';
    detail.textContent = 'A dashboard update or connection problem interrupted loading. If this keeps happening, contact your hive operator.';
    var reload = document.createElement('button');
    reload.type = 'button';
    reload.className = 'hv-btn btn-primary';
    reload.textContent = 'Reload dashboard';
    reload.addEventListener('click', function () { window.location.reload(); });
    dialog.addEventListener('cancel', function (event) { event.preventDefault(); });
    dialog.appendChild(title);
    dialog.appendChild(detail);
    dialog.appendChild(reload);
    document.body.appendChild(dialog);
    if (typeof dialog.showModal === 'function') dialog.showModal();
    else dialog.setAttribute('open', '');
    reload.focus();
  }
  function onError(event) {
    var script = document.getElementById(scriptID), missing = isMain(event);
    if (!missing && !(script && event.filename === script.src)) return;
    stopListening();
    var root = document.getElementById('hive-dashboard-root');
    if (root) root.setAttribute('inert', '');
    var state = {}, now = Date.now();
    function save() { state.last = Date.now(); sessionStorage.setItem(key, JSON.stringify(state)); }
    try {
      state = JSON.parse(sessionStorage.getItem(key)) || {};
      if (!state.since || now - state.last > giveUpMs) state = { since: now, asked: 0, reloads: 0 };
      save();
    } catch (e) {
      // No memory of earlier tries: a reload by itself could go on for ever.
      state = { since: now, asked: 0, reloads: maxReloads };
    }
    var threw = !missing && state.threw === script.src;
    if (!missing) state.threw = script.src;
    if (threw) block();
    function retry(wait) {
      setTimeout(function () {
        window.hiveReconnectLine(++state.asked);
        if (Date.now() - state.since > giveUpMs) block();
        window.hiveServedScript().then(function (path) {
          if (state.reloads >= maxReloads || (threw && script.src.slice(-path.length) === path)) { block(); throw path; }
          state.reloads++;
          save();
          window.location.reload();
        }).catch(function () { retry(Math.min(wait * 2, maxWaitMs)); });
      }, wait);
    }
    window.hiveReconnectLine(state.asked + 1);
    retry(Math.min(1000 * Math.pow(2, state.reloads), maxWaitMs));
  }
  window.addEventListener('error', onError, true);
  document.addEventListener('load', onLoad, true);
})();
</script>`

// DashboardScript is the exact main classic script from the final branded
// document. Its full SHA-256 URL changes with its bytes, including branding.
// Register it behind the same authentication middleware as the index document.
type DashboardScript struct {
	path      string
	integrity string
	document  *IndexDocument
	gzipOnce  sync.Once
	gzipETag  string
}

// ExternalizeDashboardScript replaces only the known main script with a
// same-origin deferred classic script. Keeping one script (not a module or
// wrapper) preserves its global lexical declarations and function bindings.
// The canonical generated index remains untouched for source-string consumers.
// Unexpected markup retains the original, working inline document and its CSP.
func ExternalizeDashboardScript(raw []byte) ([]byte, *DashboardScript) {
	marker := []byte(dashboardMainScriptMarker)
	if bytes.Count(raw, marker) != 1 {
		return raw, nil
	}
	start := bytes.Index(raw, marker)
	bodyStart := start + len("<script>")
	closeOffset := bytes.Index(raw[bodyStart:], []byte("</script>"))
	if closeOffset < 0 {
		return raw, nil
	}
	bodyEnd := bodyStart + closeOffset
	end := bodyEnd + len("</script>")
	// Deferring a script ahead of a later inline script would reverse their
	// execution order. Only split the final script element in the document.
	if bytes.Contains(bytes.ToLower(raw[end:]), []byte("<script")) {
		return raw, nil
	}
	body := raw[bodyStart:bodyEnd]
	sum := sha256.Sum256(body)
	asset := &DashboardScript{
		path:      "/assets/dashboard-main." + hex.EncodeToString(sum[:]) + ".js",
		integrity: "sha256-" + base64.StdEncoding.EncodeToString(sum[:]),
		document:  NewIndexDocument(body),
	}
	tag := []byte(dashboardScriptBootstrap + asset.scriptTag())
	shell := make([]byte, 0, len(raw)-(end-start)+len(tag))
	shell = append(shell, raw[:start]...)
	shell = append(shell, tag...)
	shell = append(shell, raw[end:]...)
	return shell, asset
}

// Path is the only URL this handler serves; it never opens filesystem paths.
func (s *DashboardScript) Path() string { return s.path }

func (s *DashboardScript) scriptTag() string {
	return `<script id="hive-dashboard-main-script" defer src="` + s.Path() + `" integrity="` + s.integrity + `"></script>`
}

// Precompress prepares both the compressed bytes and their strong validator.
func (s *DashboardScript) Precompress() {
	s.gzipOnce.Do(func() {
		if body := s.document.compressedBody(); body != nil {
			s.gzipETag = ETagFor(body)
		}
	})
}

func (s *DashboardScript) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	if r.URL.Path != s.path {
		h.Set("Cache-Control", "no-cache")
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Cache-Control", "no-cache")
		h.Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h.Set("Content-Type", "text/javascript; charset=utf-8")
	h.Set("Cache-Control", dashboardScriptCache)
	h.Add("Vary", "Accept-Encoding")
	body, etag := s.document.raw, s.document.etag
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		s.Precompress()
		if s.document.gzipped != nil {
			body, etag = s.document.gzipped, s.gzipETag
			h.Set("Content-Encoding", "gzip")
		}
	}
	h.Set("ETag", etag)
	if ifNoneMatchHits(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}
