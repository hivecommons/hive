package dashboard

import (
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/dashboard/webstatic"
)

// Agent-first GUI canvas (hivecommons/hive#23416, phase 1).
//
// The /ask page is the RFC's front door: a natural-language ask bar
// (typed or spoken) whose answers and generated views land on a canvas
// of composable cards instead of sending the user hunting through the
// classic dashboard. The classic dashboard stays at / as the fallback
// for browsing and audit; it is not replaced here.
//
// The canvas speaks a closed component catalog — the phase-1 slice of
// the RFC's A2UI sketch. A component is plain data with a type from a
// fixed vocabulary (stat, table, text, link; config proposals render as a
// separate diff card, not a catalog component); the page renders
// every field with textContent, never as HTML, and ignores unknown
// types. Narrowing the catalog now keeps the sandboxing question the
// RFC leaves open small: nothing the agent side emits can inject
// markup, scripts, or arbitrary UI into the page.
//
// Answers come from the existing Hive Chat endpoint (POST /api/chat):
// grounded read answers and config proposals. A config proposal
// renders here as a diff card and applies only through its own explicit
// Apply click, through the same checked endpoint the chat card uses —
// typing or speaking a request never applies a write. Read actions are
// free; writes show the exact before → after change and confirm first;
// secrets are never part of a component (the health projection below
// carries only agent name, state, backend and model, the same fields
// /api/status summary already serves).

// canvasComponent is one card in the closed catalog.
type canvasComponent struct {
	Type    string     `json:"type"`
	Title   string     `json:"title,omitempty"`
	Label   string     `json:"label,omitempty"`
	Value   string     `json:"value,omitempty"`
	Hint    string     `json:"hint,omitempty"`
	Text    string     `json:"text,omitempty"`
	URL     string     `json:"url,omitempty"`
	Columns []string   `json:"columns,omitempty"`
	Rows    [][]string `json:"rows,omitempty"`
}

// canvasAttentionRowCap bounds the attention table so a hive with many
// stopped agents cannot push an unbounded payload at the canvas.
const canvasAttentionRowCap = 50

// canvasAgentClass buckets one agent for the health canvas, following
// pkg/tui/agent_state.go (liveAgentState/agentSessionDown):
//
//   - on-demand overrides paused (paused := Paused && !OnDemand);
//   - a sandboxed agent has no session between kicks (State "idle"), so it
//     is up unless its last run's health is failed, node_unhealthy or
//     overdue — never "stopped" merely for waiting between kicks;
//   - starting agents are neither down nor held.
//
// Canvas-specific folding, where this differs from the TUI on purpose:
// on-demand counts as held instead of its own state, and the Paused stat
// counts effective paused (above), not the raw flag. running, starting
// and held are disjoint, so Stopped = total-running-starting-held >= 0.
func canvasAgentClass(a FrontendAgent) (running, starting, held, attn bool) {
	running = strings.EqualFold(strings.TrimSpace(a.State), "running")
	// Sandboxed agents have no session between kicks (State is "idle");
	// judge them by the last run's health, as agentSessionDown does.
	if run := a.SandboxRun; a.Sandboxed && run != nil && run.Health != "" {
		running = run.Health != SandboxHealthFailed &&
			run.Health != SandboxHealthNodeUnhealthy &&
			run.Health != SandboxHealthOverdue
	}
	paused := a.Paused && !a.OnDemand
	starting = a.Starting && !running
	held = !running && !a.Starting && !paused &&
		(a.OffByCadence || a.UnscheduledInMode || a.OnDemand)
	attn = a.NeedsLogin || paused || (!a.Starting && !running && !held)
	return
}

// canvasSandboxDownLabel is the short label sandboxDownLabel gives in
// pkg/tui/agent_state.go, for a sandboxed agent whose last run explains
// why it is down. A down sandboxed agent's State is "idle" between kicks,
// so the attention row shows this reason instead of a healthy-sounding
// state. Empty when the last run does not explain the downtime.
func canvasSandboxDownLabel(a FrontendAgent) string {
	run := a.SandboxRun
	if !a.Sandboxed || run == nil || run.Health == "" {
		return ""
	}
	switch run.Health {
	case SandboxHealthNodeUnhealthy:
		return "node unhealthy"
	case SandboxHealthOverdue:
		return "run overdue"
	case SandboxHealthFailed:
		switch {
		case run.FailReason == "waiting_for_node":
			return "no node"
		case run.FailReason == "setup_failed":
			return "setup failed"
		case run.TimedOut:
			return "run timed out"
		default:
			return "run failed"
		}
	}
	return ""
}

// buildHealthCanvas projects the current status snapshot onto the
// catalog: stat cards for the headline counts plus a table of the
// agents that need attention. Pure and deterministic (rows sorted by
// agent name) so the page can cache and diff it like any other view.
func buildHealthCanvas(status *StatusPayload) []canvasComponent {
	if status == nil {
		return nil
	}
	var running, needsLogin, paused, starting, held int
	type attention struct{ name, state, backend, model string }
	var rows []attention
	for _, a := range status.Agents {
		isRunning, isStarting, heldByMode, attn := canvasAgentClass(a)
		if isRunning {
			running++
		}
		if a.NeedsLogin {
			needsLogin++
		}
		if a.Paused && !a.OnDemand {
			paused++
		}
		if isStarting {
			starting++
		}
		if heldByMode {
			held++
		}
		if !attn {
			continue
		}
		state := a.State
		sandboxLabel := ""
		if a.Sandboxed && !isRunning {
			sandboxLabel = canvasSandboxDownLabel(a)
		}
		switch {
		case a.NeedsLogin:
			state = "needs login"
		case sandboxLabel != "":
			state = sandboxLabel
		case a.Paused && !a.OnDemand:
			state = "paused"
		}
		rows = append(rows, attention{a.Name, state, a.CLI, a.Model})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].name < rows[j].name })

	out := []canvasComponent{
		{Type: "stat", Title: "Health", Label: "Agents running",
			Value: fmt.Sprintf("%d/%d", running, len(status.Agents))},
		{Type: "stat", Label: "Stopped", Value: fmt.Sprintf("%d", len(status.Agents)-running-starting-held)},
		{Type: "stat", Label: "Starting", Value: fmt.Sprintf("%d", starting)},
		{Type: "stat", Label: "Held by schedule", Value: fmt.Sprintf("%d", held)},
		{Type: "stat", Label: "Needs login", Value: fmt.Sprintf("%d", needsLogin)},
		{Type: "stat", Label: "Paused", Value: fmt.Sprintf("%d", paused)},
	}
	if mode := strings.TrimSpace(status.Governor.Mode); mode != "" {
		out = append(out, canvasComponent{Type: "stat", Label: "Governor", Value: mode})
	}
	if len(rows) > 0 {
		if len(rows) > canvasAttentionRowCap {
			rows = rows[:canvasAttentionRowCap]
		}
		table := canvasComponent{
			Type:    "table",
			Title:   "Agents needing attention",
			Columns: []string{"Agent", "State", "Backend", "Model"},
		}
		for _, r := range rows {
			table.Rows = append(table.Rows, []string{r.name, r.state, r.backend, r.model})
		}
		out = append(out, table)
	}
	return out
}

// handleCanvasHealth serves the health view as canvas components:
// GET /api/canvas/health. Read-only; registered on the same mux as
// /api/status summary, so it sits behind the same authentication.
func (s *Server) handleCanvasHealth(w http.ResponseWriter, r *http.Request) {
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"no data yet"}`))
		return
	}
	jsonResponse(w, map[string]any{
		"timestamp":  status.Timestamp,
		"components": buildHealthCanvas(status),
	})
}

// handleAgentCanvasPage serves the agent-first front page at GET /ask.
// The document is a fixed constant, so it could join the startup hash
// set; it uses the per-response webstatic.ApplyDocumentScriptSrcElem
// path (built for rendered documents like /snapshot and /contribute)
// so its hash stays pinned by TestDynamicHTMLHandlersStampDocumentCSP.
func (s *Server) handleAgentCanvasPage(w http.ResponseWriter, r *http.Request) {
	doc := []byte(agentCanvasPageHTML)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	webstatic.ApplyDocumentScriptSrcElem(w, doc)
	_, _ = w.Write(doc)
}

const agentCanvasPageHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Hive — Ask</title>
<style>
:root{color-scheme:dark light}
body{font-family:system-ui,sans-serif;margin:0;background:#0a0a0a;color:#e6edf3}
main{max-width:1100px;margin:0 auto;padding:24px 16px 64px}
h1{font-size:1.4rem;margin:0 0 4px}
.sub{color:#8b949e;margin:0 0 16px}
.sub a{color:#58a6ff}
#agent-canvas-ask-form{display:flex;gap:8px;flex-wrap:wrap;margin:16px 0}
#agent-canvas-ask-input{flex:1 1 320px;padding:12px;border-radius:8px;border:1px solid #30363d;background:#0d1117;color:inherit;font-size:1rem}
button{padding:10px 16px;border-radius:8px;border:1px solid #30363d;background:#21262d;color:inherit;cursor:pointer}
button:disabled{opacity:.45;cursor:not-allowed}
.suggestions{display:flex;gap:8px;flex-wrap:wrap;margin:0 0 20px}
.suggestions button{background:transparent;color:#58a6ff}
#agent-canvas-grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(240px,1fr));gap:12px}
.card{border:1px solid #30363d;border-radius:8px;padding:14px;background:#0d1117;overflow-wrap:anywhere}
.card h2{font-size:.95rem;margin:0 0 8px}
.card .value{font-size:1.6rem;font-weight:600}
.card .hint,.card .meta{color:#8b949e;font-size:.85rem}
.card table{border-collapse:collapse;width:100%;font-size:.9rem}
.card th,.card td{border-bottom:1px solid #21262d;padding:4px 6px;text-align:left}
.card .pin{float:right;background:transparent;border:none;color:#58a6ff;padding:2px 4px}
.diff-old{color:#f85149;text-decoration:line-through}
.diff-new{color:#3fb950}
#agent-canvas-saved{margin-top:32px}
#agent-canvas-status{color:#8b949e;min-height:1.2em}
</style>
</head>
<body>
<main>
<h1>🐝 Ask Hive</h1>
<p class="sub">Ask by typing or speaking. Answers and reports appear as cards below.
Prefer the classic layout? <a href="/">Open the dashboard</a>.</p>

<form id="agent-canvas-ask-form">
<input id="agent-canvas-ask-input" type="text" autocomplete="off"
  placeholder="Are my hives healthy? Switch internal lanes to agy hydrogen…">
<button id="agent-canvas-ask-submit" type="submit">Ask</button>
<button id="agent-canvas-voice-btn" type="button" title="Voice input">🎙 Speak</button>
</form>

<div class="suggestions">
<button type="button" data-prompt="Are my hives healthy?">Are my hives healthy?</button>
<button type="button" data-prompt="Show CI queue by repo last 24h">CI queue by repo, last 24h</button>
<button type="button" data-prompt="Why is this hive not listed publicly in the directory?">Why isn't this hive listed publicly?</button>
</div>

<p id="agent-canvas-status" role="status"></p>

<section aria-label="Canvas">
<div id="agent-canvas-grid"></div>
</section>

<section id="agent-canvas-saved" aria-label="Saved views">
<h2>Saved views</h2>
<div id="agent-canvas-saved-grid"></div>
<p class="meta">Pinned cards live in this browser only.</p>
</section>
</main>

<script>
(function () {
  'use strict';
  var grid = document.getElementById('agent-canvas-grid');
  var savedGrid = document.getElementById('agent-canvas-saved-grid');
  var statusEl = document.getElementById('agent-canvas-status');
  var input = document.getElementById('agent-canvas-ask-input');
  var form = document.getElementById('agent-canvas-ask-form');
  var voiceBtn = document.getElementById('agent-canvas-voice-btn');
  var PINNED_KEY = 'hive-canvas-pinned';
  var history = [];

  function authHeaders(extra) {
    var h = { 'Content-Type': 'application/json' };
    var t = localStorage.getItem('hive-token');
    if (t) h['Authorization'] = 'Bearer ' + t;
    return Object.assign(h, extra || {});
  }
  function setStatus(msg) { statusEl.textContent = msg || ''; }
  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text != null) n.textContent = String(text);
    return n;
  }
  function pinnedCards() {
    try { return JSON.parse(localStorage.getItem(PINNED_KEY) || '[]'); }
    catch (e) { return []; }
  }
  function savePinned(cards) {
    try { localStorage.setItem(PINNED_KEY, JSON.stringify(cards)); } catch (e) {}
  }
  function addPinButton(card, title, bodyText, comp) {
    var pin = el('button', 'pin', 'Pin');
    pin.type = 'button';
    pin.addEventListener('click', function () {
      var cards = pinnedCards();
      cards.push({ title: title, text: bodyText, component: comp });
      savePinned(cards);
      renderSaved();
    });
    card.appendChild(pin);
  }
  function renderSaved() {
    savedGrid.textContent = '';
    pinnedCards().forEach(function (c, i) {
      var unpin = el('button', 'pin', 'Unpin');
      unpin.type = 'button';
      unpin.addEventListener('click', function () {
        var cards = pinnedCards();
        cards.splice(i, 1);
        savePinned(cards);
        renderSaved();
      });
      if (c.component && typeof c.component === 'object') {
        var rescued = renderComponent(c.component, true);
        if (rescued) {
          rescued.appendChild(unpin);
          savedGrid.appendChild(rescued);
          return;
        }
      }
      var card = el('article', 'card');
      card.appendChild(el('h2', null, c.title || 'Saved card'));
      card.appendChild(el('p', null, c.text || ''));
      card.appendChild(unpin);
      savedGrid.appendChild(card);
    });
  }

  // Closed catalog renderer: stat | table | text | link. Unknown types
  // are dropped, and every value is set via textContent.
  function renderComponent(c, skipPin) {
    if (!c || typeof c !== 'object') return null;
    var card = el('article', 'card');
    if (c.title) card.appendChild(el('h2', null, c.title));
    var bodyText = '';
    if (c.type === 'stat') {
      if (c.label) card.appendChild(el('div', 'meta', c.label));
      card.appendChild(el('div', 'value', c.value || ''));
      if (c.hint) card.appendChild(el('div', 'hint', c.hint));
      bodyText = (c.label || '') + ': ' + (c.value || '');
    } else if (c.type === 'table') {
      var table = document.createElement('table');
      var cols = Array.isArray(c.columns) ? c.columns : [];
      var head = document.createElement('tr');
      cols.forEach(function (name) { head.appendChild(el('th', null, name)); });
      table.appendChild(head);
      (Array.isArray(c.rows) ? c.rows : []).forEach(function (row) {
        var tr = document.createElement('tr');
        (Array.isArray(row) ? row : []).forEach(function (cell) {
          tr.appendChild(el('td', null, cell));
        });
        table.appendChild(tr);
      });
      card.appendChild(table);
      bodyText = (c.title || 'Table') + ': ' + (Array.isArray(c.rows) ? c.rows.length : 0) + ' rows';
    } else if (c.type === 'text') {
      card.appendChild(el('p', null, c.text || ''));
      bodyText = c.text || '';
    } else if (c.type === 'link') {
      var a = el('a', null, c.label || c.url || '');
      a.href = /^(https?:|\/)/i.test(String(c.url || '')) ? String(c.url) : '#';
      card.appendChild(a);
      bodyText = c.url || '';
    } else {
      return null;
    }
    if (!skipPin) addPinButton(card, c.title || c.label || c.type, bodyText, c);
    return card;
  }

  function renderAnswerCard(answer) {
    var comp = { type: 'text', title: 'Answer', text: answer };
    var card = renderComponent(comp);
    if (card) grid.prepend(card);
    return card;
  }

  // Diff/confirm card for a chat config proposal. Applying is the only
  // write path and happens only on this explicit click, through the
  // same checked endpoint the dashboard chat card uses.
  function renderProposalCard(p) {
    var card = el('article', 'card');
    card.appendChild(el('h2', null, 'Proposed change'));
    var who = el('div', null, '');
    who.appendChild(el('strong', null, p.agent || ''));
    who.appendChild(document.createTextNode(
      ': ' + (p.section || '') + ' · ' + (p.field || '')));
    card.appendChild(who);
    var diff = el('div', null, '');
    diff.appendChild(el('code', 'diff-old', p.before || '(unset)'));
    diff.appendChild(document.createTextNode(' → '));
    diff.appendChild(el('code', 'diff-new', p.after || '(unset)'));
    card.appendChild(diff);
    if (p.effect) card.appendChild(el('div', 'meta', p.effect));
    if (p.why) card.appendChild(el('div', 'meta', p.why));
    var actions = el('div', null, '');
    var apply = el('button', null, 'Apply');
    var dismiss = el('button', null, 'Dismiss');
    apply.type = 'button'; dismiss.type = 'button';
    apply.addEventListener('click', async function () {
      apply.disabled = true; dismiss.disabled = true;
      try {
        var res = await fetch('/api/config/agent/' +
          encodeURIComponent(String(p.agent || '')) + '/' +
          encodeURIComponent(String(p.section || '')), {
          method: 'PUT',
          headers: authHeaders({ 'X-Hive-Chat-Proposal': String(p.id || '') }),
          body: JSON.stringify((p.body && typeof p.body === 'object') ? p.body : {})
        });
        var data = await res.json().catch(function () { return {}; });
        if (res.ok) {
          actions.textContent = data.restart_error
            ? 'Saved; restart failed. Restart the agent to pick it up.' : 'Applied.';
        } else if (res.status === 409) {
          actions.textContent = 'Not applied: ' + (data.error || 'stale proposal') + '. Ask again.';
        } else {
          setStatus('Apply failed: ' + (data.error || ('HTTP ' + res.status)));
          apply.disabled = false; dismiss.disabled = false;
        }
      } catch (e) {
        actions.textContent = 'Not applied: network error.';
        apply.disabled = false; dismiss.disabled = false;
      }
    });
    dismiss.addEventListener('click', async function () {
      dismiss.disabled = true;
      try {
        await fetch('/api/chat/config-proposals/' +
          encodeURIComponent(String(p.id || '')) + '/decline',
          { method: 'POST', headers: authHeaders() });
      } catch (e) { /* the proposal expires on its own */ }
      actions.textContent = 'Dismissed.';
    });
    actions.appendChild(document.createTextNode(' '));
    actions.appendChild(apply);
    actions.appendChild(document.createTextNode(' '));
    actions.appendChild(dismiss);
    card.appendChild(actions);
    grid.prepend(card);
  }

  async function ask(q) {
    setStatus('Asking…');
    var res = await fetch('/api/chat', {
      method: 'POST',
      headers: authHeaders(),
      body: JSON.stringify({ query: q, history: history.slice(-10) })
    });
    var data = await res.json().catch(function () { return {}; });
    if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
    history.push({ role: 'user', text: q });
    if (!data.answer && data.accepted) {
      renderAnswerCard('Sent to Hive Chat (#' + data.seq + '); open the dashboard chat for the reply.');
    }
    if (data.answer) {
      history.push({ role: 'assistant', text: String(data.answer) });
      renderAnswerCard(String(data.answer));
    }
    if (data.config_proposal && typeof data.config_proposal === 'object') {
      renderProposalCard(data.config_proposal);
    }
    setStatus('');
  }

  form.addEventListener('submit', function (ev) {
    ev.preventDefault();
    var q = input.value.trim();
    if (!q) return;
    input.value = '';
    ask(q).catch(function (e) { setStatus('Ask failed: ' + e.message); });
  });

  document.querySelectorAll('.suggestions button').forEach(function (b) {
    b.addEventListener('click', function () {
      ask(b.getAttribute('data-prompt'))
        .catch(function (e) { setStatus('Ask failed: ' + e.message); });
    });
  });

  // Voice input via the Web Speech API when the browser offers it;
  // the button disables itself otherwise, so typing always works.
  var Ctor = window.SpeechRecognition || window.webkitSpeechRecognition || null;
  if (!Ctor) {
    voiceBtn.disabled = true;
    voiceBtn.title = 'Voice input is not supported in this browser';
  } else {
    var recog = null;
    voiceBtn.addEventListener('click', function () {
      if (recog) { recog.stop(); return; }
      recog = new Ctor();
      recog.lang = document.documentElement.lang || 'en-US';
      recog.interimResults = false;
      recog.onresult = function (ev) {
        var text = '';
        for (var i = 0; i < ev.results.length; i++) {
          if (ev.results[i].isFinal) text += ev.results[i][0].transcript;
        }
        recog = null;
        voiceBtn.textContent = '🎙 Speak';
        text = text.trim();
        if (text) {
          input.value = text;
          ask(text).catch(function (e) { setStatus('Ask failed: ' + e.message); });
        }
      };
      recog.onerror = function () {
        recog = null;
        voiceBtn.textContent = '🎙 Speak';
        setStatus('Voice input failed; typing still works.');
      };
      recog.onend = function () {
        if (recog) { recog = null; voiceBtn.textContent = '🎙 Speak'; }
      };
      voiceBtn.textContent = '⏹ Stop';
      try { recog.start(); }
      catch (e) { recog = null; voiceBtn.textContent = '🎙 Speak'; }
    });
  }

  async function loadHealth() {
    try {
      var res = await fetch('/api/canvas/health', { headers: authHeaders() });
      var data = await res.json().catch(function () { return {}; });
      if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
      (Array.isArray(data.components) ? data.components : []).forEach(function (c) {
        var card = renderComponent(c);
        if (card) grid.appendChild(card);
      });
    } catch (e) {
      var card = renderComponent({
        type: 'text', title: 'Health view unavailable', text: String(e.message || e)
      });
      if (card) grid.appendChild(card);
    }
  }

  renderSaved();
  loadHealth();
})();
</script>
</body>
</html>
`
