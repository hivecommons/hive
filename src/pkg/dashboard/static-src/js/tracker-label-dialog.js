    /* ---- The "All labels" dialog -------------------------------------------
       Every label with its count, a type-to-filter box, the same toggles the
       chips on the board use, and Clear. The filter line stays put; the stage
       chips and the grouped labels scroll under it. In-app modal
       (config-overlay recipe), never a native prompt. */
    // Labels that share a prefix ("kind/bug", "kind/feature") are drawn as one
    // group from this many members on; the rest go under "Other", last.
    const STAGE_TRACKER_LABEL_GROUP_MIN = 2;
    const STAGE_TRACKER_LABEL_GROUP_OTHER = 'Other';

    // Pure: what a label's name carries before its first "/" or ":".
    function stageTrackerLabelPrefix(label) {
      const m = /^([^/:]+)[/:]/.exec(String(label || ''));
      return m ? m[1].trim() : '';
    }
    // Pure: `rows` as [{ name, rows }], groups by name and Other last, rows in
    // the order they came. Group sizes are read from `all`, the unfiltered
    // list, so typing in the filter box never moves a label to another group.
    function stageTrackerLabelGroups(rows, all) {
      const size = new Map();
      all.forEach(c => { const p = stageTrackerLabelPrefix(c.label); size.set(p, (size.get(p) || 0) + 1); });
      const named = new Map(), other = [];
      rows.forEach(c => {
        const p = stageTrackerLabelPrefix(c.label);
        if (!p || size.get(p) < STAGE_TRACKER_LABEL_GROUP_MIN) { other.push(c); return; }
        if (!named.has(p)) named.set(p, []);
        named.get(p).push(c);
      });
      const groups = Array.from(named, ([name, members]) => ({ name, rows: members })).sort((a, b) => a.name.localeCompare(b.name));
      return other.length ? groups.concat({ name: STAGE_TRACKER_LABEL_GROUP_OTHER, rows: other }) : groups;
    }

    function stageTrackerLabelDialogChipHtml(c) {
      return `<button type="button" class="ham-chip ham-label-chip" data-ux-tier="intermediate" data-action="hamFilter" data-arg0="label" data-arg1="${esc(c.label)}" aria-pressed="${c.on ? 'true' : 'false'}" title="${esc((c.on ? 'Remove label filter ' : 'Filter by label ') + c.label)}"><span class="ham-label-dialog-name">${esc(c.label)}</span><span class="ham-chip-n">${c.count}</span></button>`;
    }
    function stageTrackerLabelDialogListHtml(data) {
      if (!data.rows.length) return `<div class="ham-empty">No label matches “${esc(data.query)}”</div>`;
      return stageTrackerLabelGroups(data.rows, data.all).map(g => `<div class="ham-label-dialog-group" role="group" aria-label="${esc(g.name)}"><span class="ham-label-dialog-prefix" title="${esc(g.name)}">${esc(g.name)}</span><div class="ham-label-dialog-chips">${g.rows.map(stageTrackerLabelDialogChipHtml).join('')}</div></div>`).join('');
    }
    function stageTrackerLabelDialogStagesHtml(data) {
      return stageTrackerYourTurnChipHtml(data.yourTurn) + stageTrackerStageChipsHtml(data.stages);
    }
    function stageTrackerLabelDialogCountText(data) {
      return (data.rows.length === data.total ? data.total + ' labels' : data.rows.length + ' of ' + data.total + ' labels') + ' · ' + data.selected + ' selected';
    }
    // Draw into a part of the dialog, and keep the keyboard on the chip that
    // was just toggled: its button is replaced by the redraw.
    function stageTrackerLabelDialogPaint(host, html) {
      const at = document.activeElement;
      const had = at && host.contains(at) ? at.dataset : null;
      if (!setIfChanged(host, html) || !had) return;
      const again = Array.from(host.querySelectorAll('.ham-chip')).find(b => b.dataset.arg0 === had.arg0 && b.dataset.arg1 === had.arg1);
      if (again) again.focus({ preventScroll: true });
    }
    // Redraw the open dialog. The filter box itself is never redrawn, so a
    // poll-driven render cannot steal the caret.
    function stageTrackerRenderLabelDialog() {
      const overlay = document.getElementById('activity-monitor-labels-overlay');
      if (!overlay || !_stageTracker || !Array.isArray(_stageTracker.items)) return;
      const facets = stageTrackerLabelFacets(_stageTracker.items, _stageTrackerFilter, stageTrackerYourTurn(_stageTracker).count, _hamStars, _stageTrackerFilterCtx);
      const data = Object.assign(stageTrackerLabelDialogData(facets, _stageTrackerLabelQuery), { all: facets.all });
      const count = overlay.querySelector('.ham-label-dialog-tools .ham-count');
      if (count.textContent !== stageTrackerLabelDialogCountText(data)) count.textContent = stageTrackerLabelDialogCountText(data);
      overlay.querySelector('.ham-label-dialog-tools .hv-btn').disabled = !data.selected;
      stageTrackerLabelDialogPaint(overlay.querySelector('.ham-label-dialog-stages'), stageTrackerLabelDialogStagesHtml(data));
      stageTrackerLabelDialogPaint(overlay.querySelector('.ham-label-dialog-list'), stageTrackerLabelDialogListHtml(data));
    }
    var _stageTrackerLabelDialogReturnFocus = null;
    function openStageTrackerLabelDialog() {
      if (document.getElementById('activity-monitor-labels-overlay')) return;
      _stageTrackerLabelDialogReturnFocus = document.activeElement;
      const overlay = document.createElement('div');
      overlay.id = 'activity-monitor-labels-overlay';
      overlay.className = 'config-overlay';
      hiveRememberModalOpen(overlay);
      overlay.innerHTML = `<div class="config-modal overview-settings-modal ham-label-dialog" role="dialog" aria-modal="true" aria-labelledby="activity-monitor-labels-title">
        <div class="config-header">
          <h2 class="config-title" id="activity-monitor-labels-title">All labels</h2>
          <button type="button" class="config-close" data-action="closeStageTrackerLabelDialog" aria-label="Close the label list">&times;</button>
        </div>
        <div class="ham-label-dialog-tools">
          <input type="search" class="ham-input" id="activity-monitor-labels-q" placeholder="Type to filter labels…" autocomplete="off" spellcheck="false" aria-label="Filter the label list" data-input-action="stageTrackerLabelDialogQuery" data-arg-types="w">
          <span class="ham-count"></span>
          <button type="button" class="hv-btn btn-secondary btn-sm" data-action="hamFilter" data-arg0="labelsClear" disabled title="Clear every label filter">Clear</button>
        </div>
        <div class="config-body overview-settings-body modal-scroll" id="activity-monitor-labels-body">
          <section aria-labelledby="activity-monitor-labels-stages-title">
            <h3 class="ham-label-dialog-title" id="activity-monitor-labels-stages-title">Stages</h3>
            <div class="ham-label-dialog-chips ham-label-dialog-stages"></div>
          </section>
          <section aria-labelledby="activity-monitor-labels-list-title">
            <h3 class="ham-label-dialog-title" id="activity-monitor-labels-list-title">Labels</h3>
            <div class="ham-label-dialog-list"></div>
          </section>
        </div>
      </div>`;
      overlay.addEventListener('click', e => { if (e.target === overlay) closeStageTrackerLabelDialog(); });
      document.body.appendChild(overlay);
      stageTrackerRenderLabelDialog();
      const q = document.getElementById('activity-monitor-labels-q');
      if (q) setTimeout(() => q.focus({ preventScroll: true }), 0);
    }
    function closeStageTrackerLabelDialog() {
      const overlay = document.getElementById('activity-monitor-labels-overlay');
      if (overlay) overlay.remove();
      _stageTrackerLabelQuery = '';
      const ret = _stageTrackerLabelDialogReturnFocus;
      _stageTrackerLabelDialogReturnFocus = null;
      if (ret && ret.focus && document.contains(ret)) setTimeout(() => ret.focus({ preventScroll: true }), 0);
    }
    function stageTrackerLabelDialogQuery(value) {
      _stageTrackerLabelQuery = String(value || '');
      stageTrackerRenderLabelDialog();
    }
