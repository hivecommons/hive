
    /* ---- Phone activity monitor row (<=480px, hivecommons/hive#22814) ----
       The approved phone layout: repo chips and the number first, then the
       title (two-line clamp, expandable in place), one state line (person
       pill, stage badge, age, claim), one action row (the reason's primary
       verb and Let hive decide, with the row's one kebab beside them) and
       one dimmed meta line. Built only under STAGE_TRACKER_PHONE_ROW_QUERY;
       every other width keeps stageTrackerRowHtml's strip layout byte for
       byte, so desktop is unchanged. Tokens only (ADR-0018). */
    /* The compact/tablet tier plus the landscape phone tier. Kept identical
       to the phone-row media query in tracker.css: a 768px coarse tablet and
       an 844x390 landscape phone draw the same row as a 390px portrait one. */
    const STAGE_TRACKER_PHONE_ROW_QUERY = '(max-width: 640px), ((pointer: coarse) and (max-width: 820px)), ((max-width: 1024px) and (max-height: 500px) and (orientation: landscape) and (pointer: coarse))';
    const STAGE_TRACKER_PHONE_HIVE_HAS_IT = 'Hive has it';
    const STAGE_TRACKER_PHONE_CLAIM_PREFIX = 'claimed by';
    const STAGE_TRACKER_PHONE_CLAIM_MINUTE_MS = 60000;
    const STAGE_TRACKER_PHONE_CLAIM_HOUR_MIN = 60;
    const STAGE_TRACKER_PHONE_CLAIM_DAY_HOURS = 24;
    const STAGE_TRACKER_DENSITY_KEY = 'hive.tracker.density';
    const STAGE_TRACKER_DENSITY_COMPACT = 'compact';
    const STAGE_TRACKER_DENSITY_COMFORTABLE = 'comfortable';

    function stageTrackerPhoneLayout() {
      return typeof window !== 'undefined' && typeof window.matchMedia === 'function' && !!window.matchMedia(STAGE_TRACKER_PHONE_ROW_QUERY).matches;
    }

    // Claim age in the row's own words: "now", "12m", "1h 40m", "2d 3h".
    function stageTrackerClaimAge(ms) {
      const min = Math.max(0, Math.floor((Number(ms) || 0) / STAGE_TRACKER_PHONE_CLAIM_MINUTE_MS));
      if (min < 1) return 'now';
      if (min < STAGE_TRACKER_PHONE_CLAIM_HOUR_MIN) return min + 'm';
      const hours = Math.floor(min / STAGE_TRACKER_PHONE_CLAIM_HOUR_MIN);
      if (hours < STAGE_TRACKER_PHONE_CLAIM_DAY_HOURS) {
        const rem = min % STAGE_TRACKER_PHONE_CLAIM_HOUR_MIN;
        return hours + 'h' + (rem ? ' ' + rem + 'm' : '');
      }
      const days = Math.floor(hours / STAGE_TRACKER_PHONE_CLAIM_DAY_HOURS);
      const rem = hours % STAGE_TRACKER_PHONE_CLAIM_DAY_HOURS;
      return days + 'd' + (rem ? ' ' + rem + 'h' : '');
    }

    // The holder's row name, without the @ the desktop chevron carries:
    // "quality@alchemy", "bob's clanker", "alice". Never a hardcoded login.
    function stageTrackerClaimantName(c) {
      if (!c) return '';
      if (c.kind === 'hive-agent') return String(c.agent || c.login || '').replace(/^@/, '');
      const login = String(c.login || '').replace(/^@/, '');
      return login + (c.kind === 'clanker' ? "'s clanker" : '');
    }

    // A claim is stale only when the payload names its lease and the lease
    // has passed; marker / assignee / author derivations carry no expiry, so
    // they never wear a warning tint the data cannot justify.
    function stageTrackerClaimantExpired(c, nowMs) {
      const expires = Date.parse((c && c.expires_at) || '');
      return !!(expires && Number(nowMs) > expires);
    }

    // Densitometry is a per-device preference, like the sound and motion
    // settings: Compact is the default, Comfortable grows body text, row
    // padding and the action bar together.
    function stageTrackerDensity() {
      try {
        return localStorage.getItem(STAGE_TRACKER_DENSITY_KEY) === STAGE_TRACKER_DENSITY_COMFORTABLE ? STAGE_TRACKER_DENSITY_COMFORTABLE : STAGE_TRACKER_DENSITY_COMPACT;
      } catch (e) {
        return STAGE_TRACKER_DENSITY_COMPACT;
      }
    }
    function stageTrackerApplyDensity() {
      const density = stageTrackerDensity();
      const section = document.getElementById('activity-monitor-section');
      if (section && section.dataset) section.dataset.hamDensity = density;
      const compact = document.getElementById('activity-monitor-density-compact');
      const comfortableChip = document.getElementById('activity-monitor-density-comfortable');
      const isComfortable = density === STAGE_TRACKER_DENSITY_COMFORTABLE;
      if (compact) compact.setAttribute('aria-pressed', isComfortable ? 'false' : 'true');
      if (comfortableChip) comfortableChip.setAttribute('aria-pressed', isComfortable ? 'true' : 'false');
      // The ⋯ Filters sheet carries the same density pair on a phone; keep
      // every marked control in step with the preference.
      if (document.querySelectorAll) document.querySelectorAll('[data-ham-density-opt]').forEach(b => b.setAttribute('aria-pressed', b.getAttribute('data-ham-density-opt') === density ? 'true' : 'false'));
      // Density changes the row and bar heights; republish the sticky bar's
      // height so whatever sticks below it follows.
      if (typeof stageTrackerPhoneBarSync === 'function') stageTrackerPhoneBarSync();
      return density;
    }
    function stageTrackerSetDensity(value) {
      const density = value === STAGE_TRACKER_DENSITY_COMFORTABLE ? STAGE_TRACKER_DENSITY_COMFORTABLE : STAGE_TRACKER_DENSITY_COMPACT;
      try { localStorage.setItem(STAGE_TRACKER_DENSITY_KEY, density); } catch (e) { /* private mode */ }
      stageTrackerApplyDensity();
      return density;
    }
    function hamDensitySet(value) {
      return stageTrackerSetDensity(value);
    }
    function hamDensityToggle() {
      return stageTrackerSetDensity(stageTrackerDensity() === STAGE_TRACKER_DENSITY_COMFORTABLE ? STAGE_TRACKER_DENSITY_COMPACT : STAGE_TRACKER_DENSITY_COMFORTABLE);
    }

    // Portrait phones wrap the compact filter bar into two rows; the Merged
    // odometer joins that wrap instead of holding the strip to ~100px
    // (#22814). Runs at startup, on every render and on a breakpoint change,
    // so a page that mounts its rows directly (the phone acceptance fixture)
    // gets the two-row bar too. Above the phone row query the chip goes back
    // beside the bar, so desktop and the 481-640 tier keep their one-line
    // strip. .ham-compact must stay a rendered box: display: contents on it
    // leaves no client rect, which the phone probes read as hidden.
    function stageTrackerPhoneBarSync() {
      const compact = document.getElementById('activity-monitor-compact');
      const merged = document.getElementById('activity-monitor-merged');
      const sticky = document.getElementById('activity-monitor-sticky');
      const section = document.getElementById('activity-monitor-section');
      const live = document.getElementById('activity-monitor-merged-live');
      if (!compact || !merged || !sticky || !section) return false;
      if (stageTrackerPhoneLayout()) {
        if (merged.parentElement !== compact) compact.appendChild(merged);
        // The bar now carries the odometer's counts line and the freshness
        // row, so its height varies. Publish it so the attention banner and
        // the column header stick below the real bar, not the tier default.
        section.style.removeProperty('--ham-sticky-bar-h');
        section.style.setProperty('--ham-sticky-bar-h', sticky.offsetHeight + 'px');
        return true;
      }
      section.style.removeProperty('--ham-sticky-bar-h');
      if (merged.parentElement === compact) sticky.insertBefore(merged, live && live.nextSibling ? live.nextSibling : null);
      return false;
    }
    if (typeof document !== 'undefined') {
      if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', stageTrackerPhoneBarSync);
      else stageTrackerPhoneBarSync();
    }

    // Bulk selection left the row's permanent checkbox (phones only): the row
    // kebab's "Select multiple rows" enters this mode, which reveals the
    // per-row checkboxes and the existing selection bar.
    var _stageTrackerSelectMode = false;
    function stageTrackerSelectMode(on) {
      _stageTrackerSelectMode = !!on;
      const el = document.getElementById('activity-monitor-panel');
      if (el && el.classList) {
        if (_stageTrackerSelectMode) el.classList.add('ham-select-mode'); else el.classList.remove('ham-select-mode');
      }
      return _stageTrackerSelectMode;
    }
    function stageTrackerEnterSelectMode(item) {
      stageTrackerSelectMode(true);
      if (item && typeof stageTrackerSelect === 'function') stageTrackerSelect(stageTrackerItemKey(item));
    }

    // Tap the title to expand it in place; a second tap clamps it again. No
    // navigation, and the full text stays in the button's title.
    function hamTitleToggle(e, btn) {
      if (e && e.preventDefault) e.preventDefault();
      if (e && e.stopPropagation) e.stopPropagation();
      if (!btn || !btn.classList) return;
      const expanded = !btn.classList.contains('ham-title-expanded');
      if (expanded) btn.classList.add('ham-title-expanded'); else btn.classList.remove('ham-title-expanded');
      btn.setAttribute('aria-expanded', expanded ? 'true' : 'false');
    }

    // The action row's buttons. A gated row offers the first verb its
    // reasons determine (Approve, Confirm safe, Release hold, …) plus Let hive
    // decide, or the next verb where delegation is the first or cannot act,
    // both with the gate's enable/disable reason. A row
    // with no gate falls back to the inline lead the desktop row draws.
    function stageTrackerPhoneActionsHtml(item, ctx, nowMs, subRows, fallbackHtml) {
      const reasons = typeof stageTrackerHumanGateReasons === 'function' ? stageTrackerHumanGateReasons(item) : [];
      if (reasons.length && typeof stageTrackerHumanGateVerbs === 'function') {
        const verbs = stageTrackerHumanGateVerbs(reasons, item, []).filter(v => v.model || typeof stageTrackerGateAccepts !== 'function' || stageTrackerGateAccepts(item, v.id));
        const primary = verbs[0] || null;
        const delegate = verbs.find(v => v.id === 'decide:delegate') || null;
        const chosen = [primary, delegate && delegate !== primary ? delegate : verbs[1] || null].filter(Boolean);
        if (chosen.length) {
          const ref = typeof stageTrackerRefOf === 'function' ? stageTrackerRefOf(item) : '';
          return chosen.map((v, idx) => {
            const state = typeof stageTrackerHumanGateVerbState === 'function' ? stageTrackerHumanGateVerbState(v.id, item, ctx || {}, []) : { enabled: true, why: '' };
            const tip = state.enabled ? (v.posts || '') : (state.why || '');
            return `<button type="button" class="ham-lead-act ${idx === 0 ? 'ham-act-primary' : 'ham-act-secondary'}" data-ham-act="${esc(v.id)}"${state.enabled ? '' : ' aria-disabled="true"'}${tip ? ` title="${esc(tip)}"` : ''} aria-label="${esc(v.label + (ref ? ' — ' + ref : ''))}"><span class="ham-act-label">${esc(v.label)}</span></button>`;
          }).join('');
        }
      }
      return stageTrackerPhoneActionLabels(fallbackHtml || '');
    }

    // The desktop lead pills draw their label straight in the button. The
    // phone action bar paints at 26px and no longer clips its own overflow
    // (that clipping also cut the 44px tap slop), so each label moves into
    // an inner span the bar can ellipsize. Markup only; desktop is untouched.
    function stageTrackerPhoneActionLabels(html) {
      return String(html || '').replace(/(<button\b[^>]*\bclass="[^"]*\bham-lead-act\b[^"]*"[^>]*>)([\s\S]*?)(<\/button>)/g,
        (m, open, inner) => inner.indexOf('ham-act-label') >= 0 || !inner.trim() ? m : open + '<span class="ham-act-label">' + inner + '</span>' + '</button>');
    }

    // One phone row. `shown` is the item the strip already reduced (a
    // covering PR's stage drives an issue row); `extra` carries the desktop
    // render's row classes, keys, nested sub-rows and panel tail.
    function stageTrackerPhoneRowHtml(item, shown, stages, nowMs, ctx, extra) {
      extra = extra || {};
      shown = shown || item;
      const key = typeof stageTrackerItemKey === 'function' ? stageTrackerItemKey(item) : '';
      const cue = typeof stageTrackerCueClasses === 'function' ? stageTrackerCueClasses(shown, ctx) : '';
      const tabClass = typeof stageTrackerRowTabClass === 'function' ? stageTrackerRowTabClass(item, ctx) : '';
      const classes = 'ham-row ham-row-phone' + cue + (extra.extraClass || '') + tabClass;
      const chipCtx = { repoChips: { primary: (ctx && ctx.repoChips && ctx.repoChips.primary) || '', active: (ctx && ctx.repoChips && ctx.repoChips.active) || '' } };
      const repoChip = typeof stageTrackerRepoChipHtml === 'function' ? stageTrackerRepoChipHtml(item.repo, chipCtx) : '';
      const basePill = typeof stageTrackerBasePillHtml === 'function' ? stageTrackerBasePillHtml(item.base_ref || shown.base_ref, item.number) : '';
      const kindIco = typeof stageTrackerIcon === 'function' ? stageTrackerIcon(item.kind === 'pr' ? 'pr' : 'issue', 'ham-kind-ico') : '';
      const ref = `<a class="ham-ref ham-phone-num" href="${esc(item.url || '#')}" target="_blank" rel="noopener" title="${esc(stageTrackerRefOf(item))}">#${Number(item.number) || 0}</a>`;
      const split = typeof stageTrackerSplitTitleTag === 'function' ? stageTrackerSplitTitleTag(item.title || '') : { tag: '', text: item.title || '' };
      const titleTag = split.tag ? `<span class="ham-badge ham-title-tag" title="${esc('Filed by [' + split.tag + ']')}">${esc(split.tag)}</span>` : '';
      const titleText = split.text || split.tag || 'Untitled';
      const title = `<button type="button" class="ham-phone-title-text" data-action="hamTitleToggle" data-arg-types="e,t" aria-expanded="false" title="${esc(item.title || titleText)}">${esc(titleText)}</button>`;

      const reasons = typeof stageTrackerHumanGateReasons === 'function' ? stageTrackerHumanGateReasons(shown) : [];
      // The phone card's compact marker carries the same accessible name as
      // the desktop pill ("Needs human"), never a second wording.
      const person = reasons.length || shown.finisher === 'person'
        ? `<span class="ham-phone-person" role="img" aria-label="${esc(typeof STAGE_TRACKER_GATE_WORD === 'string' ? STAGE_TRACKER_GATE_WORD : 'Needs human')}" title="${esc(typeof stageTrackerHumanGateTip === 'function' ? stageTrackerHumanGateTip(reasons, shown) : '')}">${stageTrackerIcon('human', 'ham-person-ico')}</span>` : '';
      // The same end-user mark the desktop strip shows; the phone card has no
      // badges row, so it rides the state line.
      const endUser = typeof stageTrackerEndUserChipHtml === 'function' ? stageTrackerEndUserChipHtml(item) : '';
      const priorityChip = typeof stageTrackerPriorityChipHtml === 'function' ? stageTrackerPriorityChipHtml(item) : '';
      const strip = typeof stageTrackerStripItems === 'function' ? `<ol class="ham-strip" aria-label="Pipeline progress">${stageTrackerStripItems(shown, stages, null, nowMs, ctx)}</ol>` : '';
      const pill = typeof stageTrackerPillHtml === 'function' ? stageTrackerPillHtml(shown, stages, null, nowMs, ctx) : '';
      const sinceHtml = typeof stageTrackerSinceHtml === 'function' ? stageTrackerSinceHtml(shown, nowMs) : '';
      // The age rides data-ham-age on the since cell, which can also carry
      // the history button (a phone row hides that copy and draws its own).
      const ageText = (/data-ham-age="([^"]*)"/.exec(sinceHtml) || [])[1] || (Number(nowMs) && Date.parse(shown.stage_since || '') ? stageTrackerShortAgo(nowMs - Date.parse(shown.stage_since)) : '');
      const historyBtn = typeof stageTrackerHistoryBtnHtml === 'function' ? stageTrackerHistoryBtnHtml(item) : '';
      const age = ageText || historyBtn ? `<span class="ham-phone-age">${historyBtn}${esc(ageText)}</span>` : '';

      const claimant = typeof stageTrackerClaimant === 'function' ? stageTrackerClaimant(item) : null;
      const claim = (function () {
        const c = claimant;
        if (!c) return '';
        const who = stageTrackerClaimantName(c);
        if (!who) return '';
        const sinceMs = Date.parse(c.since || '');
        const claimAge = sinceMs && Number(nowMs) ? `<span class="ham-claim-age">${esc(stageTrackerClaimAge(nowMs - sinceMs))}</span>` : '';
        const stale = stageTrackerClaimantExpired(c, nowMs) ? ' ham-claim-stale' : '';
        const tip = typeof stageTrackerClaimantLine === 'function' ? stageTrackerClaimantLine(c, nowMs) : '';
        const ico = typeof stageTrackerIcon === 'function' ? stageTrackerIcon(typeof stageTrackerClaimantIconKind === 'function' ? stageTrackerClaimantIconKind(c) : 'human', 'ham-claim-ico', c.kind) : '';
        return `<span class="ham-phone-claim${stale}"${tip ? ` title="${esc(tip)}"` : ''}>${ico}<span>${esc(STAGE_TRACKER_PHONE_CLAIM_PREFIX)}</span> <b>${esc(who)}</b>${claimAge ? ' ' + claimAge : ''}</span>`;
      })();

      const actions = stageTrackerPhoneActionsHtml(item, ctx, nowMs, extra.subRows, extra.actionsHtml);
      const stageActor = shown.stage_actor && shown.stage_actor.kind ? shown.stage_actor.kind : '';
      const hiveOwns = !actions && !reasons.length && (!!(claimant && (claimant.kind === 'hive-agent' || claimant.kind === 'clanker')) || stageActor === 'hive');
      const actionHtml = actions || (hiveOwns ? `<button type="button" class="ham-lead-act ham-act-primary" aria-disabled="true" disabled><span class="ham-act-label">${esc(STAGE_TRACKER_PHONE_HIVE_HAS_IT)}</span></button>` : '');
      const tools = typeof stageTrackerRowToolsHtml === 'function' ? stageTrackerRowToolsHtml(item) : '';
      const meta = String(shown.caption || shown.reason || '').trim();

      const prs = extra.prs || '';
      const trainKey = extra.trainKey || '';
      const sharedUnder = Number(extra.sharedUnder) || 0;
      return `<div class="${classes}" tabindex="0" data-ham-kind="${esc(item.kind)}" data-ham-repo="${esc(item.repo || '')}" data-ham-stage="${Number(item.stage) || 0}"${prs ? ` data-ham-prs="${esc(prs)}"` : ''}${sharedUnder ? ` data-ham-shared-under="${sharedUnder}"` : ''}${trainKey ? ` data-ham-train="${esc(trainKey)}"` : ''}>
        ${typeof stageTrackerRowTabHtml === 'function' ? stageTrackerRowTabHtml(item, ctx) : ''}
        <div class="ham-phone-title">
          <div class="ham-phone-line">${kindIco}${repoChip}${basePill}${ref}</div>
          ${titleTag}${title}
        </div>
        <div class="ham-phone-state">
          ${person}${endUser}${priorityChip}
          <span class="ham-strip-row ham-phone-strip">${strip}${pill}${typeof stageTrackerTrainStateChipHtml === 'function' ? stageTrackerTrainStateChipHtml(item) : ''}</span>
          ${age}${claim}
        </div>
        <div class="ham-phone-actions">${actionHtml}${tools}</div>
        ${meta ? `<div class="ham-phone-meta">${esc(meta)}</div>` : ''}
        ${extra.tail || ''}
      </div>`;
    }

    // The phone row kebab menu: every verb the row's gate reasons determine
    // stays visible with its reason (a sheet has no hover), then the bulk
    // selection entry. Existing non-gate actions follow.
    function stageTrackerPhoneMenuExtras(item, ctx, actions) {
      const base = Array.isArray(actions) ? actions : [];
      const reasons = item && typeof stageTrackerHumanGateReasons === 'function' ? stageTrackerHumanGateReasons(item) : [];
      const gate = [];
      const taken = {};
      if (reasons.length && typeof stageTrackerHumanGateVerbs === 'function') {
        const workflows = typeof _stageTracker !== 'undefined' && _stageTracker ? _stageTracker.workflows : null;
        const modelVerbs = typeof stageTrackerWorkflowReplies === 'function' ? stageTrackerWorkflowReplies(item, workflows) : [];
        stageTrackerHumanGateVerbs(reasons, item, modelVerbs).filter(v => v.model || typeof stageTrackerGateAccepts !== 'function' || stageTrackerGateAccepts(item, v.id)).forEach(v => {
          const state = typeof stageTrackerHumanGateVerbState === 'function' ? stageTrackerHumanGateVerbState(v.id, item, ctx || {}, []) : { enabled: true, why: '' };
          gate.push({ id: v.id, label: v.label, hint: state.enabled ? (v.posts || '') : (state.why || 'Not available on this row'), enabled: state.enabled !== false, why: state.why || '', gate: true });
          taken[v.id] = true;
        });
      }
      const rest = base.filter(a => !taken[a.id]);
      const select = { id: 'select-multiple', label: 'Select multiple rows', hint: 'starts the bulk selection bar', enabled: true, why: '', select: true };
      return gate.concat([select], rest);
    }

    // Crossing the phone breakpoint swaps row markup, so re-render once.
    if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
      const phoneRowQuery = window.matchMedia(STAGE_TRACKER_PHONE_ROW_QUERY);
      if (phoneRowQuery && typeof phoneRowQuery.addEventListener === 'function') {
        phoneRowQuery.addEventListener('change', function () { stageTrackerPhoneBarSync(); if (typeof renderStageTracker === 'function') renderStageTracker(); });
      }
    }
