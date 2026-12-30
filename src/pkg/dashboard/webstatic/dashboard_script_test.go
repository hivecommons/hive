package webstatic

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func dashboardScriptFixture() []byte {
	return []byte("<html><head></head><body><script>window.boot = true;</script><main>Loading</main>\n  " +
		dashboardMainScriptMarker + "\n    const lexical = '🐝';\n    function action() { return lexical; }\n  </script>\n</body></html>")
}

func requireDashboardScript(t *testing.T, raw []byte) ([]byte, *DashboardScript) {
	t.Helper()
	shell, asset := ExternalizeDashboardScript(raw)
	if asset == nil {
		t.Fatal("main script was not externalized")
	}
	return shell, asset
}

func TestExternalizeDashboardScriptPreservesBytesAndOrder(t *testing.T) {
	raw := InjectBranding(dashboardScriptFixture())
	shell, asset := requireDashboardScript(t, raw)
	originalScripts := ExtractInlineScripts(raw)
	retainedScripts := ExtractInlineScripts(shell)
	if len(originalScripts) != 2 || len(retainedScripts) != 2 {
		t.Fatalf("script counts before=%d after=%d, want original boot and recovery bootstrap", len(originalScripts), len(retainedScripts))
	}
	if !bytes.Equal(retainedScripts[0], originalScripts[0]) {
		t.Fatal("inline boot script changed")
	}
	if !bytes.Equal(asset.document.raw, originalScripts[1]) {
		t.Fatal("main script text, whitespace, lexical bindings or Unicode changed")
	}
	sum := sha256.Sum256(originalScripts[1])
	if want := "/assets/dashboard-main." + hex.EncodeToString(sum[:]) + ".js"; asset.Path() != want {
		t.Fatalf("asset URL = %q, want full content address %q", asset.Path(), want)
	}
	tag := []byte(`<script id="hive-dashboard-main-script" defer src="` + asset.Path() +
		`" integrity="sha256-` + base64.StdEncoding.EncodeToString(sum[:]) + `"></script>`)
	replacement := append([]byte(dashboardScriptBootstrap), tag...)
	recovered := bytes.Replace(shell, replacement, append(append([]byte("<script>"), asset.document.raw...), []byte("</script>")...), 1)
	if !bytes.Equal(recovered, raw) {
		t.Fatal("replacing external tag with recovered script did not reproduce exact original HTML")
	}
	if !bytes.Contains(shell, []byte(BrandingLinkTag)) || bytes.Index(shell, retainedScripts[0]) > bytes.Index(shell, tag) {
		t.Fatal("branding or inline boot order was lost")
	}
	_, same := requireDashboardScript(t, raw)
	if same.Path() != asset.Path() {
		t.Fatal("identical script bytes produced a different content address")
	}
	changed := bytes.Replace(raw, []byte("'🐝'"), []byte("'branded bee'"), 1)
	_, branded := requireDashboardScript(t, changed)
	if branded.Path() == asset.Path() || !bytes.Contains(branded.document.raw, []byte("'branded bee'")) {
		t.Fatal("final branded script bytes were not used for content addressing")
	}
	if bytes.Contains(shell, []byte("type=\"module\"")) || bytes.Contains(shell, []byte("async")) {
		t.Fatal("main script must remain an ordered deferred classic script")
	}
	policy := ScriptSrcElemSources(shell)
	if !strings.HasPrefix(policy, "'self' ") || !strings.Contains(policy, CSPScriptHash(retainedScripts[0])) {
		t.Fatal("shell CSP must authorize same-origin asset and exact inline boot")
	}
	if !strings.Contains(policy, CSPScriptHash(retainedScripts[1])) ||
		bytes.Index(shell, retainedScripts[1]) > bytes.Index(shell, tag) {
		t.Fatal("trusted recovery bootstrap must be CSP-authorized before the main script")
	}
	if strings.Contains(policy, CSPScriptHash(originalScripts[1])) || strings.Contains(policy, "unsafe-inline") {
		t.Fatal("shell CSP should not need main-script hash or inline weakening")
	}
}

func TestExternalizeDashboardScriptUnexpectedMarkupIsUnchanged(t *testing.T) {
	for name, raw := range map[string][]byte{
		"empty":        nil,
		"missing":      []byte("<body><script>other()</script></body>"),
		"unclosed":     []byte("<body>" + dashboardMainScriptMarker + "\nmain()"),
		"ambiguous":    append(dashboardScriptFixture(), dashboardScriptFixture()...),
		"later inline": append(dashboardScriptFixture(), []byte("<script>action()</script>")...),
		"later external": append(dashboardScriptFixture(),
			[]byte(`<SCRIPT src="/after.js"></SCRIPT>`)...),
		"changed tag": bytes.Replace(dashboardScriptFixture(), []byte(dashboardMainScriptMarker),
			[]byte(strings.Replace(dashboardMainScriptMarker, "<script>", `<script type="module">`, 1)), 1),
	} {
		t.Run(name, func(t *testing.T) {
			got, asset := ExternalizeDashboardScript(raw)
			if asset != nil || !bytes.Equal(got, raw) {
				t.Fatal("unexpected markup must retain the original inline document with no asset")
			}
		})
	}
}

func TestDashboardScriptRealIndexShellBudget(t *testing.T) {
	raw, err := os.ReadFile("../static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	shell, asset := requireDashboardScript(t, InjectBranding(raw))
	const maxShellBytes = 1024 * 1024
	const maxShellPercent = 25
	if len(shell) > maxShellBytes || len(shell)*100 > len(raw)*maxShellPercent {
		t.Fatalf("initial HTML = %d bytes from %d-byte canonical index; want <= %d bytes and <= %d%%",
			len(shell), len(raw), maxShellBytes, maxShellPercent)
	}
	scripts := ExtractInlineScripts(InjectBranding(raw))
	if len(scripts) != 2 || !bytes.Equal(asset.document.raw, scripts[1]) {
		t.Fatal("real main script bytes or script boundary changed")
	}
	retained := ExtractInlineScripts(shell)
	if len(retained) != 2 || !bytes.Equal(retained[0], scripts[0]) {
		t.Fatal("real inline boot script changed")
	}
	for _, global := range []string{
		"window.HIVE_READER", "window.HIVE_KIOSK", "window.HIVE_POPOUT",
		"window.HIVE_DISPLAY", "window.hiveURLWithHash", "window.hiveKioskCTAOn",
	} {
		if !bytes.Contains(retained[0], []byte(global)) ||
			bytes.Index(shell, []byte(global)) > bytes.Index(shell, []byte(asset.scriptTag())) {
			t.Fatalf("ordinary early boot global %q must remain inline before application script", global)
		}
	}
	// Revalidate the actual small shell, not the canonical monolith.
	index := NewIndexDocument(shell)
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; script-src-elem 'self'; script-src-attr 'none'")
	ApplyDocumentScriptSrcElem(rec, shell)
	index.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !bytes.Equal(rec.Body.Bytes(), shell) || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatal("served shell must retain index revalidation semantics")
	}
	policy := rec.Header().Get("Content-Security-Policy")
	for _, script := range retained {
		if !strings.Contains(policy, CSPScriptHash(script)) {
			t.Fatal("served shell CSP must authorize boot and failure listener exactly")
		}
	}
	if !strings.Contains(policy, "script-src-elem 'self' ") ||
		!strings.Contains(policy, "script-src-attr 'none'") || strings.Contains(policy, "unsafe-inline") {
		t.Fatal("external script source or event-handler CSP boundary changed")
	}
	req := httptest.NewRequest(http.MethodHead, "/index.html", nil)
	req.Header.Set("If-None-Match", rec.Header().Get("ETag"))
	rec = httptest.NewRecorder()
	index.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatal("shell conditional HEAD must return an empty 304")
	}
}

func TestDashboardScriptHTTPRepresentations(t *testing.T) {
	_, asset := requireDashboardScript(t, dashboardScriptFixture())
	var identityETag string
	for _, encoding := range []string{"", "gzip", "gzip;q=0"} {
		t.Run("encoding="+encoding, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, asset.Path(), nil)
			req.Header.Set("Accept-Encoding", encoding)
			rec := httptest.NewRecorder()
			rec.Header().Set("Vary", "Cookie")
			asset.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			for key, want := range map[string]string{
				"Content-Type":           "text/javascript; charset=utf-8",
				"X-Content-Type-Options": "nosniff",
				"Cache-Control":          dashboardScriptCache,
				"Content-Length":         strconv.Itoa(rec.Body.Len()),
				"ETag":                   ETagFor(rec.Body.Bytes()),
			} {
				if got := rec.Header().Get(key); got != want {
					t.Errorf("%s = %q, want %q", key, got, want)
				}
			}
			if got := strings.Join(rec.Header().Values("Vary"), ", "); got != "Cookie, Accept-Encoding" {
				t.Fatalf("Vary = %q, want existing Cookie plus Accept-Encoding", got)
			}
			body := rec.Body.Bytes()
			if encoding == "gzip" {
				if rec.Header().Get("Content-Encoding") != "gzip" {
					t.Fatal("gzip response not labeled")
				}
				zr, err := gzip.NewReader(bytes.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				body, err = io.ReadAll(zr)
				_ = zr.Close()
				if err != nil {
					t.Fatal(err)
				}
				if rec.Header().Get("ETag") == identityETag {
					t.Fatal("gzip and identity must have distinct strong validators")
				}
			} else {
				identityETag = rec.Header().Get("ETag")
				if rec.Header().Get("Content-Encoding") != "" {
					t.Fatal("identity representation labeled as compressed")
				}
			}
			if !bytes.Equal(body, asset.document.raw) {
				t.Fatal("served main script bytes changed")
			}
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				head := httptest.NewRequest(method, asset.Path(), nil)
				head.Header.Set("Accept-Encoding", encoding)
				if method == http.MethodHead {
					out := httptest.NewRecorder()
					asset.ServeHTTP(out, head)
					if out.Code != http.StatusOK || out.Body.Len() != 0 ||
						out.Header().Get("Content-Length") != rec.Header().Get("Content-Length") {
						t.Fatal("HEAD must advertise GET length with no body")
					}
				}
				for _, validator := range []string{
					rec.Header().Get("ETag"), "W/" + rec.Header().Get("ETag"),
					`"stale", ` + rec.Header().Get("ETag"), "*",
				} {
					head.Header.Set("If-None-Match", validator)
					out := httptest.NewRecorder()
					asset.ServeHTTP(out, head)
					if out.Code != http.StatusNotModified || out.Body.Len() != 0 ||
						out.Header().Get("Cache-Control") != dashboardScriptCache ||
						out.Header().Get("ETag") != rec.Header().Get("ETag") ||
						out.Header().Get("Vary") != "Accept-Encoding" ||
						out.Header().Get("Content-Length") != "" {
						t.Fatalf("%s conditional response lost cache metadata or carried body: %+v", method, out)
					}
				}
			}
			miss := httptest.NewRequest(http.MethodGet, asset.Path(), nil)
			miss.Header.Set("Accept-Encoding", encoding)
			miss.Header.Set("If-None-Match", `"stale"`)
			out := httptest.NewRecorder()
			asset.ServeHTTP(out, miss)
			if out.Code != http.StatusOK || out.Body.Len() == 0 {
				t.Fatal("stale validator must receive the selected full representation")
			}
		})
	}
}

func TestDashboardScriptOnlyServesItsExactPath(t *testing.T) {
	_, asset := requireDashboardScript(t, dashboardScriptFixture())
	for _, path := range []string{"/", "/index.html", "/assets/", asset.Path() + "/extra", "/assets/../server.go"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("If-None-Match", "*")
		rec := httptest.NewRecorder()
		asset.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound || rec.Header().Get("ETag") != "" ||
			strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
			t.Fatalf("path %q served or cached an asset: %+v", path, rec)
		}
	}

	req := httptest.NewRequest(http.MethodPost, asset.Path(), nil)
	req.Header.Set("If-None-Match", "*")
	rec := httptest.NewRecorder()
	asset.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatal("asset must reject writes before evaluating validators")
	}
}

func TestDashboardScriptLiteralAssetRoute(t *testing.T) {
	const pattern = "GET /assets/{script}"
	server, err := os.ReadFile("../server.go")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(server, []byte("s.mux.Handle("+strconv.Quote(pattern)+", mainScript)")) {
		t.Fatal("production asset route must remain a literal pattern discoverable by the API parity guard")
	}
	_, asset := requireDashboardScript(t, dashboardScriptFixture())
	mux := http.NewServeMux()
	mux.Handle(pattern, asset)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		req := httptest.NewRequest(method, asset.Path(), nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("ETag") == "" {
			t.Fatalf("%s current asset: status=%d, headers=%v", method, rec.Code, rec.Header())
		}
		if method == http.MethodHead && rec.Body.Len() != 0 {
			t.Fatal("HEAD through the literal route must not carry a body")
		}
		req.Header.Set("If-None-Match", rec.Header().Get("ETag"))
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Fatalf("%s current asset revalidation: status=%d, body=%d bytes", method, rec.Code, rec.Body.Len())
		}
	}
	for _, path := range []string{
		"/assets/dashboard-main." + strings.Repeat("0", hex.EncodedLen(sha256.Size)) + ".js",
		asset.Path() + ".extra", "/assets/server.go",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("If-None-Match", "*")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound || rec.Header().Get("ETag") != "" ||
			strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
			t.Fatalf("nonmatching asset path %q must be rejected before validators: status=%d, headers=%v",
				path, rec.Code, rec.Header())
		}
	}
	for _, path := range []string{"/", "/index.html", "/tokens.css", "/assets/nested/file.js"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusTeapot {
			t.Fatalf("path %q escaped its existing fallback route: status=%d", path, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, asset.Path(), nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST asset: status=%d, want 405", rec.Code)
	}
}

func TestDashboardScriptFailureBootstrap(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required for the bootstrap behavior regression")
	}
	scripts := ExtractInlineScripts([]byte(dashboardScriptBootstrap))
	if len(scripts) != 1 {
		t.Fatal("expected exactly one trusted recovery bootstrap")
	}
	const harness = `
	const assert = require('node:assert/strict');
	const vm = require('node:vm');
	const source = require('node:fs').readFileSync(0, 'utf8');
	const settle = async () => { for (let i = 0; i < 8; i++) await new Promise(resolve => setImmediate(resolve)); };
	const pageOf = build => '<script id="hive-dashboard-main-script" defer src="/assets/dashboard-main.' + build + '.js" integrity="x"></script>';
	const MINUTE = 60000;
	// One browser tab: the store and the clock outlive a reload.
	function tab() {
	  return {now: 1e12, store: {}, reloads: 0, asked: [], pods: [null], noStore: false};
	}
	// One page load of build. Each request is answered by the next pod: {page,
	// script}, the build whose page and whose script it has; null answers 503.
	function load(t, build = 'old') {
	  const onWindow = {}, onDocument = {}, byId = {}, timers = [];
	  function element(tag) {
	    const el = {tag, attrs: {}, events: {}, children: [],
	      setAttribute(name, value) { this.attrs[name] = value; },
	      getClientRects: () => [{}],
	      appendChild(child) { this.children.push(child); if (child.id) byId[child.id] = child; },
	      remove() { delete byId[this.id]; },
	      addEventListener(type, fn) { this.events[type] = fn; },
	      focus() { this.focused = true; }, showModal() { this.modal = true; }
	    };
	    return el;
	  }
	  const listen = on => ({
	    addEventListener(type, fn, capture) { assert.equal(capture, true); on[type] = fn; },
	    removeEventListener(type, fn, capture) { assert.equal(capture, true); assert.equal(on[type], fn); delete on[type]; }
	  });
	  const root = byId['hive-dashboard-root'] = element('main');
	  const animation = byId['oc-navbar-upgrade'] = Object.assign(element('button'), {hidden: true, title: ''});
	  const main = byId['hive-dashboard-main-script'] = {id: 'hive-dashboard-main-script', src: 'https://hive.example/assets/dashboard-main.' + build + '.js'};
	  const window = Object.assign(listen(onWindow), {location: {reload() { t.reloads++; }}});
	  const document = Object.assign(listen(onDocument), {getElementById: id => byId[id] || null, createElement: element, body: element('body')});
	  vm.runInNewContext(source, {window, document, AbortSignal, Date: {now: () => t.now},
	    setTimeout(fn, ms) { timers.push({fn, ms}); },
	    fetch: async url => {
	      const pod = t.pods[t.asked.length % t.pods.length];
	      t.asked.push(url);
	      if (!pod) return {ok: false};
	      if (url === '/') return {ok: true, text: async () => pageOf(pod.page)};
	      return {ok: url === '/assets/dashboard-main.' + pod.script + '.js'};
	    },
	    sessionStorage: {
	      getItem(k) { if (t.noStore) throw new Error('denied'); return t.store[k] ?? null; },
	      setItem(k, v) { if (t.noStore) throw new Error('denied'); t.store[k] = String(v); },
	      removeItem(k) { delete t.store[k]; }}});
	  return {root, animation, timers, window, onWindow, onDocument,
	    // The browser: an element's error event reaches window, its load event
	    // only document. An uncaught error is dispatched on window.
	    missing() { onWindow.error({target: main}); },
	    throws(src) { if (onWindow.error) onWindow.error({target: window, filename: src || main.src}); },
	    loaded() { if (onDocument.load) onDocument.load({target: main}); },
	    // The upgrade animation in the top bar: its hover text while it runs.
	    shows: () => (animation.hidden ? '' : animation.title),
	    block: () => byId['hive-dashboard-load-error'],
	    async turn() { const timer = timers.shift(); t.now += timer.ms; timer.fn(); await settle(); return timer.ms; }};
	}
	const older = {page: 'old', script: 'old'}, newer = {page: 'new', script: 'new'};
	(async () => {
	  // The reported defect: an error in a dashboard that has loaded.
	  let t = tab(), p = load(t);
	  p.loaded();
	  p.throws();
	  assert.equal(p.block(), undefined, 'an error in a working dashboard must not replace it');
	  assert.equal(p.shows(), '');
	  assert.deepEqual(p.root.attrs, {});
	  assert.deepEqual([Object.keys(p.onWindow), Object.keys(p.onDocument)], [[], []], 'both listeners are gone once the script has loaded');

	  // Loading during a 503 window, then a rollout with two builds.
	  t = tab(); p = load(t);
	  p.throws('https://hive.example/other.js');
	  assert.equal(p.shows(), '', 'an unrelated script does not matter');
	  p.missing();
	  assert.equal(p.shows(), 'Hive is restarting, reconnecting (attempt 1)');
	  assert.ok('inert' in p.root.attrs && !p.root.hidden, 'the page stays, and cannot be used');
	  const waits = [];
	  for (let i = 0; i < 6; i++) waits.push(await p.turn());
	  assert.deepEqual(waits, [1000, 2000, 4000, 8000, 15000, 15000]);
	  assert.equal(p.shows(), 'Hive is restarting, reconnecting (attempt 6)');
	  t.asked.length = 0; t.pods = [older, newer];
	  await p.turn();
	  assert.deepEqual(t.asked, ['/', '/assets/dashboard-main.old.js']);
	  assert.equal(t.reloads, 0, 'the page and the script are not from one build');
	  t.pods = [newer];
	  await p.turn();
	  assert.equal(t.reloads, 1, 'a reload without a click');
	  assert.equal(p.timers.length, 0, 'and one only');
	  assert.equal(p.block(), undefined, 'no block for an ordinary restart');
	  p = load(t, 'new'); p.loaded();
	  assert.deepEqual(t.store, {}, 'the count starts again');
	  assert.equal(t.reloads, 1);

	  // The hive stays down: no reload at all, the block after five minutes, and
	  // the page still comes back by itself.
	  t = tab(); p = load(t);
	  p.missing();
	  const since = t.now;
	  while (t.now - since < 4.5 * MINUTE) await p.turn();
	  assert.equal(p.block(), undefined);
	  while (t.now - since < 6 * MINUTE) await p.turn();
	  assert.equal(t.reloads, 0);
	  assert.equal(p.block().attrs.role, 'alertdialog');
	  assert.equal(p.block().modal, true);
	  assert.match(p.block().children[0].textContent, /could not finish loading/);
	  assert.match(p.block().children[1].textContent, /contact your hive operator/);
	  const button = p.block().children[2];
	  assert.equal(button.focused, true);
	  let prevented = false;
	  p.block().events.cancel({preventDefault() { prevented = true; }});
	  assert.equal(prevented, true);
	  t.pods = [older];
	  await p.turn();
	  assert.equal(t.reloads, 1);
	  button.events.click();
	  assert.equal(t.reloads, 2);

	  // The script is announced and never arrives: the reloads are counted
	  // across page loads, spaced out, and end.
	  t = tab(); t.pods = [older];
	  const gaps = [];
	  for (let i = 0; i < 10; i++) { p = load(t); p.missing(); gaps.push(await p.turn()); }
	  assert.deepEqual(gaps.slice(0, 6), [1000, 2000, 4000, 8000, 15000, 15000]);
	  assert.equal(t.reloads, 10);
	  p = load(t); p.missing(); await p.turn(); await p.turn();
	  assert.equal(t.reloads, 10, 'no reload loop');
	  assert.ok(p.block());

	  // A script that throws while loading: once more, then the block, until
	  // another build is served.
	  t = tab(); t.pods = [older];
	  p = load(t); p.throws(); await p.turn();
	  assert.equal(t.reloads, 1);
	  p = load(t); p.throws();
	  assert.ok(p.block());
	  await p.turn();
	  assert.equal(t.reloads, 1);
	  t.pods = [newer];
	  await p.turn();
	  assert.equal(t.reloads, 2);

	  // Without session storage nothing counts the reloads, so there are none.
	  t = tab(); t.noStore = true; t.pods = [older];
	  p = load(t); p.missing(); await p.turn();
	  assert.equal(t.reloads, 0);
	  assert.ok(p.block());
	})().catch(err => { console.error(err); process.exit(1); });
	`
	cmd := exec.Command(node, "-e", harness)
	cmd.Stdin = bytes.NewReader(scripts[0])
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bootstrap behavior regression failed: %v\n%s", err, out)
	}
}
