    // ── Meeting drafts (hivecommons/hive#18406) ──
    // Items people asked the persona for in a meeting (an issue, an RFC, a
    // Spek session, a knowledge note) wait for approval. One implementation
    // renders them in the two places approvals are expected: the Inception
    // space (the cross-cutting list) and the open meeting's detail view (so
    // what was asked while reviewing the recording can be approved there).
    // Nothing is created until an owner or read-write user approves; Edit
    // changes the draft first. GET /api/meetings/actions is the one source.
    const MEETING_DRAFTS_POLL_MS = 30000;
    const MEETING_DRAFT_TYPES = { issue: 'Issue', rfc: 'RFC', spek: 'Spek session', knowledge: 'Knowledge note' };
    const MEETING_DRAFT_STATUS = { pending: 'awaiting approval', approving: 'creating…', done: 'created', failed: 'failed', rejected: 'rejected' };
    const MEETING_DRAFT_PILL_STATUS = { pending: 'not loaded', approving: 'syncing', failed: 'error' };
    const MEETING_DRAFT_HINT = 'Nothing is created until you approve it.';
    let _meetingDrafts = null;
    let _meetingDraftsError = '';
    let _meetingDraftRepos = [];

    function meetingDraftsCanView() {
      return typeof calendarCanView === 'function' ? calendarCanView() : false;
    }
    function meetingDraftsRoleKnown() {
      return typeof calendarRoleKnown === 'function' ? calendarRoleKnown() : true;
    }

    // meetingDraftsSplit is the pending list (waiting, failed, being created)
    // and the recently decided ones.
    function meetingDraftsSplit(drafts) {
      const all = (drafts || []).filter(d => d && d.id);
      return {
        pending: all.filter(d => d.status === 'pending' || d.status === 'failed' || d.status === 'approving'),
        decided: all.filter(d => d.status === 'done' || d.status === 'rejected')
      };
    }

    async function fetchMeetingDrafts() {
      if (!meetingDraftsRoleKnown() || !meetingDraftsCanView()) {
        _meetingDrafts = null;
        _meetingDraftsError = '';
        renderMeetingDrafts();
        return;
      }
      try {
        const r = await fetch('/api/meetings/actions');
        const data = await r.json().catch(() => ({}));
        if (!r.ok) { _meetingDrafts = null; _meetingDraftsError = data.error || ('HTTP ' + r.status); }
        else { _meetingDrafts = data; _meetingDraftsError = ''; }
        if (!_meetingDraftRepos.length) {
          const s = await fetch('/api/meetings/actions/settings');
          if (s.ok) { const sd = await s.json().catch(() => ({})); _meetingDraftRepos = sd.repos || []; }
        }
      } catch (e) { return; }
      renderMeetingDrafts();
    }
    function meetingDraftsOnRoleReady() { fetchMeetingDrafts().catch(console.error); }
    (window._hiveRoleListeners = window._hiveRoleListeners || []).push(meetingDraftsOnRoleReady);
    dashboardScheduleWork('meeting-drafts', fetchMeetingDrafts).catch(console.error);
    dashboardSetInterval('meeting-drafts', fetchMeetingDrafts, MEETING_DRAFTS_POLL_MS);

    function meetingDraftEditHtml(d) {
      const id = escapeHtml(d.id);
      const types = Object.keys(MEETING_DRAFT_TYPES).map(t => '<option value="' + t + '"' + (t === d.type ? ' selected' : '') + '>' + MEETING_DRAFT_TYPES[t] + '</option>').join('');
      const repos = (_meetingDraftRepos || []).slice();
      if (d.repo && repos.indexOf(d.repo) < 0) repos.unshift(d.repo);
      const repoOpts = repos.map(r => '<option value="' + escapeHtml(r) + '"' + (r === d.repo ? ' selected' : '') + '>' + escapeHtml(r) + '</option>').join('');
      return '<details class="calendar-add" data-keep="meeting-draft:edit:' + id + '"><summary class="muted-xs">Edit</summary><div class="calendar-add-grid mt-2">' +
        '<label>Type<select class="kb-search-box" data-draft-id="' + id + '" data-draft-field="type">' + types + '</select></label>' +
        '<label>Title<input class="kb-search-box" type="text" maxlength="200" data-draft-id="' + id + '" data-draft-field="title" value="' + escapeHtml(d.title || '') + '"></label>' +
        (repoOpts ? '<label>Repo<select class="kb-search-box" data-draft-id="' + id + '" data-draft-field="repo">' + repoOpts + '</select></label>' : '') +
        '<label>Body<textarea class="kb-search-box" rows="4" maxlength="4000" data-draft-id="' + id + '" data-draft-field="body">' + escapeHtml(d.body || '') + '</textarea></label>' +
        '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="meetingDraftSave" data-arg0="' + id + '">Save</button></div></details>';
    }

    function meetingDraftRowHtml(d) {
      const id = escapeHtml(d.id);
      const status = d.status || '';
      const open = status === 'pending' || status === 'failed';
      const btn = (action, label, cls) => '<button type="button" class="hv-btn ' + cls + ' btn-sm" data-action="meetingDraftAct" data-arg0="' + id + '" data-arg1="' + action + '">' + label + '</button>';
      const where = d.type === 'knowledge' ? 'knowledge vault' : (d.repo || 'no repo set');
      const result = d.result_url ? ' · <a href="' + escapeHtml(d.result_url) + '" target="_blank" rel="noopener">' + escapeHtml(d.result_url) + '</a>' : (d.result_note ? ' · ' + escapeHtml(d.result_note) : '');
      const actions = (d.meeting_id ? '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="calendarOpenMeeting" data-arg0="' + escapeHtml(d.meeting_id) + '">Meeting</button>' : '') +
        (open ? btn('approve', 'Approve', 'btn-primary') + btn('reject', 'Reject', 'btn-secondary') : '');
      return '<div class="calendar-row" data-meeting-draft="' + id + '" data-status="' + (open ? 'awaiting_approval' : escapeHtml(status)) + '">' +
        '<div class="calendar-chips"><span class="kc-pill calendar-status" data-status="' + escapeHtml(MEETING_DRAFT_PILL_STATUS[status] || '') + '">' + escapeHtml(MEETING_DRAFT_STATUS[status] || status) + '</span>' +
        '<span class="badge">' + escapeHtml(MEETING_DRAFT_TYPES[d.type] || d.type || '') + '</span></div>' +
        '<div class="calendar-row-main"><div class="calendar-row-title">' + escapeHtml(d.title || '') + '</div>' +
        '<div class="muted-xs calendar-row-meta">' + escapeHtml(where) + (d.meeting_title ? ' · from ' + escapeHtml(d.meeting_title) : '') +
        (d.requested_by ? ' · asked by ' + escapeHtml(d.requested_by) + ' (display name)' : '') +
        (d.auto_approved ? ' · auto-approved' : '') + (d.decided_by && !d.auto_approved ? ' · ' + escapeHtml(status) + ' by ' + escapeHtml(d.decided_by) : '') +
        result + (d.error ? ' · <span class="kc-error">' + escapeHtml(d.error) + '</span>' : '') + '</div>' +
        (d.body ? '<div class="muted-xs calendar-row-body">' + escapeHtml(d.body) + '</div>' : '') +
        (d.excerpt ? '<details data-keep="meeting-draft:excerpt:' + id + '"><summary class="muted-xs">Transcript excerpt</summary><pre class="muted-xs">' + escapeHtml(d.excerpt) + '</pre></details>' : '') +
        (open ? meetingDraftEditHtml(d) : '') + '</div>' +
        (actions ? '<div class="calendar-row-actions">' + actions + '</div>' : '') + '</div>';
    }

    function meetingDraftCalloutHtml(n) {
      if (!n) return '';
      return '<div class="meeting-drafts-callout" role="note"><strong>' + n + ' draft' + (n === 1 ? '' : 's') + ' from meetings ' +
        'need' + (n === 1 ? 's' : '') + ' your approval.</strong> ' + escapeHtml(MEETING_DRAFT_HINT) + '</div>';
    }

    function meetingDraftsListHtml(drafts, emptyText) {
      return '<div class="calendar-list">' + (drafts.length ? drafts.map(meetingDraftRowHtml).join('') : '<p class="empty-dashed">' + escapeHtml(emptyText) + '</p>') + '</div>';
    }

    // meetingDraftsSectionHtml is the shared panel: a callout with the
    // pending count, the drafts waiting, and the recently decided ones.
    function meetingDraftsSectionHtml(title, hint, drafts, emptyText) {
      const split = meetingDraftsSplit(drafts);
      return '<div class="meeting-drafts-section">' +
        '<div class="section-label m-0">' + escapeHtml(title) + '</div>' +
        (hint ? '<p class="muted-xs meeting-drafts-hint">' + escapeHtml(hint) + '</p>' : '') +
        meetingDraftCalloutHtml(split.pending.length) +
        meetingDraftsListHtml(split.pending, emptyText) +
        (split.decided.length ? '<details data-keep="' + escapeHtml('meeting-drafts:recent:' + title) + '"><summary class="muted-xs">Recent (' + split.decided.length + ')</summary><div class="calendar-list mt-2">' + split.decided.map(meetingDraftRowHtml).join('') + '</div></details>' : '') +
        '</div>';
    }

    // meetingDraftsRowPanelHtml is the open meeting's detail-view host. It
    // sits beside the live panel so a re-render of the transcript does not
    // wipe an in-progress approval.
    function meetingDraftsRowPanelHtml() {
      return '<div id="meeting-drafts-panel" class="meeting-drafts-panel"></div>';
    }

    function meetingDraftsOpenMeetingId() {
      return (typeof _meetingsOpen !== 'undefined' && _meetingsOpen && _meetingsOpen.id) || '';
    }

    function meetingDraftsInceptionHtml(drafts) {
      if (_meetingDraftsError) {
        return '<div class="meeting-drafts-section"><div class="section-label m-0">Drafts from meetings</div>' +
          '<p class="kc-error muted-xs">' + escapeHtml(_meetingDraftsError) + '</p></div>';
      }
      return meetingDraftsSectionHtml('Drafts from meetings',
        'Issues, RFCs, Spek sessions and knowledge notes people asked for in a meeting. ' + MEETING_DRAFT_HINT,
        drafts, 'No drafts waiting.');
    }

    function renderMeetingDrafts() {
      const canView = meetingDraftsRoleKnown() && meetingDraftsCanView();
      const all = canView ? ((_meetingDrafts || {}).drafts || []) : [];
      const split = meetingDraftsSplit(all);
      const badge = document.getElementById('sessions-drafts-badge');
      if (badge) {
        badge.textContent = split.pending.length ? split.pending.length + ' draft' + (split.pending.length === 1 ? '' : 's') + ' awaiting approval' : '';
        badge.hidden = split.pending.length === 0;
      }
      // Inception is the cross-cutting approvals list; show the section even
      // when terminal sessions are off, so an approval request is never
      // unreachable.
      const wasPending = window._meetingDraftsPending || 0;
      window._meetingDraftsPending = split.pending.length;
      if ((wasPending === 0) !== (split.pending.length === 0) && typeof sessionsApplyVisibility === 'function') sessionsApplyVisibility();
      const inception = document.getElementById('inception-drafts-panel');
      if (inception) inception.innerHTML = canView ? meetingDraftsInceptionHtml(all) : '';
      // The open meeting's detail view lists that meeting's drafts.
      const meeting = document.getElementById('meeting-drafts-panel');
      if (meeting) {
        const id = meetingDraftsOpenMeetingId();
        const mine = id ? all.filter(d => d && d.meeting_id === id) : [];
        meeting.innerHTML = canView ? meetingDraftsSectionHtml('Drafts from this meeting',
          'What was asked for in this meeting. ' + MEETING_DRAFT_HINT, mine, 'No drafts from this meeting.') : '';
      }
    }

    function meetingDraftField(id, name) { return document.querySelector('[data-draft-id="' + CSS.escape(id) + '"][data-draft-field="' + name + '"]'); }

    async function meetingDraftPost(path, body) {
      const r = await fetch(path, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body || {}) });
      const data = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
      return data;
    }

    async function meetingDraftSave(id) {
      const body = {};
      ['type', 'title', 'body', 'repo'].forEach(k => { const el = meetingDraftField(id, k); if (el) body[k] = el.value; });
      try { await meetingDraftPost('/api/meetings/actions/' + encodeURIComponent(id) + '/edit', body); showToast('Draft saved', 'success'); }
      catch (e) { showToast('Could not save the draft: ' + e.message, 'error'); }
      fetchMeetingDrafts();
    }

    async function meetingDraftAct(id, action) {
      try {
        const d = await meetingDraftPost('/api/meetings/actions/' + encodeURIComponent(id) + '/' + encodeURIComponent(action));
        if (action === 'approve') showToast(d && d.status === 'done' ? 'Created' + (d.result_url ? ': ' + d.result_url : '') : 'Not created: ' + ((d && d.error) || 'see the draft'), d && d.status === 'done' ? 'success' : 'error');
      } catch (e) { showToast('Could not ' + action + ': ' + e.message, 'error'); }
      fetchMeetingDrafts();
    }
