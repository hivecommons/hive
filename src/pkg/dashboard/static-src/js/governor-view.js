    const RUN_STALL_THRESHOLD_MS = 60 * 60 * 1000;
    const RUN_ACTIVITY_WARN_MS = 90 * 1000;
    const RUN_ACTIVITY_STALL_MS = 5 * 60 * 1000;

    function dashboardRunsFromStatus(data) {
      if (!data || !Object.prototype.hasOwnProperty.call(data, 'runs')) return null;
      const runs = Array.isArray(data.runs) ? data.runs.slice() : [];
      // runHistory (#8349) is the bounded finished-run block; each entry
      // carries an outcome so renderRuns files it under "Run history".
      // Absent on a spoke that could not project runs: nothing is invented.
      const history = data.runHistory && Array.isArray(data.runHistory.recent) ? data.runHistory.recent : [];
      const live = new Set(runs.map(r => r && r.key));
      history.forEach(run => { if (run && run.key && !live.has(run.key)) runs.push(run); });
      return runs;
    }

    function runDateMs(value) {
      if (!value) return 0;
      const ms = new Date(value).getTime();
      return Number.isFinite(ms) ? ms : 0;
    }

    function formatRunDurationSince(value) {
      const ms = runDateMs(value);
      if (!ms) return '—';
      const age = Math.max(0, Date.now() - ms);
      const mins = Math.floor(age / 60000);
      if (mins < 1) return '<1m';
      if (mins < 60) return mins + 'm';
      const hours = Math.floor(mins / 60);
      if (hours < 48) return hours + 'h ' + (mins % 60) + 'm';
      return Math.floor(hours / 24) + 'd ' + (hours % 24) + 'h';
    }

    function formatRunPreciseDuration(seconds) {
      seconds = Math.max(0, Math.floor(Number(seconds) || 0));
      const h = Math.floor(seconds / 3600);
      const m = Math.floor((seconds % 3600) / 60);
      const s = seconds % 60;
      if (h > 0) return h + 'h ' + m + 'm ' + s + 's';
      if (m > 0) return m + 'm ' + s + 's';
      return s + 's';
    }

    function runActivityLastLabel(lastMs, agentAlive, heartbeatMs, outputIdleSeconds) {
      if (!lastMs) return { text: 'last activity unknown', cls: 'stall' };
      const ageMs = Math.max(0, Date.now() - lastMs);
      const idleSeconds = Number(outputIdleSeconds);
      const thresholdMs = Number.isFinite(idleSeconds) && idleSeconds > 0 ? idleSeconds * 1000 : ageMs;
      let cls = '';
      let hint = '';
      if (thresholdMs >= RUN_ACTIVITY_STALL_MS) {
        cls = 'stall';
        hint = (agentAlive || heartbeatMs > Date.now() - RUN_ACTIVITY_STALL_MS) ? ' · still held; may be stalled' : ' · may be stalled';
      } else if (thresholdMs >= RUN_ACTIVITY_WARN_MS) {
        cls = 'warn';
      }
      if (agentAlive) hint += ' · agent alive';
      return { text: 'last activity ' + formatRunPreciseDuration(ageMs / 1000) + ' ago' + hint, cls };
    }

    function renderRunActivity(run) {
      const a = run && run.activity;
      if (!a || !a.alive) return run && run.activity_summary ? `<div class="run-activity-line">${escapeHtml(run.activity_summary)}</div>` : '';
      const startedMs = runDateMs(a.stage_started_at || run.stage_started_at);
      const elapsedRaw = Number(a.elapsed_seconds);
      const elapsed = Number.isFinite(elapsedRaw) ? elapsedRaw : (startedMs ? Math.max(0, Math.floor((Date.now() - startedMs) / 1000)) : 0);
      const lastMs = runDateMs(a.last_activity_at);
      const heartbeatMs = runDateMs(a.lease_heartbeat_at);
      const outputAtMs = runDateMs(a.agent_output_at);
      const outputIdleSeconds = Number(a.agent_output_idle_seconds);
      const last = runActivityLastLabel(lastMs, !!a.agent_pid_alive, heartbeatMs, outputIdleSeconds);
      const phase = a.phase || run.stage || 'stage';
      return `<div class="run-live-activity" aria-label="${escapeHtml(phase)} activity">
        <div class="run-live-head"><span class="run-live-dot active" aria-hidden="true"></span><span>${escapeHtml(phase)} · <span data-run-activity-elapsed data-start-ms="${startedMs}" data-rendered-ms="${Date.now()}" data-elapsed-seconds="${elapsed}">${escapeHtml(formatRunPreciseDuration(elapsed))}</span></span></div>
        <div class="run-live-last${last.cls ? ' ' + last.cls : ''}" data-run-activity-last data-last-ms="${lastMs}" data-agent-alive="${a.agent_pid_alive ? '1' : '0'}" data-heartbeat-ms="${heartbeatMs}" data-output-at-ms="${outputAtMs}" data-output-idle-seconds="${Number.isFinite(outputIdleSeconds) ? outputIdleSeconds : ''}">${escapeHtml(last.text)}</div>
        ${a.last_event ? `<div>${escapeHtml(a.last_event)}</div>` : ''}
      </div>`;
    }

    function updateRunActivityTimers() {
      document.querySelectorAll('[data-run-activity-elapsed]').forEach(el => {
        const started = Number(el.getAttribute('data-start-ms')) || 0;
        const rendered = Number(el.getAttribute('data-rendered-ms')) || Date.now();
        const base = Number(el.getAttribute('data-elapsed-seconds')) || 0;
        const elapsed = started ? Math.max(0, Math.floor((Date.now() - started) / 1000)) : base + Math.max(0, Math.floor((Date.now() - rendered) / 1000));
        el.textContent = formatRunPreciseDuration(elapsed);
      });
      document.querySelectorAll('[data-run-activity-last]').forEach(el => {
        const outputAt = Number(el.getAttribute('data-output-at-ms')) || 0;
        const outputIdle = outputAt ? Math.max(0, Math.floor((Date.now() - outputAt) / 1000)) : Number(el.getAttribute('data-output-idle-seconds'));
        const label = runActivityLastLabel(Number(el.getAttribute('data-last-ms')) || 0, el.getAttribute('data-agent-alive') === '1', Number(el.getAttribute('data-heartbeat-ms')) || 0, outputIdle);
        el.textContent = label.text;
        el.classList.toggle('warn', label.cls === 'warn');
        el.classList.toggle('stall', label.cls === 'stall');
      });
    }

    function runCurrentAge(run) {
      return formatRunDurationSince(run.waiting_since || run.stage_started_at);
    }

    function runStageRail(run) {
      const names = ['spec', 'plan', 'implement'];
      const stages = Array.isArray(run.stages) ? run.stages : [];
      return '<div style="display:flex;gap:6px;align-items:center;flex-wrap:wrap">' + names.map(name => {
        const st = stages.find(s => s && s.name === name) || {};
        const lit = run.stage === name || st.status === 'current';
        const done = st.status === 'completed' || st.status === 'observed';
        const color = lit ? 'var(--green)' : done ? 'var(--blue)' : 'var(--muted)';
        const bg = lit ? 'color-mix(in srgb, var(--green) 18%, transparent)' : 'transparent';
        return `<span class="status-badge" style="border-color:${color};color:${color};background:${bg}" title="${escapeHtml(st.receipt || st.status || 'pending')}">${escapeHtml(name)}</span>`;
      }).join('<span style="color:var(--muted)">→</span>') + '</div>';
    }

    function runArtifactLinks(run) {
      const links = [];
      if (run.plan_epic_id) links.push(`<a href="#plan=${encodeURIComponent(run.plan_epic_id)}" data-action="gh3" title="Open plan review">plan ${escapeHtml(run.plan_epic_id)}</a>`);
      if (run.last_receipt) {
        const receipt = String(run.last_receipt);
        if (/^https?:\/\//.test(receipt)) links.push(`<a href="${escapeHtml(receipt)}" target="_blank" rel="noopener">receipt</a>`);
        else links.push(`<span title="${escapeHtml(receipt)}">receipt ${escapeHtml(receipt.slice(0, 18))}${receipt.length > 18 ? '…' : ''}</span>`);
      }
      const observed = (Array.isArray(run.stages) ? run.stages : []).filter(s => s && s.receipt && s.receipt !== run.last_receipt).slice(0, 3);
      for (const st of observed) links.push(`<span title="${escapeHtml(st.receipt)}">${escapeHtml(st.name || 'stage')} artifact</span>`);
      return links.length ? links.join(' · ') : '<span style="color:var(--muted)">No artifacts yet</span>';
    }

    function runMatchesAgent(run, agent) {
      const assignee = String(run.assignee || '').toLowerCase();
      if (!assignee || !agent) return false;
      return [agent.name, agent.id, agent.displayName].filter(Boolean).map(v => String(v).toLowerCase()).includes(assignee);
    }

    function currentRunForAgent(agent) {
      const runs = Array.isArray(window._lastRuns) ? window._lastRuns : [];
      return runs.find(run => runMatchesAgent(run, agent) && run.waiting_on !== 'none');
    }

    function agentCurrentRunRow(agent) {
      const run = currentRunForAgent(agent);
      if (!run) return '<div class="agent-field"><span class="label" title="Run lease currently held by this agent">current run</span><span class="value">—</span></div>';
      const label = run.key || run.title || 'run';
      return `<div class="agent-field"><span class="label" title="Run lease currently held by this agent">current run</span><span class="value"><button class="btn" data-action="openRunDetail" data-arg0="${escapeHtml(run.key)}" style="padding:2px 8px;font-size:0.7rem" title="${escapeHtml(run.title || label)}">${escapeHtml(label)}</button> <span class="status-badge">${escapeHtml(run.stage || 'run')}</span></span></div>`;
    }

    // RUNS_DOC_URL is the one doc the Runs section points at, including from
    // its empty state: the page that says what a run is and which setting
    // starts one.
    const RUNS_DOC_URL = 'https://docs.hivecommons.dev/docs/hive/spektacular-runs';

    // runsEmptyReason says why the Runs grid has nothing to draw, from the
    // same /api/status frame the cards render from:
    //   unconfigured   - status.spektacular is absent. The hub publishes it
    //                    only when a planning engine is enabled
    //                    (runs.spektacular.enabled), so no stage observer is
    //                    installed and no run can be admitted on this hive.
    //   binary-missing - stages are enabled but the engine's CLI probe found
    //                    no binary, so a stage would fail once launched.
    //   idle           - stages are configured; nothing is active right now.
    function runsEmptyReason(status) {
      const spek = status && status.spektacular;
      if (!spek) return 'unconfigured';
      if (spek.present === false) return 'binary-missing';
      return 'idle';
    }

    // runsEmptyStateHtml replaces the bare "No active runs." line: a first-time
    // operator is told what Runs is for, why this hive has none, and where the
    // page that explains it lives.
    function runsEmptyStateHtml(status) {
      const reason = runsEmptyReason(status);
      const line = reason === 'unconfigured'
        ? 'Run stages are not configured on this hive, so no run can start here yet (runs.spektacular.enabled).'
        : reason === 'binary-missing'
          ? 'Run stages are enabled, but the Spektacular CLI was not found on this hive.'
          : 'No active runs right now.';
      return '<div class="runs-empty">'
        + '<div>Runs are long pieces of work Hive carries out in stages on one issue (spec → plan → implement), pausing at checkpoints for your approval.</div>'
        + '<div class="runs-empty-why">' + escapeHtml(line) + '</div>'
        + '<div class="runs-empty-why"><a href="' + RUNS_DOC_URL + '" target="_blank" rel="noopener">How runs work →</a></div>'
        + '</div>';
    }

    // Pure: a run that is over.
    function runIsFinished(run) { return !!run && !!((run.outcome && run.outcome !== 'active') || run.status === 'finished' || run.waiting_on === 'none'); }
    // The Runs count in the left menu, also while the section is away.
    function runsSidebarBadgeSync(runs) {
      const el = document.getElementById('runs-sidebar-badge');
      if (!el) return;
      const active = Array.isArray(runs) ? runs.filter(run => !runIsFinished(run)).length : 0;
      el.style.display = active ? 'inline-flex' : 'none';
      if (Array.isArray(runs)) el.textContent = active;
    }

    function renderRuns(runs) {
      const el = document.getElementById('runs');
      const badge = document.getElementById('runs-summary-badge');
      const sideBadge = document.getElementById('runs-sidebar-badge');
      if (!el) return;
      if (runs === null) {
        setIfChanged(el, '<div class="loading">runs: unknown</div>');
        if (badge) badge.textContent = 'unknown';
        if (sideBadge) sideBadge.style.display = 'none';
        return;
      }
      runs = Array.isArray(runs) ? runs : [];
      const isFinishedRun = (run) => run && ((run.outcome && run.outcome !== 'active') || run.status === 'finished' || run.waiting_on === 'none');
      const activeRuns = runs.filter(run => !isFinishedRun(run));
      const finishedRuns = runs.filter(isFinishedRun);
      const human = activeRuns.filter(r => r && r.waiting_on === 'human').length;
      // "0 active" stays the count; the suffix only says WHY it is zero when
      // the hive has no run stages at all, so a configured-but-quiet hive is
      // never mistaken for a broken one.
      const emptyReason = runsEmptyReason(window._lastStatus || null);
      if (badge) badge.textContent = activeRuns.length + ' active' + (human ? ' · ' + human + ' blocked on human' : '') + (finishedRuns.length ? ' · ' + finishedRuns.length + ' recent' : '') + (!runs.length && emptyReason === 'unconfigured' ? ' · not configured' : '');
      if (sideBadge) { sideBadge.style.display = activeRuns.length ? 'inline-flex' : 'none'; sideBadge.textContent = activeRuns.length; }
      if (!runs.length) {
        setIfChanged(el, runsEmptyStateHtml(window._lastStatus || null));
        return;
      }
      const canApprove = dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      const cards = activeRuns.map(run => {
        const key = run.key || '';
        const waiting = run.waiting_on || 'unknown';
        const waitCls = waiting === 'human' ? 'needs-context' : waiting === 'agent' ? 'done' : '';
        const runGen = run.gen || 0;
        const runStage = run.stage || 'spec';
        const interview = renderSpekInterviewInline(run);
        const checkpointHeld = waiting === 'human' && run.waiting_reason === 'checkpoint_enabled' && (run.plan_epic_id || runStage === 'spec');
        const checkpointLabel = runStage === 'spec' ? 'Spec checkpoint held — review the design before Plan can start.' : 'Plan checkpoint held — review before Implement can start.';
        const actions = canApprove && checkpointHeld
          ? `<div class="campaign-empty"><strong>${escapeHtml(checkpointLabel)}</strong><div class="run-log-actions"><button class="btn" style="color:var(--green)" data-action="runCheckpointAction" data-arg0="${escapeHtml(key)}" data-arg1="${escapeHtml(String(runGen))}" data-arg2="approve">✓ Approve</button><button class="btn" style="color:var(--red)" data-action="runCheckpointAction" data-arg0="${escapeHtml(key)}" data-arg1="${escapeHtml(String(runGen))}" data-arg2="reject">✕ Reject</button><button class="btn" data-action="openRunDetail" data-arg0="${escapeHtml(key)}">Details</button></div></div>`
          : '';
        return `<div class="repo-card" style="min-width:260px">
          <div style="display:flex;justify-content:space-between;gap:8px;align-items:flex-start">
            <div><strong>${escapeHtml(run.title || key || 'run')}</strong><div style="color:var(--muted);font-size:0.75rem">${escapeHtml(key)}${run.repo ? ' · ' + escapeHtml(run.repo) : ''}</div></div>
            <button class="btn" data-action="openRunDetail" data-arg0="${escapeHtml(key)}" style="font-size:0.7rem;padding:3px 8px">detail</button>
          </div>
          <div style="margin-top:10px">${runStageRail(run)}</div>
          ${renderRunActivity(run)}
          <div style="margin-top:10px;display:flex;gap:6px;align-items:center;flex-wrap:wrap">
            <span class="status-badge ${waitCls}" title="Waiting on ${escapeHtml(waiting)}">waiting: ${escapeHtml(waiting)}</span>
            ${run.waiting_reason ? `<span class="status-badge needs-context" title="Waiting reason">${escapeHtml(run.waiting_reason)}</span>` : ''}
            ${run.waiting_reason === 'interview_questions' && run.interview ? `<span class="status-badge needs-context">Spek has ${escapeHtml(String(run.interview.pending || 0))} questions for you</span>` : ''}
            <span class="status-badge" title="${escapeHtml(run.waiting_since || run.stage_started_at || '')}">age ${escapeHtml(runCurrentAge(run))}</span>
            ${run.assignee ? `<span class="status-badge" title="Assignee">${escapeHtml(run.assignee)}</span>` : ''}
          </div>
          ${interview}
          <div style="margin-top:10px;font-size:0.78rem;color:var(--muted)">${runArtifactLinks(run)}</div>
          ${(run.artifact_id || run.artifact_name || run.document_status || run.current_step) ? `<div>${run.artifact_id ? `<span class="status-badge" title="Resolved artifact id">artifact id: ${escapeHtml(run.artifact_id)}</span>` : ''}${run.artifact_name ? `<span class="status-badge" title="Artifact name">artifact: ${escapeHtml(run.artifact_name)}</span>` : ''}${run.document_status ? `<span class="status-badge" title="Spektacular document_status">document: ${escapeHtml(run.document_status)}</span>` : ''}${run.current_step ? `<span class="status-badge" title="Spektacular current_step">step: ${escapeHtml(run.current_step)}</span>` : ''}</div>` : ''}
          <div class="run-log-actions"><button class="btn" data-action="toggleRunLog" data-arg0="${escapeHtml(key)}" data-arg1="${escapeHtml(runStage)}" data-arg2="${escapeHtml(String(runGen))}" data-arg3="run-log-${escapeHtml(safeDomId(key))}">Log</button></div><div id="run-log-${escapeHtml(safeDomId(key))}" class="run-log-panel"></div>
          <div class="text-muted">Powered by <a href="https://docs.hivecommons.dev/docs/hive/spektacular-runs" target="_blank" rel="noopener">Spektacular</a></div>
          ${actions}
        </div>`;
      }).join('');
      const history = finishedRuns.length
        ? `<details data-keep="runs:history" style="grid-column:1/-1;background:var(--card-bg);border:1px solid var(--border);border-radius:8px;padding:10px"><summary style="cursor:pointer">Run history (${finishedRuns.length})</summary><div style="margin-top:8px">${finishedRuns.map(run => `<div style="font-size:0.8rem;padding:4px 0;border-top:1px solid var(--border)"><button class="btn" data-action="openRunDetail" data-arg0="${escapeHtml(run.key || '')}" style="font-size:0.68rem;padding:2px 6px">detail</button> ${escapeHtml(run.key || run.title || 'run')} <span class="status-badge">${escapeHtml(run.outcome || run.status || 'finished')}</span>${run.stage ? ` <span class="status-badge" title="Last completed stage (gen ${escapeHtml(String(run.gen || ''))})">${escapeHtml(run.stage)}</span>` : ''}${run.completed_at ? ` <span style="color:var(--muted)" title="${escapeHtml(run.completed_at)}">${escapeHtml(formatRunDurationSince(run.completed_at))} ago</span>` : ''}</div>`).join('')}</div></details>`
        : '';
      setIfChanged(el, (cards || '<div style="color:var(--muted);font-size:0.85rem">No active runs.</div>') + history);
    }

    const _runInterviewCache = new Map();
    const _runInterviewLoading = new Set();
    function renderSpekInterviewInline(run) {
      if (!run || run.waiting_reason !== 'interview_questions' || !run.interview || !run.key) return '';
      const key = run.key;
      const cached = _runInterviewCache.get(key);
      if (!cached && !_runInterviewLoading.has(key)) {
        setTimeout(() => loadRunInterview(key), 0);
      }
      const pending = run.interview.pending || (cached && cached.pending) || 0;
      if (!cached) {
        return `<div id="interview" class="spek-interview-card"><div class="spek-interview-head"><h4>Spek has ${escapeHtml(String(pending))} question${pending === 1 ? '' : 's'} for you</h4></div><div class="spek-question-context">Loading the in-app answer form…</div></div>`;
      }
      if (!cached.pending) {
        return `<div class="spek-interview-card"><div class="spek-interview-head"><h4>Interview answers sent</h4></div><div class="spek-question-context">Spek is resuming with your answers.</div></div>`;
      }
      const questions = (cached.questions || []).map((q, i) => {
        const id = escapeHtml(q.id || '');
        const inputName = 'answer-' + safeDomId(key) + '-' + safeDomId(q.id || '');
        const hasOptions = Array.isArray(q.options) && q.options.length > 0;
        const control = hasOptions
          ? `<div class="spek-interview-options" role="radiogroup" aria-label="Options for question ${i + 1}">${q.options.map(opt => `<label><input type="radio" name="${inputName}" value="${escapeHtml(opt)}" ${q.default === opt ? 'checked' : ''}><span>${escapeHtml(opt)}</span></label>`).join('')}</div>
             <div class="spek-interview-note"><span>Optional note for Spek (details, names, caveats)</span><textarea data-interview-note="${id}" placeholder="Add context if the option above needs qualifying"></textarea></div>`
          : `<textarea data-interview-answer="${id}" aria-label="Answer to question ${i + 1}" placeholder="${escapeHtml(q.default || 'Type your answer')}"></textarea>`;
        return `<div class="spek-question" data-interview-question="${id}" data-interview-input="${escapeHtml(inputName)}"><span class="spek-question-num" aria-hidden="true">${i + 1}</span><p class="spek-question-text">${escapeHtml(q.text || q.id)}</p>${q.context ? `<div class="spek-question-context">${escapeHtml(q.context)}</div>` : ''}${control}</div>`;
      }).join('');
      const n = cached.pending;
      return `<div id="interview" data-request-id="${escapeHtml(cached.request_id || '')}" class="spek-interview-card" aria-live="polite"><div class="spek-interview-head"><h4>Spek has ${escapeHtml(String(n))} question${n === 1 ? '' : 's'} for you</h4><span class="spek-interview-step">Stage: ${escapeHtml(cached.stage || run.stage || 'spec')} · step: ${escapeHtml(cached.step || 'clarification')}</span></div>${questions}<div class="spek-interview-actions"><span class="spek-interview-hint">Answers resume the paused Spek session and are recorded in the run transcript.</span><button class="hv-btn btn-secondary btn-sm" data-action="loadRunInterview" data-arg0="${escapeHtml(key)}">Refresh questions</button><button class="hv-btn btn-primary btn-sm" data-action="submitRunInterview" data-arg0="${escapeHtml(key)}" data-arg-types="s,t">Submit answers</button></div></div>`;
    }

    async function loadRunInterview(key) {
      if (!key || _runInterviewLoading.has(key)) return;
      _runInterviewLoading.add(key);
      try {
        const res = await fetch('/api/runs/' + encodeURIComponent(key) + '/interview', { headers: _inceptionAuthHeaders() });
        if (!res.ok) throw new Error(await res.text());
        _runInterviewCache.set(key, await res.json());
        refreshStatus();
      } catch (e) {
        showToast('Interview questions unavailable: ' + (e && e.message ? e.message : e), 'error');
      } finally {
        _runInterviewLoading.delete(key);
      }
    }
    window.loadRunInterview = loadRunInterview;

    async function submitRunInterview(key, button) {
      if (!key) return;
      const card = button && button.closest ? button.closest('.spek-interview-card') : null;
      if (!card) return;
      const answers = [];
      card.querySelectorAll('[data-interview-question]').forEach(qEl => {
        const id = qEl.getAttribute('data-interview-question') || '';
        const ta = qEl.querySelector('[data-interview-answer]');
        let answer = ta ? ta.value : '';
        if (!ta) {
          const checked = qEl.querySelector('input[type="radio"]:checked');
          answer = checked ? checked.value : '';
          const note = qEl.querySelector('[data-interview-note]');
          const noteText = note && note.value ? note.value.trim() : '';
          if (answer && noteText) answer = answer + ' — ' + noteText;
        }
        if (id && String(answer).trim()) answers.push({ id, answer: String(answer).trim() });
      });
      const expected = card.querySelectorAll('[data-interview-question]').length;
      if (!answers.length || answers.length < expected) {
        showToast('Answer every pending Spek question before submitting.', 'warning');
        return;
      }
      try {
        const res = await fetch('/api/runs/' + encodeURIComponent(key) + '/interview', {
          method: 'POST', headers: Object.assign({ 'Content-Type': 'application/json' }, _inceptionAuthHeaders()),
          body: JSON.stringify({ request_id: card.dataset.requestId, answers })
        });
        if (!res.ok) throw new Error(await res.text());
        _runInterviewCache.set(key, { ok: true, pending: 0, questions: [] });
        showToast('Interview answers sent; Spek is resuming.', 'success');
        refreshStatus();
      } catch (e) {
        showToast('Submitting interview answers failed: ' + (e && e.message ? e.message : e), 'error');
      }
    }
    window.submitRunInterview = submitRunInterview;

    async function runPlanAction(epicID, action) {
      if (!epicID || !['approve', 'reject'].includes(action)) return;
      try {
        const res = await fetch('/api/plan/' + encodeURIComponent(epicID) + '/' + action, { method: 'POST', headers: _inceptionAuthHeaders() });
        if (!res.ok) throw new Error(await res.text());
        showToast(action === 'approve' ? 'Run plan approved.' : 'Run plan rejected.', 'success');
        refreshStatus();
      } catch (e) {
        showToast('Run plan action failed: ' + (e && e.message ? e.message : e), 'error');
      }
    }
    window.runPlanAction = runPlanAction;

    async function runCheckpointAction(key, gen, action) {
      if (!key || !['approve', 'reject'].includes(action)) return;
      try {
        const res = await fetch('/api/runs/' + encodeURIComponent(key) + '/checkpoint', {
          method: 'POST',
          headers: Object.assign({'Content-Type': 'application/json'}, _inceptionAuthHeaders()),
          body: JSON.stringify({ action, gen: Number(gen) || 0 })
        });
        if (!res.ok) throw new Error(await res.text());
        showToast(action === 'approve' ? 'Run checkpoint approved.' : 'Run checkpoint rejected.', 'success');
        refreshStatus();
      } catch (e) {
        showToast('Run checkpoint action failed: ' + (e && e.message ? e.message : e), 'error');
      }
    }
    window.runCheckpointAction = runCheckpointAction;

    async function openRunDetail(key) {
      const panel = document.getElementById('run-detail');
      if (!panel || !key) return;
      panel.style.display = 'block';
      panel.innerHTML = '<div class="loading">Loading run detail…</div>';
      try {
        const res = await fetch('/api/runs/' + encodeURIComponent(key), { headers: _inceptionAuthHeaders() });
        if (!res.ok) throw new Error(await res.text());
        const run = await res.json();
        let auditRows = '';
        try {
          const auditRes = await fetch('/api/audit', { headers: _inceptionAuthHeaders() });
          if (auditRes.ok) {
            const audit = await auditRes.json();
            const needle = String(key);
            const epic = String(run.plan_epic_id || '');
            auditRows = ((audit.entries || []).filter(e => {
              const text = JSON.stringify(e || {});
              return text.includes('run=' + needle) || text.includes(needle) || (epic && text.includes(epic));
            }).slice(0, 8).map(e => `<div style="font-size:0.75rem;padding:4px 0;border-top:1px solid var(--border)"><strong>${escapeHtml(e.action || 'audit')}</strong> ${escapeHtml(e.actor || '')} <span style="color:var(--muted)">${escapeHtml(e.at || e.time || '')}</span><div style="color:var(--muted)">${escapeHtml(e.detail || e.message || '')}</div></div>`).join(''));
          }
        } catch (_) {}
        const stages = (Array.isArray(run.stages) ? run.stages : []).map(st => `<div style="display:flex;justify-content:space-between;gap:10px;padding:4px 0;border-top:1px solid var(--border)"><span>${escapeHtml(st.name || 'stage')} <span class="status-badge">${escapeHtml(st.status || '')}</span></span><span style="color:var(--muted)">${escapeHtml(st.receipt || (st.gen ? 'gen ' + st.gen : ''))}</span></div>`).join('');
        const approval = auditRows || '<div style="color:var(--muted);font-size:0.8rem">No approval or audit records matched this run yet.</div>';
        const detailLogID = 'run-detail-log-' + safeDomId(key);
        panel.innerHTML = `<div style="display:flex;justify-content:space-between;gap:12px;align-items:flex-start"><div><h3 style="margin:0 0 4px">${escapeHtml(run.title || run.key || 'Run detail')}</h3><div style="color:var(--muted);font-size:0.8rem">${escapeHtml(run.key || '')}${run.repo ? ' · ' + escapeHtml(run.repo) : ''}</div></div><button class="btn" data-action="closeRunDetail">Close</button></div>
          <div style="margin-top:12px">${runStageRail(run)}</div>
          ${renderRunActivity(run)}
          <div style="margin-top:12px;font-size:0.82rem">Artifacts: ${runArtifactLinks(run)}</div>
          ${(run.artifact_id || run.artifact_name || run.document_status || run.current_step) ? `<div><span class="status-badge">artifact id: ${escapeHtml(run.artifact_id || 'unknown')}</span><span class="status-badge">artifact: ${escapeHtml(run.artifact_name || 'unknown')}</span><span class="status-badge">document: ${escapeHtml(run.document_status || 'unknown')}</span><span class="status-badge">step: ${escapeHtml(run.current_step || 'unknown')}</span></div>` : ''}
          <div class="run-log-actions"><button class="btn" data-action="toggleRunLog" data-arg0="${escapeHtml(run.key || key)}" data-arg1="${escapeHtml(run.stage || 'spec')}" data-arg2="${escapeHtml(String(run.gen || 0))}" data-arg3="${escapeHtml(detailLogID)}">Log</button></div><div id="${escapeHtml(detailLogID)}" class="run-log-panel"></div>
          <h4 style="margin:14px 0 6px">Artifact chain</h4>${stages || '<div style="color:var(--muted);font-size:0.8rem">No stage artifacts recorded.</div>'}
          <div class="text-muted">Powered by <a href="https://docs.hivecommons.dev/docs/hive/spektacular-runs" target="_blank" rel="noopener">Spektacular</a></div>
          <h4 style="margin:14px 0 6px">Approval and audit records</h4>${approval}`;
      } catch (e) {
        panel.innerHTML = `<div style="color:var(--red)">Failed to load run detail: ${escapeHtml(e && e.message ? e.message : e)}</div>`;
      }
    }
    window.openRunDetail = openRunDetail;

    function closeRunDetail() {
      const panel = document.getElementById('run-detail');
      if (panel) panel.style.display = 'none';
    }
    window.closeRunDetail = closeRunDetail;

    async function toggleRunLog(key, stage, gen, targetID) {
      const panel = document.getElementById(targetID || '');
      if (!panel || !key) return;
      if (panel.dataset.open === '1') {
        panel.dataset.open = '0';
        panel.innerHTML = '';
        return;
      }
      panel.dataset.open = '1';
      panel.innerHTML = '<div class="run-log-pre">Loading log…</div>';
      try {
        const qs = new URLSearchParams();
        if (stage) qs.set('stage', stage);
        if (gen && String(gen) !== '0') qs.set('gen', String(gen));
        qs.set('tail', '200');
        const res = await fetch('/api/runs/' + encodeURIComponent(key) + '/log?' + qs.toString(), { headers: _inceptionAuthHeaders() });
        const text = await res.text();
        if (!res.ok) throw new Error(text || ('HTTP ' + res.status));
        panel.innerHTML = '<pre class="run-log-pre">' + escapeHtml(text || '(empty log)') + '</pre>';
      } catch (e) {
        panel.innerHTML = '<pre class="run-log-pre">Log unavailable: ' + escapeHtml(e && e.message ? e.message : e) + '</pre>';
      }
    }
    window.toggleRunLog = toggleRunLog;

    function stalledRunHealthRows(runs) {
      if (!Array.isArray(runs)) return '';
      return runs.filter(run => run && run.waiting_since && (Date.now() - runDateMs(run.waiting_since)) >= RUN_STALL_THRESHOLD_MS).map(run => {
        const label = `Run ${run.key || run.title || ''} stalled`;
        return `<div class="health-item" title="${escapeHtml(run.waiting_since)}"><span class="health-dot fail"></span><span class="health-label">${escapeHtml(label)} <span class="status-badge">${escapeHtml(run.waiting_on || 'waiting')}</span> <span class="status-badge">${escapeHtml(formatRunDurationSince(run.waiting_since))}</span></span></div>`;
      }).join('');
    }



    function formatFixTime(minutes) {
      if (!minutes || minutes <= 0) return '—';
      if (minutes >= 1440) { const d = Math.floor(minutes / 1440); const h = Math.floor((minutes % 1440) / 60); return h > 0 ? `${d}d ${h}h` : `${d}d`; }
      if (minutes >= 60) { const h = Math.floor(minutes / 60); const m = Math.round(minutes % 60); return m > 0 ? `${h}h ${m}m` : `${h}h`; }
      return `${Math.round(minutes)}m`;
    }

    let govPRModelsWindow = '7d';
    // Failure attribution behind the effectiveness scores (#22313): 'model'
    // charges only task failures to the score, 'all' restores the old
    // count-everything view. Kept in the page URL (?failures=) so a shared
    // link shows the same ranking.
    let govPRModelsFailures = 'model';
    try {
      const p = new URLSearchParams(window.location.search).get('failures');
      if (p === 'all' || p === 'model') govPRModelsFailures = p;
    } catch (_) { /* keep the default */ }
    // Effort-provenance filter behind the per-effort ranking (#22390): the
    // default 'measured' counts only observed and operator-set efforts, so an
    // inferred or legacy record never contaminates a measured ranking; 'all'
    // adds every record back with the affected rows marked. Kept in the page
    // URL (?effort_source=) so a shared link shows the same ranking.
    let govPRModelsEffortSource = (() => { try { return new URLSearchParams(window.location.search).get('effort_source') === 'all' ? 'all' : 'measured'; } catch (_) { return 'measured'; } })();
    let govPRModelsSort = 'effectiveness';
    // Rank order the server ranks and tiers by (?sort=raw|adjusted, #22314),
    // kept in the page URL as gov_sort so a shared link keeps it.
    let govPRModelsRankOrder = (() => { try { return new URLSearchParams(window.location.search).get('gov_sort') === 'adjusted' ? 'adjusted' : 'raw'; } catch (_) { return 'raw'; } })();
    // Column sort from a PRs-by-model header click. An empty key means the
    // rank / PR count pills decide the order; picking a pill clears it.
    let govPRModelsColumnSort = { key: '', dir: 'desc' };
    let govPRModelReworkSort = loadGovernorPRModelReworkSort();
    let govPRModelsLoading = false;
    let govPRModelsData = null;
    let reviewerAccuracyLoading = false;
    let reviewerAccuracyData = null;
    // Head-to-head (eval) panel (hivecommons/hive#22316/#22358): sandboxed
    // same-issue evaluation runs with Bradley-Terry ratings, from the SAME
    // endpoint the contributor Operations page reads, so the two surfaces
    // cannot drift. Clearly labelled evaluation data, separate from the
    // production PRs-by-model tile above it.
    let govEvalH2HLoading = false;
    let govEvalH2HData = null;
    // Per-model PR list (#18722): the open row's model and a cache keyed by
    // window + model, filled on demand from /api/governor/pr-models?model=….
    let govPRModelPRsOpen = '';
    const govPRModelPRsCache = {};
    const govPRModelPRsLoading = {};

    function normalizeGovernorPRModelsWindowName(windowName) {
      return ['7d', '30d', 'all'].includes(windowName) ? windowName : '7d';
    }

    function renderGovernorFromLastStatus() {
      const lastStatus = window._lastStatus;
      if (!lastStatus) return;
      renderGovernor(lastStatus.governor || {}, lastStatus.cadenceMatrix || [], lastStatus);
    }

    // A window or sort pill clicked on the collapsed subsection is a request to
    // see the ranking: expand it and save that choice like the header toggle.
    function expandGovernorPRModelsSection() {
      if (isSectionCollapsed('governor-pr-models-section')) toggleSection('governor-pr-models-section', { collapsed: false });
    }
    function setGovernorPRModelsWindow(windowName) {
      govPRModelsWindow = normalizeGovernorPRModelsWindowName(windowName);
      expandGovernorPRModelsSection();
      // Re-render now so the expanded tile shows the new pill as active and
      // "Loading" instead of the previous window's ranking until the fetch lands.
      renderGovernorFromLastStatus();
      loadGovernorPRModelsSummary(true, govPRModelsWindow);
      return loadGovernorPRModels(true, govPRModelsWindow);
    }
    window.setGovernorPRModelsWindow = setGovernorPRModelsWindow;
    // Failure-attribution toggle (#22313): re-query the same window with
    // failures=model|all and keep the choice in the page URL.
    function setGovernorPRModelsFailureAttribution(mode) {
      govPRModelsFailures = mode === 'all' ? 'all' : 'model';
      expandGovernorPRModelsSection();
      try {
        const u = new URL(window.location.href);
        u.searchParams.set('failures', govPRModelsFailures);
        window.history.replaceState(null, '', u);
      } catch (_) { /* URL not writable; the toggle still re-queries */ }
      renderGovernorFromLastStatus();
      return loadGovernorPRModels(true, govPRModelsWindow);
    }
    window.setGovernorPRModelsFailureAttribution = setGovernorPRModelsFailureAttribution;
    // Effort-provenance toggle (#22390): re-query the same window with
    // effort_source=measured|all and keep the choice in the page URL.
    function setGovernorPRModelsEffortSource(mode) {
      govPRModelsEffortSource = mode === 'all' ? 'all' : 'measured';
      expandGovernorPRModelsSection();
      try {
        const u = new URL(window.location.href);
        u.searchParams.set('effort_source', govPRModelsEffortSource);
        window.history.replaceState(null, '', u);
      } catch (_) { /* URL not writable; the toggle still re-queries */ }
      renderGovernorFromLastStatus();
      return loadGovernorPRModels(true, govPRModelsWindow);
    }
    window.setGovernorPRModelsEffortSource = setGovernorPRModelsEffortSource;
    function setGovernorPRModelsSort(sortName) {
      govPRModelsSort = sortName === 'count' ? 'count' : 'effectiveness';
      govPRModelsColumnSort = { key: '', dir: 'desc' };
      expandGovernorPRModelsSection();
      if (window._lastStatus?.governor) renderGovernor(window._lastStatus.governor, window._lastStatus.cadenceMatrix || [], window._lastStatus);
    }
    window.setGovernorPRModelsSort = setGovernorPRModelsSort;
    function setGovernorPRModelsRankOrder(order) {
      govPRModelsRankOrder = order === 'adjusted' ? 'adjusted' : 'raw';
      try {
        const u = new URL(window.location.href);
        if (govPRModelsRankOrder === 'adjusted') u.searchParams.set('gov_sort', 'adjusted'); else u.searchParams.delete('gov_sort');
        history.replaceState(history.state, '', u.pathname + (u.searchParams.toString() ? '?' + u.searchParams.toString() : '') + u.hash);
      } catch (_) {}
      govPRModelsSort = 'effectiveness';
      govPRModelsColumnSort = { key: '', dir: 'desc' };
      expandGovernorPRModelsSection();
      renderGovernorFromLastStatus();
      return loadGovernorPRModels(true, govPRModelsWindow);
    }
    window.setGovernorPRModelsRankOrder = setGovernorPRModelsRankOrder;
    function governorPRModelsDataCurrent(data) {
      return !!data && data.window === govPRModelsWindow && (data.sort || 'raw') === govPRModelsRankOrder;
    }
    // Breadth and difficulty for one row (#22314): "3 contrib · 2 repos ·
    // 4 configs" plus easy / medium / hard / unknown merged PRs.
    function governorPRModelEvidenceText(eff) {
      if (!eff || (eff.distinct_contributors == null && eff.distinct_repos == null && !eff.difficulty_mix && !eff.issue_quality_mix)) return '';
      const mix = eff.difficulty_mix || {};
      const iq = eff.issue_quality_mix;
      const iqText = iq ? ` · spec ${iq.specified || 0}/${iq.partial || 0}/${iq.bare || 0}${iq.unknown ? ` (${iq.unknown} unk)` : ''}` : '';
      const fp = eff.first_pass_by_difficulty;
      const fpParts = fp ? ['easy', 'medium', 'hard'].filter(k => mix[k]).map(k => `${k} ${fp[k] || 0} of ${mix[k]}`) : [];
      const fpText = fpParts.length ? ` · first try: ${fpParts.join(', ')}` : '';
      const givenText = iq && iq.code_given ? ` · issue gave the code: ${iq.code_given} (first try ${(eff.first_pass_by_issue_quality || {}).code_given || 0})` : '';
      return `${eff.distinct_contributors || 0} contrib · ${eff.distinct_repos || 0} repos · ${eff.distinct_configurations || 0} configs · difficulty ${mix.easy || 0}/${mix.medium || 0}/${mix.hard || 0} easy/med/hard${mix.unknown ? `, ${mix.unknown} unknown` : ''}${iqText}${fpText}${givenText}`;
    }
    // Header click: a new column sorts most to least first (Model sorts A to
    // Z first); clicking the active column again flips the direction.
    function setGovernorPRModelsColumnSort(key) {
      if (!governorPRModelSortLabel(key)) return;
      govPRModelsColumnSort = govPRModelsColumnSort.key === key
        ? { key, dir: govPRModelsColumnSort.dir === 'desc' ? 'asc' : 'desc' }
        : { key, dir: key === 'model' ? 'asc' : 'desc' };
      expandGovernorPRModelsSection();
      // The card re-renders from scratch; keep keyboard focus on the control
      // that was used: the header button, or the active column-sort pill.
      const focused = typeof document !== 'undefined' ? document.activeElement : null;
      const refocus = focused?.classList?.contains('gov-pr-models-colsort') ? '.gov-pr-models-colsort'
        : focused?.classList?.contains('gov-pr-model-sort') ? `.gov-pr-model-head .gov-pr-model-sort[data-arg0="${key}"]` : '';
      renderGovernorFromLastStatus();
      if (refocus) document.querySelector(refocus)?.focus({ preventScroll: true });
    }
    window.setGovernorPRModelsColumnSort = setGovernorPRModelsColumnSort;

    function governorPRModelPRsKey(windowName, model) {
      const source = typeof governorPRModelsSourceQuery === 'function' ? governorPRModelsSourceQuery() : '';
      return `${normalizeGovernorPRModelsWindowName(windowName)}${source}\u0000${model}`;
    }

    async function loadGovernorPRModelPRs(model, windowName = govPRModelsWindow) {
      const requestedWindow = normalizeGovernorPRModelsWindowName(windowName);
      const key = governorPRModelPRsKey(requestedWindow, model);
      if (govPRModelPRsLoading[key] || govPRModelPRsCache[key]) return;
      govPRModelPRsLoading[key] = true;
      try {
        const source = typeof governorPRModelsSourceQuery === 'function' ? governorPRModelsSourceQuery() : '';
        const res = await fetch(`/api/governor/pr-models?window=${encodeURIComponent(requestedWindow)}${source}&model=${encodeURIComponent(model)}`);
        const data = res.ok ? await res.json() : null;
        govPRModelPRsCache[key] = data && Array.isArray(data.prs)
          ? { prs: data.prs, truncated: !!data.prs_truncated }
          : { prs: [], truncated: false, error: true };
      } catch (_) {
        govPRModelPRsCache[key] = { prs: [], truncated: false, error: true };
      } finally {
        delete govPRModelPRsLoading[key];
        renderGovernorFromLastStatus();
      }
    }

    function toggleGovernorPRModelPRs(model) {
      govPRModelPRsOpen = govPRModelPRsOpen === model ? '' : String(model || '');
      const pending = govPRModelPRsOpen ? loadGovernorPRModelPRs(govPRModelPRsOpen, govPRModelsWindow) : Promise.resolve();
      renderGovernorFromLastStatus();
      return pending;
    }
    window.toggleGovernorPRModelPRs = toggleGovernorPRModelPRs;

    function governorPRModelPRsToggleHtml(model) {
      const open = govPRModelPRsOpen === model;
      return `<button type="button" class="gov-pr-model-prs-toggle" aria-expanded="${open}" data-action="toggleGovernorPRModelPRs" data-arg0="${escapeHtml(model)}" data-stop="1" title="List this model's pull requests in the window">${open ? '▾' : '▸'} PRs</button>`;
    }

    function governorPRModelPRListHtml(model) {
      if (govPRModelPRsOpen !== model) return '';
      const entry = govPRModelPRsCache[governorPRModelPRsKey(govPRModelsWindow, model)];
      if (!entry) {
        // First open, or the window pill changed while a row was open: fetch on demand.
        loadGovernorPRModelPRs(model, govPRModelsWindow);
        return '<div class="gov-pr-model-prlist"><div class="gov-pr-model-sub">Loading PRs…</div></div>';
      }
      if (entry.error) return '<div class="gov-pr-model-prlist"><div class="gov-pr-model-sub">Could not load this model\'s PRs.</div></div>';
      if (!entry.prs.length) return '<div class="gov-pr-model-prlist"><div class="gov-pr-model-sub">No PRs for this model in the window.</div></div>';
      const outcomeLabel = { merged: 'merged', closed_unmerged: 'closed-unmerged', open: 'open' };
      const items = entry.prs.map(pr => {
        const label = `${pr.repo || ''}#${pr.number || ''}`;
        const href = pr.url ? ` href="${escapeHtml(pr.url)}" target="_blank" rel="noopener"` : '';
        const outcome = outcomeLabel[pr.outcome] || 'open';
        const title = pr.title ? ` ${escapeHtml(pr.title)}` : '';
        const who = [pr.agent, pr.backend].filter(Boolean).map(escapeHtml).join(' / ');
        const firstPass = pr.first_pass ? ' · first pass' : '';
        return `<li><a${href}>${escapeHtml(label)}</a>${title} <span class="gov-pr-model-prlist-outcome ${outcome === 'closed-unmerged' ? 'closed' : outcome}">${outcome}</span> · ${pr.review_rounds || 0} rounds · ${pr.fix_attempts || 0} fixes${firstPass}${who ? ` · ${who}` : ''}</li>`;
      }).join('');
      const more = entry.truncated ? `<div class="gov-pr-model-sub">Showing the first ${entry.prs.length} PRs, most reworked first.</div>` : '';
      return `<div class="gov-pr-model-prlist"><ol>${items}</ol>${more}</div>`;
    }

    function governorPRModelUnattributed(b) {
      return !!(b?.effectiveness?.unattributed) || !b?.model || String(b.model).toLowerCase() === 'unknown';
    }

    // Tooltip text for a bucket's per-repository and weekly slices (#18716).
    // Returns '' when the bucket has neither (older servers, or no PRs).
    function governorPRModelSliceDetail(b) {
      const pct = v => `${((Number(v) || 0) * 100).toFixed(0)}%`;
      const rework = s => (s.merged || 0) > 0 ? `, first-pass ${pct(s.first_pass_merge_rate)}, avg fix ${(Number(s.avg_fix_attempts) || 0).toFixed(1)}` : '';
      const repos = Array.isArray(b?.repos) ? b.repos : [];
      const weeks = Array.isArray(b?.weeks) ? b.weeks : [];
      const parts = [];
      if (repos.length) {
        parts.push('By repository:\n' + repos.map(r => `${r.repo || 'unknown'}: ${r.prs || 0} PRs (${r.merged || 0} merged${rework(r)})`).join('\n'));
      }
      if (weeks.length) {
        parts.push('Weekly trend (week of, by PR created date):\n' + weeks.map(w => `${w.week_start}: ${w.prs || 0} PRs (${w.merged || 0} merged${rework(w)})`).join('\n'));
      }
      return parts.join('\n\n');
    }

    // Column definitions for the PRs-by-model table; rendered once as a sticky
    // header (with the ? tooltips) and repeated per cell only as data-label for
    // the narrow breakpoint.
    const GOV_PR_MODEL_COLUMNS = [
      ['merged', 'Merged', 'Merged PRs in the window. Rank requires at least the minimum shown in the subtitle.'],
      ['first_pass', '1st pass', 'Share of merged PRs that merged without any review-requested fix round or commit written after they were ready for review. Rank uses the Wilson 95% lower bound of this rate, so a perfect score on a handful of PRs scores below a near-perfect score on many.'],
      ['pr_runs', 'PR runs', 'Share of recorded task runs (from the contributor run log) that ended with a verified pull request.'],
      ['fail', 'Fail', 'Share of recorded task runs that failed. With the default model-attributable view this counts only task failures the model earned; the toggle restores counting every failure. Multiplies the rank score by (1 − the upper 95% bound of fail), so a clean record over a few runs counts for less than over many.'],
      ['task_fail', 'Task fails', 'Failed runs the model earned on its merits (the relay declared the work was attempted and failed). These are the failures charged to the model in the default view.'],
      ['setup', 'Setup', 'Setup reliability: the share of attempted runs that did not fail for setup reasons (environment or unclassified failures — quota, login, crashes before the agent started). Shown with the setup-failure count beside it.'],
      ['unspec', 'Unspec.', 'Failed runs no relay classified. Always shown as their own count so gaps in classification stay visible; not charged to the model in the default view.'],
      ['no_ship', 'No ship', 'Share of recorded task runs that completed, opened no verified pull request and gave up (idle or no verdict) or named another branch. Runs that found nothing to do, asked a person or were blocked are not counted. Multiplies the rank score by (1 − the upper 95% bound of no ship).'],
      ['runs', 'Runs', 'Recorded task runs the PR runs, fail and no ship rates rest on. Rework (fix-pr) runs are not in this count: they have their own rework factor. A dash means none were recorded.'],
      ['ci_first', 'CI 1st push', 'Share of PRs whose first pushed head passed CI. PRs whose first-push CI is unknown (no checks, pending, cancelled, not measured) are left out of the denominator; the tooltip shows the sample.'],
      ['maint_edit', 'Maint edit', 'Share of merged or closed PRs a human other than the PR author pushed commits to before merge. Bot commits are ignored; PRs with unknown commit authorship are left out of the denominator.'],
      ['hive_fixer', 'Hive fixer', 'Share of merged or closed PRs where the hive fixer agent pushed fix commits after review. PRs needing the hive fixer do not earn first-pass credit for the author model.'],
      ['revert', 'Revert 14d', 'Share of merged PRs at least 14 days old that were reverted within 14 days of their merge. Younger merges stay out of the denominator, so a recent PR cannot look clean by default.'],
      ['closed', 'Closed', 'Share of merged or closed PRs that were closed without merging. The row tooltip splits them by close reason.'],
      ['claim_pr', 'Claim→PR', 'Median time from a contributor run claiming its task to the PR it opened, over runs that opened a verified PR. A dash means no sample.'],
      ['pr_merge', 'PR→merge', 'Median time from PR creation to merge over merged PRs. A dash means no sample.'],
      ['tokens_run', 'Tokens/run', 'Median tokens per run, split by role (executor / prewalk / advisor), over the runs whose relay reported usage. A dash means no run reported usage, not a measured 0.'],
      ['tokens_pr', 'Tokens/PR', 'Tokens per merged PR: the summed reported tokens of the row (failed attempts included) divided by its merged PRs, split by role.'],
      ['cost_pr', 'Cost/PR', 'Estimated USD per merged PR at the hub list-price tables, split by role. A dash when no usage was reported or any role ran an unpriced model.'],
    ];

    // governorPRModelSampledPct renders a rate that rests on its own sample:
    // a dash when nothing was measured, never a measured 0%.
    function governorPRModelSampledPct(rate, samples) {
      return Number(samples || 0) > 0 ? `${Math.round((Number(rate) || 0) * 100)}%` : '—';
    }

    // governorPRModelSampledMinutes renders a median time that rests on its
    // own sample: a dash when nothing was measured.
    function governorPRModelSampledMinutes(minutes, samples) {
      if (!(Number(samples || 0) > 0)) return '—';
      return Number(minutes || 0) > 0 ? formatFixTime(Number(minutes)) : '<1m';
    }

    // governorPRModelFmtTokens renders a token count compactly.
    function governorPRModelFmtTokens(n) {
      n = Number(n || 0);
      if (n >= 1000000) return (n / 1000000).toFixed(1) + 'M';
      if (n >= 1000) return (n / 1000).toFixed(1) + 'k';
      return String(Math.round(n));
    }

    // governorPRModelUsageTokens / governorPRModelUsageCost render one
    // role-split token or cost column: the total with the executor / prewalk /
    // advisor split beneath it, a dash when no run reported usage.
    function governorPRModelUsageTokens(split) {
      if (!split) return '—';
      return `${governorPRModelFmtTokens(split.total)}<span class="gov-pr-model-ci">e ${governorPRModelFmtTokens(split.executor)} · p ${governorPRModelFmtTokens(split.prewalk)} · a ${governorPRModelFmtTokens(split.advisor)}</span>`;
    }

    // governorPRModelTokensPerPR renders tokens per merged PR (#22335):
    // the total number with the per-role split from token_usage, a dash
    // when no run reported usage.
    function governorPRModelTokensPerPR(eff) {
      if (eff.tokens_per_merged_pr == null) return '—';
      const u = eff.token_usage || {};
      const parts = [];
      if (Number(u.executor || 0) > 0) parts.push(`e ${governorPRModelFmtTokens(u.executor)}`);
      if (Number(u.prewalk || 0) > 0) parts.push(`p ${governorPRModelFmtTokens(u.prewalk)}`);
      if (Number(u.advisor || 0) > 0) parts.push(`a ${governorPRModelFmtTokens(u.advisor)}`);
      return `${governorPRModelFmtTokens(eff.tokens_per_merged_pr)}<span class="gov-pr-model-ci">${parts.length ? parts.join(' · ') : 'no role split'}</span>`;
    }

    function governorPRModelUsageCost(split) {
      if (!split) return '—';
      const f = v => `$${(Number(v) || 0).toFixed(2)}`;
      return `${f(split.total)}<span class="gov-pr-model-ci">e ${f(split.executor)} · p ${f(split.prewalk)} · a ${f(split.advisor)}</span>`;
    }

    // Sortable PRs-by-model columns: Model, the metric columns above, and
    // "PRs · share". Returns '' for anything else.
    function governorPRModelSortLabel(key) {
      if (key === 'model') return 'Model';
      if (key === 'prs') return 'PRs · share';
      const col = GOV_PR_MODEL_COLUMNS.find(([k]) => k === key);
      return col ? col[1] : '';
    }

    // The number a column sorts on, not its rendered string. Rates compare
    // as the whole percent the cell shows, so two rows showing the same
    // percentage tie. The run columns of a row with no recorded runs render
    // a dash (not a measured 0%) and return null here, so they sort last in
    // both directions.
    function governorPRModelColumnValue(b, key) {
      const eff = b?.effectiveness || {};
      const rw = b?.rework || {};
      const num = v => Number(v) || 0;
      const pct = v => Math.round(num(v) * 100);
      const measured = Number(eff.runs || 0) > 0;
      switch (key) {
        case 'merged': return num(eff.merged_prs ?? b?.merged);
        case 'first_pass': return pct(eff.first_pass_merge_rate ?? rw.first_pass_merge_rate);
        case 'pr_runs': return measured ? pct(eff.verified_pr_run_rate) : null;
        case 'fail': return measured ? pct(eff.failure_rate) : null;
        case 'task_fail': return num(eff.task_failed_runs);
        case 'setup': {
          const attempted = num(eff.runs) + num(eff.setup_failed_runs);
          return attempted > 0 ? pct(eff.setup_reliability) : null;
        }
        case 'unspec': return num(eff.unspecified_failed_runs);
        case 'no_ship': return measured ? pct(eff.nothing_to_ship_rate) : null;
        case 'ci_first': return num(eff.first_push_ci_samples) > 0 ? pct(eff.first_push_ci_pass_rate) : null;
        case 'maint_edit': return num(eff.maintainer_edit_samples) > 0 ? pct(eff.maintainer_edit_rate) : null;
        case 'hive_fixer': return num(eff.hive_fixer_samples) > 0 ? pct(eff.hive_fixer_share) : null;
        case 'revert': return num(eff.revert_eligible_14d) > 0 ? pct(eff.revert_rate_14d) : null;
        case 'closed': return num(b?.merged) + num(b?.closed_unmerged) > 0 ? pct(eff.closed_unmerged_rate) : null;
        case 'claim_pr': return num(eff.claim_to_pr_samples) > 0 ? num(eff.median_claim_to_pr_minutes) : null;
        case 'pr_merge': return num(eff.pr_to_merge_samples) > 0 ? num(eff.median_pr_to_merge_minutes) : null;
        case 'tokens_run': return eff.median_tokens_per_run ? num(eff.median_tokens_per_run.total) : null;
        case 'tokens_pr': return eff.tokens_per_merged_pr != null ? num(eff.tokens_per_merged_pr) : null;
        case 'cost_pr': return eff.cost_per_merged_pr_usd ? num(eff.cost_per_merged_pr_usd.total) : null;
        case 'prs': return num(b?.prs);
        default: return null;
      }
    }

    // Column-sort comparator. Unattributed rows go last in both directions,
    // as under rank, after any rows with no value (no runs recorded) in a run
    // column. Ties break by PR count (most first), then model, then backend,
    // whichever way the column runs.
    function governorPRModelColumnCompare(a, b, key, dir) {
      const sign = dir === 'asc' ? 1 : -1;
      const au = governorPRModelUnattributed(a), bu = governorPRModelUnattributed(b);
      if (au !== bu) return au ? 1 : -1;
      if (key === 'model') {
        const byName = String(a.model || 'unknown').localeCompare(String(b.model || 'unknown'));
        if (byName) return sign * byName;
      } else {
        const av = governorPRModelColumnValue(a, key), bv = governorPRModelColumnValue(b, key);
        if ((av === null) !== (bv === null)) return av === null ? 1 : -1;
        if (av !== null && av !== bv) return sign * (av - bv);
      }
      return (b.prs || 0) - (a.prs || 0) || String(a.model || '').localeCompare(String(b.model || '')) || String(a.backend || '').localeCompare(String(b.backend || ''));
    }

    // One header cell: the label is a real button (keyboard reachable) that
    // sorts by the column, and its aria-label carries the sort state (the
    // header is a div grid, so there is no columnheader for aria-sort). The
    // "?" help mark and its title sit outside the button, so hovering the
    // label or the mark still shows the help.
    function governorPRModelSortHeadHtml(key, help, cls) {
      const label = governorPRModelSortLabel(key);
      const active = govPRModelsColumnSort.key === key;
      const asc = govPRModelsColumnSort.dir === 'asc';
      const order = key === 'model' ? (asc ? 'A to Z' : 'Z to A') : (asc ? 'least to most' : 'most to least');
      const ariaLabel = active ? `${label}, sorted ${order}. Activate to reverse.` : `Sort by ${label}`;
      const arrow = active ? `<span class="gov-pr-model-sort-arrow" aria-hidden="true">${asc ? '▴' : '▾'}</span>` : '';
      const button = `<button type="button" class="gov-pr-model-sort${active ? ' active' : ''}" data-action="setGovernorPRModelsColumnSort" data-arg0="${key}" aria-label="${escapeHtml(ariaLabel)}">${escapeHtml(label)}${arrow}</button>`;
      const helpMark = help ? '<span class="gov-pr-model-help" aria-hidden="true">?</span>' : '';
      const title = help ? ` title="${escapeHtml(help)}"` : '';
      return `<div${cls ? ` class="${cls}"` : ''}><span class="gov-pr-model-col"${title}>${button}${helpMark}</span></div>`;
    }

    function governorPRModelRows(data) {
      const rows = govPRModelsSplitEffort ? governorPRModelEffortRows(data?.buckets) : [...(data?.buckets || [])];
      if (govPRModelsColumnSort.key) {
        const { key, dir } = govPRModelsColumnSort;
        return rows.sort((a, b) => governorPRModelColumnCompare(a, b, key, dir));
      }
      if (govPRModelsSort === 'count') {
        return rows.sort((a, b) => (b.prs || 0) - (a.prs || 0) || String(a.model || '').localeCompare(String(b.model || '')) || String(a.backend || '').localeCompare(String(b.backend || '')));
      }
      return rows.sort((a, b) => {
        const ae = a.effectiveness || {}, be = b.effectiveness || {};
        // Unattributed ("unknown" model) rows are listed, never ranked: pin them last.
        const au = governorPRModelUnattributed(a), bu = governorPRModelUnattributed(b);
        if (au !== bu) return au ? 1 : -1;
        const ar = ae.rank || Number.MAX_SAFE_INTEGER, br = be.rank || Number.MAX_SAFE_INTEGER;
        if (ar !== br) return ar - br;
        if (!!be.eligible !== !!ae.eligible) return be.eligible ? 1 : -1;
        if ((b.merged || 0) !== (a.merged || 0)) return (b.merged || 0) - (a.merged || 0);
        return (b.prs || 0) - (a.prs || 0) || String(a.model || '').localeCompare(String(b.model || ''));
      });
    }

    async function loadGovernorPRModels(force, windowName = govPRModelsWindow) {
      const requestedWindow = normalizeGovernorPRModelsWindowName(windowName);
      if (govPRModelsLoading) return;
      // The minimum-sample / grouping selection (#22320), the rank order
      // (#22314) and the failure attribution mode (#22313) are all part of
      // the request.
      const sampleQuery = governorPRModelsSampleQuery();
      if (!force && govPRModelsData && govPRModelsData.window === requestedWindow && govPRModelsData._sampleQuery === sampleQuery && (govPRModelsData.sort || 'raw') === govPRModelsRankOrder && (govPRModelsData.failure_attribution || 'model') === govPRModelsFailures && (govPRModelsData.effort_source || 'measured') === govPRModelsEffortSource) return;
      govPRModelsWindow = requestedWindow;
      govPRModelsLoading = true;
      try {
        const res = await fetch(`/api/governor/pr-models?window=${encodeURIComponent(requestedWindow)}${sampleQuery}&sort=${encodeURIComponent(govPRModelsRankOrder)}&failures=${encodeURIComponent(govPRModelsFailures)}&effort_source=${encodeURIComponent(govPRModelsEffortSource)}`);
        if (res.ok) {
          const data = await res.json();
          govPRModelsData = { ...data, window: data?.window || requestedWindow, sort: data?.sort || govPRModelsRankOrder, _sampleQuery: sampleQuery };
        }
      } catch (_) {
        govPRModelsData = { window: requestedWindow, total: 0, buckets: [], _sampleQuery: sampleQuery };
      } finally {
        govPRModelsLoading = false;
        renderGovernorFromLastStatus();
      }
      // A control changed while this request was in flight: fetch again for it.
      if (governorPRModelsSampleQuery() !== sampleQuery || govPRModelsWindow !== requestedWindow) loadGovernorPRModels(true, govPRModelsWindow);
    }

    async function loadReviewerAccuracy(force) {
      if (reviewerAccuracyLoading) return;
      if (!force && reviewerAccuracyData) return;
      reviewerAccuracyLoading = true;
      try {
        const res = await fetch('/api/reviewer/accuracy');
        reviewerAccuracyData = res.ok ? await res.json() : { samples: 0, perspectives: [], reviewer_models: [] };
      } catch (_) {
        reviewerAccuracyData = { samples: 0, perspectives: [], reviewer_models: [] };
      } finally {
        reviewerAccuracyLoading = false;
        if (window._lastStatus?.governor) renderGovernor(window._lastStatus.governor, window._lastStatus.cadenceMatrix || [], window._lastStatus);
      }
    }

    // Head-to-head (eval) tile (#22316/#22358): Bradley-Terry ratings per
    // model × effort × run configuration over sandboxed eval runs. The judge
    // column is shown only when the judge is enabled, and is always labelled
    // as a separate judge score. The whole tile is gated on
    // features.contribute_eval_enabled (#28741): while evaluation mode is off
    // (the default) no eval task is ever handed out, so the box could only be
    // empty — it renders nowhere and its results are never requested.
    // governorEvalHeadToHeadEnabled prefers the status frame this render came
    // from and falls back to window._lastStatus, which every caller has
    // already received (renderGovernor runs from a status frame).
    function governorEvalHeadToHeadEnabled(data) {
      const feats = (data && data.features) || (window._lastStatus && window._lastStatus.features) || {};
      return feats.contribute_eval_enabled === true;
    }
    async function loadGovernorEvalHeadToHead(force) {
      if (!governorEvalHeadToHeadEnabled()) return;
      if (govEvalH2HLoading) return;
      if (!force && govEvalH2HData) return;
      govEvalH2HLoading = true;
      try {
        const res = await fetch('/api/contribute/eval-head-to-head?window=30d');
        govEvalH2HData = res.ok ? await res.json() : { rows: [] };
      } catch (_) {
        govEvalH2HData = { rows: [] };
      } finally {
        govEvalH2HLoading = false;
        renderGovernorFromLastStatus();
      }
    }

    function renderGovernorEvalHeadToHeadTile() {
      if (!governorEvalHeadToHeadEnabled()) return '';
      const data = govEvalH2HData;
      if (!data) {
        return '<div class="gov-pr-models"><div class="gov-pr-models-head"><div><div class="gov-pr-models-title">Head-to-head (eval)</div><div class="gov-pr-model-sub">Loading evaluation results…</div></div></div></div>';
      }
      const rows = data.rows || [];
      const judge = !!data.judge_enabled;
      const sub = `${rows.length} configuration${rows.length === 1 ? '' : 's'} · eval runs only · last ${data.window_days || 30}d · separate from production`;
      const table = rows.length ? `<table class="gov-pr-model-table" aria-label="Head-to-head evaluation results by configuration"><thead><tr><th>Configuration</th><th>Rating</th><th>W/T/L</th><th>Pairs</th>${judge ? '<th>Judge score</th>' : ''}</tr></thead><tbody>${rows.map(r => {
        const rating = r.rating == null ? '<span class="gov-pr-model-sub">unrated</span>' : `${Math.round(r.rating)}${r.interval_lo != null && r.interval_hi != null ? ` <span class="gov-pr-model-sub">(95% CI ${Math.round(r.interval_lo)}-${Math.round(r.interval_hi)})</span>` : ''}`;
        return `<tr><td>${escapeHtml(r.label || 'unknown')}<div class="gov-pr-model-sub">${escapeHtml(r.model || 'unknown')}${r.effort ? ' · ' + escapeHtml(r.effort) : ''}</div></td><td>${rating}</td><td>${r.wins || 0}/${r.ties || 0}/${r.losses || 0}</td><td>${r.pairs || 0}</td>${judge ? `<td>${r.judge_wins || 0}/${r.judge_ties || 0}/${r.judge_losses || 0}</td>` : ''}</tr>`;
      }).join('')}</tbody></table>` : '<div class="gov-pr-models-empty">No evaluation results recorded yet.</div>';
      return `<div class="gov-pr-models">
        <div class="gov-pr-models-head"><div><div class="gov-pr-models-title">Head-to-head (eval)</div><div class="gov-pr-model-sub">${sub}</div></div></div>
        ${table}
        <div class="gov-pr-model-sub gov-pr-model-sub-spaced">EVALUATION results from sandboxed same-issue runs (source: eval). Bradley-Terry, ties as half wins; configurations with fewer than 5 compared pairs are listed but unrated. Never mixed into the production effectiveness ranking above.</div>
      </div>`;
    }

    function renderReviewerAccuracyTile() {
      const data = reviewerAccuracyData;      const pct = v => `${((Number(v) || 0) * 100).toFixed(0)}%`;
      if (!data) {
        return '<div class="gov-pr-models"><div class="gov-pr-models-head"><div><div class="gov-pr-models-title">Reviewer accuracy</div><div class="gov-pr-model-sub">Loading verdict calibration…</div></div></div></div>';
      }
      const perspectives = data.perspectives || [];
      const models = data.reviewer_models || [];
      const row = g => `<tr><td>${escapeHtml(g.name || 'unknown')}</td><td>${pct(g.false_approve_rate)} <span class="gov-pr-model-sub">(${g.false_approvals || 0}/${g.approvals || 0})</span></td><td>${pct(g.false_block_rate)} <span class="gov-pr-model-sub">(${g.false_blocks || 0}/${g.blocks || 0})</span></td><td>${g.samples || 0}</td></tr>`;
      const modelLine = models.slice(0, 4).map(g => `${escapeHtml(g.name || 'unknown')}: FA ${pct(g.false_approve_rate)} (${g.false_approvals || 0}/${g.approvals || 0}) · FB ${pct(g.false_block_rate)} (${g.false_blocks || 0}/${g.blocks || 0})`).join('<br>');
      const conf = models.flatMap(g => (g.confidence_buckets || []).map(b => ({...b, model: g.name || 'unknown'}))).slice(0, 8);
      const confLine = conf.length ? `<div class="gov-pr-model-reworked"><div class="gov-pr-model-reworked-title">Confidence calibration by model</div><ol>${conf.map(b => `<li>${escapeHtml(b.model)} score ${escapeHtml(b.bucket)}: merge ${pct(b.merge_rate)} · bad ${pct(b.bad_outcome_rate)} · n=${b.samples || 0}</li>`).join('')}</ol></div>` : '';
      const empty = (data.recorded_verdicts || 0) > 0
        ? `<div class="gov-pr-models-empty">${data.recorded_verdicts || 0} reviewer verdict${(data.recorded_verdicts || 0) === 1 ? '' : 's'} recorded, but no merged/closed PR outcomes resolved yet.</div>`
        : '<div class="gov-pr-models-empty">No reviewer verdicts recorded in the window yet.</div>';
      const table = perspectives.length ? `<table class="gov-pr-model-table" aria-label="Reviewer accuracy by perspective"><thead><tr><th>Perspective</th><th>false approve</th><th>false block</th><th>sample</th></tr></thead><tbody>${perspectives.map(row).join('')}</tbody></table>` : empty;
      return `<div class="gov-pr-models">
        <div class="gov-pr-models-head"><div><div class="gov-pr-models-title">Reviewer accuracy</div><div class="gov-pr-model-sub">${data.samples || 0} verdict sample${(data.samples || 0) === 1 ? '' : 's'} · last ${data.window_days || 30}d</div></div></div>
        ${table}
        ${modelLine ? `<div class="gov-pr-model-sub gov-pr-model-sub-spaced">${modelLine}</div>` : ''}
        ${confLine}
      </div>`;
    }

    // Hive review cost per authoring model (#18717): what the hive's own
    // agents spent reviewing / fixing this model's PRs, from the cached
    // launch-cost join. "—" means no attributed usage, not $0.
    function governorPRModelHiveCostTip(b, data) {
      const hc = b && b.hive_cost;
      const cov = data && data.hive_cost_coverage;
      if (!hc || !cov || !cov.ready) return '';
      const prs = Number(hc.prs_with_cost) || 0;
      const usd = hc.usd == null ? '—' : fmtUSD(hc.usd);
      const per = hc.usd_per_merged_pr == null ? '' : ` · ${fmtUSD(hc.usd_per_merged_pr)} per merged PR`;
      const hours = Number(cov.window_hours) || 0;
      const windowLabel = hours ? ` (launch-cost window: last ${hours % 24 ? hours + 'h' : (hours / 24) + 'd'})` : '';
      const noUsage = hc.usd == null ? '\n— = no attributed usage, not $0' : '';
      return `\n\nHive review cost: ${usd} est. over ${prs} PR${prs === 1 ? '' : 's'} with launch records, ${Number(hc.launches) || 0} launch${hc.launches === 1 ? '' : 'es'}${per}${windowLabel}${noUsage}\n${cov.disclaimer || ''}`;
    }
    function governorPRModelsHiveCostNote(data) {
      const cov = data && data.hive_cost_coverage;
      if (!cov || !cov.ready || !(data.total > 0)) return '';
      const hours = Number(cov.window_hours) || 0;
      const span = hours ? `last ${hours % 24 ? hours + 'h' : (hours / 24) + 'd'}` : 'launch-cost window';
      const gaps = [];
      if (cov.unattributed_usd != null) gaps.push(`${fmtUSD(cov.unattributed_usd)} unattributed`);
      if (cov.backend_unsupported_usd != null) gaps.push(`${fmtUSD(cov.backend_unsupported_usd)} from backends without a usage timeline`);
      return `<div class="gov-pr-model-sub gov-pr-model-sub-spaced gov-pr-models-hive-cost">Hive review cost (hover a row) is an estimate over the ${escapeHtml(span)} of launch records${gaps.length ? '; not tied to any PR: ' + gaps.join(', ') : ''}. ${escapeHtml(cov.disclaimer || '')}</div>`;
    }
    // Rework table sort. It is separate from the sort on the model rows above
    // and is remembered per viewer. An empty key keeps the server's order.
    const GOV_PR_REWORK_COLUMNS = [
      ['model', 'Model'],
      ['first_pass', 'First-pass'],
      ['review_rounds', 'Review rounds'],
      ['fix_attempts', 'Fix attempts'],
      ['follow_up_commits', 'Follow-up commits'],
      ['median_merge', 'Median merge'],
      ['sample', 'Sample'],
    ];

    function loadGovernorPRModelReworkSort() {
      try {
        const [key, dir] = String(localStorage.getItem('hive-gov-pr-model-rework-sort') || '').split(':');
        if (key && (dir === 'asc' || dir === 'desc')) return { key, dir };
      } catch (_) { /* storage unavailable: use the server order */ }
      return { key: '', dir: 'desc' };
    }

    // A new column sorts most to least first (Model A to Z); clicking the
    // active column again flips the direction.
    function setGovernorPRModelReworkSort(key) {
      if (!GOV_PR_REWORK_COLUMNS.some(([k]) => k === key)) return;
      govPRModelReworkSort = govPRModelReworkSort.key === key
        ? { key, dir: govPRModelReworkSort.dir === 'desc' ? 'asc' : 'desc' }
        : { key, dir: key === 'model' ? 'asc' : 'desc' };
      try {
        localStorage.setItem('hive-gov-pr-model-rework-sort', `${govPRModelReworkSort.key}:${govPRModelReworkSort.dir}`);
      } catch (_) { /* storage unavailable: keep the choice for this page only */ }
      renderGovernorFromLastStatus();
      // The card re-renders from scratch; keep keyboard focus on the header.
      if (typeof document !== 'undefined') document.querySelector(`.gov-pr-model-table .gov-pr-model-sort[data-arg0="${key}"]`)?.focus({ preventScroll: true });
    }
    window.setGovernorPRModelReworkSort = setGovernorPRModelReworkSort;

    // The values a column sorts on, compared in turn. Review rounds and fix
    // attempts compare the average, then the worst. null means nothing to sort on.
    function governorPRModelReworkValues(b, key) {
      const rw = b?.rework || {};
      const num = v => Number(v) || 0;
      switch (key) {
        case 'first_pass': return [num(rw.first_pass_merge_rate)];
        case 'review_rounds': return [num(rw.avg_review_rounds), num(rw.worst_review_rounds)];
        case 'fix_attempts': return [num(rw.avg_fix_attempts), num(rw.worst_fix_attempts)];
        case 'follow_up_commits': return rw.avg_follow_up_commits == null ? null : [num(rw.avg_follow_up_commits)];
        case 'median_merge': return num(rw.median_time_to_merge_minutes) > 0 ? [num(rw.median_time_to_merge_minutes)] : null;
        case 'sample': return [num(rw.sample_prs)];
        default: return null;
      }
    }

    // Rows with sample 0 go last in both directions, then rows with no value.
    function governorPRModelReworkRows(data) {
      const rows = govPRModelsSplitEffort ? governorPRModelEffortRows(data?.buckets) : [...(data?.buckets || [])];
      const { key, dir } = govPRModelReworkSort;
      if (!GOV_PR_REWORK_COLUMNS.some(([k]) => k === key)) return rows;
      const sign = dir === 'asc' ? 1 : -1;
      const byName = (a, b) => String(a.model || 'unknown').localeCompare(String(b.model || 'unknown')) || String(a.backend || '').localeCompare(String(b.backend || '')) || String(a.effort || '').localeCompare(String(b.effort || ''));
      return rows.sort((a, b) => {
        const aEmpty = !a.rework?.sample_prs, bEmpty = !b.rework?.sample_prs;
        if (aEmpty !== bEmpty) return aEmpty ? 1 : -1;
        if (key === 'model') return sign * byName(a, b);
        const av = governorPRModelReworkValues(a, key), bv = governorPRModelReworkValues(b, key);
        if ((av === null) !== (bv === null)) return av === null ? 1 : -1;
        const diff = av ? av.map((v, i) => v - bv[i]).find(d => d !== 0) : 0;
        return diff ? sign * diff : byName(a, b);
      });
    }

    // Same accessible header button as the sortable column headers elsewhere on
    // the card: a real button whose aria-label carries the sort state.
    function governorPRModelReworkHeadHtml([key, label]) {
      const active = govPRModelReworkSort.key === key;
      const asc = govPRModelReworkSort.dir === 'asc';
      const order = key === 'model' ? (asc ? 'A to Z' : 'Z to A') : (asc ? 'least to most' : 'most to least');
      const ariaLabel = active ? `${label}, sorted ${order}. Activate to reverse.` : `Sort by ${label}`;
      const arrow = active ? `<span class="gov-pr-model-sort-arrow" aria-hidden="true">${asc ? '▴' : '▾'}</span>` : '';
      return `<th><button type="button" class="gov-pr-model-sort${active ? ' active' : ''}" data-action="setGovernorPRModelReworkSort" data-arg0="${key}" aria-label="${escapeHtml(ariaLabel)}">${label}${arrow}</button></th>`;
    }

    // governorPRModelEffortChipHtml renders a row's effort chip (#21605),
    // marked when the combined effort-provenance view (#22390) folded
    // inferred or unknown-provenance runs into the row's ranking: a marked
    // chip is never read as a fully measured one.
    function governorPRModelEffortChipHtml(b) {
      if (!b.effort) return '';
      const inferred = (b.inferred_runs || 0) + (b.unknown_runs || 0);
      const mark = inferred ? ` <span class="gov-pr-model-effort-src" title="${inferred} of this row's runs have inferred or unknown effort provenance (shown because the 'all effort' view is on)">~${inferred}</span>` : '';
      return ` <b title="Reasoning effort; unknown means none was recorded${inferred ? `; ${inferred} runs of inferred or unknown provenance are folded in` : ''}">(${escapeHtml(b.effort_label || b.effort)})</b>${mark}`;
    }

    function governorPRModelReworkTableHtml(data) {
      return `<div class="gov-pr-model-sub gov-pr-model-sub-spaced">Rework by model${govPRModelsSplitEffort ? ' and effort' : ''}. Click a column to sort. This table keeps its own sort: the controls for the model rows above do not change it. Rows with sample 0 stay last. Unranked rows do not meet the card's minimum sample requirements.</div>
      <table class="gov-pr-model-table" aria-label="PR rework by model">
        <thead><tr>${GOV_PR_REWORK_COLUMNS.map(governorPRModelReworkHeadHtml).join('')}</tr></thead>
        <tbody>${governorPRModelReworkRows(data).map(b => {
          const rw = b.rework || {};
          // Sample 0 means nothing was measured: show a dash, not a zero.
          const measured = value => rw.sample_prs ? value() : '—';
          const unranked = b.effectiveness && !b.effectiveness.rank && !governorPRModelUnattributed(b);
          const effort = governorPRModelEffortChipHtml(b);
          return `<tr>
            <td><b>${escapeHtml(b.model || 'unknown')}</b>${effort}${unranked ? ' <span class="gov-pr-model-sub">unranked</span>' : ''}<div class="gov-pr-model-sub">${escapeHtml(b.backend || 'unknown')}</div></td>
            <td>${measured(() => `${((rw.first_pass_merge_rate || 0) * 100).toFixed(0)}%`)}</td>
            <td>${measured(() => `${(rw.avg_review_rounds || 0).toFixed(1)} / ${rw.worst_review_rounds ?? '—'}`)}</td>
            <td>${measured(() => `${(rw.avg_fix_attempts || 0).toFixed(1)} / ${rw.worst_fix_attempts ?? '—'}`)}</td>
            <td>${measured(() => rw.avg_follow_up_commits == null ? '—' : rw.avg_follow_up_commits.toFixed(1))}</td>
            <td>${formatFixTime(rw.median_time_to_merge_minutes || 0)}</td>
            <td>${rw.sample_prs || 0}</td>
          </tr>`;
        }).join('')}</tbody>
      </table>`;
    }

    // Timed boost (#21676): owner-only control on the Governor card, backed by
    // GET/POST/DELETE /api/governor/boost. govBoost is null until the first
    // read; unavailable (not an owner, or no governor) hides the control.
    const GOV_BOOST_DURATIONS = ['1h', '2h', '4h', '8h', '24h', '48h', '72h'];
    let govBoost = null;
    let govBoostDuration = '2h';
    let govBoostBusy = false;
    // Re-read at most this often while rendering so issuesTaken and automatic
    // expiry do not go stale between page loads.
    const GOV_BOOST_REFRESH_MS = 30000;
    let govBoostLoadedAt = 0;
    let govBoostLoading = false;
    async function loadGovernorBoost() {
      if (govBoostLoading) return;
      govBoostLoading = true;
      const prev = govBoost && !govBoost.unavailable ? govBoost : null;
      try {
        const res = await fetch('/api/governor/boost');
        govBoost = res.ok ? await res.json() : { unavailable: true };
      } catch (_) {
        // A transient failure on a refresh keeps the last known state.
        govBoost = prev || { unavailable: true };
      } finally {
        govBoostLoading = false;
        govBoostLoadedAt = Date.now();
      }
      renderGovernorFromLastStatus();
    }
    function governorBoostNeedsRefresh() {
      if (govBoostLoading || govBoostBusy) return false;
      const age = Date.now() - govBoostLoadedAt;
      if (govBoost === null) return true;
      if (govBoost.unavailable) return false;
      if (age >= GOV_BOOST_REFRESH_MS) return true;
      // Boost ran past its end time: pick up the server-side expiry promptly.
      const end = govBoost.active && govBoost.expiresAt ? Date.parse(govBoost.expiresAt) : NaN;
      return !isNaN(end) && end <= Date.now() && age >= 2000;
    }
    function setGovernorBoostDuration(value) {
      if (GOV_BOOST_DURATIONS.includes(value)) govBoostDuration = value;
    }
    window.setGovernorBoostDuration = setGovernorBoostDuration;
    async function govBoostRequest(method, body) {
      if (govBoostBusy) return;
      govBoostBusy = true;
      try {
        const opts = { method };
        if (body) { opts.headers = { 'Content-Type': 'application/json' }; opts.body = JSON.stringify(body); }
        const res = await fetch('/api/governor/boost', opts);
        const data = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(data.error || `server returned ${res.status}`);
        govBoost = data;
        govBoostLoadedAt = Date.now();
        showToast(method === 'DELETE' ? 'Boost stopped' : `Boost started for ${govBoostDuration}`, 'success');
      } catch (err) {
        showToast(`Boost failed: ${err.message}`, 'error');
      } finally {
        govBoostBusy = false;
        renderGovernorFromLastStatus();
      }
    }
    function startGovernorBoost() { return govBoostRequest('POST', { duration: govBoostDuration }); }
    function stopGovernorBoost() { return govBoostRequest('DELETE'); }
    window.startGovernorBoost = startGovernorBoost;
    window.stopGovernorBoost = stopGovernorBoost;
    function renderGovernorBoost() {
      const b = govBoost;
      if (!b || b.unavailable) return '';
      if (b.active) {
        const end = b.expiresAt ? new Date(b.expiresAt) : null;
        const endText = end && !isNaN(end) ? formatDashboardDateTime(end, undefined, 'unknown') : 'unknown';
        const by = b.startedBy ? ` by ${escapeHtml(b.startedBy)}` : '';
        return `<div class="gov-boost gov-boost-active" role="status"><span>Boost active${by}: ends ${escapeHtml(endText)} · ${Number(b.issuesTaken) || 0} issues taken so far</span> <button type="button" class="hv-btn btn-danger btn-sm" data-action="stopGovernorBoost" ${govBoostBusy ? 'disabled' : ''}>Stop</button></div>`;
      }
      const opts = GOV_BOOST_DURATIONS.map(d => `<option value="${d}"${d === govBoostDuration ? ' selected' : ''}>${d}</option>`).join('');
      return `<div class="gov-boost"><label>Boost for <select class="hv-btn btn-secondary btn-sm" data-change-action="setGovernorBoostDuration" data-arg-types="v" aria-label="Boost duration">${opts}</select></label> <button type="button" class="hv-btn btn-primary btn-sm" data-action="startGovernorBoost" ${govBoostBusy ? 'disabled' : ''} title="Run scanner agents at the continuous cadence for this long">Boost</button></div>`;
    }
    // Per-executor configuration comparison (#22356): each executor's run
    // configurations side by side, solo / +prewalk / +advisor / both, with
    // the delta against its solo configuration. 'not enough data' marks a
    // delta whose sides do not both meet the sample threshold; a legacy row
    // is never the baseline.
    function governorPRModelComparisonCellHtml(value, isRate) {
      if (value == null) return 'unknown';
      return isRate ? `${Math.round((Number(value) || 0) * 100)}%` : String(Math.round(Number(value) || 0));
    }
    function governorPRModelComparisonHtml(list) {
      const groups = list.map(g => {
        const rows = (g.rows || []).map(r => {
          let vsSolo;
          if (g.solo && r.config_id === g.solo.config_id) vsSolo = 'baseline';
          else if (!g.solo) vsSolo = 'no solo baseline';
          else if (!r.delta) vsSolo = 'not enough data';
          else vsSolo = `${Math.round((Number(r.delta.merge_rate) || 0) * 100)}% merge · ${(Number(r.delta.avg_review_rounds) || 0).toFixed(1)} rounds${Number(r.delta.tokens_per_merged_pr_ratio || 0) > 0 ? ` · ×${(Number(r.delta.tokens_per_merged_pr_ratio) || 0).toFixed(1)} tokens` : ''}`;
          const ci = Array.isArray(r.merge_rate_ci) && r.merge_rate_ci.length === 2 ? `<span class="gov-pr-model-ci">n=${r.prs || 0} · ${Math.round((Number(r.merge_rate_ci[0]) || 0) * 100)}-${Math.round((Number(r.merge_rate_ci[1]) || 0) * 100)}%</span>` : '';
          return `<tr><td><div class="gov-pr-model-name">${escapeHtml(r.configuration || 'unknown')}</div><div class="gov-pr-model-sub">${escapeHtml(r.mode || 'unknown')}</div></td>` +
            `<td class="gov-pr-model-metric">${r.prs || 0}</td>` +
            `<td class="gov-pr-model-metric">${r.merged_prs || 0}</td>` +
            `<td class="gov-pr-model-metric">${escapeHtml(governorPRModelComparisonCellHtml(r.merge_rate, true))}${ci}</td>` +
            `<td class="gov-pr-model-metric">${(Number(r.avg_review_rounds) || 0).toFixed(1)}</td>` +
            `<td class="gov-pr-model-metric">${r.runs || 0}</td>` +
            `<td class="gov-pr-model-metric">${escapeHtml(governorPRModelComparisonCellHtml(r.tokens_per_merged_pr))}</td>` +
            `<td>${escapeHtml(vsSolo)}</td></tr>`;
        }).join('');
        return `<details class="gov-pr-model-compare" data-keep="${escapeHtml('pr-models:compare:' + (g.model || '') + '|' + (g.effort || ''))}"><summary>${escapeHtml(g.model || 'unknown')}${g.effort ? ` · effort ${escapeHtml(g.effort)}` : ''}</summary>` +
          `<table class="gov-pr-model-compare-table"><thead><tr><th>Configuration</th><th>PRs</th><th>Merged</th><th>Merge rate</th><th>Review rounds</th><th>Runs</th><th>Tokens / merged PR</th><th>vs solo</th></tr></thead><tbody>${rows}</tbody></table></details>`;
      }).join('');
      return `<div class="gov-pr-model-sub gov-pr-model-sub-spaced">Prewalk and advisor by executor</div>${groups}`;
    }

    // The split view (#22318): one row per model x effort x run
    // configuration, listed under the model rollup.
    function governorPRModelSplitRowHtml(r) {
      // #23154/#23109: the server groups spelling variants, puts the CLI and
      // effort label in the heading, and lists the merged spellings for the
      // tooltip.
      const heading = r.heading || `${r.model || 'unknown'} (${r.effort_label || r.effort || 'unknown'})`;
      const seen = Array.isArray(r.model_spellings) && r.model_spellings.length > 1 ? ` · seen as ${r.model_spellings.join(', ')}` : '';
      return `<div class="gov-pr-model-sub gov-pr-model-sub-spaced" title="${escapeHtml(`${r.configuration || 'unknown'}${seen}`)}">#${r.effectiveness_rank || '-'} <b>${escapeHtml(heading)}</b> · ${escapeHtml(r.configuration || 'unknown')} · score ${(Number(r.score) || 0).toFixed(3)} · ${r.merged_prs || 0} merged of ${r.prs || 0} PRs · ${r.runs || 0} runs</div>`;
    }
    function governorPRModelSplitRowsHtml(split) {
      const ranked = (split.ranked || []).map(governorPRModelSplitRowHtml).join('');
      const insufficient = (split.insufficient || []).length
        ? `<div class="gov-pr-model-sub gov-pr-model-sub-spaced">Not enough data yet (split by model, effort and run configuration)</div>${(split.insufficient || []).map(governorPRModelSplitRowHtml).join('')}`
        : '';
      return `<div class="gov-pr-model-sub gov-pr-model-sub-spaced">Ranked (split by model, effort and run configuration)</div>${ranked}${insufficient}`;
    }

    function renderGovernorPRModelsTile() {
      const data = governorPRModelsDataCurrent(govPRModelsData) ? govPRModelsData : null;
      const total = data?.total || 0;
      const buttons = ['7d', '30d', 'all'].map(w => `<button type="button" class="${govPRModelsWindow === w ? 'active' : ''}" data-action="setGovernorPRModelsWindow" data-arg0="${w}" title="Show PRs authored in ${w === 'all' ? 'all time' : 'the last ' + w}">${w}</button>`).join('');
      // Failure-attribution toggle (#22313): model-attributable by default,
      // "all failures" restores the previous behavior.
      const failureButtons = [['model', 'Model fails'], ['all', 'All fails']].map(([v, label]) => `<button type="button" class="${govPRModelsFailures === v ? 'active' : ''}" data-action="setGovernorPRModelsFailureAttribution" data-arg0="${v}" title="${v === 'model' ? 'Charge the score only with failures the model caused; setup failures move to the setup reliability column' : 'Charge every recorded failure to the model, as this card did before failure attribution'}">${label}</button>`).join('');
      const colSort = govPRModelsColumnSort;
      // An active column sort also shows as a pill, so it stays visible (and
      // reversible) on narrow screens, where the header row is hidden.
      const colSortLabel = colSort.key ? governorPRModelSortLabel(colSort.key) : '';
      const colSortButton = colSortLabel ? `<button type="button" class="active gov-pr-models-colsort" data-action="setGovernorPRModelsColumnSort" data-arg0="${colSort.key}" title="Sorted by ${escapeHtml(colSortLabel)}. Click to reverse; choose rank or PR count to go back.">${escapeHtml(colSortLabel)} ${colSort.dir === 'asc' ? '▴' : '▾'}</button>` : '';
      const sortButtons = [['effectiveness', 'rank'], ['count', 'PR count']].map(([v, label]) => `<button type="button" class="${!colSort.key && govPRModelsSort === v ? 'active' : ''}" data-action="setGovernorPRModelsSort" data-arg0="${v}" title="Sort PRs by model by ${label}">${label}</button>`).join('') + colSortButton + governorPRModelsSplitEffortButton() +
        [['measured', 'measured effort'], ['all', 'all effort']].map(([v, label]) => `<button type="button" class="${govPRModelsEffortSource === v ? 'active' : ''}" data-action="setGovernorPRModelsEffortSource" data-arg0="${v}" title="${v === 'measured' ? 'Rank each effort only on runs the CLI or operator actually set (observed or explicit); inferred and legacy records are excluded' : 'Add inferred and unknown-provenance runs back into the effort ranking, with the affected rows marked'}">${label}</button>`).join('') +
        [['raw', 'raw score'], ['adjusted', 'difficulty-adjusted']].map(([v, label]) => `<button type="button" class="${govPRModelsRankOrder === v ? 'active' : ''}" data-action="setGovernorPRModelsRankOrder" data-arg0="${v}" title="Rank and tier models by the ${label} score">${label}</button>`).join('');
      const modelRows = data ? governorPRModelRows(data) : [];
      const modelCount = data && Array.isArray(data.buckets) ? data.buckets.length : 0;
      const minMerged = data?.min_merged_prs || 5;
      // Collapsed summary "#1": under rank or PR count, the first row shown (as
      // before); under a column sort, the rank leader (rank 1), if any.
      const topRow = colSort.key ? (data?.buckets || []).find(b => b?.effectiveness?.rank === 1) : modelRows[0];
      const topModel = topRow && ((topRow.model || 'unknown') + (topRow.effort ? ` · ${topRow.effort}` : ''));
      const verdictCounts = governorPRModelsSummaryCounts();
      const collapsedSummary = !govPRModelsDetailed && verdictCounts ? escapeHtml(verdictCounts) : topModel ? `#1 ${escapeHtml(topModel)} · ${modelCount} model${modelCount === 1 ? '' : 's'}` : `${modelCount} model${modelCount === 1 ? '' : 's'}`;
      const minRuns = data?.min_runs || 0;
      const applied = governorPRModelsAppliedSample(data);
      const rankRule = data?.sample_basis === 'runs' ? `${applied.min} runs` : `${data?.min_sample || minMerged} merged${minRuns ? ` and ${minRuns} runs` : ''}`;
      const summaryData = governorPRModelsSummaryCurrent();
      const summaryBaseline = !govPRModelsDetailed && summaryData ? governorPRModelsSummaryBaselineHtml(summaryData) : '';
      const summarySubtitle = summaryData ? `${summaryData.total || 0} agent-authored PR${(summaryData.total || 0) === 1 ? '' : 's'} · good, mixed or poor against this hive's baseline` : 'Loading verdicts…';
      const subtitle = !govPRModelsDetailed ? summarySubtitle : `${total} agent-authored PR${total === 1 ? '' : 's'} · rank requires ${rankRule}${data?.sample_fallback ? ' (no runs recorded: counted on merged PRs)' : ''}${govPRModelsFailures === 'all' ? ' · charging all failures' : ' · model-attributable failures'}`;
      // Emit the saved collapse state in the markup itself. renderGovernor
      // replays sparklines (a layout read) before applySectionCollapse runs on
      // this subsection, so a body emitted expanded and collapsed afterwards
      // runs the .section-body max-height/opacity transition: the ranking
      // flashed open on every re-render of a collapsed subsection.
      const collapsed = isSectionCollapsed('governor-pr-models-section');
      const collapsedCls = collapsed ? ' collapsed' : '';
      const rows = !data
        ? '<div class="gov-pr-models-empty">Loading PRs by model…</div>'
        : total === 0
          ? '<div class="gov-pr-models-empty">No agent-authored PRs in window.</div>'
          : modelRows.map((b, rowIdx) => {
              const prs = b.prs || 0;
              const share = total ? (prs / total * 100) : 0;
              const mergedPct = prs ? (b.merged || 0) / prs * 100 : 0;
              const openPct = prs ? (b.open || 0) / prs * 100 : 0;
              const closedPct = Math.max(0, 100 - mergedPct - openPct);
              const rw = b.rework || {};
              const eff = b.effectiveness || {};
              const pct = v => `${((Number(v) || 0) * 100).toFixed(0)}%`;
              const unattributed = governorPRModelUnattributed(b);
              // Tier headers only while rows are in rank order (#22314).
              const prevTier = rowIdx > 0 ? (modelRows[rowIdx - 1]?.effectiveness?.tier || 0) : 0;
              const tierHead = !colSort.key && govPRModelsSort === 'effectiveness' && !govPRModelsSplitEffort && eff.tier && eff.tier !== prevTier
                ? `<div class="gov-pr-model-tier">Tier ${eff.tier} · differences within a tier are not significant</div>` : '';
              const evidence = governorPRModelEvidenceText(eff);
              const singleSetup = eff.concentrated ? `<span class="gov-pr-model-effort" title="One contributor (${pct(eff.top_contributor_share)}) or one configuration (${pct(eff.top_configuration_share)}) produced most of this row's evidence">single setup</span>` : '';
              const rank = eff.rank ? `<span class="gov-pr-model-rank">#${eff.rank}</span>` : (unattributed ? '<span class="gov-pr-model-rank unattributed" title="No model recorded on these PRs; listed but not ranked">unattributed</span>' : '');
              const measured = Number(eff.runs || 0) > 0;
              const runPct = v => measured ? pct(v) : '—';
              const ci = r => Array.isArray(r) && r.length === 2 ? ` (95% CI ${pct(r[0])}–${pct(r[1])})` : '';
              const values = {
                merged: String(eff.merged_prs ?? b.merged ?? 0),
                first_pass: pct(eff.first_pass_merge_rate ?? rw.first_pass_merge_rate),
                pr_runs: runPct(eff.verified_pr_run_rate),
                fail: runPct(eff.failure_rate),
                task_fail: String(eff.task_failed_runs ?? 0),
                setup: (() => {
                  const attempted = Number(eff.runs || 0) + Number(eff.setup_failed_runs || 0);
                  if (attempted <= 0) return '—';
                  const env = Number(eff.environment_failed_runs || 0);
                  const unspec = Number(eff.unspecified_failed_runs || 0);
                  return `<span title="${env} environment and ${unspec} unclassified of the ${Number(eff.setup_failed_runs || 0)} setup failures">${pct(eff.setup_reliability)} · ${Number(eff.setup_failed_runs || 0)} setup fails</span>`;
                })(),
                unspec: String(eff.unspecified_failed_runs ?? 0),
                no_ship: runPct(eff.nothing_to_ship_rate),
                runs: measured ? String(eff.runs) : runPct(0),
                ci_first: governorPRModelSampledPct(eff.first_push_ci_pass_rate, eff.first_push_ci_samples),
                maint_edit: governorPRModelSampledPct(eff.maintainer_edit_rate, eff.maintainer_edit_samples),
                hive_fixer: governorPRModelSampledPct(eff.hive_fixer_share, eff.hive_fixer_samples),
                revert: governorPRModelSampledPct(eff.revert_rate_14d, eff.revert_eligible_14d),
                closed: governorPRModelSampledPct(eff.closed_unmerged_rate, (b.merged || 0) + (b.closed_unmerged || 0)),
                claim_pr: escapeHtml(governorPRModelSampledMinutes(eff.median_claim_to_pr_minutes, eff.claim_to_pr_samples)),
                pr_merge: escapeHtml(governorPRModelSampledMinutes(eff.median_pr_to_merge_minutes, eff.pr_to_merge_samples)),
                tokens_run: governorPRModelUsageTokens(eff.median_tokens_per_run),
                tokens_pr: governorPRModelTokensPerPR(eff),
                cost_pr: governorPRModelUsageCost(eff.cost_per_merged_pr_usd),
              };
              // Sample size and compact Wilson 95% interval under each primary
              // rate, the full interval on hover (#22319). No interval, no change.
              const rateCI = (v, r, n) => {
                if (!Array.isArray(r) || r.length !== 2) return v;
                const size = Number(n) || 0;
                return `<span class="gov-pr-model-rate" title="95% Wilson interval ${pct(r[0])} to ${pct(r[1])} over n=${size}">${v}<span class="gov-pr-model-ci">n=${size} · ${Math.round((Number(r[0]) || 0) * 100)}-${pct(r[1])}</span></span>`;
              };
              const cells = {
                ...values,
                first_pass: rateCI(values.first_pass, eff.first_pass_merge_rate_ci || rw.first_pass_merge_rate_ci, eff.first_pass_merge_rate_n ?? eff.merged_prs ?? rw.sample_prs),
                pr_runs: measured ? rateCI(values.pr_runs, eff.verified_pr_run_rate_ci, eff.verified_pr_run_rate_n ?? eff.runs) : values.pr_runs,
                fail: measured ? rateCI(values.fail, eff.failure_rate_ci, eff.failure_rate_n ?? eff.runs) : values.fail,
                no_ship: measured ? rateCI(values.no_ship, eff.nothing_to_ship_rate_ci, eff.nothing_to_ship_rate_n ?? eff.runs) : values.no_ship,
              };
              const metrics = `<div class="gov-pr-model-metrics" role="group" aria-label="Model effectiveness metrics">${GOV_PR_MODEL_COLUMNS.map(([key, label]) => `<div class="gov-pr-model-metric" data-label="${label}">${cells[key]}</div>`).join('')}</div>`;
              const backends = Array.isArray(b.backends) && b.backends.length ? b.backends : String(b.backend || 'unknown').split(',').map(x => x.trim()).filter(Boolean);
              const backendChips = backends.map(x => `<span class="gov-pr-model-backend">${escapeHtml(x)}</span>`).join('');
              const sliceRework = s => `${s.prs || 0} PRs (${s.merged || 0} merged, ${s.open || 0} open, ${s.closed_unmerged || 0} closed-unmerged) · first pass ${s.first_pass_merged || 0}/${s.sample_prs || 0} · avg rounds ${(s.avg_review_rounds || 0).toFixed(1)} · avg fix attempts ${(s.avg_fix_attempts || 0).toFixed(1)}`;
              const sources = (b.sources || []).map(src => `${src.model || 'unknown'} / ${src.backend || 'unknown'}: ${sliceRework(src)}`).join('\n');
              const effortBreakdown = (b.efforts || []).map(e => `effort ${e.effort || 'unknown'}: ${sliceRework(e)}`).join('\n');
              const sliceDetail = governorPRModelSliceDetail(b);
              const agentBreakdown = (b.agents || []).map(a => `${a.agent || 'unknown'} / ${a.backend || b.backend || 'unknown'}: ${a.prs} PRs (${a.merged || 0} merged, ${a.open || 0} open, ${a.closed_unmerged || 0} closed-unmerged)`).join('\n');
              // Why the closed-unmerged PRs were closed (#18719); empty when the server predates the field.
              const closeReasons = b.closed_unmerged_reasons && (b.closed_unmerged || 0) > 0 ? ` (${b.closed_unmerged_reasons.superseded || 0} superseded · ${b.closed_unmerged_reasons.duplicate || 0} duplicate · ${b.closed_unmerged_reasons.other || 0} other)` : '';
              // PRs a replacement carried forward (#24969): counted through that chain, not as closed.
              const movedReasons = b.closed_unmerged_reasons && (b.closed_unmerged_reasons.moved || 0) > 0 ? ` · ${b.closed_unmerged_reasons.moved} moved into a replacement PR` : '';
              const scoreFormula = measured ? ` × (1 − upper bound of fail) × (1 − upper bound of no ship)${((eff.rework_pushed_runs || 0) + (eff.rework_no_push_runs || 0)) >= 10 ? ` × (1 − lower bound of rework no-push, ${eff.rework_no_push_runs || 0} of ${(eff.rework_pushed_runs || 0) + (eff.rework_no_push_runs || 0)} rework runs with a known push)` : ''}, over ${eff.runs} runs` : ' (first-pass bound only: no runs recorded, so the run factors were skipped)';
              const scoreLine = eff.rank ? `\nRank #${eff.rank} · score ${(Number(eff.score) || 0).toFixed(3)} = Wilson lower bound(${eff.first_pass_merged ?? '?'}/${eff.merged_prs ?? b.merged ?? 0} first pass)${scoreFormula}` : (unattributed ? '\nUnattributed: no model recorded, listed but not ranked' : `\nUnranked: fewer than ${data.min_merged_prs || 5} merged PRs${minRuns ? ` or ${minRuns} runs` : ''}`);
              const adjusted = eff.adjusted_score != null || eff.difficulty_factor != null
                ? `\nAdjusted score ${(Number(eff.adjusted_score) || 0).toFixed(3)}${eff.adjusted_fallback ? ' (no merged PR of known difficulty: equals the raw score)' : ` = score × difficulty factor ${(Number(eff.difficulty_factor) || 1).toFixed(2)}`}` : '';
              const tierLine = eff.tier ? `\nTier ${eff.tier}${Array.isArray(eff.score_interval) && eff.score_interval.length === 2 ? ` · score interval ${(Number(eff.score_interval[0]) || 0).toFixed(3)}–${(Number(eff.score_interval[1]) || 0).toFixed(3)}` : ''}` : '';
              const evidenceLine = evidence ? `\nEvidence: ${evidence}${eff.concentrated ? ' · single setup' : ''}` : '';
              const effortChip = governorPRModelEffortChipHtml(b); const modelDisplay = b.model === 'router-alias-unresolved' ? 'router alias (model not resolved)' : (b.model || 'unknown'); const outsideQueueChip = (b.outside_queue_prs || 0) > 0 ? `<span class="gov-pr-model-effort" title="${b.outside_queue_prs} of ${prs} PRs opened outside the hive queue">${pct(b.outside_queue_share)} outside the queue</span>` : '';
              const tip = `${modelDisplay}${b.effort ? ` at effort ${b.effort}` : ''} via ${backends.join(', ')}${scoreLine}${adjusted}${tierLine}${evidenceLine}\n${prs} PRs (${share.toFixed(1)}%)${(b.outside_queue_prs || 0) > 0 ? ` · ${b.outside_queue_prs} outside the queue (${pct(b.outside_queue_share)})` : ''}\n${b.merged || 0} merged · ${b.open || 0} open · ${b.closed_unmerged || 0} closed-unmerged${closeReasons}${movedReasons}\nFirst-pass ${values.first_pass}${ci(eff.first_pass_merge_rate_ci || rw.first_pass_merge_rate_ci)} · PR run rate ${values.pr_runs}${measured ? ci(eff.verified_pr_run_rate_ci) : ''} · failure ${values.fail}${measured ? ci(eff.failure_rate_ci) : ''} · nothing-to-ship ${values.no_ship}${measured ? ci(eff.nothing_to_ship_rate_ci) : ''}${measured ? '' : '\n— = no runs recorded, not a measured 0%'}\nAvg rounds ${(rw.avg_review_rounds || 0).toFixed(1)} · avg fix attempts ${(rw.avg_fix_attempts || 0).toFixed(1)}\nCI 1st push ${values.ci_first} of ${eff.first_push_ci_samples || 0} measured · maintainer edit ${values.maint_edit} of ${eff.maintainer_edit_samples || 0} measured · reverted within 14d ${values.revert} of ${eff.revert_eligible_14d || 0} old enough · claim→PR over ${eff.claim_to_pr_samples || 0} runs · PR→merge over ${eff.pr_to_merge_samples || 0} PRs${sources ? '\n\nRaw model ids folded into this row:\n' + sources : ''}${agentBreakdown ? '\n\n' + agentBreakdown : ''}${effortBreakdown ? '\n\nBy effort:\n' + effortBreakdown : ''}${governorPRModelHiveCostTip(b, data)}${sliceDetail ? '\n\n' + sliceDetail : ''}`;
              return `${tierHead}<div class="gov-pr-model-row${unattributed ? ' unattributed' : ''}" title="${escapeHtml(tip)}">
                <div><div class="gov-pr-model-name">${rank}<b>${escapeHtml(modelDisplay)}</b>${effortChip}${singleSetup}${outsideQueueChip}</div><div class="gov-pr-model-sub">${backendChips}${b.effort ? '' : governorPRModelPRsToggleHtml(b.model || 'unknown')}</div>${evidence ? `<div class="gov-pr-model-sub gov-pr-model-evidence">${escapeHtml(evidence)}</div>` : ''}</div>
                <div class="gov-pr-model-bar" aria-label="${escapeHtml(tip)}">
                  <div class="gov-pr-model-seg merged" style="width:${mergedPct}%"></div>
                  <div class="gov-pr-model-seg open" style="width:${openPct}%"></div>
                  <div class="gov-pr-model-seg closed" style="width:${closedPct}%"></div>
                </div>
                ${metrics}
                <div class="gov-pr-model-share">${prs} · ${share.toFixed(1)}%</div>
              </div>${b.effort ? '' : governorPRModelPRListHtml(b.model || 'unknown')}`;
            }).join('');
      const configComparison = data && Array.isArray(data.config_comparison) && data.config_comparison.length ? governorPRModelComparisonHtml(data.config_comparison) : '';
      const splitRowsHtml = data && data.split_rows && ((data.split_rows.ranked || []).length || (data.split_rows.insufficient || []).length) ? governorPRModelSplitRowsHtml(data.split_rows) : '';
      const reworkTable = data && total > 0 ? governorPRModelReworkTableHtml(data) : '';
      const mostReworked = data && (data.most_reworked || []).length ? `<div class="gov-pr-model-reworked">
        <div class="gov-pr-model-reworked-title">Most reworked PRs</div>
        <ol>${(data.most_reworked || []).map(pr => {
          const label = `${pr.repo || ''}#${pr.number || ''}`;
          const href = pr.url ? ` href="${escapeHtml(pr.url)}" target="_blank" rel="noopener"` : '';
          const fixers = (pr.fixer_models || []).length ? ` · fixer ${escapeHtml((pr.fixer_models || []).join(', '))}` : '';
          return `<li><a${href}>${escapeHtml(label)}</a> ${escapeHtml(pr.model || 'unknown')} · ${pr.review_rounds || 0} rounds · ${pr.fix_attempts || 0} fixes · ${pr.follow_up_commits || 0} follow-up commits${fixers}</li>`;
        }).join('')}</ol>
      </div>` : '';
      const cov = data && data.coverage;
      const covParts = [];
      if (cov && cov.closed_prs_partial) covParts.push(`closed PRs: last ${cov.closed_pr_lookback_days || 0} days scanned${data.earliest_pr_created_at ? ` (earliest counted ${escapeHtml(String(data.earliest_pr_created_at).slice(0, 10))})` : ''}`);
      if (cov && cov.runs_partial) covParts.push(`runs: ${cov.runs_since ? 'since ' + escapeHtml(String(cov.runs_since).slice(0, 10)) : 'none retained'} (older runs rotated out)`);
      // Runs older than the closed-PR history are never scored (#22313):
      // say so, with the count and the date scoring starts from.
      if (cov && Number(cov.runs_excluded_before_pr_history || 0) > 0 && cov.scored_runs_since) covParts.push(`scoring starts ${escapeHtml(String(cov.scored_runs_since).slice(0, 10))}: ${Number(cov.runs_excluded_before_pr_history || 0)} older run${Number(cov.runs_excluded_before_pr_history || 0) === 1 ? '' : 's'} excluded (closed-PR history does not reach back that far)`);
      const coverageNote = covParts.length ? `<div class="gov-pr-model-sub gov-pr-model-sub-spaced gov-pr-models-coverage">Partial history: ${covParts.join(' · ')}. Run columns come from the task-run log; — means no runs recorded, not a measured 0%.</div>` : '';
      const hiveCostNote = governorPRModelsHiveCostNote(data);
      // Summary by default; the detailed table and its controls one click
      // away, unchanged (#22628).
      const detailToggle = `<button type="button" class="${govPRModelsDetailed ? 'active' : ''}" data-action="setGovernorPRModelsDetailed" data-arg0="${govPRModelsDetailed ? '' : '1'}" aria-pressed="${govPRModelsDetailed ? 'true' : 'false'}" title="${govPRModelsDetailed ? 'Back to the verdict summary' : 'Show the detailed table with every metric and control'}">Detailed analysis</button>`;
      const header = data && total > 0 ? `<div class="gov-pr-model-row gov-pr-model-head" aria-hidden="false">
          ${governorPRModelSortHeadHtml('model', '', '')}
          <div>Outcome</div>
          <div class="gov-pr-model-metrics">${GOV_PR_MODEL_COLUMNS.map(([key, , help]) => governorPRModelSortHeadHtml(key, help, 'gov-pr-model-metric')).join('')}</div>
          ${governorPRModelSortHeadHtml('prs', '', 'gov-pr-model-share')}
        </div>` : '';
      return `<div id="governor-pr-models-section" class="advisory-subsection governor-subsection${collapsedCls}">
        <div class="section-label section-header-toggle gov-pr-models-subheader" role="button" tabindex="0" aria-expanded="${collapsed ? 'false' : 'true'}" aria-controls="governor-pr-models-section-body" data-action="toggleSection" data-keydown-action="sectionHeaderKey" data-arg-types="e,s" data-arg0="governor-pr-models-section" data-arg1="governor-pr-models-section" data-keys="*">
          <span class="section-chevron${collapsedCls}" aria-hidden="true">▼</span>
          <span>PRS BY MODEL${dashboardSectionHelpMark('governor-pr-models-section')}<span class="gov-pr-models-subtitle">${escapeHtml(subtitle)}</span>${summaryBaseline}</span>
          <span class="gov-pr-models-summary">${collapsedSummary}</span>
          <span class="gov-pr-models-toggle" data-stop="1">${buttons}${detailToggle}${govPRModelsDetailed ? failureButtons + sortButtons : ''}</span>
        </div>
        <div class="section-body${collapsedCls}" id="governor-pr-models-section-body">${!govPRModelsDetailed ? `<div class="gov-pr-models">${governorPRModelsSummaryHtml()}</div>` : `<div class="gov-pr-models">
          ${governorPRModelsSampleControlsHtml(data)}
          ${governorPRModelsSampleNoteHtml(data)}
          ${coverageNote}
          ${hiveCostNote}
          ${header}
          ${rows}
          ${splitRowsHtml}
          ${configComparison}
          ${reworkTable}
          ${mostReworked}
          <div class="gov-pr-model-legend"><span class="merged">merged</span><span class="open">open</span><span class="closed">closed-unmerged</span></div>
          <div class="gov-pr-model-sub gov-pr-model-sub-spaced">Ranked rows are grouped into tiers by score-interval overlap; differences within a tier are not significant. <a href="https://github.com/hivecommons/hive/blob/v6/docs/model-rankings.md" target="_blank" rel="noopener">How rankings work</a></div>
        </div>`}</div>
      </div>`;
    }

    /* Webhooks tile (hivecommons/hive#18017): whether GitHub deliveries
       reach this hive (direct or hub relay) and how many in the last hour.
       Owners click through to Settings → Forge App → GitHub webhooks. */
    function webhookGovStatHtml(data) {
      const wh = data && data.webhooks;
      if (!wh || typeof wh !== 'object') return '';
      const owner = dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      const none = !wh.verification || wh.verification === 'none';
      const n = Number(wh.events_1h || 0);
      let val, cls;
      if (none) { val = 'off'; cls = ' dead'; }
      else if (n > 0 || wh.healthy) { val = n + '/1h'; cls = ''; }
      else if (wh.last_event_at) { val = 'quiet'; cls = ' starting'; }
      else { val = 'no events'; cls = ' starting'; }
      const how = none
        ? 'OFF — no webhook secret and no hub relay key, so every delivery is rejected and the hive polls GitHub on the base cadence.'
        : `Verification: ${wh.verification}. Cadence: ${wh.mode || 'polling'}${wh.mode_reason ? ' (' + wh.mode_reason + ')' : ''}. ${n} deliveries in the last hour.`;
      const tip = 'WEBHOOKS — does GitHub tell this hive about changes as they happen?\n\nWHAT: With webhooks on, pushes, PRs, reviews and checks wake the governor at once, CI failures kick the owning agent, and the safety-net cadence slows to save API calls.\n\nHOW: ' + how
        + (owner ? '\n\nClick to set up or check webhooks (Settings → Forge App).' : '');
      const action = owner ? ' data-action="openConfigDialog" data-config-type="governor" data-tab="Forge App"' : '';
      const label = owner && none ? 'webhooks · set up →' : 'webhooks';
      return `<div class="gov-stat${owner ? ' wh-clickable' : ''}"${action} title="${escapeHtml(tip)}"><div class="label">${label}</div><div class="val${cls}">${escapeHtml(val)}</div></div>`;
    }

    // The Governor count in the left menu, from the status frame alone: also
    // called while the section is not on screen (js/one-section.js).
    function governorSidebarBadgeSync(data) {
      if (!data || !data.actionableNow) return;
      const now = data.actionableNow, gov = data.governor || {};
      const issues = Number(now.issues ?? gov.issues ?? 0) || 0, prs = Number(now.prs ?? gov.prs ?? 0) || 0;
      setSidebarPairBadge(document.getElementById('governor-sidebar-badge'), issues, prs, 'actionable: ' + issues + ' issues / ' + prs + ' PRs');
    }

    function renderGovernor(gov, cadenceMatrix, data) {
      if (typeof oneSectionDefer === 'function' && oneSectionDefer('governor', 'governor', renderGovernorFromLastStatus)) { governorSidebarBadgeSync(data); return; }
      const el = document.getElementById('governor');
      const isStarting = !gov.active && !gov.mode;
      const cls = gov.active ? 'active' : (isStarting ? 'starting' : 'dead');
      el.className = `governor ${cls}`;
      const issuesSpark = sparkline('govIssues');
      const prsSpark = sparkline('govPrs');
      const totalSpark = sparkline('govTotal');
      const sharedActionable = (data && data.actionableNow) || {};
      const issueCount = Number(sharedActionable.issues ?? gov.issues ?? 0) || 0;
      const prCount = Number(sharedActionable.prs ?? gov.prs ?? 0) || 0;
      const actionableTotal = Number(sharedActionable.total ?? (issueCount + prCount)) || 0;
      // The gauge plots the queue the governor laddered on (gov.issues + gov.prs),
      // not the Overview actionable-now total, so the needle matches the mode (#22674).
      const govIssueQueue = Number(gov.issues ?? issueCount) || 0;
      const govPrQueue = Number(gov.prs ?? prCount) || 0;
      const govPressure = govIssueQueue + govPrQueue;
      if (data && data.actionableNow) setSidebarPairBadge(document.getElementById('governor-sidebar-badge'), issueCount, prCount, 'actionable: ' + issueCount + ' issues / ' + prCount + ' PRs');
      const fallbackGovEquations = overviewKPIGovernorFallbackEquations(data, issueCount, prCount);
      const issueEquation = sharedActionable.issueEquation || fallbackGovEquations.issueEq;
      const prEquation = sharedActionable.prEquation || fallbackGovEquations.prEq;
      const issueEquationText = issueEquation?.text || '';
      const prEquationText = prEquation?.text || '';
      const issueEquationHTML = issueEquationText ? renderActionableEquationSubline(issueEquation) : '';
      const prEquationHTML = prEquationText ? renderActionableEquationSubline(prEquation) : '';
      const issueEquationTitle = issueEquation?.title || issueEquationText || 'ACTIONABLE ISSUES — issue work that can move without waiting.';
      const prEquationTitle = prEquation?.title || prEquationText || 'ACTIONABLE PRS — pull requests that can move without waiting.';
      const currentMode = gov.mode || 'idle';
      const modes = GOVERNOR_MODES;

      // Gauge bar — thresholds from governor.env (dynamic via status API)
      const _gt = gov.thresholds || {};
      const CLASSIC_THRESH_QUIET = _gt.quiet ?? 2;
      const CLASSIC_THRESH_BUSY = _gt.busy ?? 10;
      const CLASSIC_THRESH_SURGE = _gt.surge ?? 20;
      const gaugeBounds = governorPressureBarBoundaries({ quiet: CLASSIC_THRESH_QUIET, busy: CLASSIC_THRESH_BUSY, surge: CLASSIC_THRESH_SURGE }, govPressure);
      const maxQ = gaugeBounds.max;
      const pct = gaugeBounds.pressurePct;
      const modeColor = GOVERNOR_MODE_COLORS[gov.mode] || 'var(--muted)';

      // Timeline strip from 24h persistent timeline data
      const rawTl = window._timelineData || {};
      const tlData = Array.isArray(rawTl) ? rawTl : (rawTl.modes || []);
      const tlModes = tlData.map(s => s.mode || 'unknown');
      const ticks = tlModes.map(m => `<div class="tick tick-${m}"></div>`).join('');
      const firstTime = tlData.length > 0 ? formatDashboardDateTime(tlData[0].t, {month:'numeric',day:'numeric',hour:'numeric',minute:'2-digit',hour12:true,timeZoneName:'short'}) : '';
      const lastTime = tlData.length > 0 ? formatDashboardDateTime(tlData[tlData.length-1].t, {month:'numeric',day:'numeric',hour:'numeric',minute:'2-digit',hour12:true,timeZoneName:'short'}) : '';

      const itm = data.issueToMerge || {};
      const itmAvg = itm.avg_minutes || 0;
      const itmMedian = itm.median_minutes || 0;
      const itmCount = itm.count || 0;
      const FIX_TIME_SPARK_COLOR = 'var(--muted)'; /* sparkline tint only — the value itself is neutral */
      const itmHistory = (itm.history || []).map(h => h.median || h.avg);
      const itmSpark = sparkSvg(itmHistory, FIX_TIME_SPARK_COLOR, (itm.history || []).map(h => h.t), 'governor:mttr');
      const itmExplain = 'MTTR — how fast issues get resolved.\n\nWHAT: The headline figure is the MEDIAN time from an issue being opened to the fixing PR being merged. Lower is better; the sparkline shows the recent trend.\n\nHOW: For every issue closed by a merged PR in the last 30 days, we measure (merge time − open time). The tile shows the median of those durations; the breakdown below lists avg / p90 / fastest / slowest and the sample size.\n\n';
      const itmTitle = itmCount > 0 ? itmExplain + `median: ${formatFixTime(itmMedian)} | avg: ${formatFixTime(itmAvg)} | p90: ${formatFixTime(itm.p90_minutes)} | fastest: ${formatFixTime(itm.fastest_minutes)} | slowest: ${formatFixTime(itm.slowest_minutes)} | ${itmCount} fixes in last 30d` : itmExplain + 'No fixes recorded in the last 30 days yet.';

      const holdData = data.hold || {};
      const holdTotal = holdData.total || 0;
      const holdItems = holdData.items || [];
      const holdExplain = 'ON HOLD — work intentionally paused, awaiting a human.\n\nWHAT: Issues and PRs that agents will NOT act on until a maintainer clears them. Excluded from the shared Actionable now count.\n\nHOW: Count of open issues/PRs carrying a hold label (hold / do-not-merge / blocked). The list below names each held item; the sparkline shows how the backlog of held work is trending.\n\n';
      // Hold items arrive pre-sorted by review class (fixes > refactors/docs
      // > tests) then age (#6183); the class tag makes that order legible.
      const holdTooltip = holdItems.length > 0 ? escapeHtml(holdExplain + holdItems.map(h => `${h.type === 'pr' ? 'PR' : 'Issue'} ${h.repo}#${h.number}${h.review_class ? ' [' + h.review_class + ']' : ''}: ${h.title}`).join('\n')) : escapeHtml(holdExplain + 'Nothing is currently on hold.');
      const holdSpark = sparkline('govHold');
      loadGovernorPRModels(false, govPRModelsWindow);
      loadGovernorPRModelsSummary(false, govPRModelsWindow);
      loadReviewerAccuracy(false);
      // #28741: the eval tile loads (and renders, below) only while
      // evaluation mode is switched on; data is the status frame this render
      // came from, so a freshly toggled setting applies on the next frame.
      const evalH2HEnabled = governorEvalHeadToHeadEnabled(data);
      if (evalH2HEnabled) loadGovernorEvalHeadToHead(false);
      if (governorBoostNeedsRefresh()) {
        if (govBoost === null) govBoost = { unavailable: true };
        loadGovernorBoost();
      }

      const governorBody = `
        <div class="gov-title"><button type="button" class="dashboard-grip" data-dashboard-grip data-stop="1" aria-label="Move Governor section" aria-pressed="false">⠿</button>Governor</div>
        <div class="gov-grid sec-headline" data-collapsed-keep>
          <div class="gov-stat" title="TIMER — is the governor's evaluation loop alive?&#10;&#10;WHAT: The governor re-evaluates mode and kicks due agents on a fixed cadence. This shows whether that loop is running.&#10;&#10;HOW: 'active' if the governor reported a heartbeat within its expected interval; 'starting' during boot before the first tick; 'DEAD' if no heartbeat has arrived — agents will NOT be kicked automatically until it recovers."><div class="label">timer</div><div class="val ${cls}">${gov.active ? '● active' : (isStarting ? '⏳ starting' : '⚠ DEAD')}</div></div>
          <div class="gov-stat" title="MODE — the governor's current activity level.&#10;&#10;WHAT: Sets how aggressively agents are scheduled. idle → quiet → busy → surge, each with faster cadences.&#10;&#10;HOW: The mode comes from the governor's latest queue evaluation; the gauge plots the open issues + PRs the governor laddered on, which can differ from the Actionable now tiles. Thresholds are configurable in Governor settings."><div class="label">mode</div><div class="val" style="color:${modeColor}">${escapeHtml(gov.mode)}</div></div>
          <div class="gov-stat" aria-label="${escapeHtml(issueEquationTitle)}"><div class="label">actionable issues</div><div class="spark-row"><span class="val">${issueCount}</span>${issuesSpark}</div>${issueEquationHTML ? `<div class="overview-kpi-subline">${issueEquationHTML}</div>` : ''}</div>
          <div class="gov-stat" aria-label="${escapeHtml(prEquationTitle)}"><div class="label">actionable PRs</div><div class="spark-row"><span class="val">${prCount}</span>${prsSpark}</div>${prEquationHTML ? `<div class="overview-kpi-subline">${prEquationHTML}</div>` : ''}</div>
          <div class="gov-stat" title="${itmTitle}"><div class="label">MTTR</div><div class="spark-row"><span class="val">${formatFixTime(itmMedian)}</span>${itmSpark}</div></div>
          ${fleetRunStatHtml()}
          ${webhookGovStatHtml(data)}
          <div class="gov-stat" title="${holdTooltip}"><div class="label">on hold</div><div class="spark-row"><span class="val">${holdTotal}</span>${holdSpark}</div></div>
          ${standbyPauseFactsHtml(gov, 'stat')}
          ${laneHealthFactsHtml('stat')}
          ${configDriftFactsHtml('stat')}
          ${contributorFirstFactsHtml(gov, 'stat')}
          <div class="gov-stat" title="RUNS BLOCKED ON HUMAN — active long-running runs whose projection says waiting_on=human."><div class="label">blocked on human</div><div class="val">${(Array.isArray(data.runs) ? data.runs : []).filter(r => r && r.waiting_on === 'human').length}</div></div>
          ${(() => {
            // Merge hotspots tile (GET /api/hotspots): files concurrent PRs
            // keep colliding on; present only when the advisor is wired.
            const hs = data && data.hotspots;
            if (!hs || typeof hs.count !== 'number') return '';
            const tip = `MERGE HOTSPOTS — files concurrent PRs keep colliding on.&#10;&#10;WHAT: ${hs.count} file(s) above the hotspot thresholds in the window; ${hs.actionable || 0} warrant a split; ${hs.filed || 0} already have a modularize issue filed for the ci-maintainer.&#10;&#10;HOW: GET /api/hotspots (hivectl governor hotspots) lists each file with its PRs, concurrent pairs, conflicts, size, recommendation and issue.`;
            const label = hs.filed > 0 ? `merge hotspots · ${hs.filed} filed` : 'merge hotspots';
            return `<div class="gov-stat" title="${tip}"><div class="label">${label}</div><div class="val${hs.actionable > 0 ? ' starting' : ''}">${hs.count}</div></div>`;
          })()}
          ${(() => {
            // Planning tile: active plan-trees, with plans-awaiting-review highlighted
            // amber (human-action-required, like on-hold). Reads /api/status planning
            // block. Hidden entirely when planning is unavailable (ACMM < 5, where the
            // architect isn't scheduled) so it never shows a misleading 0.
            const plan = (data && data.planning) || {};
            if (!plan.available) return '';
            const active = plan.active_plans || 0;
            const awaiting = plan.awaiting_review || 0;
            const pending = plan.decomposing || 0;
            const alertCls = awaiting > 0 ? ' planning-alert' : '';
            const planExplain = 'PLANNING — goals being decomposed into work.\n\nWHAT: The architect agent breaks high-level goals (epics) into a tree of child issues before other agents execute them. Available only at ACMM level 5–6, where the architect is scheduled.\n\nHOW: Counts plan-trees by state from the planning ledger — active (approved, in progress), awaiting review (need your approval before work starts), and decomposing (being broken down now). Amber means human action is required.\n\n';
            const tip = planExplain + (awaiting > 0
              ? `${awaiting} plan(s) awaiting your review — approve them in the plan view before agents start the work`
              : `${active} active plan-tree(s)` + (pending ? `, ${pending} decomposing` : '')) + '\n\nClick to open the plan view.';
            const valTxt = awaiting > 0 ? `${awaiting} to review` : String(active);
            return `<div class="gov-stat" style="cursor:pointer" data-action="openPlanList" title="${escapeHtml(tip)}"><div class="label">planning</div><div class="val${alertCls}">${escapeHtml(valTxt)}${pending > 0 ? ` <span style="opacity:.6;font-size:.7em">+${pending}</span>` : ''}</div></div>`;
          })()}
          <div class="gov-stat" title="NEXT RUN — when the governor next wakes up.&#10;&#10;WHAT: The next scheduled moment the governor will re-evaluate mode and kick any agents that are due.&#10;&#10;HOW: Computed from the last governor evaluation plus the effective evaluation interval, including API-budget stretch. If that moment has already passed while the timer is active, this tile says delayed instead of showing a stale past timestamp."><div class="label">next run</div><div class="val">${escapeHtml(formatGovernorNextRun(gov))}</div></div>
        </div>
        ${renderGovernorBoost()}
        <div class="temp-gauge" style="cursor:pointer" data-action="gh5" title="Click to adjust governor thresholds">
          <div class="temp-gauge-label"><span>Pressure: ${govPressure} (${govIssueQueue} issues + ${govPrQueue} PRs)${actionableTotal !== govPressure ? ` · actionable now: ${actionableTotal}` : ''}</span><span>max ${maxQ}</span></div>
          <div class="temp-gauge-track" style="background:${governorModeGradient(gaugeBounds)}">
            <div class="temp-gauge-glow" style="width:100%"></div>
            <div class="temp-gauge-ticks"><span style="left:2%;-webkit-transform:translate(0,-50%);transform:translate(0,-50%)">0</span><span style="left:${gaugeBounds.quietPct}%;-webkit-transform:translate(-50%,-50%);transform:translate(-50%,-50%)">${CLASSIC_THRESH_QUIET}</span><span style="left:${gaugeBounds.busyPct}%;-webkit-transform:translate(-50%,-50%);transform:translate(-50%,-50%)">${CLASSIC_THRESH_BUSY}</span><span style="left:${gaugeBounds.surgePct}%;-webkit-transform:translate(-50%,-50%);transform:translate(-50%,-50%)">${CLASSIC_THRESH_SURGE}</span><span style="left:98%;-webkit-transform:translate(-100%,-50%);transform:translate(-100%,-50%)">${maxQ}</span></div>
            <div class="temp-gauge-needle" style="left:${pct}%;--gauge-position:${pct}%" data-val="${govPressure}"></div>
          </div>
          <div class="temp-gauge-labels">
            <span class="tl-idle" style="position:absolute;left:${gaugeBounds.quietPct / 2}%;transform:translateX(-50%)">idle</span>
            <span class="tl-quiet" style="position:absolute;left:${(gaugeBounds.quietPct + gaugeBounds.busyPct) / 2}%;transform:translateX(-50%)">quiet</span>
            <span class="tl-busy" style="position:absolute;left:${(gaugeBounds.busyPct + gaugeBounds.surgePct) / 2}%;transform:translateX(-50%)">busy</span>
            <span class="tl-surge" style="position:absolute;left:${(gaugeBounds.surgePct + 100) / 2}%;transform:translateX(-50%)">surge</span>
          </div>
        </div>
        <div class="gov-timeline">
          <div class="gov-timeline-label"><span>${firstTime}</span><span>Mode Timeline</span><span>${lastTime}</span></div>
          <div class="gov-timeline-strip">${ticks || '<div class="tick tick-unknown" style="flex:1"></div>'}</div>
          <div class="gov-timeline-legend">
            <span class="tl-idle">idle</span>
            <span class="tl-quiet">quiet</span>
            <span class="tl-busy">busy</span>
            <span class="tl-surge">surge</span>
          </div>
        </div>
        ${renderBudgetBar(data.budget || {})}
        ${renderGovernorPRModelsTile()}
        ${evalH2HEnabled ? renderGovernorEvalHeadToHeadTile() : ''}
        ${renderReviewerAccuracyTile()}
        ${renderCadenceMatrix(cadenceMatrix, currentMode, modes)}`;
      const paint = () => { el.innerHTML = sectionCardShell({ id: 'governor', title: '🚦 Governor', gripLabel: 'Governor', panelClass: 'governor-card', settingsHtml: DASHBOARD_SECTION_CARD_CONFIG.governor.settingsHtml, summaryHtml: `${esc(currentMode)} · ${govPressure} pressure`, summaryTitle: 'Governor mode and queue pressure' }, governorBody.replace(/<div class="gov-title"[\s\S]*?<\/div>\n?/, '')); };
      if (typeof sectionPaintKeep === 'function') sectionPaintKeep(el, paint); else paint();
      applySectionCollapse('governor');
      applySectionCollapse('governor-pr-models-section');
    }

    function renderCadenceMatrix(matrix, currentMode, modes) {
      if (!matrix || !matrix.length) return '';
      const agents = _sidebarAgents();
      // #7112: follow the sidebar-visible agent set — live status.agents plus
      // disabled config-only agents from configuredAgents — rather than the
      // ACMM pack rule AND its "active outside pack" escape hatch
      // (buildAgentsWithHidden) — instead of re-deriving the raw pack roster
      // from acmmPackAgents. The raw roster omits a running/enabled agent
      // outside the level's pack (e.g. a custom "review" agent), so filtering on
      // it dropped that agent's cadence row even though #7110 makes its nav item
      // and card render. Using _sidebarAgents() keeps the matrix aligned with
      // the sidebar for disabled config-only agents too: configuredAgents is
      // exactly how the sidebar shows rows whose enabled flag is false and who
      // therefore have no runtime status entry. acmmPackAgents keeps its raw
      // roster meaning for its other consumer (_packAgentNote).
      const statusAgentSet = new Set(agents.map(a => a.name));
      // Fail open when the agent list is unpopulated — mirroring the old
      // `!packSet ||` bypass. window._lastAgents can be empty independently of
      // _lastStatus.cadenceMatrix: an SSE agent-status delta may carry an empty
      // roster (it overwrites _lastAgents but not cadenceMatrix), or the first
      // governor paint may beat the first full status. With no authoritative
      // set to filter against, show every cadence row rather than blanking the
      // whole matrix. When the set IS populated (the normal case, including the
      // #7112 out-of-pack "review" agent and disabled sidebar agents), filtering
      // proceeds and only agents absent from the sidebar stay suppressed.
      const filterByStatus = statusAgentSet.size > 0;
      const { sorted: sortedAgents } = _sortAgentsBySidebar(agents);
      const sidebarOrder = sortedAgents.map(a => a.name);
      const matrixNames = matrix.map(r => r.agent).filter(n => !filterByStatus || statusAgentSet.has(n));
      const agentOrder = sidebarOrder.filter(n => matrixNames.includes(n));
      for (const n of matrixNames) { if (!agentOrder.includes(n)) agentOrder.push(n); }
      const rows = agentOrder.map(aname => {
        const row = matrix.find(r => r.agent === aname);
        if (!row) return '';
        const agentData = agents.find(a => a.name === aname);
        // Manual/persisted pause wins over offByCadence (matches the card/
        // sidebar/detail renderers) — the row badge must say "paused", not
        // "off", when the operator paused the agent.
        const agentPaused = agentData && agentData.paused === true;
        // #12015: name non-operator pause triggers (thrash-breaker, login-detector…)
        // inline so a breaker pause does not read like a cadence choice.
        const pausedTrigger = agentPaused ? String(agentData.pausedTrigger || '') : '';
        const pausedLabel = pausedTrigger && pausedTrigger !== 'dashboard-api' ? 'paused · ' + pausedTrigger : 'paused';
        const pausedBadgeHtml = agentPaused ? `<span class="pause-badge" data-status="warn" title="${esc(pauseProvenanceLine(agentData))}">${esc(pausedLabel)}</span>` : '<span class="pause-badge" data-status="warn">paused</span>';
        const agentOff = agentData && agentData.offByCadence === true && !agentPaused;
        const agentOnDemand = agentData && agentData.onDemand === true;
        // The green "working" dot means "the governor is running this agent
        // on schedule". An agent that is paused or has no cadence in the
        // current mode is NOT supposed to be running, so a lingering busy
        // flag (a run kicked before the mode/pack change, or a stale summary)
        // must not paint it green — that read as "L6 is kicking operations".
        // Same rule the sidebar/card renderers apply via isRunning.
        const isWorking = !!(agentData && agentData.busy === 'working' && !agentPaused && !agentOff);
        const agentDisabled = agentData && agentIsDisabled(agentData);
        const rowClass = agentDisabled ? ' class="agent-disabled"' : '';
        const continuousModes = agentData && Array.isArray(agentData.continuousModes) ? agentData.continuousModes : [];
        const cells = modes.map(m => {
            const val = row[m] || '?';
            const tip = row[`${m}Title`] || `Click to adjust ${aname} ${m} cadence`;
            const isActive = m === currentMode;
            const isContinuous = val === 'continuous';
            const isOff = val === 'off';
            // In the active mode the cell must agree with the row badge: when the
            // agent is off by cadence here, say "no cadence", not "paused".
            const showOff = (isOff || (isActive && agentOff)) && !agentOnDemand && !isContinuous;
            const showOnDemand = agentOnDemand || val === 'on demand';
            const showPaused = !showOff && !showOnDemand && !isContinuous && (val === 'paused' || agentPaused);
            const colCls = isActive ? `col-active mode-${m}` : '';
            const stateCls = isContinuous ? ' continuous' : showOnDemand ? ' on-demand' : showOff ? ' off' : showPaused ? ' paused' : '';
            const dot = (isActive && isWorking && !agentPaused && !showOff && !showOnDemand && !agentDisabled && !isContinuous) ? '<span class="active-dot"></span>' : '';
            const badge = isContinuous ? '<span class="on-demand-badge" data-status="info">∞ continuous</span>' : showOnDemand ? '<span class="on-demand-badge" data-status="info">on demand</span>' : showOff ? '<span class="off-badge" data-status="neutral" title="No cadence configured for this mode — the governor never kicks this agent while the hive is in it. The agent is still enabled; this is a per-mode schedule gap, not the 0/1 switch.">no cadence</span>' : showPaused ? '<span class="muted-xs">paused</span>' : val;
            if (agentDisabled) {
              return `<td class="${colCls} cadence-disabled-cell" title="${esc((agentData && (agentData.displayName || agentData.name)) || aname)} is disabled; cadence intervals apply again when the agent is enabled">${badge}</td>`;
            }
            return `<td class="${colCls}${stateCls}" data-action="openConfigDialog" data-config-type="agent" data-agent="${esc(aname)}" data-tab="Cadences" title="${esc(tip)}">${dot}${badge}</td>`;
          }).join('');
        const nameDot = isWorking ? '<span class="agent-dot"></span>' : '';
        const pauseBadge = agentDisabled ? '<span class="off-badge" data-status="neutral" title="Disabled in config — the governor does not schedule this agent">off</span>' : agentOnDemand ? '<span class="on-demand-badge" data-status="info">on demand</span>' : agentPaused ? pausedBadgeHtml : agentOff ? `<span class="off-badge" data-status="neutral">${esc(agentCadenceOffLabel())}</span>` : '';
        const continuousBadge = agentData && agentData.continuous === true ? ` <span class="on-demand-badge" data-status="${agentData.continuousBlocked && agentData.continuousBlocked !== 'not_in_mode' ? 'warn' : 'info'}" title="Continuous mode — re-kick after session end plus cool-down${continuousModes.length ? '; modes ' + esc(continuousModes.join(', ')) : ''}${agentData.continuousBlocked === 'budget' ? '; held by budget guard' : ''}">${esc(agentCadenceDisplay(agentData))}${agentData.continuousBlocked && agentData.continuousBlocked !== 'not_in_mode' ? ' held' : ''}</span>` : '';
        const displayLabel = (agentData && agentData.displayName) || aname;
        const powerCell = agentData
          ? `<td class="power-col">${agentPowerSwitchHtml(agentData)}</td>`
          : '<td class="power-col">—</td>';
        const cliPinned = agentData && (agentData.pinnedBoth || agentData.pinnedCli);
        const modelPinned = agentData && (agentData.pinnedBoth || agentData.pinnedModel);
        const cChip = agentData && agentData.cli ? cliChip(agentData.cli, cliPinned, aname) : '?';
        const mChip = agentData && agentData.model ? modelChip(agentData.model, agentData.govReason, modelPinned, aname) : '';
        const cliPinBtn = (agentData && !cliPinned) ? `<button class="hv-btn pin-toggle btn-icon btn-sm" data-action="togglePin" data-agent="${aname}" data-pin-type="cli" data-unpin="false" title="Pin CLI">📌</button>` : '';
        const modelPinBtn = (agentData && !modelPinned) ? `<button class="hv-btn pin-toggle btn-icon btn-sm" data-action="togglePin" data-agent="${aname}" data-pin-type="model" data-unpin="false" title="Pin model">📌</button>` : '';
        return `<tr${rowClass}>${powerCell}<td class="name-col">${nameDot}<button type="button" class="gov-agent-name-link" data-action="ocSelectAgent" data-agent="${esc(aname)}" title="Open ${esc(displayLabel)}'s agent card">${esc(displayLabel)}</button>${pauseBadge}${continuousBadge}</td>${cells}<td>${cChip} ${cliPinBtn}</td><td>${mChip} ${modelPinBtn}</td></tr>`;
      }).join('');
      const headers = modes.map(m => {
        const isActive = m === currentMode;
        const cls = `mode-${m}${isActive ? ' mode-active' : ''}`;
        return `<th class="${cls}">${m}${isActive ? ' ◀' : ''}</th>`;
      }).join('');
      const templateBar = `<div class="gov-matrix-templates-bar">
        <span class="gov-matrix-templates-label">Cadence templates:</span>
        <div class="gov-matrix-templates-buttons">
          <button type="button" class="hv-btn btn-secondary btn-sm" data-action="applyCadenceTemplate" data-arg0="testing" title="New Level testing: sets conservative cadence (idle: 8h, quiet: 4h, busy: 2h, surge: pause) for all agents to reduce risk of token over-consumption">New Level testing</button>
          <button type="button" class="hv-btn btn-secondary btn-sm" data-action="applyCadenceTemplate" data-arg0="weekly" title="Weekly sprint: sets moderate cadence (idle: 8h, quiet: 4h, busy: 2h, surge: 1h) for all agents">Weekly sprint</button>
          <button type="button" class="hv-btn btn-secondary btn-sm" data-action="applyCadenceTemplate" data-arg0="biweekly" title="Biweekly sprint: sets relaxed cadence (idle: 16h, quiet: 8h, busy: 4h, surge: 2h) for all agents">Biweekly sprint</button>
          <button type="button" class="hv-btn btn-secondary btn-sm" data-action="applyCadenceTemplate" data-arg0="daily" title="Daily cadence: sets active daily cadence (idle: 4h, quiet: 2h, busy: 1h, surge: 30m) for all agents">Daily cadence</button>
        </div>
      </div>`;
      return `${templateBar}<div class="gov-matrix-wrap" tabindex="0" role="region" aria-label="Agent cadence table"><p class="mobile-table-hint">Scroll horizontally for more columns.</p><table class="gov-matrix">
        <thead><tr><th class="power-col" title="Agent power: 1 enabled, 0 disabled">Power</th><th></th>${headers}<th>method</th><th>model</th></tr></thead>
        <tbody>${rows}</tbody>
      </table></div>`;
    }

    /* --- Collapsible advisory sections (persisted in localStorage) --- */
    const ADVISORY_COLLAPSE_PREFIX = 'hive-collapse-'; /* localStorage key prefix */
    const COLLAPSE_TRANSITION_MS = 200; /* match CSS transition duration */

    function isAdvisoryCollapsed(key) {
      return localStorage.getItem(ADVISORY_COLLAPSE_PREFIX + key) === 'true';
    }

    function setAdvisoryCollapsed(key, collapsed) {
      localStorage.setItem(ADVISORY_COLLAPSE_PREFIX + key, collapsed ? 'true' : 'false');
    }

    function toggleAdvisorySection(sectionId) {
      const body = document.getElementById(sectionId + '-body');
      const chevron = document.getElementById(sectionId + '-chevron');
      if (!body || !chevron) return;
      const isCollapsed = body.classList.contains('collapsed');
      if (isCollapsed) {
        body.classList.remove('collapsed');
        body.style.maxHeight = body.scrollHeight + 'px';
        chevron.classList.remove('collapsed');
        /* After transition, remove max-height so content can resize naturally */
        setTimeout(() => { if (!body.classList.contains('collapsed')) body.style.maxHeight = 'none'; }, COLLAPSE_TRANSITION_MS);
      } else {
        body.style.maxHeight = body.scrollHeight + 'px';
        /* Force reflow before adding collapsed class so transition triggers */
        void body.offsetHeight;
        body.classList.add('collapsed');
        chevron.classList.add('collapsed');
      }
      setAdvisoryCollapsed(sectionId, !isCollapsed);
    }

    function advisoryFindingTime(iso) {
      const time = iso ? new Date(iso).getTime() : NaN;
      if (!Number.isFinite(time) || time <= 0) return 'unknown';
      const seconds = Math.max(0, Math.floor((Date.now() - time) / 1000));
      const age = seconds < 60 ? 'just now' : seconds < 3600 ? Math.floor(seconds / 60) + 'm ago'
        : seconds < 86400 ? Math.floor(seconds / 3600) + 'h ago' : Math.floor(seconds / 86400) + 'd ago';
      return `<time datetime="${escapeHtml(iso)}" title="${escapeHtml(formatDashboardDateTime(time))}">${age}</time>`;
    }

    function advisoryFindingStateHTML(f) {
      const warnings = [];
      if (f.provenance_stale) warnings.push('provenance stale — not re-verified at the analyzed snapshot');
      // Match Hive's existing cached-evidence caption: a pinned provenance
      // takes precedence over the no-provenance replay counter.
      if (f.cached_replays > 0 && !f.provenance_sha) warnings.push('cached replay — not re-verified');
      if (f.path_stale) warnings.push('referenced file/path stale');
      const evidence = f.provenance_sha ? ` @ <code title="${escapeHtml(f.provenance_sha)}">${escapeHtml(f.provenance_sha.slice(0, 12))}</code>` : '';
      let html = `<div class="advisory-finding-state" style="margin-top:5px;color:var(--muted);font-size:var(--fs-sm)">
        <div>Created ${advisoryFindingTime(f.timestamp)} · last seen ${advisoryFindingTime(f.last_seen_at)}</div>
        <div class="text-warn"${warnings.length ? '' : ''}>${warnings.length ? '⚠ ' : ''}Evidence${evidence} · ${warnings.length ? warnings.map(escapeHtml).join('; ') : 'no known freshness warning'}</div>`;
      const work = f.linked_work || [];
      if (!work.length) html += '<div>No linked remediation</div>';
      for (const ref of work) {
        const kind = ref.kind === 'pr' ? 'PR' : ref.kind === 'issue' ? 'Issue' : 'Work';
        const label = `${kind} #${ref.number} (${ref.owner}/${ref.repo})`;
        const url = /^https:\/\/github\.com\/[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+\/(issues|pull)\/[1-9][0-9]*$/.test(ref.url || '') ? ref.url : '';
        const link = url ? `<a href="${escapeHtml(url)}" target="_blank" rel="noopener noreferrer">${escapeHtml(label)}</a>` : escapeHtml(label);
        const state = ['OPEN', 'CLOSED', 'MERGED'].includes(ref.state) ? ref.state : 'UNKNOWN';
        html += `<div>${link} · ${state}${state === 'UNKNOWN' ? ' (state unavailable)' : ref.kind === 'pr' && state === 'OPEN' ? ' · in flight' : ''}${ref.checked_at ? ' · checked ' + advisoryFindingTime(ref.checked_at) : ''}</div>`;
      }
      return html + '</div>';
    }

    function renderAdvisoryDigest(digest) {
      refreshSectionCardShell('advisory-digest-section');
      const el = document.getElementById('advisory-digest');
      if (!el) return;
      if (!digest || !digest.total_count) {
        setSectionSummary('advisory-digest-section', '0 findings');
        setIfChanged(el, `<div id="advisory-digest-main-body" class="advisory-agent-body muted" style="font-size:var(--fs-base);text-align:left">No advisory findings yet. Agents will post findings here as they analyze the codebase.</div>`);
        applySectionCollapse('advisory-digest-section');
        return;
      }
      setSectionSummary('advisory-digest-section', `${digest.total_count} finding${digest.total_count === 1 ? '' : 's'}`);
      const sevIcon = s => ({ critical: '🔴', high: '🟠', medium: '🟡', low: '🔵' }[s] || '⚪');
      const agents = Object.keys(digest.by_agent || {}).sort();
      let html = `<div id="advisory-digest-main-body" class="advisory-agent-body" style="max-height:none">`;
      html += `<div class="muted-xs mb-5">
        <strong>Mode:</strong> ${escapeHtml(digest.mode)} | <strong>Findings:</strong> ${digest.total_count} | <strong>Updated:</strong> ${formatDashboardDateTime(digest.generated_at)}
      </div>`;
      for (const agent of agents) {
        const findings = digest.by_agent[agent] || [];
        const agentKey = 'advisory-agent-' + agent;
        const agentCollapsed = isAdvisoryCollapsed(agentKey);
        html += `<div class="mb-5">
          <div style="font-weight:600;font-size:0.85rem;margin-bottom:var(--sp-3);color:var(--text);cursor:pointer;user-select:none" data-action="toggleAdvisorySection" data-arg0="${agentKey}">
            <span id="${agentKey}-chevron" class="collapse-chevron${agentCollapsed ? ' collapsed' : ''}">▼</span>
            ${escapeHtml(agent)} <span style="color:var(--muted);font-weight:400">(${findings.length})</span>
          </div>
          <div id="${agentKey}-body" class="advisory-agent-body${agentCollapsed ? ' collapsed' : ''}" style="display:flex;flex-direction:column;gap:var(--sp-2);${agentCollapsed ? 'max-height:0' : 'max-height:none'}">`;
        for (const f of findings) {
          const loc = f.file ? ` <code class="muted-xs">${escapeHtml(f.file)}${f.line ? ':' + f.line : ''}</code>` : '';
          html += `<div style="font-size:0.8rem;padding:6px 10px;background:var(--bg);border-radius:var(--r-sm);border-left:3px solid ${f.severity === 'critical' ? 'var(--red)' : f.severity === 'high' ? 'var(--orange)' : f.severity === 'medium' ? 'var(--yellow)' : 'var(--muted)'}">
            ${sevIcon(f.severity)} <strong>[${escapeHtml(f.type || 'finding')}]</strong> ${escapeHtml(f.title)}${loc}
            ${f.detail ? `<div class="mt-2 text-muted fs-sm">${escapeHtml(f.detail)}</div>` : ''}
            ${advisoryFindingStateHTML(f)}
          </div>`;
        }
        html += '</div></div>';
      }
      html += '</div>';
      setIfChanged(el, html);
      applySectionCollapse('advisory-digest-section');
    }

    // Planning (⧉ Plan button + `plan`-label trigger) requires ACMM L5+: the
    // architect agent that decomposes epics only has a cadence at L5/L6. Below
    // that, offering the button would mint an epic nothing ever decomposes, so
    // hide it entirely. Mirrors planning.PlanningMinACMMLevel on the backend.
    const PLANNING_MIN_ACMM_LEVEL = 5;
    function planningAllowed() {
      return ((window._lastStatus && window._lastStatus.acmmLevel) || 0) >= PLANNING_MIN_ACMM_LEVEL;
    }

    function dashboardRoleAtLeast(role, tier) {
      const rank = { 'read': 1, 'read-write': 2, 'merger': 3, 'owner': 4 };
      return (rank[role] || 0) >= (rank[tier] || 0);
    }

    // `mergeable` on an open PR is the tri-state string the Go side has sent
    // since #2365 — "yes", "no", or "" for not-yet-known — NOT a bool. A
    // truthiness test on the raw field reads "no" as eligible, which is
    // how ~90% of the pills on a hosted hive wore the green ✓ while GitHub
    // reported them DIRTY or BLOCKED (#7471). Every reader of the field goes
    // through here so the comparison cannot drift back to truthiness.
    function prMergeable(p) {
      return !!p && p.mergeable === 'yes';
    }

    // The pill's colour state (#7478). Green may mean one thing only: the
    // governor's merge-eligible classifier — the same rule that writes
    // merge-eligible.json for the sweep — put this PR in the eligible
    // bucket, so the sweep would merge it now. GitHub's own verdict is
    // looser: mergeable_state "unstable" is "no conflicts, nothing REQUIRED
    // red", which on a repo without branch protection includes red CI and no
    // review, and the sweep will not touch those. So:
    //   'eligible'    → green ✓   the sweep would merge this now
    //   'outstanding' → amber ◐   GitHub says mergeable; the sweep still
    //                             wants something (reason in the tooltip)
    //   ''            → no tint   dirty / blocked / draft / unknown
    // A payload without merge_verdict (an older governor, a replayed
    // snapshot) falls back to GitHub's flag — and lands on AMBER, never
    // green, because "the sweep would merge this" is exactly what such a PR
    // has not been shown to satisfy.
    function prMergeState(p) {
      const v = p && p.merge_verdict ? p.merge_verdict : null;
      if (v && typeof v.state === 'string') {
        if (v.state === 'eligible') return 'eligible';
        if (v.state === 'outstanding') return 'outstanding';
        return '';
      }
      return prMergeable(p) ? 'outstanding' : '';
    }

    // The tooltip fragment describing mergeability: the verdict's own reason
    // when the governor supplied one, else GitHub's raw mergeable_state. An
    // unknown verdict says so instead of saying nothing, and "no" names the
    // state (dirty, blocked, ...) that refused it.
    function prMergeNote(p) {
      const v = p && p.merge_verdict ? p.merge_verdict : null;
      const state = p && p.mergeable_state ? String(p.mergeable_state) : '';
      const reason = v && v.reason ? String(v.reason) : '';
      const tier = v && v.tier ? String(v.tier) : '';
      const tierNote = tier ? ' tier=' + tier + ': ' : ' ';
      switch (prMergeState(p)) {
        case 'eligible':
          return ' (merge eligible:' + tierNote + (reason || 'the sweep would merge this now') + ')';
        case 'outstanding':
          if (reason) return ' (mergeable on GitHub, not yet eligible: ' + reason + ')';
          if (state === 'unstable') return ' (mergeable on GitHub, sweep verdict not available — GitHub state: unstable; non-required checks may be red)';
          return ' (mergeable on GitHub, sweep verdict not available' + (state ? ' — GitHub state: ' + state : '') + ')';
      }
      if (reason) return ' (' + reason + ')';
      if (p && p.mergeable === 'no') return ' (not mergeable' + (state ? ' — GitHub state: ' + state : '') + ')';
      return ' (mergeability not yet known)';
    }

    async function queuePRAutoMerge(owner, repo, number, btn) {
      if (btn && btn.dataset.busy === '1') return;
      if (btn) { btn.dataset.busy = '1'; btn.textContent = '🔀'; }
      try {
        const resp = await fetch('/api/prs/' + encodeURIComponent(owner) + '/' + encodeURIComponent(repo) + '/' + number + '/queue-automerge', { method: 'POST' });
        const data = await resp.json().catch(() => ({}));
        if (!resp.ok) throw new Error(data.error || ('HTTP ' + resp.status));
        // A queue that Prow cannot see must not read as a clean queue: when the
        // `prow/lgtm` binding failed the response carries prow_reporting_error
        // and a warning naming the step a person still owes, and the operator
        // has to see it, not just the backend (hivecommons/hive#24356).
        const warn = data && (data.warning || data.prow_reporting_error)
          ? String(data.warning || data.prow_reporting_error) : '';
        if (warn) {
          showToast('Queued #' + number + ', but the Prow binding failed: ' + warn, 'warning', { persistent: true, dismissible: true });
          if (btn) { btn.textContent = '🔀'; btn.disabled = true; btn.title = warn; btn.setAttribute('aria-label', warn); }
        } else {
          showToast('Queued #' + number + ' for auto-merge when checks pass', 'success');
          if (btn) { btn.textContent = '🔀'; btn.disabled = true; btn.title = 'Queued for Hive auto-merge'; btn.setAttribute('aria-label', 'Queued for Hive auto-merge'); }
        }
        fetch('/api/status').then(r => r.json()).then(render).catch(() => {});
      } catch (e) {
        showToast('Queue failed: ' + (e && e.message ? e.message : 'network error'), 'error');
        if (btn) { btn.dataset.busy = ''; btn.textContent = '🔀'; }
      }
    }

