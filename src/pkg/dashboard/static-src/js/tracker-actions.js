    // Pure: plain words for a glossary slug ("supersede" → "close this PR and
    // open a fresh hive-authored PR with the same commits"). Strips a lane
    // prefix ("adoption-stalled:", "contributor-lane:"); unknown slugs are
    // humanised (dashes/underscores → spaces), never shown raw. itemKind
    // 'issue' takes the entry's issue words where it has them: an issue's
    // approve is "approved to proceed — an agent may claim it", never
    // "approved for merge" (#15021).
    function stageTrackerPlainWords(slug, detail, itemKind) {
      let s = String(slug == null ? '' : slug).trim().toLowerCase();
      if (!s) return '';
      const hit = k => STAGE_TRACKER_DECISION_GLOSSARY[k] ? STAGE_TRACKER_DECISION_GLOSSARY[k] : null;
      let e = hit(s);
      if (!e && s.indexOf(':') > 0) { e = hit(s.slice(0, s.indexOf(':'))) || hit(s.slice(s.indexOf(':') + 1).trim()); }
      if (!e && s.indexOf('/') > 0) e = hit(s.slice(s.lastIndexOf('/') + 1));
      if (e) {
        const issue = itemKind === 'issue';
        if (detail) return (issue && e.issue_detail) || e.detail;
        return (issue && e.issue_plain) || e.plain;
      }
      return s.replace(/^[a-z-]+:/, '').replace(/[-_]+/g, ' ').trim();
    }
    // Pure: the DCO caveat the merge confirmations print BEFORE acting
    // when the stage record counted unsigned commits on the head (#15136):
    // merging as-is then fails where DCO is required; adopting as a hive
    // PR is the separate choice.
    function stageTrackerDCOCaveat(items) {
      const rows = (Array.isArray(items) ? items : [items]).filter(it => it && Number(it.dco_unsigned) > 0);
      if (!rows.length) return '';
      const it = rows[0];
      const total = Number(it.dco_total) || 0;
      const of = total > 0 ? ' of ' + total + ' commit' + (total === 1 ? '' : 's') : ' commit' + (Number(it.dco_unsigned) === 1 ? '' : 's');
      return ' Before you do: ' + Number(it.dco_unsigned) + of + ' on ' + (rows.length > 1 ? 'the first of these' : 'this head') + ' lack a Signed-off-by (DCO). "Adopt now" is the separate choice for that; approving does not adopt.';
    }
    const STAGE_TRACKER_ACTION_LABELS = {
      'decide:delegate': 'Let hive decide', 'decide:delegate-all': 'Let hive decide — all PRs', 'decide:delegate:rerun': 'Re-run decision', 'decide:approve': 'Approve', 'decide:direction': 'Give direction',
      'decide:close-superseded': 'Close as superseded by', 'decide:close-wontfix': "Close as won't-fix",
      'decide:close-read': 'Close now', 'decide:close-deferred': 'Close now',
      'decide:close-issue': 'Close issue',
      // "Let <filer> work on this" (hivecommons/hive#24141): the server's
      // option carries the filer's name; this is the fallback and the
      // confirmation-settings name.
      'decide:release-filed-for-help': 'Let the filer work on it',
      'decide:give-back-to-agents': 'Give it back to agents',
      'decide:owner-will-do': 'I will do it',
      'open:filed-for-help-setting': 'Release such issues after a wait…',
      'wf-dispatch': 'Send to agent',
      // Both decision ids are the one adopt offer; they share the one word
      // (tracker-words.js) so the button, menu and chip never disagree.
      'decide:adopt': STAGE_TRACKER_ADOPT_LABEL,
      'decide:queue-merge': 'Approve and let hive merge', 'decide:merge-now': 'Merge PR…', 'decide:allow-ci': 'Allow CI to run',
      'decide:adopt-now': STAGE_TRACKER_ADOPT_LABEL, 'decide:reroute': 'Reroute to another clanker',
      'decide:release-queue': 'Release to the fix queue (any lane may take it)',
      hold: 'Hold', release: 'Release hold', retry: 'Refresh from GitHub', 'accept-triage': 'Accept triage', 'needs-human': 'Mark needs-human',
      // This operator's own PR notices (#25219); the entry's label flips
      // with the watch state.
      watch: 'Watch', unwatch: 'Unwatch',
      'claim:release': 'Release claim',
      open: 'Open on GitHub', copy: 'Copy link',
      // A PR at 090 renders its diff for the person who merges it
      // (hivecommons/hive#24141 P0-2): the row had only the generic item.
      'open:review': 'Review on GitHub',
      'open:app-settings': 'Grant the App permission', 'blocker:recheck': 'Re-check permissions', 'blocker:patch': 'Prepare the patch for a person to push',
      'blocker:handoff': 'Hand to workflows lane', 'blocker:close-partial': 'Mark partially-addressed and close', 'blocker:wait': 'Keep waiting',
      // The human-gate pill's reason-bound verbs (hivecommons/hive#17470).
      'gate:decide': 'Decide', 'gate:request-changes': 'Request changes', 'gate:confirm-sentinel': 'Confirm safe',
    };
    // One mark for where an action happens (hivecommons/hive#24141): `↗`
    // opens a GitHub page in a new tab (you leave Hive), `…` opens a dialog
    // or confirm in Hive first, no suffix acts now in Hive. These ids leave
    // Hive; "Grant the App permission" among them, so it never wears the
    // in-Hive lead glyph (tracker.css .ham-lead-act::after).
    const STAGE_TRACKER_GITHUB_ACTIONS = ['open', 'open:github', 'open:app-settings', 'open:triage-pr', 'open:review'];
    const STAGE_TRACKER_GITHUB_MARK = '↗';
    // Pure: does this action (a row action `{id}` or a server option
    // `{action}`) open a GitHub page?
    function stageTrackerActionOpensGitHub(a) {
      return !!a && STAGE_TRACKER_GITHUB_ACTIONS.indexOf(String(a.id || a.action || '')) >= 0;
    }
    // Pure: the text a button or menu item shows: its label, with ` ↗`
    // when it opens GitHub (never twice).
    function stageTrackerActionText(a, label) {
      const text = String(label == null ? ((a && (a.label || a.id || a.action)) || '') : label).trim();
      if (!stageTrackerActionOpensGitHub(a) || text.endsWith(STAGE_TRACKER_GITHUB_MARK)) return text;
      return text + ' ' + STAGE_TRACKER_GITHUB_MARK;
    }
    // Pure: what a verb is called on this row. On a head with a failing
    // blocking check "Let hive decide" is not a merge decision: it posts one
    // instruction to make CI green, and it reads "Ask author to fix CI"
    // everywhere the row names it. A head with no verdict keeps the plain
    // label. A sentinel hold also keeps "Let hive decide" (hivecommons/hive#24344).
    // '' for every other verb and row.
    function stageTrackerCIVerbLabel(id, item) {
      if (id !== 'decide:delegate' || typeof stageTrackerCINudgeOffered !== 'function' || !stageTrackerCINudgeOffered(item)) return '';
      return typeof STAGE_TRACKER_CI_NUDGE_LABEL === 'string' ? STAGE_TRACKER_CI_NUDGE_LABEL : 'Ask author to fix CI';
    }
    // Actions that end with a commit on the base branch — the lead
    // "Approve and let hive merge" (the hive's sweep merges on its next
    // tick once CI is green) and the secondary "Merge PR…":
    // merger or owner only, like POST .../queue-automerge.
    const STAGE_TRACKER_MERGE_ACTIONS = ['decide:queue-merge', 'decide:merge-now'];
    // Generic items every row has; a server-named decision option with one
    // of these ids is not repeated at the top of the menu. `decide:adopt`
    // is not generic: a row offers it either from the nudge (`adoption`)
    // or as a server decision option (a contributor PR's DCO / fixer
    // exhaustion, where it replaced "re-author"), never both.
    const STAGE_TRACKER_GENERIC_ACTIONS = ['hold', 'release', 'sha-waive', 'sha-restore', 'retry', 'needs-human', 'accept-triage', 'open', 'copy', 'decide:delegate', 'decide:delegate-all', 'decide:close-issue'];
    const _stageTrackerCloseIssueBusy = new Set();
    // Accept triage shows on an issue the chevron calls "Triage needed":
    // stage 015, or the needs-triage pill on a pre-claim stage (010 / 017 /
    // 045). A needs-triage left on a claimed or covered issue is reported
    // as stale_labels, not a modifier, so no action is offered for it
    // (hivecommons/hive#14586). 018-open-for-discussion outranks triage in
    // the stage engine's own rule, so a needs-triage label lingering there
    // is not an ask. Never on a PR.
    const STAGE_TRACKER_TRIAGE_STAGE = 15;
    const STAGE_TRACKER_OPEN_FOR_DISCUSSION_STAGE = 18;
    const STAGE_TRACKER_ACTIONABLE_STAGE = 10;
    // The PR stage a person merges personally; its row offers the diff for
    // review on GitHub (hivecommons/hive#24141).
    const STAGE_TRACKER_HUMAN_MERGE_STAGE = 90;
    const STAGE_TRACKER_TRIAGE_LABEL = 'triage/accepted';
    const STAGE_TRACKER_NEW_MOVER_MAINTAINER = 'maintainer';
    const STAGE_TRACKER_NEW_MOVER_HIVE = 'hive';
    const STAGE_TRACKER_MINUTE_MS = 60000;
    const STAGE_TRACKER_WHY_WRITE = 'Sign in with write access to this repo';
    const STAGE_TRACKER_WHY_ROLE = 'Needs the merger or owner role';
    const STAGE_TRACKER_DELEGATE_POLL_MS = 1500;
    const STAGE_TRACKER_DELEGATE_POLL_MAX = 40;
    // An issue row with this many open nested PRs offers "Let hive decide —
    // all N PRs" (one decision per PR, server-side fan-out) and no longer a
    // single Decide that would silently pick one (hivecommons/hive#15009).
    const STAGE_TRACKER_DELEGATE_ALL_MIN = 2;
    var _stageTrackerSel = new Set();
    var _stageTrackerSelAnchor = '';
    var _stageTrackerMenu = null;

    function stageTrackerRefOf(item) { return (item.repo || '') + '#' + (Number(item.number) || 0); }
    // Pure: the gutter controls of a row. Selection state is never written
    // here (the reconcile keys rows on their HTML); stageTrackerApplySelection
    // sets aria-checked / .ham-selected on the live node.
    // The star state is baked in so the reconcile rebuilds only that row.
    function stageTrackerRowToolsHtml(item) {
      const ref = stageTrackerRefOf(item);
      const starKey = ref.toLowerCase();
      const on = typeof _hamStars !== 'undefined' && _hamStars.has(starKey);
      const failed = typeof _hamStarsFailed !== 'undefined' && _hamStarsFailed.get(starKey);
      const starName = failed ? `Star not saved on ${ref}: ${failed.replace(/\.$/, '')}. Press to try again.` : `${on ? 'Unstar' : 'Star'} ${ref}`;
      const star = typeof window !== 'undefined' && window._hiveUser ? `<button type="button" class="ham-star" data-ux-tier="intermediate" data-ham-star-key="${esc(starKey)}"${failed ? ' data-ham-star-failed="1"' : ''} aria-pressed="${on ? 'true' : 'false'}" aria-label="${esc(starName)}" title="${failed ? esc(starName) : on ? 'Unstar' : 'Star: pin to the top and show under ★ Starred'}" data-action="hamStarToggle" data-arg-types="e,t" data-stop="1" data-prevent="1">${failed ? '⚠' : on ? '★' : '☆'}</button>` : '';
      return `<span class="ham-row-tools">${star}<button type="button" class="ham-sel" role="checkbox" aria-checked="false" aria-label="Select ${esc(ref)} (Shift+click for a range)" data-action="hamSelectClick" data-arg-types="e,t" data-stop="1" data-prevent="1"></button><button type="button" class="ham-kebab" aria-label="Actions for ${esc(ref)}" aria-haspopup="menu" data-action="hamRowMenu" data-arg-types="e,t" data-stop="1" data-prevent="1">⋯</button></span>`;
    }
    // Pure: the next selection after a click on `key`. Shift extends from
    // the anchor over the rows' current order (Cmd/Ctrl+Shift keeps what was
    // selected outside the range); a plain or Cmd/Ctrl click toggles the row
    // and moves the anchor.
    function stageTrackerSelectionNext(sel, anchor, keys, key, mods) {
      mods = mods || {};
      const next = new Set(mods.shift && mods.meta ? sel : []);
      if (mods.shift && anchor && keys.indexOf(anchor) >= 0 && keys.indexOf(key) >= 0) {
        const a = keys.indexOf(anchor), b = keys.indexOf(key);
        for (let i = Math.min(a, b); i <= Math.max(a, b); i++) next.add(keys[i]);
        return { sel: next, anchor };
      }
      sel.forEach(k => next.add(k));
      if (next.has(key)) next.delete(key); else next.add(key);
      return { sel: next, anchor: key };
    }
    // Pure: a row key that stands for an item — not the column header, not
    // a group:owner/repo header — and so can be selected.
    function stageTrackerSelectableKey(key) {
      return !!key && key !== STAGE_TRACKER_HEADER_KEY && key.indexOf(STAGE_TRACKER_GROUP_KEY_PREFIX) !== 0;
    }
    // Pure: keep only the keys still rendered as selectable rows.
    function stageTrackerSelectionPrune(sel, keys) {
      const present = new Set(keys.filter(stageTrackerSelectableKey));
      const next = new Set();
      sel.forEach(k => { if (present.has(k)) next.add(k); });
      return next;
    }
    // The nested PR sub-rows of a row node, in document order.
    function stageTrackerSubNodes(n) {
      return n && typeof n.querySelectorAll === 'function' ? Array.from(n.querySelectorAll('[data-ham-sub-key]')) : [];
    }
    function stageTrackerSubKeyOf(n) {
      return n ? (n.dataset && n.dataset.hamSubKey) || (typeof n.getAttribute === 'function' ? n.getAttribute('data-ham-sub-key') : '') || '' : '';
    }
    function stageTrackerApplySelection(el, sel) {
      let any = false;
      const paint = (n, key) => {
        const on = sel.has(key);
        if (on) any = true;
        if (on) n.classList.add('ham-selected'); else n.classList.remove('ham-selected');
        const cb = typeof n.querySelector === 'function' ? n.querySelector('.ham-sel') : null;
        if (cb) cb.setAttribute('aria-checked', on ? 'true' : 'false');
      };
      for (const n of Array.from(el.children || [])) {
        const key = n.dataset && n.dataset.hamKey;
        if (!stageTrackerSelectableKey(key)) continue;
        paint(n, key);
        for (const sub of stageTrackerSubNodes(n)) paint(sub, stageTrackerSubKeyOf(sub));
      }
      if (any) el.classList.add('ham-has-sel'); else el.classList.remove('ham-has-sel');
      return any;
    }
    // Row keys in document order, each row followed by its nested PR
    // sub-row keys, so a Shift+click range runs over sub-rows too.
    function stageTrackerRowKeys(el) {
      const out = [];
      for (const n of Array.from(el.children || [])) {
        const key = n.dataset && n.dataset.hamKey;
        if (!stageTrackerSelectableKey(key)) continue;
        out.push(key);
        for (const sub of stageTrackerSubNodes(n)) { const k = stageTrackerSubKeyOf(sub); if (k && out.indexOf(k) < 0) out.push(k); }
      }
      return out;
    }
    // After a render: drop keys whose rows left, paint the rest, refresh the bar.
    function stageTrackerSelectionSync(el, keys) {
      _stageTrackerSel = stageTrackerSelectionPrune(_stageTrackerSel, keys);
      if (_stageTrackerSelAnchor && keys.indexOf(_stageTrackerSelAnchor) < 0) _stageTrackerSelAnchor = '';
      stageTrackerApplySelection(el, _stageTrackerSel);
      stageTrackerRenderSelBar();
      stageTrackerWireRowActions(el);
    }
    function stageTrackerItemByKey(d, key) {
      if (!d || !Array.isArray(d.items)) return null;
      for (const it of d.items) if (stageTrackerItemKey(it) === key) return it;
      for (const it of d.items) {
        for (const li of (Array.isArray(it.linked_issues) ? it.linked_issues : [])) {
          const issue = { repo: it.repo, number: li.number, kind: 'issue', title: li.title || '', url: li.url || '', state: li.state || '', private: !!li.private };
          if (stageTrackerItemKey(issue) === key) return issue;
        }
        for (const lp of (Array.isArray(it.linked_prs) ? it.linked_prs : [])) {
          const pr = stageTrackerLinkedPRItem(it, lp);
          if (stageTrackerItemKey(pr) === key) return pr;
        }
      }
      return null;
    }
    // Linked issues in a PR-only view still have their own exact target.
    function stageTrackerLinkedIssueToolsHtml(item) {
      return (Array.isArray(item.linked_issues) ? item.linked_issues : []).filter(li => li && Number(li.number) > 0 && li.state === 'open').map(li => {
        const issue = { repo: item.repo, number: li.number, kind: 'issue', private: !!li.private };
        const ref = stageTrackerRefOf(issue);
        return `<span class="ham-badge" data-ham-sub-key="${esc(stageTrackerItemKey(issue))}">Issue #${Number(li.number)} <button type="button" class="ham-kebab" aria-label="Actions for ${esc(ref)}" aria-haspopup="menu" data-action="hamRowMenu" data-arg-types="e,t" data-stop="1" data-prevent="1">⋯</button></span>`;
      }).join('');
    }
    function stageTrackerItemsForKeys(keys) {
      const data = typeof stageTrackerTerminalView === 'function' ? stageTrackerTerminalView(_stageTracker, Date.now()) : _stageTracker;
      return keys.map(k => stageTrackerItemByKey(data, k)).filter(Boolean);
    }
    // Pure: whether the viewer's identity is still loading — the auth
    // fetch (showGHAuthState) has not answered yet and nothing else has
    // named a user or role. Unknown is not "read": on a hard reload the
    // tracker's first paint lands before auth resolves, and gating the
    // pills on 'read' here made them flash disabled for a poll interval
    // (hivecommons/hive#16754).
    function stageTrackerAuthPending() {
      if (typeof window === 'undefined') return false;
      return !window._hiveAuthKnown && window._hiveRole === undefined && !window._hiveUser;
    }
    // What the signed-in viewer may do on this repo. Hold permission is
    // looked up lazily (the server answers 403 either way); needs-human is
    // merger/owner only. While the viewer's identity is still loading the
    // ctx is optimistic — like canHold === null, unknown renders enabled
    // and the server's 403 is the answer to a click that beat auth; the
    // repaint showGHAuthState schedules settles the pills within the tick.
    function stageTrackerActionCtx(repo) {
      const governor = (window._lastStatus && window._lastStatus.governor) || null;
      if (stageTrackerAuthPending()) return { user: true, canHold: null, canHuman: true, owner: true, authPending: true, login: '', governor };
      const role = window._hiveRole || 'read';
      const owner = dashboardRoleAtLeast(role, 'owner');
      const user = !!window._hiveUser || owner;
      // The viewer's PR watches load once, after the first paint that knows
      // who is looking (#25219); the load re-renders when it answers.
      if (typeof stageTrackerLoadWatches === 'function') stageTrackerLoadWatches(false);
      if (typeof ensureRepoHoldPermission === 'function') ensureRepoHoldPermission(repo);
      const canHold = owner || (typeof repoHoldPermissionKnown === 'function' && repoHoldPermissionKnown(repo)) ? true : (user ? null : false);
      return { user, canHold, canHuman: user && dashboardRoleAtLeast(role, 'merger'), owner, login: String(window._hiveUser || ''), governor };
    }
    // Pure: the item a row's "Decide…" acts on. A PR parked at 085 (the
    // "Needs human decision" pill on the Merge queue column) decides itself;
    // an issue row decides a nested PR parked at 085 when it has one (its
    // own stage is only mirrored from that PR), else itself when parked at
    // 045. null when nothing on the row is waiting on a person.
    // Pure: whether a PR waits on a person — parked at 045/085, the
    // needs-decision pill, superseded, or "Ready for human merge" (a
    // human-merge reason such as an untrusted author).
    function stageTrackerPRParked(it) {
      return !!it && (!!it.superseded || (Array.isArray(it.modifiers) ? it.modifiers : []).indexOf('needs-decision') >= 0 || STAGE_TRACKER_DECISION_STAGES.indexOf(Number(it.stage) || 0) >= 0 || !!it.manual_merge || !!it.human_merge_reason);
    }
    // Pure: the parked nested PRs of an issue row, as row items. An adopted
    // original whose hive copy is listed under the issue is not parked —
    // its "changes requested" belongs to the pair the copy now carries.
    function stageTrackerParkedNestedPRs(item) {
      if (!item || item.kind === 'pr') return [];
      return (Array.isArray(item.linked_prs) ? item.linked_prs : []).filter(lp => lp && stageTrackerPRParked(lp) && (!!lp.superseded || stageTrackerLinkedPROpen(lp, item))).map(lp => stageTrackerLinkedPRItem(item, lp));
    }
    // Pure: whether the server's decision_needed lists an enabled merge option.
    function stageTrackerOffersMerge(it) {
      const d = it && it.decision_needed;
      return !!d && Array.isArray(d.options) && d.options.some(o => !!o && !!o.enabled && (o.action === 'decide:merge-now' || o.action === 'decide:queue-merge'));
    }
    function stageTrackerDecisionTarget(item) {
      if (!item) return null;
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      // A PR whose server decision_needed offers an enabled merge option is
      // a decision target even when the client's park signals miss it, so the
      // enabled Merge now click never answers "nothing to act on"
      // (hivecommons/hive#24924).
      if (item.kind === 'pr') return stageTrackerPRParked(item) || stageTrackerOffersMerge(item) ? item : null;
      // Exactly one parked nested PR: the issue row decides it. Two or more
      // is ambiguous — each sub-row has its own menu, and the issue row
      // offers "Let hive decide — all N PRs" (hivecommons/hive#15009).
      const parkedPRs = stageTrackerParkedNestedPRs(item);
      if (parkedPRs.length === 1) return parkedPRs[0];
      if (parkedPRs.length > 1) return null;
      if (item.mirrored) return null;
      return (mods.indexOf('needs-decision') >= 0 || (Number(item.stage) || 0) === 45) ? item : null;
    }
    // Pure: what bulk "Let hive decide" acts on for one row — its decision
    // target when it has one (so "Decide PR #N" on an issue row stays on
    // that PR), else every open PR of a multi-PR parent (the delegate-all
    // fan-out); [] when there is nothing to decide.
    function stageTrackerDelegateTargets(item) {
      const target = stageTrackerDecisionTarget(item);
      if (target) return [target];
      const nested = stageTrackerNestedOpenPRs(item);
      return nested.length >= STAGE_TRACKER_DELEGATE_ALL_MIN ? nested : [];
    }
    // Pure: who carries a direction on these PRs — the hive's own author
    // agent, or (a clanker-authored PR, hivecommons/hive#15159) the owning
    // contributor's clanker, which is nudged with the text.
    function stageTrackerDirectionCarrier(items) {
      const list = (items || []).filter(it => it && it.kind === 'pr');
      if (!list.length || !list.every(it => it.author_kind === 'clanker')) return 'the author agent';
      const authors = Array.from(new Set(list.map(it => String(it.author || '').replace(/^@/, '')).filter(Boolean)));
      if (authors.length === 1) return "@" + authors[0] + "'s clanker";
      return "the contributor's clanker";
    }
    // Pure: the decision choices for one decision target. On an issue
    // parked at 045 the verbs are /hive approve and /hive decision. On a PR
    // parked at 085, Approve posts the /lgtm + /approve commands as the
    // operator (the merge queue decides from there — nothing merges here),
    // Close as superseded names the PR that won, and Give direction is the
    // /hive decision fix lane.
    function stageTrackerDecideOptions(item, ctx) {
      const enabled = ctx.canHold !== false && !!ctx.user;
      const why = enabled ? '' : STAGE_TRACKER_WHY_WRITE;
      const out = [];
      // First: the hive decides as the owner's delegate (policy + rails on
      // the server; recorded as a human decision with an audit marker).
      // The server may rule delegation out for this row (a capability gap
      // no decision closes — hivecommons/docs#612); its reason wins.
      const served = stageTrackerServerDelegate(item);
      const delegateOff = (!!served && served.enabled === false) || !!(item.simple && item.simple.no_delegate);
      out.push({ id: 'decide:delegate', label: (typeof stageTrackerCIVerbLabel === 'function' ? stageTrackerCIVerbLabel('decide:delegate', item) : '') || 'Let hive decide', hint: item.sentinel_alert && !item.sentinel_notice ? 'records its view only; you press Confirm safe' : 'delegate', enabled: enabled && !delegateOff, why: delegateOff ? ((served && served.reason_if_disabled) || 'The hive cannot decide this one') : why });
      if (item.kind === 'pr') {
        out.push({ id: 'decide:approve', label: 'Approve (/lgtm + /approve)', enabled, why });
        out.push({ id: 'decide:close-superseded', label: 'Close as superseded by…', enabled, why, danger: true });
        out.push({ id: 'decide:close-wontfix', label: "Won't fix…", enabled, why, danger: true });
        out.push({ id: 'decide:direction', label: 'Give direction…', enabled, why });
        // A red or inconclusive head drops the approval and the merges, and
        // says so on the remaining delegate verb.
        const gated = typeof stageTrackerCIGateOptions === 'function' ? stageTrackerCIGateOptions(out, item) : out;
        // A head whose CI or review is still running is not decided on yet.
        return typeof stageTrackerMidFlightApply === 'function' ? stageTrackerMidFlightApply(gated, item) : gated;
      }
      out.push({ id: 'decide:approve', label: 'Approve direction', enabled, why });
      out.push({ id: 'decide:direction', label: 'Send back to the hive…', enabled, why });
      out.push({ id: 'decide:close-superseded', label: 'Close as superseded by…', enabled, why, danger: true });
      out.push({ id: 'decide:close-wontfix', label: "Close as won't-fix…", enabled, why, danger: true });
      return out;
    }
    // Pure: the server's decide:delegate option on the row, or null.
    function stageTrackerServerDelegate(item) {
      const opts = item && item.decision_needed && Array.isArray(item.decision_needed.options) ? item.decision_needed.options : [];
      return opts.find(o => o && o.action === 'decide:delegate') || null;
    }
    // Pure: the operator note for labels the row's stage has outrun
    // (stale_labels: a needs-triage still on a claimed issue, which the
    // reconciler removes on its next pass — hivecommons/hive#14586). '' when none.
    function stageTrackerStaleLabelsText(item) {
      const all = item && Array.isArray(item.stale_labels) ? item.stale_labels.filter(Boolean) : [];
      // Prow, not the hive, owns needs-rebase. A merge train lists it too,
      // while it repairs a real conflict, and keeps the general wording.
      const rebase = all.indexOf('needs-rebase') >= 0 && !(item && item.merge_train);
      const note = rebase ? 'Out-of-date label: needs-rebase (GitHub reports no conflict on the current head; Prow removes the label)' : '';
      const stale = rebase ? all.filter(l => l !== 'needs-rebase') : all;
      if (!stale.length) return note;
      return (note ? note + '. ' : '') + 'Stale label' + (stale.length > 1 ? 's' : '') + ': ' + stale.join(', ') + ' (stage has moved on; the hive removes it on its next pass)';
    }
    // Pure: the operator note for a stage the write-back gate kept off
    // GitHub (labels_suppressed: the gate's reason). The row's stage is the
    // hive's record; the item carries no such label. '' when none.
    function stageTrackerLabelsSuppressedText(item) {
      const why = item && typeof item.labels_suppressed === 'string' ? item.labels_suppressed.trim() : '';
      if (!why) return '';
      return 'Stage label not on GitHub: the write-back gate refused it (' + why + '). The hive tracks this stage itself.';
    }
    // Pure: whether a row is an issue waiting on a maintainer's triage.
    function stageTrackerTriageNeeded(item) {
      if (!item || item.kind === 'pr') return false;
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      const stage = Number(item.stage) || 0;
      if (stage === STAGE_TRACKER_TRIAGE_STAGE) return true;
      // An 018 discussion is past triage; the label lingers because the
      // sweep clears it only once a claim settles triage.
      if (stage !== STAGE_TRACKER_OPEN_FOR_DISCUSSION_STAGE && mods.indexOf('needs-triage') >= 0) return true;
      // A label-less 000-new issue the reporter-trust gate holds for a
      // maintainer (next_mover: maintainer) before the first stage pass
      // has even placed it at 015 (hivecommons/hive#15215).
      const fresh = stageTrackerTriageNewState(item);
      return !!fresh && fresh.next_mover === STAGE_TRACKER_NEW_MOVER_MAINTAINER;
    }
    // Pure: the 000-new narration of a row, or null (stageTrackerNewState
    // without the dependency, for the row-actions helpers).
    function stageTrackerTriageNewState(item) {
      return item && (Number(item.stage) || 0) === 0 && item.new && typeof item.new === 'object' ? item.new : null;
    }
    // Pure: the triage label Accept triage applies — the one the row's
    // 000-new narration names in backticks, else the default.
    function stageTrackerTriageLabel(item) {
      const fresh = stageTrackerTriageNewState(item);
      const m = fresh && typeof fresh.next_mover_text === 'string' ? fresh.next_mover_text.match(/`([^`]+)`/) : null;
      return m ? m[1] : STAGE_TRACKER_TRIAGE_LABEL;
    }
    // Pure: milliseconds until the hive's next pass for a row — the 000-new
    // narration's next_pass_at, else the governor's published next kick —
    // or null when neither is known.
    function stageTrackerNextPassLeftMs(item, nowMs, governor) {
      const fresh = stageTrackerTriageNewState(item);
      let at = Date.parse((fresh && fresh.next_pass_at) || '');
      if (!at && governor) at = Date.parse(governor.nextKickAt || '');
      return at ? at - nowMs : null;
    }
    // Pure: "≈13 min" / "due now" from a next-pass delta, '' when unknown.
    function stageTrackerNextPassWord(leftMs) {
      if (leftMs == null || !Number.isFinite(leftMs)) return '';
      if (leftMs <= 0) return 'due now';
      const min = Math.max(1, Math.round(leftMs / STAGE_TRACKER_MINUTE_MS));
      return '≈' + min + ' min';
    }
    // Pure: the Accept triage hint — what the click writes, as whom, and
    // when the hive takes it: "adds `triage/accepted` as @you; the hive
    // takes it on its next pass (≈13 min)".
    function stageTrackerTriageHint(item, ctx, nowMs, governor) {
      ctx = ctx || {};
      const who = ctx.login ? '@' + ctx.login : 'you';
      const when = stageTrackerNextPassWord(stageTrackerNextPassLeftMs(item, nowMs || Date.now(), governor));
      // Guarded: fixtures lift this function by name without the helper.
      const pr = typeof stageTrackerTriagePRNumber === 'function' ? stageTrackerTriagePRNumber(item) : 0;
      // Accepting the issue is also what lifts the open PR's merge-side
      // reporter-trust hold (hivecommons/hive#19843).
      const lifts = pr ? '; PR #' + pr + ' can then be reviewed and merged' : '';
      return 'adds `' + stageTrackerTriageLabel(item) + '` as ' + who + '; the hive takes it on its next pass' + (when ? ' (' + when + ')' : '') + lifts;
    }
    // Pure: the open contributor PR number on an issue waiting on triage
    // (the payload's triage_pr), or 0.
    function stageTrackerTriagePRNumber(item) {
      if (!item || item.kind === 'pr' || !item.triage_pr || typeof item.triage_pr !== 'object') return 0;
      return Number(item.triage_pr.number) || 0;
    }
    // Pure: the "Open contributor PR #N" menu entry under Accept triage, or
    // null when the issue has no open contributor PR. It opens the PR on
    // GitHub; the review itself happens there.
    function stageTrackerTriagePRAction(item) {
      const n = stageTrackerTriagePRNumber(item);
      if (!n) return null;
      const url = String(item.triage_pr.url || '');
      const by = item.triage_pr.author ? ' by @' + item.triage_pr.author : '';
      return { id: 'open:triage-pr', label: 'Open contributor PR #' + n, hint: 'review the PR' + by + ' on GitHub', enabled: !!url, why: url ? '' : 'No GitHub link', url, lead: true };
    }
    // Pure: the item as it reads once triage is accepted — 010 Actionable,
    // the needs-triage pill and the 👤 next-move gone — for the optimistic
    // re-render before the tracker's next payload confirms it.
    function stageTrackerTriageAccepted(item) {
      const next = Object.assign({}, item);
      // Accepted: the contributor PR is ordinary covering work now.
      delete next.triage_pr;
      next.modifiers = (Array.isArray(item.modifiers) ? item.modifiers : []).filter(m => m !== 'needs-triage');
      if ((Number(item.stage) || 0) === STAGE_TRACKER_TRIAGE_STAGE) {
        next.stage = STAGE_TRACKER_ACTIONABLE_STAGE;
        next.stage_slug = 'actionable';
        next.stage_label = 'stage/010-actionable';
        next.caption = ''; next.actor = ''; next.reason = '';
        return next;
      }
      // A 000-new row has no stage label to move yet: the triage gate reads
      // done and the hive's stage-label pass is the next mover, exactly
      // what the server narrates once the label is on.
      const fresh = stageTrackerTriageNewState(item);
      if (fresh && fresh.next_mover === STAGE_TRACKER_NEW_MOVER_MAINTAINER) {
        const text = 'the stage-label pass (→ 010 actionable), then the scanner';
        const gates = (Array.isArray(fresh.gates) ? fresh.gates : []).map(g => g && g.name === 'triage' ? Object.assign({}, g, { state: 'done', text: 'triage accepted (' + stageTrackerTriageLabel(item) + ')' }) : (g && g.name === 'actionable' ? Object.assign({}, g, { state: 'next' }) : g));
        next.new = Object.assign({}, fresh, { next_mover: STAGE_TRACKER_NEW_MOVER_HIVE, next_mover_text: text, gates, text: 'New · waiting for ' + text });
        next.caption = next.new.text; next.actor = STAGE_TRACKER_NEW_MOVER_HIVE;
      }
      return next;
    }
    // Pure: whether this viewer may run a decision option: write access,
    // and the merger/owner role for anything that merges.
    function stageTrackerActionAllowed(id, ctx) {
      ctx = ctx || {};
      if (STAGE_TRACKER_MERGE_ACTIONS.indexOf(id) >= 0) return ctx.canHuman ? { enabled: true, why: '' } : { enabled: false, why: STAGE_TRACKER_WHY_ROLE };
      const can = ctx.canHold !== false && !!ctx.user;
      return { enabled: can, why: can ? '' : STAGE_TRACKER_WHY_WRITE };
    }
    // Pure: the row's lead actions — the server's decision_needed.options
    // (the item's own, else its one asking nested PR's) that neither the
    // generic items every row has nor the Decide… submenu (`taken`) already
    // offer, in the server's order, each carrying its consequence as the
    // hint. Enabled only when the server and this viewer's permissions
    // agree; otherwise disabled with the reason.
    function stageTrackerLeadActions(item, ctx, taken) {
      const dec = typeof stageTrackerDecisionOf === 'function' ? stageTrackerDecisionOf(item) : null;
      const d = dec && dec.item && dec.item.decision_needed;
      const server = d && Array.isArray(d.options) ? d.options : [];
      // The item whose payloads say what this row offers: the decision's
      // own item (an ask may belong to a nested PR drawn on its issue
      // row), else the row itself.
      const src = (dec && dec.item) || item;
      // One adopt entry per row, on the server-option path too. The ask
      // lane lists the policy decide:adopt and, when the takeover payload
      // also offers adoption, the takeover's decide:adopt-now among the
      // decision options, while the row menu renders the takeover
      // affordance itself below (stageTrackerTakeoverActions). So the
      // policy decide:adopt is skipped when the takeover offer is live
      // (the takeover entry is the one that renders), and a server
      // decide:adopt-now is skipped on any row that carries a takeover
      // payload (the hand-built entry below, with its consequence note,
      // is the one that renders). Before, a row carrying both payload
      // spellings drew two or three "Adopt now" entries posting different
      // payloads.
      const adoptTakenOver = typeof stageTrackerTakeoverAdoptNowOffered === 'function' && stageTrackerTakeoverAdoptNowOffered(src);
      const rowHasTakeover = typeof stageTrackerTakeoverOf === 'function' && !!stageTrackerTakeoverOf(item);
      const out = [];
      for (const o of server) {
        // A server-marked lead (`lead`) heads the menu even when the
        // Decide… submenu lists the same verb generically: the row's
        // answer is this one, with its consequence.
        // The generic Close issue… every issue row has is not repeated, but a
        // server-marked lead Close (a churn-withheld or verified-complete
        // issue, hivecommons/hive#25797) is the row's answer and leads inline.
        const genericOnly = STAGE_TRACKER_GENERIC_ACTIONS.indexOf(o.action) >= 0 && !(o.lead && o.action === 'decide:close-issue');
        if (!o || !o.action || genericOnly || o.action.indexOf('decide:') !== 0 || (taken && taken[o.action] && !o.lead)) continue;
        if (o.action === 'decide:adopt' && adoptTakenOver) continue;
        if (o.action === 'decide:adopt-now' && rowHasTakeover) continue;
        const allowed = stageTrackerActionAllowed(o.action, ctx);
        const enabled = !!o.enabled && allowed.enabled;
        const why = enabled ? '' : (o.enabled ? allowed.why : (o.reason_if_disabled || 'Not available on this row'));
        // A destructive option never leads the row on its own: only when
        // the server marks it (`lead`, the reviewer named the PR that
        // supersedes this one) does a close become the inline button. It
        // still sits in the ⋯ menu either way.
        const danger = /^decide:close-/.test(o.action);
        out.push({ id: o.action, label: o.label || STAGE_TRACKER_ACTION_LABELS[o.action] || o.action, hint: o.consequence || '', enabled, why, danger, lead: !danger || !!o.lead, target: dec.item });
      }
      return out;
    }
    // Pure: the actions that apply to one row in its current state.
    // The Close-now hint and confirm text of an advisory row. A checklist
    // the hive is working (advisory.total > 0) says so: the sweep ticks the
    // items and closes it itself, so closing now is optional.
    function stageTrackerAdvisoryCloseHint(advisory) {
      if (!advisory) return '';
      if (advisory.empty) return 'nothing found · closes as completed';
      if (advisory.total > 0 && advisory.resolved < advisory.total) return 'optional · hive is working ' + advisory.resolved + '/' + advisory.total + ' items; close anyway';
      if (advisory.total > 0) return 'all items resolved · closes as completed';
      return 'advisory acknowledged · closes as completed';
    }
    function stageTrackerAdvisoryCloseMessage(items, refs, who) {
      const adv = items && items.length === 1 ? stageTrackerAdvisoryOf(items[0]) : null;
      if (adv && adv.total > 0 && adv.resolved < adv.total) {
        return 'Close ' + refs + ' now, as ' + who + '? The hive is working its items (' + adv.resolved + '/' + adv.total + ' resolved) and closes it itself when all are; closing now is optional. The issue closes as completed with a note that you read it.';
      }
      return 'Close ' + refs + ' as read, as ' + who + '? It is an advisory for maintainers — nothing waits on it; the issue closes as completed with a note that you read it.';
    }
    // Pure: the confirm of "Let <filer> work on this" (hivecommons/hive#24141):
    // which issue loses its marker, who may then claim it, and that a note
    // naming the operator is posted there.
    function stageTrackerFiledForHelpReleaseConfirm(items, who) {
      const list = (items || []).filter(Boolean);
      if (list.length > 1) {
        // Bulk (hivecommons/hive#25437): one line per issue and its filer;
        // a PR row names the issue it is held for.
        const names = list.map(it => {
          const filer = String(it.filed_for_help || 'its filer');
          return it.kind === 'pr' ? (it.repo || '') + '#' + (Number(it.filed_for_help_issue) || 0) + ' (' + filer + ', holding ' + stageTrackerRefOf(it) + ')' : stageTrackerRefOf(it) + ' (' + filer + ')';
        }).join(', ');
        return { title: 'Let filers work on these (' + list.length + ')', message: 'Remove the filed-for-help marker from ' + names + ' as ' + who + '? Each filer filed its issue without --claim, which kept it off that issue. A note naming you is posted on each issue. Each filer may claim its issue on its next pass, and the merge gate stops holding each listed PR on its next pass.', confirmLabel: 'Let filers work on these' };
      }
      const it = (items || [])[0] || {};
      const filer = String(it.filed_for_help || 'its filer');
      const pr = it.kind === 'pr';
      const issue = pr ? '#' + (Number(it.filed_for_help_issue) || 0) : stageTrackerRefOf(it);
      const after = pr ? ' The merge gate then stops holding ' + stageTrackerRefOf(it) + ' for it on its next pass.' : ' ' + filer + ' may claim it on its next pass.';
      return { title: 'Let ' + filer + ' work on this', message: 'Remove the filed-for-help marker from ' + issue + ' as ' + who + '? ' + filer + ' filed it without --claim, which kept ' + filer + ' off it. A note naming you is posted on the issue.' + after, confirmLabel: 'Let ' + filer + ' work on it' };
    }
    // Pure: the confirm of "Give it back to agents"
    // (hivecommons/hive#26501): the churn hold lifts — `hive:
    // churn-triaged` is applied and a note naming the operator is posted —
    // so the hive offers the issue to agents again on its next pass. The
    // alternative, Close, is wrong whenever work is left.
    function stageTrackerGiveBackConfirm(items, who) {
      const list = (items || []).filter(Boolean);
      const refs = list.map(stageTrackerRefOf).join(', ');
      if (list.length > 1) {
        return { title: 'Give these back to agents (' + list.length + ')', message: 'Lift the churn hold from ' + refs + ' as ' + who + '? Several pull requests already merged or closed on each, so the hive withholds them until a maintainer says what is left. `hive: churn-triaged` is applied to each and a note naming you is posted; the hive offers each to agents again on its next pass.', confirmLabel: 'Give them back to agents' };
      }
      return { title: 'Give it back to agents', message: 'Lift the churn hold from ' + refs + ' as ' + who + '? Several pull requests already merged or closed on it, so the hive withholds it until a maintainer says what is left. `hive: churn-triaged` is applied and a note naming you is posted; the hive offers it to agents again on its next pass.', confirmLabel: 'Give it back to agents' };
    }
    /* ---- The viewer's own PR watches (hivecommons/hive#25219) ------------
       A watch is per operator, so it never rides the shared
       /api/stage-tracker body: the SPA loads GET /api/pr-follow once for
       this viewer, keeps the canonical "owner/repo#number" keys in a Set,
       and refreshes it whenever the SSE `stage-tracker` frame carries a new
       seq. null means "not loaded yet" and reads as not watched; the POST's
       answer flips the row at once. */
    let _stageTrackerWatches = null;
    let _stageTrackerWatchesLoading = false;
    let _stageTrackerWatchesTried = false;
    let _stageTrackerWatchesSeq = -1;
    // Pure: the canonical key a watch uses ("owner/repo#number", lower-case);
    // '' for anything that is not a PR with a repo and number.
    function stageTrackerWatchKey(item) {
      const repo = String(item && item.repo || '').trim().toLowerCase();
      const number = Number(item && item.number) || 0;
      return repo && number > 0 ? repo + '#' + number : '';
    }
    // Pure: does this viewer watch the item? Only the caller's own list is
    // ever loaded, so another operator's watch can never show here. An issue
    // shares its number with no PR: only a PR row can be watched.
    function stageTrackerWatched(item) {
      if (!item || item.kind !== 'pr') return false;
      const key = stageTrackerWatchKey(item);
      return !!key && !!_stageTrackerWatches && _stageTrackerWatches.has(key);
    }
    function stageTrackerSetWatched(item, watching) {
      const key = stageTrackerWatchKey(item);
      if (!key) return;
      if (!_stageTrackerWatches) _stageTrackerWatches = new Set();
      if (watching) _stageTrackerWatches.add(key); else _stageTrackerWatches.delete(key);
    }
    // Load (or refresh) this viewer's watches. A first attempt is made once
    // auth has answered; `force` is the SSE refresh and the click that just
    // changed one. A failed read is not retried on every render — the next
    // stage-tracker seq, or the operator's own click, tries again.
    async function stageTrackerLoadWatches(force) {
      if (_stageTrackerWatchesLoading) return;
      if (!force && _stageTrackerWatchesTried) return;
      if (stageTrackerAuthPending()) return;
      _stageTrackerWatchesLoading = true;
      _stageTrackerWatchesTried = true;
      try {
        const r = await fetch('/api/pr-follow');
        if (!r.ok) { if (!_stageTrackerWatches) _stageTrackerWatches = new Set(); return; }
        const data = await r.json().catch(() => null);
        const list = data && Array.isArray(data.watches) ? data.watches : null;
        if (!list) return;
        _stageTrackerWatches = new Set(list.map(w => String(w || '').trim().toLowerCase()).filter(Boolean));
        if (typeof renderStageTracker === 'function' && _stageTracker) renderStageTracker(_stageTracker);
      } catch (e) {
        // Keep the previous set: a dropped connection is not "no watches".
      } finally {
        _stageTrackerWatchesLoading = false;
      }
    }
    // Pure: the seq an SSE `stage-tracker` frame names (-1 when it names
    // none, so a malformed frame still triggers one refresh).
    function stageTrackerWatchFrameSeq(e) {
      try { const seq = Number((JSON.parse((e && e.data) || '{}') || {}).seq); return Number.isFinite(seq) ? seq : -1; } catch (err) { return -1; }
    }
    // The SSE hook: a newly published stage tracker means the hive may have
    // changed this viewer's list elsewhere (another tab, the MCP), so refetch
    // it. The same seq is a no-op.
    function stageTrackerRefreshWatches(e) {
      const seq = stageTrackerWatchFrameSeq(e);
      if (seq >= 0 && seq === _stageTrackerWatchesSeq) return;
      _stageTrackerWatchesSeq = seq;
      stageTrackerLoadWatches(true);
    }
    // Pure: the Watch / Unwatch entry (hivecommons/hive#25219). The route is
    // read-write and above, so a read-only viewer never sees it; while auth
    // is still loading it renders optimistically like every other gated
    // action and the repaint settles it. Only PRs carry a watch.
    function stageTrackerWatchAction(item, ctx) {
      if (!ctx || !ctx.user || !item || item.kind !== 'pr') return null;
      if (!ctx.authPending) {
        const role = typeof window !== 'undefined' ? String(window._hiveRole || '') : '';
        const atLeast = typeof dashboardRoleAtLeast === 'function'
          ? dashboardRoleAtLeast(role, 'read-write')
          : (role === 'read-write' || role === 'merger' || role === 'owner');
        if (!atLeast) return null;
      }
      const watching = stageTrackerWatched(item);
      return watching
        ? { id: 'unwatch', label: 'Unwatch', hint: 'stop the notices for this PR', enabled: true, why: '' }
        : { id: 'watch', label: 'Watch', hint: 'notify me when this PR changes', enabled: true, why: '' };
    }
    // Pure: the eye badge beside a row's chips on a PR this viewer watches.
    // Its hover says how to stop, since the action lives in ⋯.
    function stageTrackerWatchBadgeHtml(item) {
      if (!stageTrackerWatched(item)) return '';
      const ref = stageTrackerRefOf(item);
      const tip = 'You watch ' + ref + ': Hive sends you its enabled PR notices for it until it merges or closes. Unwatch it from the row\'s ⋯ menu.';
      const eye = typeof stageIconHtml === 'function' ? stageIconHtml('eye', 'ham-ico') : '';
      return `<span class="ham-badge ham-watch-eye" role="img" title="${esc(tip)}" aria-label="${esc('Watching ' + ref)}">${eye}<span>watching</span></span>`;
    }
    // Pure: where a PR's diff is reviewed on GitHub — the pull page's Files
    // tab when the row carries a pull URL, else the URL itself ('' when the
    // row has none). The 090 row's "Review on GitHub" target.
    function stageTrackerReviewUrl(item) {
      const url = String(item && item.url || '');
      if (!url) return '';
      return /\/pull\/\d+\/?$/.test(url) ? url.replace(/\/$/, '') + '/files' : url;
    }
    // Pure: "Release claim…" (hivecommons/hive#24823), through DELETE
    // /api/claims with force, the request `hivectl unclaim --force` sends. It
    // follows that endpoint's bar: a hive owner releases anybody's claim, a
    // person their own, and only a claim the hive's ledger holds. A row at
    // Claimed always lists it, greyed with the reason when it is not on offer;
    // elsewhere it is an owner's alone.
    function stageTrackerClaimReleaseAction(item, ctx) {
      const c = item && item.claimant;
      if (!ctx || !item || item.kind !== 'issue' || !c || String(item.state || '').toLowerCase() === 'closed') return null;
      const ledger = c.source === 'claim-ledger';
      const owner = !!ctx.owner && !ctx.authPending;
      const claimed = !!item.simple && item.simple.stage === 'Claimed';
      if (!claimed && !(owner && ledger)) return null;
      const who = c.login || c.agent || c.session || c.kind || 'its holder';
      const mine = !ctx.authPending && !!ctx.login && c.kind === 'person' && String(ctx.login).toLowerCase() === String(c.login || '').toLowerCase();
      const why = owner || mine ? (ledger ? '' : 'The hive did not record this claim: ' + (c.source === 'assignee' || c.source === 'claim-comment' ? 'take ' + who + ' off the issue on GitHub' : 'it ends when ' + who + ' stops working on the issue')) : ctx.user && !ctx.authPending ? 'Needs the owner role' : STAGE_TRACKER_WHY_WRITE;
      return { id: 'claim:release', label: STAGE_TRACKER_ACTION_LABELS['claim:release'] + '…', hint: 'held by ' + who, enabled: !why, why };
    }
    // The row's menu as it is drawn. With `simple.surface` on the row
    // (hivecommons/hive#27691) it is exactly the entries the server lists
    // there, each carried out by the action stageTrackerRowActions already
    // has for it; the other actions stay reachable through the API only. A
    // row with no surface (an older spoke) and a merged row keep the full list.
    function stageTrackerRowMenu(item, ctx) {
      const all = stageTrackerRowActions(item, ctx);
      const surface = item && item.simple && item.simple.surface;
      if (!surface || !Array.isArray(surface.menu) || typeof stageTrackerSurfaceMenu !== 'function') return all;
      if (typeof stageTrackerMergedPRKnown === 'function' && stageTrackerMergedPRKnown(item)) return all;
      return stageTrackerSurfaceMenu(item, all, surface.menu);
    }
    function stageTrackerRowActions(item, ctx) {
      ctx = ctx || {};
      if (typeof stageTrackerMergedPRKnown === 'function' && stageTrackerMergedPRKnown(item)) {
        return [
          { id: 'open', label: 'Open on GitHub', enabled: !!item.url, why: item.url ? '' : 'No GitHub link' },
          { id: 'copy', label: 'Copy link', enabled: !!item.url, why: item.url ? '' : 'No GitHub link' },
          ...(ctx.user && typeof stageTrackerNotesMenuItem === 'function' ? [stageTrackerNotesMenuItem(item)] : []),
        ];
      }
      const mods = Array.isArray(item.modifiers) ? item.modifiers : [];
      const has = m => mods.indexOf(m) >= 0;
      const write = ctx.canHold !== false;
      const out = [];
      const nested = stageTrackerNestedOpenPRs(item);
      if (nested.length >= STAGE_TRACKER_DELEGATE_ALL_MIN) {
        const can = write && !!ctx.user;
        // PRs whose CI or review is still running on the current head are
        // skipped by the fan-out (the server answers each one no-effect);
        // when every PR is mid-flight the action is disabled with the reason
        // (hivecommons/hive#18889).
        const flying = typeof stageTrackerMidFlightOf === 'function' ? nested.filter(stageTrackerMidFlightOf) : [];
        const allFlying = flying.length === nested.length;
        const flightWhy = allFlying ? 'Every PR is still waiting: ' + flying.map(p => '#' + p.number + ' ' + stageTrackerMidFlightOf(p).text).join('; ') : '';
        out.push({ id: 'decide:delegate-all', label: 'Let hive decide — all ' + nested.length + ' PRs', hint: flying.length && !allFlying ? 'per PR · skips ' + flying.length + ' still running' : 'per PR', enabled: can && !allFlying, why: !can ? STAGE_TRACKER_WHY_WRITE : flightWhy, prs: nested.map(p => p.number) });
      }
      // The row asks the human for something (decision_needed on the item
      // or its one asking nested PR): the server's answers lead the menu,
      // each with its consequence, so the pill's ask always has its action
      // right here (hivecommons/hive#15078: "Ready for human merge" with no
      // way to merge).
      const target = stageTrackerDecisionTarget(item);
      const submenu = target ? stageTrackerDecideOptions(target, ctx) : [];
      const taken = {};
      for (const o of submenu) taken[o.id] = true;
      const lead = stageTrackerLeadActions(item, ctx, taken);
      // Accept triage heads the menu of an issue waiting on a maintainer's
      // triage (015, the needs-triage pill, or a 000-new reporter-trust
      // hold): the ask the row makes has its answer first.
      const triage = stageTrackerTriageNeeded(item);
      if (triage) out.push({ id: 'accept-triage', label: 'Accept triage', hint: stageTrackerTriageHint(item, ctx, ctx.nowMs, ctx.governor), enabled: write, why: write ? '' : STAGE_TRACKER_WHY_WRITE, lead: true });
      // An untriaged issue with an open contributor PR (hivecommons/hive#19843):
      // the PR to review sits right under Accept triage.
      const triagePR = triage && typeof stageTrackerTriagePRAction === 'function' ? stageTrackerTriagePRAction(item) : null;
      if (triagePR) out.push(triagePR);
      // An advisory issue (hivecommons/hive#15381) asks for one thing:
      // read it, then close it. "Close now" leads; it is the existing
      // decision close path with the verdict `close-read`. A checklist the
      // hive is still working says so: closing it is optional
      // (hivecommons/hive#15754).
      const advisory = typeof stageTrackerAdvisoryOf === 'function' ? stageTrackerAdvisoryOf(item) : null;
      if (advisory) out.push(Object.assign({ id: 'decide:close-read', label: STAGE_TRACKER_ACTION_LABELS['decide:close-read'], hint: stageTrackerAdvisoryCloseHint(advisory), lead: true }, stageTrackerActionAllowed('decide:close-read', ctx)));
      // A PR the hive deferred whose deferral says a maintainer may close
      // it now (hivecommons/hive#17347): "Close now" leads, the decision
      // close path with the won't-fix verdict on the PR row itself.
      const deferral = typeof stageTrackerDeferralOf === 'function' ? stageTrackerDeferralOf(item) : null;
      if (deferral && deferral.close_ok) out.push(Object.assign({ id: 'decide:close-deferred', label: STAGE_TRACKER_ACTION_LABELS['decide:close-deferred'], hint: stageTrackerDeferralCloseHint(deferral), danger: true, lead: true }, stageTrackerActionAllowed('decide:close-deferred', ctx)));
      for (const a of lead) out.push(a);
      if (target) {
        const on = target === item ? '' : ' PR #' + (Number(target.number) || 0);
        out.push({ id: 'decide', label: 'Decide' + on + '…', enabled: write, why: write ? '' : STAGE_TRACKER_WHY_WRITE, submenu, target, sep: lead.length > 0 || triage });
      }
      // A nudged contributor PR the engine would adopt but for the owner's
      // say-so (maintainer_policy: ask) offers the adopt action
      // (hivecommons/hive#14524). The same offer also arrives as
      // takeover.adopt_now; when it does, the takeover entry below is the
      // one that renders, so the menu never shows two "Adopt now" rows.
      if (typeof stageTrackerBlockerActions === 'function') for (const a of stageTrackerBlockerActions(item, ctx)) out.push(a);
      const adoptsNow = typeof stageTrackerTakeoverAdoptNowOffered === 'function' && stageTrackerTakeoverAdoptNowOffered(item);
      if (!adoptsNow && typeof stageTrackerAdoptOffered === 'function' && stageTrackerAdoptOffered(item) && !out.some(a => a.id === 'decide:adopt')) out.push({ id: 'decide:adopt', label: STAGE_TRACKER_ACTION_LABELS['decide:adopt'] + '…', hint: 'adoption', enabled: write && !!ctx.user, why: write && ctx.user ? '' : STAGE_TRACKER_WHY_WRITE });
      // The unclaimed-queue release, Adopt's takeover-free alternative
      // (hivecommons/hive#25040): offered wherever Adopt is, under the same
      // gate, so the two are never both hidden or both shown.
      if (typeof stageTrackerReleaseOffered === 'function' && stageTrackerReleaseOffered(item) && !out.some(a => a.id === 'decide:release-queue')) out.push({ id: 'decide:release-queue', label: STAGE_TRACKER_ACTION_LABELS['decide:release-queue'] + '…', hint: 'unclaimed fix queue', enabled: write && !!ctx.user, why: write && ctx.user ? '' : STAGE_TRACKER_WHY_WRITE });
      // A PR waiting on a contributor's clanker offers Adopt now and Reroute
      // (hivecommons/hive#15038); each disabled with the server's reason.
      // One adopt entry per row, on this path too: when the row renders the
      // policy ask (decide:adopt above — the takeover's offer not live), the
      // takeover's disabled decide:adopt-now duplicate is skipped, so the
      // menu never shows two "Adopt now" entries; the live path already
      // keeps only the takeover's (the policy entry is suppressed above).
      if (typeof stageTrackerTakeoverActions === 'function') for (const a of stageTrackerTakeoverActions(item, ctx, ctx.nowMs)) {
        if (a.id === 'decide:adopt-now' && out.some(x => x.id === 'decide:adopt')) continue;
        out.push(a);
      }
      out.push(has('hold')
        ? { id: 'release', label: 'Release hold', enabled: write, why: write ? '' : STAGE_TRACKER_WHY_WRITE, sep: triage && !target }
        : { id: 'hold', label: 'Hold', enabled: write, why: write ? '' : STAGE_TRACKER_WHY_WRITE, sep: triage && !target });
      // Watch / Unwatch sits beside Hold: both are this operator's own
      // toggles on this item (#25219). It is hidden, never greyed, from a
      // reader, because the follow route is read-write and above.
      const watch = stageTrackerWatchAction(item, ctx);
      if (watch) out.push(watch);
      // A SHA-held issue (needs-sha) offers the override next to the hold
      // actions: Waive SHA requirement, then Restore once it is waived
      // (hivecommons/hive#18866). Same roles as releasing a hold.
      const shaHold = typeof stageTrackerSHAHoldOf === 'function' ? stageTrackerSHAHoldOf(item) : null;
      if (shaHold) out.push(shaHold.state === 'waived'
        ? { id: 'sha-restore', label: 'Restore SHA requirement', enabled: write, why: write ? '' : STAGE_TRACKER_WHY_WRITE }
        : { id: 'sha-waive', label: 'Waive SHA requirement', hint: 'hive works it without a SHA', enabled: write, why: write ? '' : STAGE_TRACKER_WHY_WRITE });
      out.push({ id: 'retry', label: 'Refresh from GitHub', hint: 'hive-wide read-only rescan, never starts work', enabled: true, why: '' });
      // A model-bound row whose state the model hands to an agent profile
      // (cncf/techdocs#395): the owner can send it now.
      const wfDispatch = typeof stageTrackerWorkflowDispatchAction === 'function' && typeof _stageTracker !== 'undefined' && _stageTracker ? stageTrackerWorkflowDispatchAction(item, _stageTracker.workflows, ctx) : null;
      if (wfDispatch) out.push(wfDispatch);
      const claimRelease = stageTrackerClaimReleaseAction(item, ctx);
      if (claimRelease) out.push(claimRelease);
      if (!has('needs-human')) out.push({ id: 'needs-human', label: 'Mark needs-human…', enabled: !!ctx.canHuman, why: ctx.canHuman ? '' : STAGE_TRACKER_WHY_ROLE });
      if (item.kind === 'issue' && String(item.state || '').toLowerCase() !== 'closed' && !out.some(a => a.id === 'decide:close-issue')) out.push(Object.assign({ id: 'decide:close-issue', label: 'Close issue…', danger: true, hint: 'only this issue · completed' }, stageTrackerActionAllowed('decide:close-issue', ctx)));
      // A row waiting on a filed-for-help marker links the hive-wide
      // alternative to releasing it by hand (hivecommons/hive#24141).
      if ((typeof stageTrackerServerOption === 'function' && stageTrackerServerOption(item, 'decide:release-filed-for-help')) || (item.needs_human_why && item.needs_human_why.source === 'filed-for-help')) out.push({ id: 'open:filed-for-help-setting', label: STAGE_TRACKER_ACTION_LABELS['open:filed-for-help-setting'], hint: 'Settings → Labels · every such issue', enabled: true, why: '' });
      // A PR a person merges personally offers its diff for review first
      // (hivecommons/hive#24141 P0-2): 090 had no such label, only the
      // generic "Open on GitHub". It opens GitHub, so it wears ↗.
      if (item.kind === 'pr' && typeof STAGE_TRACKER_HUMAN_MERGE_STAGE === 'number' && Number(item.stage) === STAGE_TRACKER_HUMAN_MERGE_STAGE) {
        const reviewUrl = stageTrackerReviewUrl(item);
        out.push({ id: 'open:review', label: STAGE_TRACKER_ACTION_LABELS['open:review'], hint: 'the diff on GitHub', enabled: !!reviewUrl, why: reviewUrl ? '' : 'No GitHub link', url: reviewUrl, sep: true });
      }
      out.push({ id: 'open', label: 'Open on GitHub', enabled: !!item.url, why: item.url ? '' : 'No GitHub link', sep: true });
      out.push({ id: 'copy', label: 'Copy link', enabled: !!item.url, why: item.url ? '' : 'No GitHub link' });
      if (ctx.user && typeof stageTrackerNotesMenuItem === 'function') out.push(stageTrackerNotesMenuItem(item));
      return out;
    }
    // Pure: the one action a row leads with, rendered inline on the row
    // header so the ask the caption makes has its answer in sight
    // (hivecommons/hive#15456: "waiting for a maintainer's triage" with
    // Accept triage hidden behind ⋯). The ⋯ menu's `lead` entry first
    // (Accept triage, the server's lead answer such as Merge now, Close
    // (read)); else the first Decide… option (Let hive decide, carrying the
    // decide target); else Adopt, Adopt now or Let hive decide — all N
    // PRs. null when the row asks nothing of the viewer here. Disabled
    // entries are returned as-is so the button can say why.
    function stageTrackerLeadAction(item, ctx) {
      if (!item) return null;
      const actions = stageTrackerRowActions(item, ctx);
      const lead = actions.find(a => a.lead);
      if (lead) return lead;
      const decide = actions.find(a => a.id === 'decide');
      const safe = decide && Array.isArray(decide.submenu) ? decide.submenu.filter(x => x && !x.danger) : [];
      // The server ruled delegation out (a capability gap): the first
      // enabled, non-destructive blocker option leads instead — the
      // person's actual move (open App settings, re-check permissions),
      // not a greyed "Let hive decide" (hivecommons/docs#612).
      const served = stageTrackerServerDelegate(item);
      if (served && served.enabled === false) {
        const b = stageTrackerBlockerActions(item, ctx).find(x => x.enabled && !x.danger);
        if (b) return Object.assign({}, b, { target: (decide && decide.target) || { kind: item.kind, number: item.number, repo: item.repo } });
      }
      if (safe.length) {
        const o = safe.find(x => x.enabled) || safe[0];
        const enabled = !!decide.enabled && !!o.enabled;
        return Object.assign({}, o, { target: decide.target, enabled, why: enabled ? '' : (decide.enabled ? o.why : decide.why) });
      }
      const fallback = stageTrackerFallbackLead(item, actions);
      if (fallback) return fallback;
      if (typeof stageTrackerDevWarn === 'function' && stageTrackerMaintainerMoved(item)) stageTrackerDevWarn('row ' + stageTrackerRefOf(item) + ' waits on the maintainer but offers no lead action');
      return null;
    }
    // Pure: the lead when nothing else leads: Adopt, Adopt now or Let hive
    // decide — all N PRs, from the row's ⋯ actions. Adopt now never leads on
    // a person's PR (author_kind 'human', or takeover.person on a linked
    // sub-row): taking over a person's work is an
    // explicit operator choice, so it stays in the ⋯ menu only
    // (hivecommons/hive#19645).
    function stageTrackerFallbackLead(item, actions) {
      const human = !!item && (item.author_kind === 'human' || !!(item.takeover && item.takeover.person));
      for (const id of ['decide:adopt', 'decide:adopt-now', 'decide:delegate-all']) {
        if (id === 'decide:adopt-now' && human) continue;
        const a = (actions || []).find(x => x.id === id);
        if (a && (a.enabled || id !== 'decide:adopt-now')) return a;
      }
      return null;
    }
    // Pure: whether the server says the next move is the maintainer's.
    function stageTrackerMaintainerMoved(item) {
      return !!item && (item.actor === 'maintainer' || !!(item.new && item.new.next_mover === 'maintainer'));
    }
    // A console warning on a development host only (localhost, 127.0.0.1).
    function stageTrackerDevWarn(msg) {
      const host = typeof window !== 'undefined' && window.location ? String(window.location.hostname || '') : '';
      if ((host === 'localhost' || host === '127.0.0.1') && typeof console !== 'undefined' && console.warn) console.warn('[tracker] ' + msg);
    }
    // Pure: the lead the row itself renders. An issue row whose lead acts
    // on a nested PR (stageTrackerDecisionTarget resolved to the one parked
    // PR) renders none when that PR has its own sub-row carrying the same
    // button — "Let hive decide" showed twice per item (hive#15320 →
    // #15647, hive#15338 → #15648). The ⋯ menu's "Decide PR #N…" stays on
    // the parent. subRows: the linked PRs drawn as sub-rows, or none.
    // Pure: is the covering PR also a row of its own among rows, the rows
    // the render draws (a top-level row, not a sub-row)? Then only that row
    // carries the button. rows is ctx.rows at the call site — the drawn
    // page (tracker-filter-render.js _stageTrackerRows), not the payload's
    // items: a PR nested_under a listed issue is in items but is never its
    // own row outside the Pull requests view (tracker-filter.js
    // stageTrackerVisible), and a filter or the page may hide the PR while
    // it shows the issue. With no rows given nothing is drawn, so nothing
    // is "listed" and the chip is not shown.
    function stageTrackerPRListedOwnRow(issue, t, rows) {
      if (!Array.isArray(rows)) return false;
      const key = stageTrackerItemKey({ repo: t.repo || issue.repo, kind: 'pr', number: t.number });
      return rows.some(it => it && stageTrackerItemKey(it) === key);
    }
    // Pure: the number of the other listed issue whose row draws the
    // covering PR, or 0. The server nests a PR that closes several issues
    // under the lowest one (stage_tracker_links.go NestedUnder → each
    // issue's linked_prs[].drawn_under); the PR is then never a row of its
    // own and the secondary issue draws no sub-row either (hivecommons/hive
    // #15503 under #15502), so the decision button belongs to the row that
    // draws the PR and this issue chips to it.
    function stageTrackerPRDrawnUnderOther(issue, t, rows) {
      if (!Array.isArray(rows) || !issue || !Array.isArray(issue.linked_prs)) return 0;
      const lp = issue.linked_prs.find(x => x && Number(x.number) === Number(t.number) && (!x.repo || !t.repo || x.repo === t.repo));
      const under = Number(lp && lp.drawn_under) || 0;
      if (!under || under === (Number(issue.number) || 0)) return 0;
      const key = stageTrackerItemKey({ repo: t.repo || issue.repo, kind: 'issue', number: under });
      return rows.some(it => it && stageTrackerItemKey(it) === key) ? under : 0;
    }
    function stageTrackerLeadActionOnRow(item, ctx, subRows) {
      const a = stageTrackerLeadAction(item, ctx);
      if (a && a.target && item.kind === 'issue' && a.target.kind === 'pr') {
        const rows = ctx && ctx.rows;
        if (stageTrackerPRListedOwnRow(item, a.target, rows)) return Object.assign({}, a, { passive: a.target.number });
        const under = stageTrackerPRDrawnUnderOther(item, a.target, rows);
        if (under) return Object.assign({}, a, { passive: a.target.number, passiveUnder: under });
      }
      if (!a || !a.target || !Array.isArray(subRows) || !subRows.length || item.kind !== 'issue') return a;
      const t = a.target;
      if (t.kind !== 'pr') return a;
      const lp = subRows.find(x => x && Number(x.number) === Number(t.number) && !x.superseded && (!x.repo || !t.repo || x.repo === t.repo));
      if (!lp) return a;
      const sub = typeof stageTrackerLinkedPRItem === 'function' ? stageTrackerLinkedPRItem(item, lp) : null;
      return sub && stageTrackerLeadAction(sub, ctx) ? null : a;
    }
    // Pure: the second inline pill of a row parked on a human decision —
    // the Decide… submenu's "Let hive decide" (decide:delegate), carrying
    // the decide target and enable reason the way stageTrackerLeadAction's
    // fallback does — when the server's lead is another verb (Re-author,
    // Merge now…). A row saw only "Re-author" and asked where "Let hive
    // decide" went (hivecommons/hive#16265 / #16456): the ⋯ menu is
    // invisible, so both stand on the row. null when the lead already is
    // delegate, the row has no human decision, or the lead is a passive chip.
    function stageTrackerLeadCompanion(item, ctx, lead) {
      if (!item || !lead || lead.passive || lead.id === 'decide:delegate') return null;
      const dec = typeof stageTrackerDecisionOf === 'function' ? stageTrackerDecisionOf(item) : null;
      const human = !!(dec && dec.item && dec.item.decision_needed) || !!item.decision_needed || (item.stage_actor && item.stage_actor.kind === 'human') || (Number(item.stage) || 0) === 85;
      if (!human) return null;
      const decide = stageTrackerRowActions(item, ctx).find(a => a.id === 'decide');
      const o = decide && Array.isArray(decide.submenu) ? decide.submenu.find(x => x && x.id === 'decide:delegate') : null;
      if (!o) return null;
      const enabled = !!decide.enabled && !!o.enabled;
      return Object.assign({}, o, { target: decide.target, enabled, why: enabled ? '' : (decide.enabled ? o.why : decide.why), hint: STAGE_TRACKER_ACTION_CONSEQUENCES['decide:delegate'], companion: true });
    }
    // Pure: the inline pills a row renders — its lead, then (a row parked
    // on a human decision whose lead is not delegate) "Let hive decide".
    function stageTrackerLeadActionsOnRow(item, ctx, subRows) {
      const a = stageTrackerLeadActionOnRow(item, ctx, subRows);
      if (!a) return [];
      const companion = stageTrackerLeadCompanion(item, ctx, a);
      return companion ? [a, companion] : [a];
    }
    // The inline lead button(s) for a row: real <button>s carrying the same
    // id, hint and enable/disable reason as the ⋯ menu entries they mirror;
    // '' when the row has no lead. Click handling is delegated in
    // stageTrackerWireRowActions and runs runRowAction, the menu's path.
    function stageTrackerLeadActionHtml(item, ctx, subRows) {
      return stageTrackerLeadActionsOnRow(item, ctx, subRows).map(a => stageTrackerLeadPillHtml(item, a)).join('');
    }
    // The hover text of an inline pill when the server sent no
    // `consequence`: what happens when it is pressed, in one clause.
    const STAGE_TRACKER_ACTION_CONSEQUENCES = { 'decide:delegate': 'The hive decides for you under its policy and rails; recorded as your decision with an audit marker.', 'decide:adopt': 'The hive takes the PR over: a hive copy on its own branch; the original is closed as superseded.', 'decide:release-queue': 'Puts the PR in the unclaimed fix queue: any relay, hive lane or person may pick it up; the author keeps the PR and their commits.', 'accept-triage': 'Marks the issue accepted; the hive takes it on its next pass.' };
    // A row's inline pills are buttons and must read as buttons beside the
    // record pills they share a slot with ("adopted from #N", the base
    // branch): a filled chip — ham-act-primary (the lead), ham-act-secondary
    // ("Let hive decide" beside it) or ham-menu-danger — with a trailing
    // glyph (tracker.css ::after). Owner on #16456: "Re-author" in the
    // outlined pill read as a record of what happened, not a verb.
    function stageTrackerLeadPillHtml(item, a) {
      if (!a) return '';
      // The covering PR has its own row (or is drawn under another listed
      // issue): the decision — whatever its lead (Let hive decide, Merge
      // now, Adopt…) — is taken there, so this row shows a passive chip
      // that names that lead rather than a second button.
      // Clicking it scrolls to the row that carries the button.
      if (a.passive) {
        const where = a.passiveUnder ? 'the row of #' + Number(a.passiveUnder) + ', which draws the PR' : 'its row';
        const repo = (a.target && a.target.repo) || item.repo;
        const to = stageTrackerItemKey({ repo, kind: 'pr', number: a.passive });
        const via = a.passiveUnder ? ` data-ham-scroll-row="${esc(stageTrackerItemKey({ repo, kind: 'issue', number: a.passiveUnder }))}"` : '';
        return `<button type="button" class="ham-badge ham-decision-pending" data-ham-scroll-to="${esc(to)}"${via} title="${esc('The decision is on PR #' + a.passive + ' — ' + String(a.label || a.id) + ' lives on ' + where + '. Click to go there.')}">decision pending on #${Number(a.passive) || 0}</button>`;
      }
      const label = String(a.label || a.id);
      const tip = a.enabled ? String(a.hint || a.note || a.consequence || STAGE_TRACKER_ACTION_CONSEQUENCES[a.id] || '') : String(a.why || '');
      const ref = typeof stageTrackerRefOf === 'function' ? stageTrackerRefOf(item) : '';
      const state = a.enabled ? (tip ? ` title="${esc(tip)}"` : '') : ` aria-disabled="true" title="${esc(tip)}"`;
      const tone = (typeof stageTrackerActionToneClass === 'function' ? stageTrackerActionToneClass(a) : (a.danger ? ' ham-menu-danger' : '')) || (a.companion ? ' ham-act-secondary' : ' ham-act-primary');
      // A pill that opens GitHub carries ↗ in place of the in-Hive ▸.
      const github = typeof stageTrackerActionOpensGitHub === 'function' && stageTrackerActionOpensGitHub(a);
      const where = github ? ' ham-act-github' : '';
      const aria = label + (github ? ' (opens GitHub in a new tab)' : '') + (ref ? ' — ' + ref : '');
      return `<button type="button" class="ham-lead-act${tone}${where}" data-ham-act="${esc(a.id)}"${state} aria-label="${esc(aria)}">${esc(github ? stageTrackerActionText(a, label) : label)}</button>`;
    }
    // Pure: the actions for a row parked on a blocker (hivecommons/hive#15099):
    // the server lists them in decision_needed.options (a capability gap
    // offers the App settings link, a permission re-check and the disabled
    // patch hand-off; every blocker offers close-as-partial and wait). The
    // link opens for anyone; the rest need write access.
    const STAGE_TRACKER_BLOCKER_ACTIONS = ['blocker:handoff', 'open:app-settings', 'blocker:recheck', 'blocker:patch', 'blocker:close-partial', 'blocker:wait'];
    function stageTrackerBlockerActions(item, ctx) {
      ctx = ctx || {};
      if (!item || !item.blocker || !item.decision_needed) return [];
      const write = ctx.canHold !== false && !!ctx.user;
      const server = Array.isArray(item.decision_needed.options) ? item.decision_needed.options : [];
      const out = [];
      for (const o of server) {
        if (STAGE_TRACKER_BLOCKER_ACTIONS.indexOf(o.action) < 0) continue;
        const link = o.action === 'open:app-settings';
        const enabled = !!o.enabled && (link || o.action === 'blocker:wait' || write);
        const why = enabled ? '' : (o.enabled ? STAGE_TRACKER_WHY_WRITE : (o.reason_if_disabled || ''));
        out.push({ id: o.action, label: o.label || STAGE_TRACKER_ACTION_LABELS[o.action] || o.action, hint: 'blocked', enabled, why, url: o.url || '', danger: o.action === 'blocker:close-partial' });
      }
      return out;
    }
    function stageTrackerFlatActions(actions) {
      const flat = {};
      for (const a of actions) {
        flat[a.id] = a;
        for (const s of (a.submenu || [])) flat[s.id] = s;
      }
      return flat;
    }
    // Pure: the actions for a selection — each enabled only when it applies
    // to, and is allowed on, every item; otherwise disabled with the first
    // reason. Open is per-row only; Copy copies every link.
    function stageTrackerSelectionActions(items, ctxOf) {
      const per = items.map(it => ({ it, flat: stageTrackerFlatActions(stageTrackerRowActions(it, typeof ctxOf === 'function' ? ctxOf(it.repo) : ctxOf)) }));
      const judge = id => {
        for (const p of per) {
          // A multi-PR parent delegates all its PRs, not one ambiguous target.
          const a = p.flat[id] || (id === 'decide:delegate' ? p.flat['decide:delegate-all'] : null);
          if (!a) return { enabled: false, why: 'Not applicable to ' + stageTrackerRefOf(p.it) };
          if (!a.enabled) return { enabled: false, why: a.why + ' (' + stageTrackerRefOf(p.it) + ')' };
        }
        return { enabled: items.length > 0, why: items.length ? '' : 'Nothing selected' };
      };
      const decideIds = ['decide:delegate', 'decide:approve', 'decide:direction', 'decide:close-superseded', 'decide:close-wontfix'];
      const submenu = decideIds.map(id => Object.assign({ id, label: STAGE_TRACKER_ACTION_LABELS[id] + (id === 'decide:approve' || id === 'decide:delegate' ? '' : '…'), danger: id.indexOf('close') > 0 }, judge(id)));
      // The kind mix counts a multi-PR parent's open PRs (what bulk
      // delegation acts on), so a parent plus a parked issue is refused.
      const targets = items.map(stageTrackerDelegateTargets);
      if (items.length && targets.every(ts => ts.length)) {
        const kinds = {};
        for (const t of [].concat(...targets)) kinds[t.kind] = true;
        if (kinds.pr && kinds.issue) {
          for (const sm of submenu) if (sm.enabled) Object.assign(sm, { enabled: false, why: 'Selection mixes issues and pull requests waiting on a decision' });
        }
      }
      const out = [Object.assign({ id: 'decide', label: 'Decide…', submenu }, submenu.some(s => s.enabled) ? { enabled: true, why: '' } : { enabled: false, why: submenu[0].why })];
      // One click for the whole selection: each item is decided on its own
      // (a nested PR sub-row by its own number), summed up in one toast.
      out.push(Object.assign({}, submenu[0], { label: 'Let hive decide (' + items.length + ' selected)', hint: 'per item' }));
      // Accept triage for every selected issue waiting on a maintainer's
      // triage, one click (hivecommons/hive#15475: four "Triage needed"
      // rows selected, no bulk Accept triage). Rows that are not — PRs, issues past 015 —
      // are skipped, and the count says so ("3 of 4"). It leads the bar
      // and the menu when the whole selection is triage, as on one row.
      const triage = stageTrackerSelectionTriage(items, per);
      if (triage) { if (triage.lead) out.unshift(triage); else out.push(triage); }
      // "Let filers work on these (N)" (hivecommons/hive#25437, #24141 P2):
      // offered only when every selected row offers its own "Let <filer> work
      // on this"; enabled only when each of those is enabled (the first
      // reason otherwise). Each row is released by its own request, as on one row.
      if (items.length && per.every(p => p.flat['decide:release-filed-for-help'])) {
        out.push(Object.assign({ id: 'decide:release-filed-for-help', label: 'Let filers work on these (' + items.length + ')', hint: 'per issue' }, judge('decide:release-filed-for-help')));
      }
      for (const id of STAGE_TRACKER_SEL_ACTIONS) out.push(Object.assign({ id, label: STAGE_TRACKER_ACTION_LABELS[id] + (id === 'needs-human' ? '…' : id === 'copy' ? 's' : '') }, judge(id)));
      return out;
    }
    // Pure: the selection's Accept triage entry, or null when no selected
    // row is waiting on triage. `per` is the per-item flat action map
    // stageTrackerSelectionActions built; enabled when every eligible row
    // allows it (the first reason otherwise), `lead` when every selected
    // row is eligible.
    function stageTrackerSelectionTriage(items, per) {
      const eligible = per.filter(p => p.flat['accept-triage']);
      if (!eligible.length) return null;
      const blocked = eligible.find(p => !p.flat['accept-triage'].enabled);
      const all = eligible.length === items.length;
      return {
        id: 'accept-triage',
        label: 'Accept triage (' + (all ? items.length + ' selected' : eligible.length + ' of ' + items.length) + ')',
        hint: all ? 'per issue' : 'skips the ' + (items.length - eligible.length) + ' not waiting on triage',
        enabled: !blocked,
        why: blocked ? blocked.flat['accept-triage'].why + ' (' + stageTrackerRefOf(blocked.it) + ')' : '',
        lead: all,
        count: eligible.length,
      };
    }
    function stageTrackerMenuItemHtml(a) {
      const dis = a.enabled ? '' : ` aria-disabled="true" title="${esc(a.why || '')}"`;
      if (a.submenu) {
        return `${a.sep ? '<div class="ham-menu-sep" role="separator"></div>' : ''}<button type="button" role="menuitem" class="ham-menu-item" data-ham-act="${esc(a.id)}" aria-haspopup="menu" aria-expanded="false" tabindex="-1"${dis}>${stageTrackerMenuTextHtml(a)}<span class="ham-menu-more" aria-hidden="true">▸</span></button><div class="ham-submenu" role="menu" aria-label="${esc(a.label)}">${a.submenu.map(stageTrackerMenuItemHtml).join('')}</div>`;
      }
      // A hint stacks under the label (ham-menu-item-hinted) and wraps, so
      // the consequence line never overflows the menu (#15165).
      const tone = typeof stageTrackerActionToneClass === 'function' ? stageTrackerActionToneClass(a) : (a.danger ? ' ham-menu-danger' : '');
      return `${a.sep ? '<div class="ham-menu-sep" role="separator"></div>' : ''}<button type="button" role="menuitem" class="ham-menu-item${tone}${a.hint ? ' ham-menu-item-hinted' : ''}" data-ham-act="${esc(a.id)}" tabindex="-1"${dis}>${stageTrackerMenuTextHtml(a)}${a.hint ? `<span class="ham-menu-hint">${esc(a.hint)}</span>` : ''}</button>`;
    }
    // Pure: true when any action (or submenu action) carries a hint.
    function stageTrackerMenuHasHints(actions) {
      return (actions || []).some(a => !!a.hint || (a.submenu && stageTrackerMenuHasHints(a.submenu)));
    }
    // Pure: the label, with its consequence line under it when the action has one.
    function stageTrackerMenuTextHtml(a) {
      const label = typeof stageTrackerActionText === 'function' ? stageTrackerActionText(a) : a.label;
      if (!a.note) return esc(label);
      return `<span class="ham-menu-text"><span>${esc(label)}</span><span class="ham-menu-note">${esc(a.note)}</span></span>`;
    }
    // Pure: the menu markup (roles menu / menuitem, the Decide group as a
    // nested menu toggled by its item). A menu with hints is ham-menu-hinted
    // (wider, hints stacked and wrapping).
    function stageTrackerMenuHtml(actions, head) {
      return `<div class="ham-menu${stageTrackerMenuHasHints(actions) ? ' ham-menu-hinted' : ''}" role="menu" aria-label="Row actions" tabindex="-1">${head ? `<div class="ham-menu-head" title="${esc(head)}">${esc(head)}</div>` : ''}${actions.map(stageTrackerMenuItemHtml).join('')}</div>`;
    }
    // Pure: place the menu at the pointer, flipped/clamped to stay on screen.
    function stageTrackerMenuPosition(x, y, w, h, vw, vh) {
      const m = STAGE_TRACKER_MENU_MARGIN;
      let left = x, top = y;
      if (left + w + m > vw) left = Math.max(m, Math.min(x - w, vw - w - m));
      if (top + h + m > vh) top = Math.max(m, Math.min(y - h, vh - h - m));
      return { left: Math.max(m, left), top: Math.max(m, top) };
    }
    function stageTrackerMenuItems(menu) {
      return Array.from(menu.querySelectorAll('[role="menuitem"]')).filter(b => {
        const sub = b.closest('.ham-submenu');
        return !sub || (sub.previousElementSibling && sub.previousElementSibling.getAttribute('aria-expanded') === 'true');
      });
    }
    function stageTrackerMenuFocus(menu, dir, from) {
      const items = stageTrackerMenuItems(menu).filter(b => b.getAttribute('aria-disabled') !== 'true');
      if (!items.length) { menu.focus({ preventScroll: true }); return; }
      let i = items.indexOf(from);
      if (dir === 'first') i = 0; else if (dir === 'last') i = items.length - 1;
      else i = (i + dir + items.length) % items.length;
      items[i].focus({ preventScroll: true });
    }
    // While the context menu is open every row shows its gutter at full
    // emphasis (the CSS keys on .ham-menu-open on the panel), so the row
    // the menu acts on is not the only one with visible controls.
    function stageTrackerSetMenuOpen(el, on) {
      if (!el || !el.classList) return;
      if (on) el.classList.add('ham-menu-open'); else el.classList.remove('ham-menu-open');
    }
    function stageTrackerCloseMenu(refocus) {
      const m = _stageTrackerMenu;
      if (!m) return;
      _stageTrackerMenu = null;
      stageTrackerSetMenuOpen(document.getElementById('activity-monitor-panel'), false);
      document.removeEventListener('pointerdown', m.onAway, true);
      document.removeEventListener('keydown', m.onKey, true);
      window.removeEventListener('resize', m.onAway);
      window.removeEventListener('scroll', m.onAway, true);
      const host = m.host || m.el;
      if (host.hiveDialogClose) host.hiveDialogClose(); else if (host.parentNode) host.parentNode.removeChild(host);
      if (refocus && m.restore && typeof m.restore.focus === 'function' && document.contains(m.restore)) m.restore.focus({ preventScroll: true });
    }
    // The phone tier of the dashboard's .modal-sheet (responsive.css): on a
    // phone the row menu and the Merged / queue popovers open as full-screen
    // sheets instead of anchored popovers. One query, shared with the CSS.
    const STAGE_TRACKER_SHEET_QUERY = '(max-width: 640px), ((pointer: coarse) and (max-width: 820px))';
    function stageTrackerIsPhoneSheet() {
      return typeof window !== 'undefined' && typeof window.matchMedia === 'function' && !!window.matchMedia(STAGE_TRACKER_SHEET_QUERY).matches;
    }
    // Wrap `body` in a .hive-dialog.modal-sheet overlay (Esc / ✕ / backdrop
    // close via hiveWireDialog; safe-area pad from the shared sheet CSS) and
    // return the overlay. `onClose` runs once, however the sheet was closed;
    // `onEnter` runs for Enter on a focused control inside the body.
    function stageTrackerOpenSheet(title, body, cls, onClose, onEnter) {
      const overlay = document.createElement('div');
      overlay.className = 'hive-dialog-overlay';
      if (typeof hiveRememberModalOpen === 'function') hiveRememberModalOpen(overlay);
      const id = 'ham-sheet-' + Math.random().toString(36).slice(2);
      overlay.innerHTML = `<div class="hive-dialog ham-sheet ${esc(cls || '')}" role="dialog" aria-modal="true" aria-labelledby="${id}"><div id="${id}" class="hive-dialog-title">${esc(title)}</div><div class="modal-scroll ham-sheet-body"></div></div>`;
      overlay.querySelector('.ham-sheet-body').appendChild(body);
      document.body.appendChild(overlay);
      hiveWireDialog(overlay, () => { if (typeof onClose === 'function') onClose(); }, null, null, null, () => { if (typeof onEnter === 'function') onEnter(); });
      return overlay;
    }
    // The phone header's single ⋯ control (hivecommons/hive#mobile): the five
    // 44px tools leave the title row and move, unchanged, into this sheet.
    // Their ids and data-actions stay attached, so popout / full screen /
    // display and the settings/help handlers do not fork. Each control comes
    // back to the comment marker it left on close, so desktop markup and
    // order are restored exactly.
    var _stageTrackerHeaderToolsReturn = null;
    function openStageTrackerHeaderTools() {
      if (document.getElementById('activity-monitor-header-tools-overlay')) return;
      const title = document.querySelector('#activity-monitor-section .dash-card-title');
      const more = document.getElementById('activity-monitor-header-more');
      if (!title) return;
      const picks = [
        ['Help', title.querySelector('.section-help-mark')],
        ['Settings', title.querySelector('.section-settings-gear:not(.ham-header-more)')],
        ['Pop out', title.querySelector('.ham-popout-btn')],
        ['Full screen', title.querySelector('.ham-fullscreen-btn')],
        ['Display', title.querySelector('.ham-display-btn')],
      ].filter(p => p[1]);
      if (!picks.length) return;
      _stageTrackerHeaderToolsReturn = document.activeElement;
      const body = document.createElement('div');
      body.className = 'ham-header-tools';
      const homes = [];
      for (const [label, node] of picks) {
        const home = document.createComment('ham-header-tools-home');
        if (node.parentNode) { node.parentNode.insertBefore(home, node); homes.push([node, home]); }
        const row = document.createElement('div');
        row.className = 'ham-header-tools-row';
        const name = document.createElement('span');
        name.className = 'ham-header-tools-label';
        name.textContent = label;
        row.appendChild(name);
        node.classList.add('ham-header-tools-item');
        row.appendChild(node);
        body.appendChild(row);
      }
      if (more) more.setAttribute('aria-expanded', 'true');
      const overlay = stageTrackerOpenSheet('Activity monitor tools', body, 'ham-header-tools-dialog', () => {
        for (const [node, home] of homes) {
          if (home.parentNode) { home.parentNode.insertBefore(node, home); home.remove(); }
        }
        if (more) {
          more.setAttribute('aria-expanded', 'false');
          if (_stageTrackerHeaderToolsReturn && document.contains(_stageTrackerHeaderToolsReturn) && _stageTrackerHeaderToolsReturn.focus) _stageTrackerHeaderToolsReturn.focus({ preventScroll: true });
        }
        _stageTrackerHeaderToolsReturn = null;
      });
      if (overlay) overlay.id = 'activity-monitor-header-tools-overlay';
    }
    // Open the menu for `items` at (x, y) — or below `anchor` — and run the
    // picked action on them.
    // Pure: does the menu (or one of its submenus) offer an enabled Let hive decide.
    function stageTrackerMenuOffersDelegate(actions) {
      return (actions || []).some(a => a && ((a.id === 'decide:delegate' && a.enabled !== false) || stageTrackerMenuOffersDelegate(a.submenu)));
    }
    function stageTrackerOpenMenu(items, at) {
      stageTrackerCloseMenu(false);
      if (!items.length) return;
      let actions = items.length === 1 ? (typeof stageTrackerRowMenu === 'function' ? stageTrackerRowMenu : stageTrackerRowActions)(items[0], stageTrackerActionCtx(items[0].repo)) : stageTrackerSelectionActions(items, stageTrackerActionCtx);
      // Phone rows fold the gate verbs into this one kebab menu: every
      // reason-bound verb stays visible with its reason, and bulk selection
      // enters through "Select multiple rows" rather than a permanent
      // checkbox on every card.
      if (items.length === 1 && typeof stageTrackerPhoneMenuExtras === 'function' && stageTrackerPhoneLayout()) {
        actions = stageTrackerPhoneMenuExtras(items[0], stageTrackerActionCtx(items[0].repo), actions);
      }
      if (items.length === 1 && typeof stageTrackerMenuCopyFirst === 'function') actions = stageTrackerMenuCopyFirst(items[0], actions);
      // "Report this row" ends the menu the way Copy link heads it: last,
      // however the menu's list was made (hivecommons/hive#28749).
      if (items.length === 1 && typeof stageTrackerMenuReportLast === 'function') actions = stageTrackerMenuReportLast(items[0], actions);
      if (items.length === 1 && stageTrackerMenuOffersDelegate(actions)) stageTrackerPrefetchDelegatePlan(items[0]);
      const head = items.length === 1 ? stageTrackerRefOf(items[0]) + (items[0].title ? ' · ' + items[0].title : '') : items.length + ' selected';
      const tpl = document.createElement('template');
      tpl.innerHTML = stageTrackerMenuHtml(actions, head);
      const el = tpl.content.firstElementChild;
      // On a phone the menu is a full-screen sheet (#17163): the fixed
      // popover's ~30px items are too small to tap and it can land under
      // the thumb. Same markup, roles and keyboard model; the sheet adds ✕,
      // backdrop and Esc via the shared dialog wiring.
      const sheet = stageTrackerIsPhoneSheet();
      const m = { el, items, restore: at.restore || at.anchor || null };
      if (sheet) {
        el.classList.add('ham-menu-sheet');
        m.host = stageTrackerOpenSheet(head, el, 'ham-menu-dialog', () => stageTrackerCloseMenu(true), () => {
          const b = document.activeElement && document.activeElement.closest ? document.activeElement.closest('[role="menuitem"]') : null;
          if (b && el.contains(b)) b.click();
        });
      } else {
        document.body.appendChild(el);
        let x = at.x, y = at.y;
        if (at.anchor && typeof at.anchor.getBoundingClientRect === 'function') { const r = at.anchor.getBoundingClientRect(); x = r.left; y = r.bottom; }
        const pos = stageTrackerMenuPosition(x, y, el.offsetWidth, el.offsetHeight, window.innerWidth, window.innerHeight);
        el.style.setProperty('left', pos.left + 'px');
        el.style.setProperty('top', pos.top + 'px');
      }
      m.onAway = e => {
        // The view pin's own correction scrolls the window to keep this row
        // where it is, so the menu is still on its row: not a scroll away.
        if (e.type === 'scroll' && typeof hamViewPinSelfScrolling === 'function' && hamViewPinSelfScrolling()) return;
        if (e.type !== 'pointerdown' || !el.contains(e.target)) stageTrackerCloseMenu(false);
      };
      m.onKey = e => {
        if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); stageTrackerCloseMenu(true); return; }
        if (!el.contains(e.target)) return;
        const b = e.target.closest('[role="menuitem"]');
        switch (e.key) {
          case 'ArrowDown': e.preventDefault(); stageTrackerMenuFocus(el, 1, b); break;
          case 'ArrowUp': e.preventDefault(); stageTrackerMenuFocus(el, -1, b); break;
          case 'Home': e.preventDefault(); stageTrackerMenuFocus(el, 'first'); break;
          case 'End': e.preventDefault(); stageTrackerMenuFocus(el, 'last'); break;
          case 'ArrowRight': if (b && b.getAttribute('aria-haspopup') === 'menu' && b.getAttribute('aria-disabled') !== 'true') { e.preventDefault(); b.setAttribute('aria-expanded', 'true'); stageTrackerMenuFocus(el, 1, b); } break;
          case 'ArrowLeft': { const sub = b && b.closest('.ham-submenu'); if (sub && sub.previousElementSibling) { e.preventDefault(); sub.previousElementSibling.setAttribute('aria-expanded', 'false'); sub.previousElementSibling.focus({ preventScroll: true }); } break; }
          case 'Tab': if (!sheet) stageTrackerCloseMenu(true); break;
        }
      };
      el.addEventListener('click', e => {
        const b = e.target.closest('[data-ham-act]');
        if (!b || b.getAttribute('aria-disabled') === 'true') return;
        e.preventDefault(); e.stopPropagation();
        const act = b.dataset.hamAct;
        if (b.getAttribute('aria-haspopup') === 'menu') {
          const open = b.getAttribute('aria-expanded') === 'true';
          b.setAttribute('aria-expanded', open ? 'false' : 'true');
          if (!open) stageTrackerMenuFocus(el, 1, b);
          return;
        }
        if (act === 'select-multiple') {
          stageTrackerCloseMenu(true);
          if (typeof stageTrackerEnterSelectMode === 'function') stageTrackerEnterSelectMode(m.items[0]);
          return;
        }
        stageTrackerCloseMenu(true);
        stageTrackerDoAction(m.items, act);
      });
      if (!sheet) {
        document.addEventListener('pointerdown', m.onAway, true);
        window.addEventListener('resize', m.onAway);
        window.addEventListener('scroll', m.onAway, true);
      }
      document.addEventListener('keydown', m.onKey, true);
      _stageTrackerMenu = m;
      stageTrackerSetMenuOpen(document.getElementById('activity-monitor-panel'), true);
      if (at.expandDecide) { const d = el.querySelector('[data-ham-act="decide"]'); if (d && d.getAttribute('aria-disabled') !== 'true') d.setAttribute('aria-expanded', 'true'); }
      stageTrackerMenuFocus(el, 'first');
    }
    // The row (or nested PR) an event happened on, as the items a menu acts
    // on: a selected row with company stands for the whole selection.
    function stageTrackerMenuTargets(target) {
      const sub = target && target.closest ? target.closest('[data-ham-sub-key], [data-ham-target-key]') : null;
      const row = target && target.closest ? target.closest('.ham-row[data-ham-key]') : null;
      if (!row && !sub) return null;
      // On a number, the item that number links to; elsewhere, the row's own.
      const link = typeof stageTrackerMenuLinkItem === 'function' ? stageTrackerMenuLinkItem(target) : null;
      const key = link ? link.key : sub ? (sub.dataset.hamTargetKey || sub.dataset.hamSubKey) : row.dataset.hamKey;
      const list = row ? row.parentNode : sub.closest('#activity-monitor-panel');
      const keys = _stageTrackerSel.has(key) && _stageTrackerSel.size > 1 && list ? stageTrackerRowKeys(list).filter(k => _stageTrackerSel.has(k)) : [key];
      const items = stageTrackerItemsForKeys(keys);
      if (link && keys.length === 1 && (!items.length || String(items[0].state || '').toLowerCase() === 'closed')) items.splice(0, 1, link.item);
      return { items, restore: sub ? (sub.querySelector('.ham-kebab') || row) : row };
    }
    function stageTrackerWireRowActions(el) {
      if (!el || !el.dataset || el.dataset.hamWired === '1' || typeof el.addEventListener !== 'function') return;
      el.dataset.hamWired = '1';
      el.addEventListener('contextmenu', e => {
        if (e.shiftKey) return; // Shift+right-click keeps the browser's own menu
        const t = stageTrackerMenuTargets(e.target);
        if (!t || !t.items.length) return;
        e.preventDefault();
        stageTrackerOpenMenu(t.items, { x: e.clientX, y: e.clientY, restore: t.restore });
      });
      el.addEventListener('keydown', e => {
        const row = e.target.closest ? e.target.closest('.ham-row[data-ham-key]') : null;
        if (!row) return;
        if ((e.shiftKey && e.key === 'F10') || e.key === 'ContextMenu') {
          const t = stageTrackerMenuTargets(e.target);
          if (!t || !t.items.length) return;
          e.preventDefault();
          stageTrackerOpenMenu(t.items, { anchor: row, restore: row });
          return;
        }
        if (e.key === ' ' && e.target === row) {
          e.preventDefault();
          stageTrackerSelect(row.dataset.hamKey, { shift: e.shiftKey, meta: e.metaKey || e.ctrlKey });
        }
      });
      // The covered issue's "decision pending on #N" chip goes to the row
      // that carries the decision.
      el.addEventListener('click', e => {
        const c = e.target.closest ? e.target.closest('[data-ham-scroll-to]') : null;
        if (!c) return;
        e.preventDefault(); e.stopPropagation();
        stageTrackerScrollToRow(el, c.getAttribute('data-ham-scroll-to'), c.getAttribute('data-ham-scroll-row'));
      });
      // Revealing a row's Let hive decide (hover or focus) prefetches its plan.
      const prefetchLead = e => {
        const b = e.target.closest ? e.target.closest('.ham-lead-act[data-ham-act="decide:delegate"]') : null;
        if (!b || b.getAttribute('aria-disabled') === 'true') return;
        const sub = b.closest('[data-ham-sub-key]');
        const row = b.closest('.ham-row[data-ham-key]');
        const key = sub ? sub.dataset.hamSubKey : (row ? row.dataset.hamKey : '');
        const item = key ? stageTrackerItemByKey(_stageTracker, key) : null;
        if (item) stageTrackerPrefetchDelegatePlan(item);
      };
      el.addEventListener('pointerover', prefetchLead);
      el.addEventListener('focusin', prefetchLead);
      // The row's inline lead button runs the same path as its ⋯ entry.
      el.addEventListener('click', e => {
        const b = e.target.closest ? e.target.closest('.ham-lead-act[data-ham-act]') : null;
        if (!b) return;
        e.preventDefault(); e.stopPropagation();
        if (b.getAttribute('aria-disabled') === 'true') return;
        // The one row (or nested PR) the button sits on, never the selection.
        const sub = b.closest('[data-ham-sub-key]');
        const row = b.closest('.ham-row[data-ham-key]');
        const key = sub ? sub.dataset.hamSubKey : (row ? row.dataset.hamKey : '');
        const item = key ? stageTrackerItemByKey(_stageTracker, key) : null;
        if (!item) return;
        const run = stageTrackerDecisionRun(item, b.dataset.hamAct);
        // A human-gate verb that went through reads "settling…" on its pill
        // until the next snapshot re-renders the row (hivecommons/hive#17470).
        if (b.classList.contains('ham-gate-act') && run && typeof run.then === 'function' && typeof stageTrackerHumanGateSettling === 'function') {
          run.then(r => { if (r && !r.cancelled && Array.isArray(r.results) && r.results.length && r.results.every(x => x && x.ok)) stageTrackerHumanGateSettling(b); }, () => {});
        }
      });
      if (typeof stageTrackerWireHumanGate === 'function') stageTrackerWireHumanGate(el);
      // Cmd/Ctrl- or Shift-click anywhere on a row (not on its links or
      // buttons) selects it too.
      el.addEventListener('click', e => {
        if (!(e.metaKey || e.ctrlKey || e.shiftKey)) return;
        if (e.target.closest('a, button, input, select, textarea')) return;
        const row = e.target.closest ? e.target.closest('.ham-row[data-ham-key]') : null;
        if (!row) return;
        e.preventDefault();
        stageTrackerSelect(row.dataset.hamKey, { shift: e.shiftKey, meta: e.metaKey || e.ctrlKey });
      });
      if (typeof stageTrackerWireDecisionPop === 'function') stageTrackerWireDecisionPop(el);
    }

    // ---- "Needs human" decision popover (owner request, 2026-10-28) ----
    // Hovering or focusing the "Needs human decision" chevron word or the
    // needs-human pill says WHAT the person must decide — the reviewer's own
    // question, who asked and when, the blocker in plain words — and offers
    // the actions that advance the row, "Let hive decide" first. The buttons
    // run the row context menu's code path (runRowAction when the shared
    // helper is present, else stageTrackerDoAction), so the same result
    // toast and in-flight chevron apply. The payload's `decision_needed`
    // (stage_tracker_decision.go) carries the text and the option ids.
    const STAGE_TRACKER_DECISION_LEAVE_MS = 250;
    var _stageTrackerDecisionPop = null;
    // Pure: the row's decision — the item's own, else (an issue listing a
    // parked PR) the first nested PR's, as the item the actions act on.
    // An issue row drawn through its one covering PR (via_pr) carries the
    // PR's decision_needed under the issue's number: key it on the PR, or
    // the popover looks up the issue, finds no decision and never opens.
    function stageTrackerDecisionOf(item) {
      if (!item) return null;
      if (item.decision_needed && item.decision_needed.question && !item.via_pr) return { key: stageTrackerItemKey(item), item };
      if (item.kind !== 'issue') return null;
      // Two or more nested PRs each asking: the issue's chevron has no one
      // decision to show — each sub-row's own chevron opens its PR's.
      const asking = (Array.isArray(item.linked_prs) ? item.linked_prs : []).filter(lp => lp && lp.decision_needed && lp.decision_needed.question);
      if (asking.length !== 1) return null;
      const pr = stageTrackerLinkedPRItem(item, asking[0]);
      return { key: stageTrackerItemKey(pr), item: pr };
    }
    // Pure: whether the row's decision card (its own or its one parked
    // PR's) offers the server option `action`.
    function stageTrackerServerOption(item, action) {
      const dec = stageTrackerDecisionOf(item);
      const d = dec && dec.item && dec.item.decision_needed;
      return !!(d && Array.isArray(d.options) && d.options.some(o => o && o.action === action));
    }
    // Pure: the trigger — the chevron word or the pill, as a button that
    // owns the popover. No native title: the popover is the hover text.
    function stageTrackerDecisionTriggerHtml(decision, innerHtml, tip, cls) {
      return `<button type="button" class="${esc(cls || '')} ham-decision-trigger" data-ham-decision="${esc(decision.key)}"${tip ? ` data-ham-tip="${esc(tip)}"` : ''} aria-haspopup="dialog" aria-expanded="false">${innerHtml}</button>`;
    }
    // Pure: the popover's options — the server's (what the row's state
    // allows) narrowed by the client's (what this viewer may do): enabled
    // only when both agree, the first reason wins. "Let hive decide" leads.
    function stageTrackerDecisionOptions(item, ctx) {
      const d = item && item.decision_needed;
      const server = d && Array.isArray(d.options) ? d.options : [];
      const flat = stageTrackerFlatActions(stageTrackerRowActions(item, ctx || { user: false, canHold: false, canHuman: false }));
      // An issue row's popover may name its nested PR's takeover options.
      const tkTarget = typeof stageTrackerTakeoverTarget === 'function' ? stageTrackerTakeoverTarget(item) : null;
      if (tkTarget && tkTarget !== item) for (const a of stageTrackerTakeoverActions(tkTarget, ctx || { user: false, canHold: false, canHuman: false })) if (!flat[a.id]) flat[a.id] = a;
      // The head's CI state narrows the server's list the same way it
      // narrows the row's own: no approval, no merge, and the delegate verb
      // reads as the author nudge only where a check is actually failing.
      const blockedCi = typeof stageTrackerCIBlocksHead === 'function' && stageTrackerCIBlocksHead(item);
      const allowed = o => {
        if (!blockedCi) return true;
        if (typeof stageTrackerCIAllowsAction === 'function') return stageTrackerCIAllowsAction(o.action, item);
        return typeof STAGE_TRACKER_CI_BLOCKED_VERBS === 'undefined' || STAGE_TRACKER_CI_BLOCKED_VERBS.indexOf(o.action) < 0;
      };
      const out = server
        .filter(allowed)
        .map(o => {
          const c = flat[o.action];
          const enabled = !!o.enabled && !!(c && c.enabled);
          const why = enabled ? '' : (o.reason_if_disabled || (c ? c.why : 'Not available on this row') || '');
          const nudge = typeof stageTrackerCIVerbLabel === 'function' ? stageTrackerCIVerbLabel(o.action, item) : '';
          return { id: o.action, label: nudge || o.label || STAGE_TRACKER_ACTION_LABELS[o.action] || o.action, enabled, why, consequence: o.consequence || '', danger: !!(c && c.danger) || /^decide:close-/.test(o.action), url: o.url || (c && c.url) || '' };
        });
      // "Let hive decide" leads — except where the server's first option
      // is the merge the pill asks for (090: hivecommons/hive#15078).
      const lead = out.findIndex(o => o.id === 'decide:delegate');
      if (lead > 0 && STAGE_TRACKER_MERGE_ACTIONS.indexOf(out[0].id) < 0) out.unshift(out.splice(lead, 1)[0]);
      return out;
    }
    // Pure: drop any sentence already said earlier in the text, so a hover
    // never repeats itself (hivecommons/hive#15394).
    function stageTrackerSayOnce(parts) {
      const seen = new Set();
      const out = [];
      for (const part of parts) {
        const keep = [];
        for (const raw of String(part || '').split(/(?<=[.?!])\s+|\s+—\s+(?=[A-Z@])|\s+·\s+/)) {
          const key = raw.trim().replace(/[.?!]+$/, '').toLowerCase();
          if (!key || seen.has(key)) continue;
          seen.add(key);
          keep.push(raw.trim());
        }
        if (keep.length) out.push(keep.join(' · '));
      }
      return out;
    }
    // Pure: the row's needs-human ask, whatever computes it. The server sets
    // needs_human_why on every row a person must move (a decision, a filed
    // -for-help marker, a 090 merge, a level gate, a hive hold); a row that
    // predates the block still resolves through decision_needed. Returns
    // {key, item, why}: `key` is the row the popover keys on, `item` the item
    // its actions act on. null when no person is owed anything here.
    // hivecommons/hive#24141 P1-1: this is what lets one popover serve every
    // needs-human row, not only the ones with a decision question.
    function stageTrackerHumanAskOf(item) {
      if (!item || item.advisory || item.state === 'closed') return null;
      if (item.needs_human_why && typeof item.needs_human_why === 'object') {
        return { key: stageTrackerItemKey(item), item, why: item.needs_human_why };
      }
      const dec = typeof stageTrackerDecisionOf === 'function' ? stageTrackerDecisionOf(item) : null;
      if (dec) return { key: dec.key, item: dec.item, why: (dec.item && dec.item.needs_human_why) || null };
      if (item.kind === 'issue') {
        const asking = (Array.isArray(item.linked_prs) ? item.linked_prs : []).filter(lp => lp && lp.needs_human_why && typeof lp.needs_human_why === 'object');
        if (asking.length === 1 && typeof stageTrackerLinkedPRItem === 'function') {
          const pr = stageTrackerLinkedPRItem(item, asking[0]);
          return { key: stageTrackerItemKey(pr), item: pr, why: pr.needs_human_why };
        }
      }
      return null;
    }
    // Pure: the first sentence of a reason, so the popover's first read is
    // one plain sentence even when the server's line runs on.
    function stageTrackerPopWhySentence(text) {
      const s = String(text || '').trim();
      if (!s) return '';
      const m = s.match(/^[\s\S]*?[.!?](?=\s|$)/);
      return (m ? m[0] : s).trim();
    }
    // Pure: the popover markup. One fixed layout for every needs-human row
    // (hivecommons/hive#24141 P1-1): the ref and title, "Why Hive is
    // waiting" (one plain sentence, the server's needs_human_why when it
    // sent one), "What you can do" (the main action first, with the P0-2
    // marks: ↗ leaves Hive), and a collapsed Details holding the stage,
    // labels, markers and policy text. "More ⋯" always sits at the end: it
    // opens the row's full menu, so every action stays reachable even when
    // the gate folds to one verb on a narrow head.
    function stageTrackerDecisionPopHtml(item, options, nowMs, tip) {
      const d = item.decision_needed || {};
      const why = (item.needs_human_why && item.needs_human_why.reason) || d.question || d.blocker || tip || '';
      // The Details facts: stage, labels, markers, who asked and when, and
      // the policy text behind the wait. Inline so the popover stays
      // self-contained for every harness that lifts it by name.
      const facts = [];
      const stage = Number(item.stage) || 0;
      const stageName = typeof stageTrackerStageName === 'function' ? stageTrackerStageName(stage) : '';
      facts.push(['Stage', String(stage).padStart(3, '0') + (stageName ? ' · ' + stageName : '')]);
      const factLabels = Array.isArray(item.labels) ? item.labels : [];
      if (factLabels.length) facts.push(['Labels', factLabels.join(', ')]);
      const factMods = Array.isArray(item.modifiers) ? item.modifiers : [];
      if (factMods.length) facts.push(['Markers', factMods.join(', ')]);
      const sinceMs = Date.parse(d.since || item.stage_since || '');
      if (d.asked_by || !isNaN(sinceMs)) facts.push(['Asked by', (d.asked_by || 'the hive') + (!isNaN(sinceMs) ? ' · ' + agentNowAgo(nowMs - sinceMs) : '')]);
      for (const x of [d.blocker, d.detail, tip]) if (x) facts.push(['Policy', x]);
      const detailsHtml = `<details class="ham-decision-details" data-keep="${esc('decision:' + (item.repo || '') + '#' + (Number(item.number) || 0))}"><summary>Details</summary><dl class="ham-decision-facts">${facts.map(([k, v]) => `<dt>${esc(k)}</dt><dd>${esc(v)}</dd>`).join('')}</dl></details>`;
      const whyOne = typeof stageTrackerPopWhySentence === 'function' ? stageTrackerPopWhySentence(why) : why;
      const ref = stageTrackerRefOf(item);
      // The one recommended action: the first the viewer may take, else the
      // lead option greyed with its reason. Short verbs here; the ⋯ menu
      // keeps the full labels.
      const shortLabel = { 'decide:queue-merge': 'Let hive merge', 'decide:merge-now': 'Merge now', 'decide:direction': 'Send back' };
      const primary = options && options.length ? (options.find(o => o.enabled) || options[0]) : null;
      const primaryText = primary ? (typeof stageTrackerActionText === 'function' ? stageTrackerActionText(primary, shortLabel[primary.id] || primary.label) : (shortLabel[primary.id] || primary.label)) : '';
      const primaryTone = typeof stageTrackerActionToneClass === 'function' ? stageTrackerActionToneClass(primary) : (primary && primary.danger ? ' ham-menu-danger' : '');
      const lead = primary ? `<button type="button" class="ham-decision-act ham-decision-lead${primaryTone}" data-ham-act="${esc(primary.id)}"${primary.enabled ? (primary.consequence ? ` title="${esc(primary.consequence)}"` : '') : ` aria-disabled="true" title="${esc(primary.why)}"`}>${esc(primaryText)}</button>` : '';
      // Where the person leaves Hive: a 090 PR reviews its diff, every other
      // row opens on GitHub. Skipped when the primary already is that link.
      const mergeStage = item.kind === 'pr' && typeof STAGE_TRACKER_HUMAN_MERGE_STAGE === 'number' && Number(item.stage) === STAGE_TRACKER_HUMAN_MERGE_STAGE;
      const openId = mergeStage ? 'open:review' : 'open';
      const openAction = item.url && (!primary || primary.id !== openId) ? { id: openId, label: STAGE_TRACKER_ACTION_LABELS[openId] } : null;
      const openText = openAction ? (typeof stageTrackerActionText === 'function' ? stageTrackerActionText(openAction) : openAction.label) : '';
      const github = openAction ? `<button type="button" class="ham-decision-act ham-decision-github" data-ham-act="${esc(openAction.id)}" title="${esc(mergeStage ? 'Opens the PR diff on GitHub in a new tab' : 'Opens this item on GitHub in a new tab')}">${esc(openText)}</button>` : '';
      const more = `<button type="button" class="ham-decision-act ham-decision-more" data-ham-more="1" title="Every action for this row">More ⋯</button>`;
      const redundantOf = Number(d.redundant_of) || 0;
      const redundantChip = redundantOf ? `<p class="ham-decision-redundant"><span class="ham-chip" title="${esc('A reviewer found this change already on the base through #' + redundantOf)}">redundant of #${redundantOf}</span></p>` : '';
      return `<div class="ham-decision-pop" role="dialog" aria-label="${esc('Needs human on ' + ref)}" tabindex="-1">
        <div class="ham-decision-head" title="${esc(ref)}${item.title ? ' · ' + esc(item.title) : ''}">${esc(ref)}${item.title ? ' · ' + esc(item.title) : ''}</div>
        <h4 class="ham-decision-h">Why Hive is waiting</h4>
        <p class="ham-decision-q">${esc(whyOne)}</p>${redundantChip}
        ${typeof stageTrackerPresenceTip === 'function' && stageTrackerPresenceTip(item, nowMs) ? `<p class="ham-decision-presence">${stageTrackerPresenceDotHtml(item, nowMs)}${esc(stageTrackerPresenceTip(item, nowMs))}</p>` : ''}
        <h4 class="ham-decision-h">What you can do</h4>
        <div class="ham-decision-acts">${lead}${github}${more}</div>
        ${detailsHtml}
      </div>`;
    }
    // Run a popover action down the row context menu's path.
    // Scroll the tracker row (or nested PR sub-row) with key into view and
    // focus it; fallbackKey names the row that draws it when it is not a
    // row of its own. False when neither is on the board.
    function stageTrackerScrollToRow(el, key, fallbackKey) {
      if (!el || typeof el.querySelector !== 'function' || !key) return false;
      const sel = k => `[data-ham-key="${CSS.escape(k)}"], [data-ham-sub-key="${CSS.escape(k)}"]`;
      const row = el.querySelector(sel(key)) || (fallbackKey ? el.querySelector(sel(fallbackKey)) : null);
      if (!row) return false;
      const reduced = typeof stageTrackerReducedMotion === 'function' && stageTrackerReducedMotion();
      if (typeof row.scrollIntoView === 'function') row.scrollIntoView({ block: 'center', behavior: reduced ? 'auto' : 'smooth' });
      if (typeof row.focus === 'function') row.focus({ preventScroll: true });
      return true;
    }
    function stageTrackerDecisionRun(item, act) {
      if (typeof runRowAction === 'function') return runRowAction(act, item);
      return stageTrackerDoAction([item], act);
    }
    function stageTrackerCloseDecisionPop(refocus) {
      const p = _stageTrackerDecisionPop;
      if (!p) return;
      _stageTrackerDecisionPop = null;
      clearTimeout(p.timer);
      document.removeEventListener('pointerdown', p.onAway, true);
      document.removeEventListener('keydown', p.onKey, true);
      window.removeEventListener('resize', p.onAway);
      window.removeEventListener('scroll', p.onAway, true);
      if (p.el.parentNode) p.el.parentNode.removeChild(p.el);
      const trig = stageTrackerDecisionTrigger(p.key);
      if (trig) trig.setAttribute('aria-expanded', 'false');
      // Focus goes back to the trigger without reopening the popover: its
      // focusin would pin it open again, so Esc never closed it and a
      // picked action (Let hive decide) left a stale popover behind the
      // preview, showing through the phone's full-screen sheet.
      if (refocus && trig && typeof trig.focus === 'function') {
        trig._hamDecisionRefocus = true;
        try { trig.focus({ preventScroll: true }); } finally { trig._hamDecisionRefocus = false; }
      }
    }
    function stageTrackerDecisionTrigger(key) {
      const el = document.getElementById('activity-monitor-panel');
      if (!el || !key) return null;
      for (const b of el.querySelectorAll('.ham-decision-trigger')) if (b.dataset.hamDecision === key) return b;
      return null;
    }
    // Open (or pin) the popover for a trigger. Hover opens it unpinned: it
    // closes once neither the trigger nor the popover is hovered. Click or
    // focus pins it: it then closes on Esc, click-away, scroll or resize.
    function stageTrackerOpenDecisionPop(trigger, pin) {
      const key = trigger && trigger.dataset ? trigger.dataset.hamDecision : '';
      if (!key) return;
      if (typeof hideConfigTooltip === 'function') hideConfigTooltip();
      if (_stageTrackerDecisionPop && _stageTrackerDecisionPop.key === key) {
        if (pin) _stageTrackerDecisionPop.pinned = true;
        clearTimeout(_stageTrackerDecisionPop.timer);
        if (pin && pin.focus) {
          const first = _stageTrackerDecisionPop.el.querySelector('.ham-decision-act:not([aria-disabled="true"])');
          (first || _stageTrackerDecisionPop.el).focus({ preventScroll: true });
        }
        return;
      }
      stageTrackerCloseDecisionPop(false);
      stageTrackerCloseMenu(false);
      const item = stageTrackerItemByKey(_stageTracker, key);
      // One popover for every needs-human row (hivecommons/hive#24141):
      // the server's needs_human_why is enough, even with no decision
      // question. A row that carries neither still opens nothing.
      if (!item || (!item.decision_needed && !(item.needs_human_why && typeof item.needs_human_why === 'object'))) return;
      const ctx = stageTrackerActionCtx(item.repo);
      let options = item.decision_needed ? stageTrackerDecisionOptions(item, ctx) : [];
      // With no decision question the row's lead action is the main move.
      if (!options.length && typeof stageTrackerLeadAction === 'function') {
        const only = stageTrackerLeadAction(item, ctx);
        if (only) options = [only];
      }
      if (options.some(o => o && o.id === 'decide:delegate' && o.enabled)) stageTrackerPrefetchDelegatePlan(item);
      const tpl = document.createElement('template');
      tpl.innerHTML = stageTrackerDecisionPopHtml(item, options, Date.now(), trigger.dataset.hamTip || '');
      const el = tpl.content.firstElementChild;
      document.body.appendChild(el);
      const r = trigger.getBoundingClientRect();
      const pos = stageTrackerMenuPosition(r.left, r.bottom, el.offsetWidth, el.offsetHeight, window.innerWidth, window.innerHeight);
      el.style.setProperty('left', pos.left + 'px');
      el.style.setProperty('top', pos.top + 'px');
      trigger.setAttribute('aria-expanded', 'true');
      const p = { el, key, item, pinned: !!pin, timer: 0 };
      p.onAway = e => { if (e.type !== 'pointerdown' || !(el.contains(e.target) || (e.target.closest && e.target.closest('.ham-decision-trigger') === stageTrackerDecisionTrigger(key)))) stageTrackerCloseDecisionPop(false); };
      p.onKey = e => {
        if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); stageTrackerCloseDecisionPop(true); return; }
        if (e.key === 'Tab' && el.contains(e.target)) {
          const acts = Array.from(el.querySelectorAll('.ham-decision-act, .ham-decision-details > summary'));
          const last = acts[acts.length - 1], first = acts[0];
          if ((!e.shiftKey && e.target === last) || (e.shiftKey && (e.target === first || e.target === el))) stageTrackerCloseDecisionPop(true);
        }
      };
      el.addEventListener('pointerenter', () => clearTimeout(p.timer));
      el.addEventListener('pointerleave', () => stageTrackerDecisionPopLeave());
      el.addEventListener('focusin', () => { p.pinned = true; clearTimeout(p.timer); });
      el.addEventListener('click', e => {
        const moreBtn = e.target.closest('[data-ham-more]');
        if (moreBtn) {
          // "More ⋯" hands over to the row's own menu, anchored on the trigger.
          e.preventDefault(); e.stopPropagation();
          const anchor = stageTrackerDecisionTrigger(key) || trigger;
          stageTrackerCloseDecisionPop(false);
          stageTrackerOpenMenu([p.item], { anchor, restore: anchor });
          return;
        }
        const b = e.target.closest('[data-ham-act]');
        if (!b || b.getAttribute('aria-disabled') === 'true') return;
        e.preventDefault(); e.stopPropagation();
        const act = b.dataset.hamAct;
        stageTrackerCloseDecisionPop(true);
        stageTrackerDecisionRun(p.item, act);
      });
      document.addEventListener('pointerdown', p.onAway, true);
      document.addEventListener('keydown', p.onKey, true);
      window.addEventListener('resize', p.onAway);
      window.addEventListener('scroll', p.onAway, true);
      _stageTrackerDecisionPop = p;
      if (pin && pin.focus) { const first = el.querySelector('.ham-decision-act:not([aria-disabled="true"])'); (first || el).focus({ preventScroll: true }); }
    }
    // The pointer left the trigger or the popover: close after a beat unless
    // it is pinned or the pointer is back over either (rows re-render, so
    // the trigger is looked up afresh by key).
    function stageTrackerDecisionPopLeave() {
      const p = _stageTrackerDecisionPop;
      if (!p || p.pinned) return;
      clearTimeout(p.timer);
      p.timer = setTimeout(() => {
        const q = _stageTrackerDecisionPop;
        if (!q || q.pinned) return;
        const trig = stageTrackerDecisionTrigger(q.key);
        if (q.el.matches(':hover') || (trig && trig.matches(':hover'))) { stageTrackerDecisionPopLeave(); return; }
        stageTrackerCloseDecisionPop(false);
      }, STAGE_TRACKER_DECISION_LEAVE_MS);
    }
    // A press on the trigger focuses it before its click lands (a tap on a
    // phone: pointerdown, pointerup, focusin, click). The focusin used to
    // pin the popover open and the click then read "already pinned" and
    // closed it, so on a touch screen the popover, and the Let hive decide
    // it leads with, never stayed up. Focus that a press caused within
    // this window leaves the opening to the click.
    const STAGE_TRACKER_DECISION_PRESS_FOCUS_MS = 1500;
    function stageTrackerWireDecisionPop(el) {
      let pressed = null;
      el.addEventListener('pointerover', e => {
        const b = e.target.closest ? e.target.closest('.ham-decision-trigger') : null;
        if (b && el.contains(b) && e.pointerType !== 'touch') stageTrackerOpenDecisionPop(b, false);
      });
      el.addEventListener('pointerout', e => {
        const b = e.target.closest ? e.target.closest('.ham-decision-trigger') : null;
        if (b) stageTrackerDecisionPopLeave();
      });
      el.addEventListener('pointerdown', e => {
        const b = e.target.closest ? e.target.closest('.ham-decision-trigger') : null;
        pressed = b ? { b, at: Date.now() } : null;
      });
      el.addEventListener('focusin', e => {
        const b = e.target.closest ? e.target.closest('.ham-decision-trigger') : null;
        if (!b || b._hamDecisionRefocus) return;
        if (pressed && pressed.b === b && Date.now() - pressed.at < STAGE_TRACKER_DECISION_PRESS_FOCUS_MS) return;
        stageTrackerOpenDecisionPop(b, true);
      });
      el.addEventListener('click', e => {
        const b = e.target.closest ? e.target.closest('.ham-decision-trigger') : null;
        pressed = null;
        if (!b || e.metaKey || e.ctrlKey || e.shiftKey) return;
        e.preventDefault(); e.stopPropagation();
        if (_stageTrackerDecisionPop && _stageTrackerDecisionPop.key === b.dataset.hamDecision && _stageTrackerDecisionPop.pinned) { stageTrackerCloseDecisionPop(false); return; }
        stageTrackerOpenDecisionPop(b, { focus: true });
      });
      el.addEventListener('keydown', e => {
        const b = e.target.closest ? e.target.closest('.ham-decision-trigger') : null;
        if (b && (e.key === 'ArrowDown' || e.key === 'Enter' || e.key === ' ')) { e.preventDefault(); stageTrackerOpenDecisionPop(b, { focus: true }); }
      });
    }
    function stageTrackerSelect(key, mods) {
      const el = document.getElementById('activity-monitor-panel');
      if (!el || !key) return;
      const next = stageTrackerSelectionNext(_stageTrackerSel, _stageTrackerSelAnchor, stageTrackerRowKeys(el), key, mods);
      _stageTrackerSel = next.sel;
      _stageTrackerSelAnchor = next.anchor;
      stageTrackerApplySelection(el, _stageTrackerSel);
      stageTrackerRenderSelBar();
      // Selecting nothing leaves the phone's bulk-selection mode: the
      // checkboxes fold away and the row kebab is the only tool again.
      if (_stageTrackerSel.size === 0 && typeof stageTrackerSelectMode === 'function') stageTrackerSelectMode(false);
    }
    function hamSelectClick(e, btn) {
      const sub = btn && btn.closest ? btn.closest('[data-ham-sub-key]') : null;
      const row = btn && btn.closest ? btn.closest('.ham-row[data-ham-key]') : null;
      const key = sub ? sub.dataset.hamSubKey : (row ? row.dataset.hamKey : '');
      if (key) stageTrackerSelect(key, { shift: !!(e && e.shiftKey), meta: !!(e && (e.metaKey || e.ctrlKey)) });
    }
    function hamRowMenu(e, btn) {
      const t = stageTrackerMenuTargets(btn);
      if (!t || !t.items.length) return;
      stageTrackerOpenMenu(t.items, { anchor: btn, restore: btn });
    }
    function hamSelClear() {
      _stageTrackerSel = new Set();
      _stageTrackerSelAnchor = '';
      const el = document.getElementById('activity-monitor-panel');
      if (el) stageTrackerApplySelection(el, _stageTrackerSel);
      stageTrackerRenderSelBar();
      if (typeof stageTrackerSelectMode === 'function') stageTrackerSelectMode(false);
    }
    function hamSelAction(id, btn) {
      if (btn && btn.getAttribute('aria-disabled') === 'true') return;
      const el = document.getElementById('activity-monitor-panel');
      const items = stageTrackerItemsForKeys(el ? stageTrackerRowKeys(el).filter(k => _stageTrackerSel.has(k)) : []);
      if (!items.length) return;
      if (id === 'decide') { stageTrackerOpenMenu(items, { anchor: btn, restore: btn, expandDecide: true }); return; }
      stageTrackerDoAction(items, id);
    }
    // Pure: the selection bar — count, Clear, and the shared actions
    // (disabled ones keep their tooltip, so aria-disabled rather than disabled).
    // An entry flagged `lead` (Accept triage when every selected row waits
    // on triage) renders as the row header's lead button, not a chip.
    function stageTrackerSelBarHtml(items, actions) {
      if (!items.length) return '';
      const btn = a => `<button type="button" class="${a.lead ? 'ham-lead-act' : 'ham-chip'}" data-action="hamSelAction" data-arg0="${esc(a.id)}" data-arg-types="s,t"${a.enabled ? '' : ` aria-disabled="true" title="${esc(a.why || '')}"`}>${esc(a.label)}</button>`;
      return `<span class="ham-sel-count">${items.length} selected</span><button type="button" class="ham-chip" data-action="hamSelClear">Clear</button>${actions.map(btn).join('')}`;
    }
    function stageTrackerRenderSelBar() {
      const bar = document.getElementById('activity-monitor-selbar');
      if (!bar) return;
      const el = document.getElementById('activity-monitor-panel');
      const items = stageTrackerItemsForKeys(el ? stageTrackerRowKeys(el).filter(k => _stageTrackerSel.has(k)) : []);
      if (!items.length) { bar.hidden = true; bar.innerHTML = ''; return; }
      bar.hidden = false;
      const html = stageTrackerSelBarHtml(items, stageTrackerSelectionActions(items, stageTrackerActionCtx));
      if (bar.innerHTML !== html) bar.innerHTML = html;
    }
    function stageTrackerActionLabel(id) {
      const modelVerb = typeof stageTrackerModelReplyVerb === 'function' ? stageTrackerModelReplyVerb(id) : '';
      if (modelVerb) return typeof stageTrackerWorkflowReplyLabel === 'function' ? stageTrackerWorkflowReplyLabel(modelVerb) : modelVerb;
      const base = typeof stageTrackerActionBase === 'function' ? stageTrackerActionBase(id) : id;
      return STAGE_TRACKER_ACTION_LABELS[base] || id;
    }
    // Pure: the model verb a `wf:<verb>` human-gate action carries
    // (hivecommons/hive#17620, RFC phase 4), '' for any other id.
    function stageTrackerModelReplyVerb(id) {
      return String(id || '').indexOf('wf:') === 0 ? String(id).slice(3).trim() : '';
    }
    // Pure: which endpoint an action hits for one item. `once` marks a
    // hive-wide call made one time per batch.
    function stageTrackerActionRequest(item, id, payload) {
      if (typeof stageTrackerTerminalView === 'function') {
        item = stageTrackerTerminalView({ items: [item] }, Date.now()).items[0];
        if (!item || (typeof stageTrackerMergedPRKnown === 'function' && stageTrackerMergedPRKnown(item))) return null;
      }
      payload = payload || {};
      const p = repoParts(item.repo);
      const n = Number(item.number) || 0;
      if (!p.owner || !p.repo || !n) return null;
      const seg = encodeURIComponent(p.owner) + '/' + encodeURIComponent(p.repo);
      const type = item.kind === 'pr' ? 'pr' : 'issue';
      switch (id) {
        case 'hold': return { url: '/api/repos/' + seg + '/items/' + n + '/hold', body: { held: true, type } };
        case 'release': return { url: '/api/repos/' + seg + '/items/' + n + '/hold', body: { held: false, type, head: item.head || '' } };
        // This operator's own follow list (#25219): the route takes the PR
        // as repo+number and records watch / unwatch in the ledger.
        case 'watch': return item.kind !== 'pr' ? null : { url: '/api/pr-follow', body: { repo: item.repo, number: n, watching: true } };
        case 'unwatch': return item.kind !== 'pr' ? null : { url: '/api/pr-follow', body: { repo: item.repo, number: n, watching: false } };
        case 'sha-waive': return item.kind === 'pr' ? null : { url: '/api/repos/' + seg + '/items/' + n + '/sha-waiver', body: { waived: true } };
        case 'sha-restore': return item.kind === 'pr' ? null : { url: '/api/repos/' + seg + '/items/' + n + '/sha-waiver', body: { waived: false } };
        case 'retry': return { url: '/api/repos/rescan', body: {}, once: true };
        case 'wf-dispatch': return { url: '/api/workflows/dispatch', body: { repo: item.repo, number: n } };
        case 'needs-human': return { url: '/api/review/pipeline/' + seg + '/' + n + '/send-to-human', body: { reason: payload.comment || ('flagged from the activity monitor for ' + stageTrackerRefOf(item)) } };
        case 'accept-triage': return item.kind === 'pr' ? null : { url: '/api/repos/' + seg + '/items/' + n + '/accept-triage', body: {} };
        case 'claim:release': return item.kind !== 'issue' ? null : { url: '/api/claims/' + seg + '/' + n, method: 'DELETE', body: { force: true, reason: String(payload.comment || '').trim() } };
        case 'blocker:handoff': return item.kind === 'pr' ? null : { url: '/api/repos/' + seg + '/items/' + n + '/blocker/handoff', body: {} };
        case 'blocker:recheck': return item.kind === 'pr' ? null : { url: '/api/repos/' + seg + '/items/' + n + '/blocker/recheck', body: {} };
        case 'blocker:close-partial': return item.kind === 'pr' ? null : { url: '/api/repos/' + seg + '/items/' + n + '/blocker/close-partial', body: { comment: payload.comment || '' } };
        case 'decide:close-deferred': return item.kind !== 'pr' ? null : { url: '/api/repos/' + seg + '/items/' + n + '/decision', body: { decision: 'close-wontfix', comment: payload.comment || '', type: 'pr' } };
        case 'decide:close-issue': return item.kind !== 'issue' || String(item.state || '').toLowerCase() === 'closed' ? null : { url: '/api/repos/' + seg + '/items/' + n + '/decision', body: { decision: 'close-issue', comment: payload.comment || '', type: 'issue' } };
        case 'decide:release-filed-for-help': {
          // On a PR row the release acts on the issue its park names.
          const issue = type === 'pr' ? Number(item.filed_for_help_issue) || 0 : 0;
          if (type === 'pr' && !issue) return null;
          const body = { decision: 'release-filed-for-help', comment: payload.comment || '', type };
          if (issue) body.issue = issue;
          return { url: '/api/repos/' + seg + '/items/' + n + '/decision', body };
        }
      }
      if (id === 'decide:delegate' || id === 'decide:delegate:rerun') {
        const body = { type, reason: item.reason || '', caption: item.caption || '', sentinel_reason: item.sentinel_reason || '' };
        // Re-run skips the "already recorded" dedup on a stuck decision.
        if (id === 'decide:delegate:rerun') body.force = true;
        if (payload.chosen) body.chosen = payload.chosen;
        // The head keys the server's plan cache: a push is a fresh plan.
        if (item.head) body.head = String(item.head);
        return { url: '/api/repos/' + seg + '/items/' + n + '/decide-delegated', body, poll: true };
      }
      if (id === 'decide:delegate-all') {
        // The issue's open nested PRs by number: the server decides each
        // one and answers with `items` (one outcome per PR) + a summary.
        const prs = stageTrackerNestedOpenPRs(item).map(p => p.number);
        if (type !== 'issue' || prs.length < STAGE_TRACKER_DELEGATE_ALL_MIN) return null;
        return { url: '/api/repos/' + seg + '/items/' + n + '/decide-delegated', body: { type, prs, reason: item.reason || '', caption: item.caption || '', sentinel_reason: item.sentinel_reason || '' }, poll: true };
      }
      if (id === 'decide:adopt-now') {
        return { url: '/api/repos/' + seg + '/items/' + n + '/decision', body: { decision: 'adopt', force: true, comment: payload.comment || '', type } };
      }
      if (stageTrackerActionBase(id) === 'decide:reroute') {
        const to = payload.to || stageTrackerRerouteTargetOf(id) || STAGE_TRACKER_REROUTE_ANY;
        return { url: '/api/repos/' + seg + '/items/' + n + '/decision', body: { decision: 'reroute', to, comment: payload.comment || '', type } };
      }
      // The human-gate verbs: Decide… and Request changes… are directions
      // (the "/hive decision …" carrier); Confirm safe clears the sentinel.
      if (id === 'gate:decide' || id === 'gate:request-changes') {
        return { url: '/api/repos/' + seg + '/items/' + n + '/decision', body: { decision: 'direction', comment: payload.comment || '', type } };
      }
      if (id === 'gate:confirm-sentinel') {
        return { url: '/api/repos/' + seg + '/items/' + n + '/sentinel-confirm', body: { comment: payload.comment || '', type } };
      }
      // A workflow model's reply verb: recorded as "/hive <verb>" on the
      // item — a parked issue or a pull request at one of the model's
      // states (hivecommons/hive#28667); the server checks the verb
      // against the bound model.
      const modelVerb = typeof stageTrackerModelReplyVerb === 'function' ? stageTrackerModelReplyVerb(id) : '';
      if (modelVerb) {
        return { url: '/api/repos/' + seg + '/items/' + n + '/decision', body: { decision: 'model-reply', reply: modelVerb, comment: payload.comment || '', type } };
      }
      if (id.indexOf('decide:') === 0) {
        const body = { decision: id.slice('decide:'.length), comment: payload.comment || '', type };
        if (payload.supersededBy) body.superseded_by = payload.supersededBy;
        if ((id === 'decide:merge-now' || id === 'decide:allow-ci' || id === 'decide:owner-will-do') && item.head) body.head = String(item.head);
        if (payload.chosen) body.chosen = payload.chosen;
        return { url: '/api/repos/' + seg + '/items/' + n + '/decision', body };
      }
      return null;
    }
    // Pure: one line for the result toast. A bulk Accept triage sums up as
    // "Accepted 4 issues" (the per-row toasts carry the rest).
    function stageTrackerActionSummary(label, results, id) {
      const n = results.length;
      const fails = results.filter(r => !r.ok);
      const ok = n - fails.length;
      let msg = label + ': ' + (id === 'decide:delegate' || id === 'decide:delegate-all' ? stageTrackerDelegateTally(results) : ok + '/' + n + ' done');
      if (id === 'accept-triage' && n > 1) msg = 'Accepted ' + ok + (fails.length ? ' of ' + n : '') + ' issue' + (ok === 1 && !fails.length ? '' : 's');
      const debounced = results.some(r => r.ok && r.data && (r.data.status === 'debounced' || r.data.status === 'in-progress'));
      if (debounced) msg += ' (a rescan is running or recently finished; results appear on refresh)';
      if (fails.length) {
        msg += '. Failed: ' + fails.slice(0, STAGE_TRACKER_MENU_FAIL_LINES).map(r => stageTrackerRefOf(r.item) + ' — ' + r.error).join('; ');
        if (fails.length > STAGE_TRACKER_MENU_FAIL_LINES) msg += '; +' + (fails.length - STAGE_TRACKER_MENU_FAIL_LINES) + ' more';
      }
      const decided = stageTrackerDelegatedSummary(results);
      if (decided) msg += '. ' + decided;
      return { msg, type: fails.length ? 'error' : 'success' };
    }
    // Pure: the delegate tally — "3 sent · 2 decided · 1 no-op[ · 1 failed]".
    // An issue decided per PR (`items`) counts each PR, not the issue.
    function stageTrackerDelegateTally(results) {
      let sent = 0, decided = 0, noop = 0, failed = 0, waiting = 0;
      const one = (ok, action, error) => { sent++; if (!ok || error) failed++; else if (action === STAGE_TRACKER_ACTION_DECIDING) waiting++; else if (action === STAGE_TRACKER_ACTION_NOOP) noop++; else decided++; };
      for (const r of results) {
        const subs = r && r.ok && r.data && Array.isArray(r.data.items) ? r.data.items : null;
        if (subs && subs.length) { for (const it of subs) one(true, it.result && it.result.action, it.error); continue; }
        one(!!r.ok, r.result ? r.result.action : (r.data && r.data.result ? r.data.result.action : ''), '');
      }
      return sent + ' sent · ' + decided + ' decided · ' + noop + ' no-op' + (waiting ? ' · ' + waiting + ' still deciding, check the row shortly' : '') + (failed ? ' · ' + failed + ' failed' : '');
    }
    // Pure: the per-PR outcomes of an issue decided per PR, as
    // {item, result} pairs for one toast each; [] when the job had none.
    function stageTrackerDelegatedSubResults(issue, data) {
      const subs = data && Array.isArray(data.items) ? data.items : [];
      return subs.map(it => {
        const n = Number(it.number) || 0;
        const key = stageTrackerItemKey({ repo: issue.repo, kind: 'pr', number: n });
        const item = stageTrackerItemByKey(_stageTracker, key) || { repo: issue.repo, kind: 'pr', number: n, url: '' };
        const result = it.error ? stageTrackerErrorResult('decide:delegate', item, it.error) : stageTrackerResultOf('decide:delegate', item, it);
        return { item, result };
      });
    }
    // Pure: one clause per delegated decision — "#12 approve (small-low-risk)",
    // with "kept for owner" when the hive only recommended.
    function stageTrackerDelegatedSummary(results) {
      const parts = [];
      for (const r of results) {
        const subs = r && r.ok && r.data && Array.isArray(r.data.items) ? r.data.items : [];
        for (const it of subs) {
          const sd = it.decision;
          if (sd) parts.push((r.item.repo || '') + '#' + it.number + ' ' + (sd.verdict || '?') + (sd.rule ? ' (' + sd.rule + ')' : '') + (sd.keeps_park ? ' — kept for the owner' : ''));
          else if (it.error) parts.push((r.item.repo || '') + '#' + it.number + ' failed — ' + it.error);
        }
        const d = r && r.ok && r.data && r.data.decision;
        if (!d) continue;
        parts.push(stageTrackerRefOf(r.item) + ' ' + (d.verdict || '?') + (d.rule ? ' (' + d.rule + ')' : '') + (d.keeps_park ? ' — kept for the owner' : ''));
      }
      return parts.length ? 'Hive decided: ' + parts.slice(0, STAGE_TRACKER_MENU_FAIL_LINES).join('; ') + (parts.length > STAGE_TRACKER_MENU_FAIL_LINES ? '; +' + (parts.length - STAGE_TRACKER_MENU_FAIL_LINES) + ' more' : '') : '';
    }
    // Pure: whether a delegated-decision job has finished.
    function stageTrackerDelegatedDone(job) { return !!job && job.status !== 'running'; }
    // Poll a delegated-decision job until it ends (or the budget runs out);
    // resolves with the last job payload read.
    async function stageTrackerAwaitDelegated(url, job) {
      for (let i = 0; i < STAGE_TRACKER_DELEGATE_POLL_MAX && !stageTrackerDelegatedDone(job); i++) {
        await new Promise(res => setTimeout(res, STAGE_TRACKER_DELEGATE_POLL_MS));
        try {
          const r = await fetch(url);
          if (r.ok) job = await r.json();
        } catch (e) { /* keep polling */ }
      }
      return job;
    }
    function stageTrackerProgressToast(label, n) {
      const el = showToast('', 'info', true);
      const text = document.createTextNode('');
      if (el) el.appendChild(text);
      return {
        update(i, item) { text.nodeValue = label + ' ' + (i + 1) + '/' + n + ' — ' + stageTrackerRefOf(item) + '…'; },
        done(msg, type) { if (!msg) { if (el) dismissToast(el); return; } if (el) dismissToast(el, msg, type); else showToast(msg, type); },
      };
    }
    // Replace one item in the current tracker payload with fn(item) and
    // re-render, so the row reads its new state before the next fetch.
    function stageTrackerPatchItem(item, fn) {
      const d = _stageTracker;
      if (!d || !Array.isArray(d.items)) return;
      const key = stageTrackerItemKey(item);
      const i = d.items.findIndex(x => stageTrackerItemKey(x) === key);
      if (i < 0) return;
      d.items[i] = fn(d.items[i]);
      if (typeof renderStageTracker === 'function') renderStageTracker(d);
    }
    function stageTrackerAfterActions() {
      _stageTrackerEtag = '';
      _stageTrackerSig = '';
      fetchStageTracker();
      fetch('/api/status').then(r => r.json()).then(render).catch(() => {});
    }
    // The body the hosted gateway substitutes for a 502/503 it intercepted
    // (deploy/k8s/error-pages.yaml): it never came from the hive.
    const STAGE_TRACKER_PLAN_GATEWAY_ERROR = 'hive unavailable';
    // Pure: the message a failed row action reports. The hive's own error
    // when it answered (the body of a 4xx — 403 "write permission
    // required", 424 "GitHub add hold label failed: … 422 …"), the bare
    // status when the body carried none. A 502–504 whose body is the
    // gateway's placeholder (or no JSON at all) is named as such: the hive
    // may well be up and its real reply was replaced on the way
    // (hivecommons/hive#17037), so "hive unavailable" alone misled.
    function stageTrackerActionError(status, data) {
      data = data || {};
      const gateway = status >= 502 && status <= 504 && (!data.error || data.error === STAGE_TRACKER_PLAN_GATEWAY_ERROR);
      if (gateway) return 'HTTP ' + status + ' from the gateway — the hive\'s reply was replaced (it may be restarting, or the gateway hid an upstream error); retry, and check the hive log if it persists';
      return data.error || ('HTTP ' + status);
    }
    // Run one action over the items in order, one request each (a hive-wide
    // one once), reporting progress and the per-row outcome.
    async function stageTrackerRunActions(items, id, payload, rows) {
      // A delegate on a head with a failing check is the author nudge, and
      // every toast and summary line reads that name.
      const nudge = items && items.length && typeof stageTrackerCINudgeOffered === 'function' && items.every(stageTrackerCINudgeOffered) ? ((typeof stageTrackerCIVerbLabel === 'function' ? stageTrackerCIVerbLabel(id, items[0]) : '')) : '';
      const label = nudge || stageTrackerActionLabel(id);
      const prog = stageTrackerProgressToast(label, items.length);
      const results = [];
      const once = {};
      const toasts = [];
      const pending = [];
      for (let i = 0; i < items.length; i++) {
        const it = items[i];
        prog.update(i, it);
        const req = stageTrackerActionRequest(it, id, payload);
        if (!req) { results.push({ item: it, ok: false, error: 'not applicable' }); continue; }
        if (req.once && once[req.url]) { results.push({ item: it, ok: true, data: once[req.url] }); continue; }
        // The clicked row and the item acted on (a nested PR for an issue
        // row's decision) both read "acting…" from the first byte sent.
        const keys = stageTrackerPendingKeys(it, rows);
        const pend = stageTrackerSetPending(keys, stageTrackerActingCaption(id, it));
        pending.push(pend);
        if (typeof stageTrackerDecisionMark === 'function' && stageTrackerDecisionMark(id, keys, pend.caption)) pend.marked = keys;
        stageTrackerClearActionFailure(it);
        try {
          let r = await fetch(req.url, { method: req.method || 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(req.body) });
          let data = await r.json().catch(() => ({}));
          // An open change request (hivecommons/hive#20067): the server
          // names it first; the decision proceeds only with a reason the
          // operator types, which the hive audits.
          if (r.status === 409 && data && data.needs_override_reason === true && typeof hivePrompt === 'function') {
            const reason = await hivePrompt({ title: 'Open change request on ' + stageTrackerRefOf(it), label: data.error || 'This pull request has an open change request.', placeholder: 'Reason for proceeding anyway', confirmLabel: 'Override and continue', validate: v => v ? true : 'A reason is required to override.' });
            if (!reason) throw new Error(data.error || 'open change request');
            r = await fetch(req.url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(Object.assign({}, req.body, { override_reason: reason, override_review_ids: (data.change_requests || []).map(c => c.review_id) })) });
            data = await r.json().catch(() => ({}));
          }
          if (!r.ok) throw new Error(stageTrackerActionError(r.status, data));
          // The hive-wide rescan answers 202 and runs in the background: wait
          // for it to settle so a scan that fails after the 202 is a failure here too.
          if (id === 'retry' && typeof reposRescanSettle === 'function') data = await reposRescanSettle(data, {});
          if (id === 'accept-triage' && data.ok !== true) throw new Error(data.error || 'The server did not confirm the triage handoff');
          if (id === 'claim:release' && data.released !== true) throw new Error(data.error || 'Nobody holds a claim on this issue now');
          if (id === 'decide:close-issue' && data.status !== 'closed' && data.status !== 'refused') throw new Error(data.error || 'The server did not confirm that the issue closed');
          if (data.minStatusSeq != null) _statusSeqFloor = Math.max(_statusSeqFloor || 0, Number(data.minStatusSeq) || 0);
          if (req.poll && !stageTrackerDelegatedDone(data)) {
            showToast('Hive is deciding ' + stageTrackerRefOf(it) + '…', 'info');
            data = await stageTrackerAwaitDelegated(req.url, data);
          }
          if (req.poll) {
            if (!stageTrackerDelegatedDone(data)) throw Object.assign(new Error('still deciding — check the row shortly'), { deciding: true });
            if (data.status === 'failed') throw new Error(data.error || 'the hive could not decide');
          }
          if (req.once) once[req.url] = data;
          if (id === 'accept-triage') stageTrackerPatchItem(it, stageTrackerTriageAccepted);
          const result = stageTrackerResultOf(id, it, data);
          results.push({ item: it, ok: true, data, result });
          // A follow is this viewer's own state, not the item's: flip it and
          // repaint so the eye badge and the ⋯ entry agree at once (#25219).
          if (result.action === 'watched' || result.action === 'unwatched') {
            stageTrackerSetWatched(it, result.action === 'watched');
            if (typeof renderStageTracker === 'function' && _stageTracker) renderStageTracker(_stageTracker);
          }
          // No change → nothing to wait for; otherwise the row keeps
          // acting until the tracker reports the target's new state.
          // An approval is recorded the moment the server answers; the
          // row's next state (the gate, or "Rebasing · attempt n/2") is
          // the tracker's to show, so "Approving…" must not linger beside
          // the ✓ waiting for it (#15103).
          if (result.action === 'refused') stageTrackerNoteActionFailure(it, id, result.outcome || 'refused');
          // The hive will not carry it out, or left the choice to a person:
          // stop, and let the chevron's hover say what is owed.
          if (pend.marked && ((result.action === STAGE_TRACKER_ACTION_NOOP && !(typeof STAGE_TRACKER_DECISION_VERB_RE !== 'undefined' && STAGE_TRACKER_DECISION_VERB_RE.test(String(id)))) || result.action === 'recommended' || result.action === 'refused' || result.action === STAGE_TRACKER_ACTION_NO_EFFECT)) stageTrackerDecisionQuiet(keys, result.action === STAGE_TRACKER_ACTION_NOOP ? '' : (result.next || result.outcome));
          if (result.action === STAGE_TRACKER_ACTION_NOOP || result.action === STAGE_TRACKER_ACTION_NO_EFFECT || result.action === 'refused' || result.action === 'approved' || result.action === 'watched' || result.action === 'unwatched' || result.action === 'dispatched' || (pend.marked && result.action === 'recommended')) stageTrackerClearPending(pend);
          else {
            if (typeof stageTrackerDecidePending === 'function') stageTrackerDecidePending(pend, result, stageTrackerItemByKey(_stageTracker, stageTrackerTargetKey(result.target)));
            // Closed / merged: the terminal caption stays on the chevron
            // until the row leaves the list on the next tracker poll.
            const terminal = stageTrackerTerminalCaption(result);
            if (terminal) { pend.caption = terminal; pend.decided = true; pend.terminal = true; }
            stageTrackerArmPending(pend, result.target);
          }
          if (result.action !== STAGE_TRACKER_ACTION_NOOP && result.action !== STAGE_TRACKER_ACTION_NO_EFFECT && typeof stageTrackerNoteOwnerEvent === 'function') stageTrackerNoteOwnerEvent(stageTrackerTargetKey(result.target) || stageTrackerItemKey(it), STAGE_TRACKER_ACTION_WORDS[result.action] || stageTrackerActionLabel(id));
          if (items.length <= STAGE_TRACKER_RESULT_TOAST_MAX) toasts.push(stageTrackerResultToast(result, it, { id, rowRef: stageTrackerRefOf(it) }));
          // An issue decided per PR: one toast per PR as well, each on its
          // own sub-row (hivecommons/hive#15009).
          for (const sub of stageTrackerDelegatedSubResults(it, data)) {
            if (sub.result.action !== STAGE_TRACKER_ACTION_NOOP && sub.result.action !== 'error') { const sp = stageTrackerSetPending([stageTrackerItemKey(sub.item)], stageTrackerActingCaption('decide:delegate')); pending.push(sp); if (typeof stageTrackerDecisionMark === 'function' && stageTrackerDecisionMark('decide:delegate', sp.keys, sp.caption)) sp.marked = sp.keys; if (typeof stageTrackerDecidePending === 'function') stageTrackerDecidePending(sp, sub.result, sub.item); stageTrackerArmPending(sp, sub.result.target); }
            if (items.length <= STAGE_TRACKER_RESULT_TOAST_MAX) toasts.push(stageTrackerResultToast(sub.result, sub.item, { id: 'decide:delegate', rowRef: stageTrackerRefOf(sub.item) }));
          }
        } catch (e) {
          const error = e && e.message ? e.message : 'network error';
          // Still deciding is not a failure: the row keeps waiting, and
          // nothing on it or in a toast says it failed.
          if (e && e.deciding) {
            results.push({ item: it, ok: true, data: {}, result: { action: STAGE_TRACKER_ACTION_DECIDING } });
            stageTrackerClearPending(pend);
            continue;
          }
          results.push({ item: it, ok: false, error });
          if (pend.marked) stageTrackerDecisionUnmark(keys);
          stageTrackerClearPending(pend);
          stageTrackerNoteActionFailure(it, id, stageTrackerActionLabel(id) + ' failed: ' + error);
          if (items.length <= STAGE_TRACKER_RESULT_TOAST_MAX) toasts.push(stageTrackerResultToast(stageTrackerErrorResult(id, it, error), it, { id, rowRef: stageTrackerRefOf(it) }));
        }
      }
      const sum = stageTrackerActionSummary(label, results, id);
      // One item that succeeded: its result toast says it all. A batch or
      // a failure keeps the summary line beside the per-item toasts.
      // The Simple view's one line is the result toast, failed or not.
      const simple = typeof stageTrackerSimpleOn === 'function' && stageTrackerSimpleOn();
      if (toasts.length === 1 && results.length === 1 && (results[0].ok || simple)) prog.done(null); else prog.done(sum.msg, sum.type);
      stageTrackerAfterActions();
      results.toasts = toasts;
      results.pending = pending;
      return results;
    }
    // What an action needs from the operator first (in-app dialogs only);
    // null = cancelled.
    // Pure: the other open PRs in the same repos as items, newest first, as
    // datalist options for the "superseded by" picker.
    function stageTrackerSupersederOptions(d, items) {
      const repos = {};
      const skip = {};
      for (const it of items) { repos[it.repo] = true; skip[stageTrackerItemKey(it)] = true; }
      const out = [];
      const seen = {};
      const add = pr => {
        const k = stageTrackerItemKey(pr);
        if (skip[k] || seen[k] || !repos[pr.repo]) return;
        seen[k] = true;
        out.push({ value: pr.repo + '#' + pr.number, label: (pr.title || '').slice(0, 80) });
      };
      for (const it of ((d && d.items) || [])) {
        if (it.kind === 'pr') add(it);
        for (const lp of (Array.isArray(it.linked_prs) ? it.linked_prs : [])) add({ repo: it.repo, number: lp.number, kind: 'pr', title: lp.title || '' });
      }
      return out.sort((a, b) => Number(b.value.split('#')[1]) - Number(a.value.split('#')[1]));
    }
    // Pure: the pre-filled winner for "Close as superseded by": the merged
    // PR the supersession sweep already detected on the row (its closer —
    // #15303 sat superseded by #15304 with the field empty), else, for a
    // nested PR with exactly one open sibling under the same issue (two PRs
    // for one issue), that sibling; '' when neither is known. A closer in
    // another repo is only named when the sweep spelt it owner/repo.
    function stageTrackerSupersederDefault(items) {
      const one = Array.isArray(items) && items.length === 1 ? items[0] : null;
      if (!one) return '';
      const sup = one.superseded && typeof one.superseded === 'object' ? one.superseded : null;
      const closer = sup ? Number(sup.closer_pr) || 0 : 0;
      if (closer) {
        const cr = String(sup.closer_repo || '');
        return (cr.indexOf('/') >= 0 ? cr : String(one.repo || '')) + '#' + closer;
      }
      if (Array.isArray(one.siblings) && one.siblings.length === 1) return one.repo + '#' + one.siblings[0];
      return '';
    }
    // Pure: validates a "superseded by" reference; "" is allowed (no winner named).
    function stageTrackerSupersederValid(s, items) {
      s = String(s || '').trim();
      if (!s) return true;
      const m = s.match(/^(?:https?:\/\/[^\/]+\/([^\/#]+\/[^\/#]+)\/(?:pull|issues)\/(\d+)\/?|(?:([^\/#\s]+\/[^\/#\s]+))?#?(\d+))$/);
      if (!m) return 'Enter a PR number, owner/repo#number or a GitHub PR URL';
      const repo = m[1] || m[3] || (items[0] && items[0].repo) || '';
      const n = Number(m[2] || m[4]);
      for (const it of items) if (it.repo === repo && Number(it.number) === n) return 'A pull request cannot supersede itself';
      return true;
    }
    // Pure: the sentinel preface for a Decide… dialog — one line per
    // flagged PR, so the operator reads the security reason before
    // choosing Approve; '' when nothing in items is flagged.
    function stageTrackerSentinelPreface(items) {
      return (items || []).filter(stageTrackerSentinelAlertOpen).map(it => '⚠ ' + stageTrackerRefOf(it) + ' — ' + stageTrackerSentinelTipWithPaths(it)).join('\n');
    }
    // Every confirm a row action raises can be opted out of per browser,
    // per action id (the dialog's "Don't ask again for this action" box;
    // the tracker's ⚙ settings → Confirmations → Reset confirmations turns
    // them all back on). A skipped confirm runs the action at once; what the
    // dialog would have said — notably a sentinel ⚠ line, which is per head
    // — still reaches the owner in the persistent result toast. Prompts
    // whose input is required (a direction, the superseding PR) cannot be
    // skipped; optional-comment prompts can, and then post without a comment.
    const STAGE_TRACKER_CONFIRM_KEY_PREFIX = 'hive.tracker.confirm.';
    const STAGE_TRACKER_CONFIRM_SKIP = 'skip';
    const STAGE_TRACKER_CONFIRM_CHECK_LABEL = 'Don\'t ask again for this action';
    const STAGE_TRACKER_DELEGATE_EXPLANATION = 'It records a "/hive decision" (or a recommendation when the question is the hive\'s own policy), lifts the park and stamps an audit marker. Rails: it never merges, never acts on a held item, never grants secrets or permissions, and leaves the sentinel label to a person.';
    function stageTrackerConfirmSkipped(id) {
      try { return localStorage.getItem(STAGE_TRACKER_CONFIRM_KEY_PREFIX + id) === STAGE_TRACKER_CONFIRM_SKIP; } catch { return false; }
    }
    function stageTrackerSetConfirmSkip(id, skip) {
      try { if (skip) localStorage.setItem(STAGE_TRACKER_CONFIRM_KEY_PREFIX + id, STAGE_TRACKER_CONFIRM_SKIP); else localStorage.removeItem(STAGE_TRACKER_CONFIRM_KEY_PREFIX + id); } catch {}
      return !!skip;
    }
    // The action ids whose confirm is skipped in this browser, in menu order.
    function stageTrackerSkippedConfirms() {
      return Object.keys(STAGE_TRACKER_ACTION_LABELS).filter(stageTrackerConfirmSkipped);
    }
    function stageTrackerResetConfirms() {
      const n = stageTrackerSkippedConfirms().length;
      for (const id of Object.keys(STAGE_TRACKER_ACTION_LABELS)) stageTrackerSetConfirmSkip(id, false);
      if (typeof stageTrackerRenderSettings === 'function') stageTrackerRenderSettings();
      if (typeof showToast === 'function') showToast(n ? 'Row actions ask again before they run (' + n + ' reset)' : 'No confirmations were skipped', 'success');
      return n;
    }
    // Pure: the hiveConfirm / hivePrompt config for a skippable ask — the
    // opt-out checkbox is added unless the input is required.
    function stageTrackerAskConfig(cfg, required) {
      return required ? cfg : Object.assign({}, cfg, { check: { label: STAGE_TRACKER_CONFIRM_CHECK_LABEL } });
    }
    // A yes/no dialog (kind: confirm) or an optional text dialog (kind: prompt) that
    // honours the per-action opt-out. Resolves true / the entered text, ''
    // for a skipped prompt, or null when cancelled.
    async function stageTrackerAsk(id, kind, cfg) {
      if (stageTrackerConfirmSkipped(id)) return kind === 'prompt' ? '' : true;
      const res = kind === 'prompt' ? await hivePrompt(stageTrackerAskConfig(cfg, false)) : await hiveConfirm(stageTrackerAskConfig(cfg, false));
      if (res == null || res === false) return null;
      if (res && typeof res === 'object' && res.checked) { stageTrackerSetConfirmSkip(id, true); if (typeof stageTrackerRenderSettings === 'function') stageTrackerRenderSettings(); }
      return kind === 'prompt' ? (res && typeof res === 'object' ? res.value : res) : true;
    }
    // Pure: the Let hive decide confirm — the sentinel ⚠ line(s) first, the
    // question, then the owner-delegate explanation.
    function stageTrackerDelegateConfirm(items) {
      const refs = (items || []).map(stageTrackerRefOf).join(', ');
      const sentinel = stageTrackerSentinelPreface(items);
      // A head with a check actually failing is not decided: the one action
      // is the nudge to its author, and the dialog says that, not "Let hive
      // decide".
      const list = (items || []).filter(Boolean);
      if (list.length && typeof stageTrackerCINudgeOffered === 'function' && list.every(stageTrackerCINudgeOffered)) {
        const failing = typeof stageTrackerCIFailingWord === 'function' ? stageTrackerCIFailingWord(list[0]) : '';
        return {
          title: (typeof stageTrackerCIVerbLabel === 'function' ? stageTrackerCIVerbLabel('decide:delegate', list[0]) : '') || 'Ask author to fix CI',
          message: (sentinel ? sentinel + '\n\n' : '') + 'Ask the author of ' + refs + ' to make CI green? The hive posts one instruction on the PR — make the failing checks pass' + failing + ' — and nothing else: nothing is approved, merged, or re-authored. Merge stays with you once the checks pass.',
          confirmLabel: (typeof stageTrackerCIVerbLabel === 'function' ? stageTrackerCIVerbLabel('decide:delegate', list[0]) : '') || 'Ask author to fix CI',
          danger: !!sentinel,
        };
      }
      // A sentinel hold on a red head keeps the delegate decision, but the
      // dialog still says CI is red (the server's popover consequence and
      // the verb hover do too): nothing is approved or merged on that head.
      const ciRed = list.length && typeof stageTrackerCIGateState === 'function' && list.every(it => stageTrackerCIGateState(it) === 'red');
      const ciWhyRed = ciRed && typeof stageTrackerCIWhyRed === 'function' ? stageTrackerCIWhyRed(list[0]).trim() : '';
      return { title: 'Let hive decide', message: (sentinel ? sentinel + '\n\n' : '') + (ciWhyRed ? ciWhyRed + '\n\n' : '') + 'Let the hive decide ' + refs + ' as the owner\'s delegate, under the owner-delegate policy? ' + STAGE_TRACKER_DELEGATE_EXPLANATION, confirmLabel: 'Let hive decide', danger: !!sentinel };
    }
    // The "Let hive decide" preview (hivecommons/hive#15126), redesigned on
    // operator feedback from hive's own spoke (the dialog for
    // hivecommons/hive#15332: "yikes - this is a mess … this needs to be
    // exceedingly simple to understand and act on"). Budget: title + one
    // subject line; ONE decision sentence; ONE why line; at most two
    // "then" items; everything else — the sentinel finding, the rails, the
    // rungs ruled out — behind a single collapsed Details. Two buttons,
    // [Cancel] [Let hive do that]; the merge button — "Approve and let hive
    // merge" (queue-merge), or "Merge PR…" when the hive
    // would approve anyway — only when the plan says the head is mergeable
    // as it is.
    const STAGE_TRACKER_PLAN_BUTTON_DELEGATE = 'Let hive do that';
    const STAGE_TRACKER_PLAN_BUTTON_MERGE = 'Approve and let hive merge';
    const STAGE_TRACKER_PLAN_MERGE_ACTIONS = ['decide:queue-merge', 'decide:merge-now'];
    const STAGE_TRACKER_PLAN_TITLE = 'Let hive decide';
    const STAGE_TRACKER_PLAN_EYEBROW = 'Hive would';
    // A step the hive cannot take: the dialog names it and its button does it.
    const STAGE_TRACKER_PLAN_EYEBROW_CANNOT = 'Hive cannot do this; you need to';
    // Owner steps that run as they are; the click in the dialog confirmed
    // them. A direction needs its words, so it and the rest open a dialog.
    const STAGE_TRACKER_PLAN_DIRECT_ACTIONS = ['decide:approve', 'decide:close-wontfix', 'decide:owner-will-do', 'decide:give-back-to-agents', 'release'];
    const STAGE_TRACKER_PLAN_NEXT_MAX = 2;
    // Rendered size of a Clanker face in the preview, in CSS pixels. Same
    // visual language as the activity monitor's rows (13px) but a touch larger:
    // the dialog is a deliberate read, not a dense row.
    const STAGE_TRACKER_PLAN_ACTOR_PX = 20;
    const STAGE_TRACKER_PLAN_RAILS = 'Rails: never merges, never touches held items, never grants secrets; the sentinel label stays with a person.';
    const STAGE_TRACKER_PLAN_MERGE_WHY = 'Not mergeable as it is';
    // Pure: the decision sentence without a stale "Hive would:" prefix —
    // the eyebrow says it once (the duplicated prefix of #15332's dialog).
    function stageTrackerPlanSentence(pl) {
      let text = String(pl.summary || pl.would || 'decide it').trim().replace(/^(hive would:\s*)+/i, '');
      if (!text) text = 'decide it';
      text = text.charAt(0).toUpperCase() + text.slice(1);
      return /[.!?]$/.test(text) ? text : text + '.';
    }
    // Pure: one view model for every decision the preview can show — a
    // PR or an issue; direction, adopt, close, approve, recommend-only.
    //   { title, subject, finding, decisions: [{ ref, sentence, why, unchecked, next[], saw[], rule, rationale }],
    //     ruledOut[], rails, mergeable, mergeWhy, mergeAction, mergeLabel, danger }
    // saw is the plan's "What hive saw" facts ({label, value, state}); rule
    // and rationale are the rule that decided and its whole reason. All three
    // sit under Details, so the visible budget is unchanged.
    // The finding is the row's sentinel preface, or, when the row predates
    // the alert, the plan's own sentinel_finding: the danger
    // primary follows the server's sentinel label either way.
    // Pure: the contributors the server could prove touched this item, in the
    // order it sent them (newest first). A malformed entry is dropped rather
    // than drawn as an empty face.
    function stageTrackerPlanClankers(pl) {
      const list = pl && Array.isArray(pl.clankers) ? pl.clankers : [];
      return list.filter(a => a && typeof a === 'object' && (a.login || a.initials)).map(a => ({
        login: String(a.login || ''),
        contributorId: String(a.contributorId || ''),
        initials: String(a.initials || ''),
        role: String(a.role || ''),
        action: String(a.action || ''),
        head: String(a.head || ''),
        at: String(a.at || ''),
        count: Number(a.count) || 0,
      }));
    }
    // "security · reviewed · head abc1234 · 3 actions"
    function stageTrackerPlanActorFacts(a) {
      const facts = [];
      if (a.role) facts.push(a.role);
      if (a.action) facts.push(a.action);
      if (a.head) facts.push('head ' + a.head);
      if (a.count > 1) facts.push(a.count + ' actions');
      return facts;
    }
    // The hover: who, their relay identity, then the role and the LAST action
    // they took, so five perspectives from one person stay one face while still
    // naming what that face did.
    function stageTrackerPlanActorTitle(a) {
      const facts = stageTrackerPlanActorFacts(a);
      // The shared actor card (actor-card.js) when it is on the page, so these
      // faces open the same hover as every other avatar. Guarded: this branch
      // and the card PR land independently, and the sentence below is the
      // correct fallback until both are in.
      const cardFn = typeof window !== 'undefined' ? window.actorCardText : null;
      if (typeof cardFn === 'function') {
        const card = cardFn({
          kind: 'clanker',
          login: a.login,
          id: a.contributorId,
          role: a.role,
          extra: facts.filter(f => f !== a.role).join(' · '),
        });
        if (card) return card;
      }
      const who = a.login || a.initials;
      return who + (a.contributorId ? ' (' + a.contributorId + ')' : '') + (facts.length ? ' · ' + facts.join(' · ') : '');
    }
    // The accessible name of a face: the image has an empty alt and the
    // initials are aria-hidden, so the li itself names who and in what role.
    function stageTrackerPlanActorLabel(a) {
      const who = a.login || a.initials || '?';
      return a.role ? who + ', ' + a.role : who;
    }
    // A face: the contributor's avatar only when the hive resolved BOTH a login
    // and that login's contributor id. An unresolved actor has no URL to ask
    // for, so it gets an initials tile instead - never a broken image.
    function stageTrackerPlanActorFace(a, esc) {
      const px = STAGE_TRACKER_PLAN_ACTOR_PX;
      if (a.login && a.contributorId && typeof ghAvatarURL === 'function' && typeof avatarImg === 'function') {
        return avatarImg(ghAvatarURL(a.login, px * 2), px, 'flex:0 0 auto');
      }
      const initials = a.initials || String(a.login || '').slice(0, 2).toUpperCase() || '?';
      return '<span class="ham-plan-actor-initials" aria-hidden="true">' + esc(initials) + '</span>';
    }
    function stageTrackerPlanClankersHtml(list, esc) {
      if (!Array.isArray(list) || !list.length) return '';
      return '<div class="ham-plan-actors-block">'
        + '<div class="ham-plan-label">Who has been on this' + (list.length > 1 ? ' (' + list.length + ')' : '') + '</div>'
        + '<ul class="ham-plan-actors" aria-label="Who has been on this item">'
        + list.map(a => '<li class="ham-plan-actor" title="' + esc(stageTrackerPlanActorTitle(a)) + '" aria-label="' + esc(stageTrackerPlanActorLabel(a)) + '">'
          + stageTrackerPlanActorFace(a, esc)
          + (a.role || a.action ? '<span class="ham-plan-actor-role">' + esc(a.role || a.action) + '</span>' : '')
          + '</li>').join('')
        + '</ul></div>';
    }

    // Pure: the plan with the row's line from the adjudicator beside it. The
    // page adds it: the server's plan never reads the adjudicator.
    function stageTrackerPlanWithAdjudicator(plan, item) {
      return plan && item && item.adjudicator_says ? Object.assign({}, plan, { adjudicator_says: item.adjudicator_says }) : plan;
    }
    function stageTrackerDelegatePlanView(plans, sentinel, copy) {
      plans = plans || [];
      copy = copy || {};
      const finding = sentinel || plans.filter(pl => pl && pl.sentinel_alert).map(pl => '⚠ ' + (pl.ref || ('#' + pl.number)) + ' — ' + String(pl.sentinel_finding || STAGE_TRACKER_SENTINEL_TIP)).join('\n');
      // One item: "repo#N · title"; a batch names each item on its own
      // block instead, so no reference is printed twice.
      let subject = plans.length + ' items';
      if (plans.length === 1) {
        subject = plans[0].ref || ('#' + plans[0].number);
        // The subject names the decision in full: never cut the title the
        // operator is deciding on (the dialog wraps it, the phone sheet
        // scrolls) — a mid-word "…" hid what was at stake.
        if (plans[0].title) subject += ' · ' + plans[0].title;
      }
      const decisions = plans.map(pl => ({
        ref: pl.ref || ('#' + pl.number),
        cannot: !!pl.cannot,
        sentence: stageTrackerPlanSentence(pl),
        why: pl.why ? String(pl.why).trim() : '',
        adjudicator: pl.adjudicator_says ? String(pl.adjudicator_says).trim() : '',
        question: pl.question ? String(pl.question).trim() : '',
        choices: (pl.choices || []).filter(c => c && c.text).map(c => ({ text: String(c.text), recommended: !!c.recommended, evidence: c.recommended && c.evidence ? String(c.evidence) : '' })),
        unchecked: pl.unchecked ? String(pl.unchecked).trim() : '',
        next: (pl.consequences || []).slice(0, STAGE_TRACKER_PLAN_NEXT_MAX).map(String),
        saw: (pl.saw || []).filter(f => f && f.label).map(f => ({ label: String(f.label), value: String(f.value || ''), state: f.state === 'ok' || f.state === 'blocks' ? f.state : 'info' })),
        rule: pl.rule_plain ? String(pl.rule_plain).trim() : '',
        rationale: pl.rationale ? String(pl.rationale).trim() : '',
      }));
      // Each ruled-out option with the fact that ruled it out ("Approve as
      // it is — CI not green"); the ladder's raw "rung: reason" when the
      // plan predates why_not.
      const ruledOut = [].concat(...plans.map(pl => (pl.why_not && pl.why_not.length)
        ? pl.why_not.map(w => w.because ? w.option + ' — ' + w.because : w.option)
        : ((pl.ladder && pl.ladder.ruled_out) || [])));
      const mergeable = stageTrackerDelegatePlanMergeable(plans);
      const ownerAction = plans.length === 1 && plans[0].cannot && plans[0].owner_action && plans[0].owner_action.action ? plans[0].owner_action : null;
      // The other ways out of something only a person can do: hand it to an
      // agent, hold it, close without it (hivecommons/hive#27810).
      const ownerSteps = ownerAction ? (plans[0].alternatives || []).filter(a => a && a.action && a.enabled !== false && STAGE_TRACKER_PLAN_MERGE_ACTIONS.indexOf(a.action) < 0).map(a => ({ action: String(a.action), label: String(a.label || a.action) })) : [];
      return {
        title: copy.title || STAGE_TRACKER_PLAN_TITLE,
        primary: ownerAction ? ownerAction.label : (plans.length === 1 && plans[0].primary) || copy.primary || STAGE_TRACKER_PLAN_BUTTON_DELEGATE,
        ownerAction,
        ownerSteps,
        // The nudge is never a merge: no merge button rides beside it.
        nudge: !!copy.nudge,
        subject,
        finding,
        decisions,
        ruledOut,
        // Who the hive can prove touched this item. Only one item's history is
        // shown: a batch preview would have to name which face belongs to
        // which item, and the dialog's subject is the batch, not one PR.
        clankers: plans.length === 1 ? stageTrackerPlanClankers(plans[0]) : [],
        attempts: plans.length === 1 && Array.isArray(plans[0].attempts) ? plans[0].attempts : [],
        opened: (plans.length === 1 && plans[0].opened) || null,
        rails: STAGE_TRACKER_PLAN_RAILS,
        mergeable,
        mergeWhy: mergeable ? '' : (stageTrackerDelegatePlanMergeReason(plans) || STAGE_TRACKER_PLAN_MERGE_WHY),
        showMerge: !copy.nudge && stageTrackerDelegatePlanOffersMerge(plans),
        mergeAction: stageTrackerDelegatePlanMergeAction(plans),
        mergeLabel: stageTrackerDelegatePlanMergeLabel(plans),
        danger: !!finding,
      };
    }
    // Pure: the item's question and every way to answer it, the one the hive
    // recommends named with what that rests on (hivecommons/hive#27736). The
    // question is left out where the sentence above already states it.
    function stageTrackerPlanChoicesHtml(d, esc) {
      return (d.question && !d.sentence.includes(d.question) ? '<p class="ham-plan-why ham-plan-question"><span class="ham-plan-label">The question</span> ' + esc(d.question) + '</p>' : '')
        + '<div class="ham-plan-label">Your options</div><ul class="ham-plan-next">'
        + d.choices.map(c => '<li' + (c.recommended ? ' data-recommended="true"' : '') + '>' + esc(c.text)
          + (c.recommended ? ' <strong>(recommended)</strong>' : '')
          + (c.evidence ? '<br><span class="muted-xs">' + esc(c.evidence) + '</span>' : '') + '</li>').join('') + '</ul>';
    }
    // Pure: one owner-step button — a way out of something only a person can
    // do (hivecommons/hive#27810). The static dialog build and the preview's
    // re-wire share this one template, so the two cannot drift apart.
    function stageTrackerOwnerStepButtonHtml(s, esc) {
      return '<button type="button" class="hv-btn btn-secondary hive-dialog-btn ham-plan-owner-step" data-owner-step="' + esc(s.action) + '">' + esc(s.label) + '</button>';
    }
    // Pure: the dialog's inner HTML from the view model. The Details
    // disclosure is the only place the finding, the rails and the ruled-out
    // rungs appear; it is collapsed by default.
    function stageTrackerDelegatePlanHtml(view) {
      const esc = hiveDialogEscape;
      const blocks = view.decisions.map(d => {
        const multi = view.decisions.length > 1;
        return '<div class="ham-plan-decision">'
          + (multi ? '<div class="ham-plan-ref">' + esc(d.ref) + '</div>' : '')
          + '<div class="ham-plan-eyebrow">' + esc(d.cannot ? STAGE_TRACKER_PLAN_EYEBROW_CANNOT : STAGE_TRACKER_PLAN_EYEBROW) + '</div>'
          + '<p class="ham-plan-sentence">' + esc(d.sentence) + '</p>'
          + (d.why ? '<p class="ham-plan-why"><span class="ham-plan-label">Why</span> ' + esc(d.why) + '</p>' : '')
          + (d.adjudicator ? '<p class="ham-plan-why">' + esc(d.adjudicator) + '</p>' : '')
          + ((d.choices || []).length ? stageTrackerPlanChoicesHtml(d, esc) : '')
          + (d.unchecked ? '<p class="ham-plan-why ham-plan-unchecked">' + esc(d.unchecked) + '</p>' : '')
          + (d.next.length ? '<div class="ham-plan-label">Then</div><ol class="ham-plan-next">' + d.next.map(n => '<li>' + esc(n) + '</li>').join('') + '</ol>' : '')
          + '</div>';
      }).join('');
      // What hive saw: every fact the rules read, marked ✓ (does not hold it
      // back), ✗ (holds it back) or • (steers the decision); then the rule
      // that decided and its whole reason.
      const marks = { ok: ['✓', 'fine'], blocks: ['✗', 'holds it back'], info: ['•', ''] };
      const saw = view.decisions.map(d => {
        if (!d.saw.length && !d.rule && !d.rationale) return '';
        const multi = view.decisions.length > 1;
        return '<div class="ham-plan-saw-block">'
          + '<div class="ham-plan-label">What hive saw' + (multi ? ' · ' + esc(d.ref) : '') + '</div>'
          + (d.saw.length ? '<ul class="ham-plan-saw">' + d.saw.map(f => '<li class="ham-plan-fact" data-state="' + f.state + '"><span class="ham-plan-fact-mark" aria-hidden="true">' + marks[f.state][0] + '</span> <span class="ham-plan-fact-label">' + esc(f.label) + '</span> ' + esc(f.value) + (marks[f.state][1] ? '<span class="ham-plan-sr"> (' + marks[f.state][1] + ')</span>' : '') + '</li>').join('') + '</ul>' : '')
          + (d.rule ? '<p class="ham-plan-rule"><span class="ham-plan-label">Rule</span> ' + esc(d.rule) + '</p>' : '')
          + (d.rationale ? '<p class="ham-plan-rationale">' + esc(d.rationale) + '</p>' : '')
          + '</div>';
      }).filter(Boolean);
      const details = []
        .concat(view.finding ? ['<p class="ham-plan-finding">' + esc(view.finding) + '</p>'] : [])
        .concat(saw)
        .concat(view.ruledOut.length ? ['<div class="ham-plan-label">Why not the others</div><ul class="ham-plan-ruled-out">' + view.ruledOut.map(r => '<li>' + esc(r) + '</li>').join('') + '</ul>'] : [])
        .concat(['<p class="ham-plan-rails">' + esc(view.rails) + '</p>']);
      return '<div id="hive-dialog-title" class="hive-dialog-title">' + esc(view.title) + '</div>'
        + '<div class="ham-plan-subject" title="' + esc(view.subject) + '">' + esc(view.subject) + '</div>'
        + '<div class="hive-dialog-body ham-plan-body">' + blocks + stageTrackerPlanClankersHtml(view.clankers, esc) + (typeof stageTrackerProvenanceOpenedHtml === 'function' ? stageTrackerProvenanceOpenedHtml(view.opened, Date.now()) + stageTrackerProvenanceAttemptsHtml(view, Date.now()) : '') + '</div>'
        + '<details class="ham-plan-details" data-keep="decision-plan"><summary>Details</summary>' + details.join('') + '</details>'
        + '<div class="hive-dialog-buttons">'
        + '<button type="button" class="hv-btn btn-secondary hive-dialog-btn cancel">Cancel</button>'
        + (view.showMerge ? '<button type="button" class="hv-btn btn-secondary hive-dialog-btn ham-plan-merge"' + (view.mergeable ? '' : ' aria-disabled="true" disabled title="' + esc(view.mergeWhy) + '"') + '>' + esc(view.mergeLabel || STAGE_TRACKER_PLAN_BUTTON_MERGE) + '</button>' : '')
        + (view.ownerSteps || []).map(s => stageTrackerOwnerStepButtonHtml(s, esc)).join('')
        + '<button type="button" class="hv-btn ' + (view.danger ? 'btn-danger' : 'btn-primary') + ' hive-dialog-btn primary" data-initial-focus>' + esc(view.primary || STAGE_TRACKER_PLAN_BUTTON_DELEGATE) + '</button>'
        + '</div>';
    }
    // Pure: the preview's visible words — everything outside Details and
    // the buttons. Kept for the three-second budget test.
    function stageTrackerDelegatePlanVisibleText(html) {
      return String(html).replace(/<details[\s\S]*?<\/details>/g, ' ').replace(/<div class="hive-dialog-buttons">[\s\S]*$/, ' ').replace(/<[^>]+>/g, ' ').replace(/&[a-z]+;/g, ' ').replace(/\s+/g, ' ').trim();
    }
    // Pure: the merge alternative every plan shares — the lead queue-merge
    // ("Approve and let hive merge") when each plan lists it, else merge-now
    // ("Merge PR…", the one left when the hive would approve
    // anyway); '' when the plans disagree or list neither.
    function stageTrackerDelegatePlanMergeAction(plans) {
      for (const action of STAGE_TRACKER_PLAN_MERGE_ACTIONS) {
        if ((plans || []).length > 0 && plans.every(pl => (pl.alternatives || []).some(a => a.action === action))) return action;
      }
      return '';
    }
    // Pure: does the dialog offer a merge button at all — only when every
    // plan says the head is mergeable as it is (the ladder's
    // mergeable-as-is rung, or green and conflict-free without a ladder)
    // and they share a merge alternative.
    function stageTrackerDelegatePlanOffersMerge(plans) {
      return (plans || []).length > 0 && plans.every(pl => pl.mergeable_as_is === true) && stageTrackerDelegatePlanMergeAction(plans) !== '';
    }
    // Pure: the merge button's label — the shared alternative's own label.
    function stageTrackerDelegatePlanMergeLabel(plans) {
      const action = stageTrackerDelegatePlanMergeAction(plans);
      for (const pl of plans || []) for (const a of pl.alternatives || []) if (a.action === action && a.label) return a.label;
      return (action && STAGE_TRACKER_ACTION_LABELS[action]) || STAGE_TRACKER_PLAN_BUTTON_MERGE;
    }
    // Pure: can the merge button run — offered, and every plan lists the
    // shared merge alternative as enabled (merge rights).
    function stageTrackerDelegatePlanMergeable(plans) {
      const action = stageTrackerDelegatePlanMergeAction(plans);
      return stageTrackerDelegatePlanOffersMerge(plans) && plans.every(pl => (pl.alternatives || []).some(a => a.action === action && a.enabled !== false));
    }
    function stageTrackerDelegatePlanMergeReason(plans) {
      const action = stageTrackerDelegatePlanMergeAction(plans);
      for (const pl of plans || []) for (const a of pl.alternatives || []) if (a.action === action && a.enabled === false && a.reason_if_disabled) return a.reason_if_disabled;
      return '';
    }
    // The plan gathers the PR live from GitHub. Revealing a row's decision
    // options (the decision popover, the ⋯ menu, hovering or focusing its
    // Let hive decide button) prefetches it; the click takes the prefetched
    // answer when it is fresh, else asks again, which the server answers
    // from its own cache for as long as the board still shows the row
    // unchanged (hivecommons/hive#15773,
    // api_repo_item_decide_delegated_plan_cache.go).
    const STAGE_TRACKER_PLAN_PREFETCH_MS = 30000;
    const _stageTrackerPlanPrefetch = new Map();
    function stageTrackerPlanRequestKey(req) { return req.url + '/plan ' + JSON.stringify(req.body); }
    // Pure: why a plan failed, in the server's words. A 429 is GitHub's
    // rate limit and says when to retry: the server's message names the
    // time, else Retry-After does. 502/503 on a hosted hive are the
    // Ingress's own "hive unavailable" page, which may not be JSON.
    function stageTrackerDelegatePlanErrorText(status, data, retryAfter, nowMs) {
      const msg = data && typeof data.error === 'string' ? data.error.trim() : '';
      if (status === 429 && !/\d\d:\d\dZ/.test(msg)) {
        const secs = Number(retryAfter);
        const at = secs > 0 ? nowMs + secs * 1000 : Date.parse(retryAfter || '');
        const when = at > 0 ? '; retry after ' + new Date(Math.ceil(at / 60000) * 60000).toISOString().slice(11, 16) + 'Z' : '; retry in a minute';
        return (msg || 'GitHub rate limit reached') + when;
      }
      if (msg) return msg;
      return status === 502 || status === 503 ? 'hive unavailable' : 'HTTP ' + status;
    }
    async function stageTrackerPostDelegatePlan(item, req, prefetch) {
      try {
        const headers = { 'Content-Type': 'application/json' };
        if (prefetch) headers['X-Hive-Prefetch'] = '1';
        const r = await fetch(req.url + '/plan', { method: 'POST', headers, body: JSON.stringify(req.body) });
        const data = await r.json().catch(() => ({}));
        if (!r.ok) {
          // The server's structured failure, with the message the status
          // itself explains (a 429's retry time, the gateway's 502 page).
          const retryAfter = r.headers && r.headers.get ? r.headers.get('Retry-After') : '';
          return stageTrackerDelegatePlanFailure(item, r.status, Object.assign({}, data, { error: stageTrackerDelegatePlanErrorText(r.status, data, retryAfter, Date.now()) }));
        }
        return Object.assign({ ref: stageTrackerRefOf(item) + (typeof stageTrackerLineageClause === 'function' ? stageTrackerLineageClause(item) : '') }, data);
      } catch (e) { return stageTrackerDelegatePlanFailure(item, 0, { error: String(e && e.message || e), reason: 'network', retryable: true }); }
    }
    // Pure: one failed plan — the server's structured failure (reason,
    // hint, retryable, hive, attempts, elapsed_ms; delegatedPlanFailure in
    // api_repo_item_decide_delegated_plan.go) when it answered, else what
    // the transport said. A 502/503 whose body is the hosted gateway's
    // generic "hive unavailable" page (STAGE_TRACKER_PLAN_GATEWAY_ERROR)
    // never came from the hive at all.
    function stageTrackerDelegatePlanFailure(item, status, data) {
      data = data || {};
      const gateway = status >= 502 && status <= 504 && (!data.reason || data.error === STAGE_TRACKER_PLAN_GATEWAY_ERROR);
      return {
        ref: stageTrackerRefOf(item), number: item.number,
        error: data.error || ('HTTP ' + status),
        status,
        reason: gateway ? 'gateway' : (data.reason || (status ? 'http' : 'network')),
        retryable: gateway || data.retryable === true || (!data.reason && status === 0),
        hint: data.hint || '',
        hive: data.hive || '',
        attempts: data.attempts || 0,
        elapsed_ms: data.elapsed_ms || 0,
      };
    }
    // Fire-and-forget: one plan request per Let hive decide target of the
    // row, at most once per STAGE_TRACKER_PLAN_PREFETCH_MS. Returns how many
    // requests it started.
    function stageTrackerPrefetchDelegatePlan(item, nowMs) {
      if (!item) return 0;
      const now = typeof nowMs === 'number' ? nowMs : Date.now();
      for (const [k, v] of _stageTrackerPlanPrefetch) if (now - v.at >= STAGE_TRACKER_PLAN_PREFETCH_MS) _stageTrackerPlanPrefetch.delete(k);
      let n = 0;
      for (const t of stageTrackerDelegateTargets(item)) {
        const req = stageTrackerActionRequest(t, 'decide:delegate', {});
        if (!req) continue;
        const k = stageTrackerPlanRequestKey(req);
        if (_stageTrackerPlanPrefetch.has(k)) continue;
        _stageTrackerPlanPrefetch.set(k, { at: now, promise: stageTrackerPostDelegatePlan(t, req, true) });
        n++;
      }
      return n;
    }
    async function stageTrackerFetchDelegatePlan(item) {
      const req = stageTrackerActionRequest(item, 'decide:delegate', {});
      if (!req) return { ref: stageTrackerRefOf(item), number: item.number, error: 'no route' };
      // A prefetched answer serves one click; Retry always asks again.
      const k = stageTrackerPlanRequestKey(req);
      const hit = _stageTrackerPlanPrefetch.get(k);
      _stageTrackerPlanPrefetch.delete(k);
      if (hit && Date.now() - hit.at < STAGE_TRACKER_PLAN_PREFETCH_MS) {
        const pl = await hit.promise;
        if (pl && !pl.error) return pl;
      }
      // "Still reading" (reason slow) is the server's budget running out
      // with its gather still going: ask again, which joins that gather,
      // and say so in the open skeleton instead of failing the preview.
      let pl = await stageTrackerPostDelegatePlan(item, req, false);
      for (let i = 0; i < STAGE_TRACKER_PLAN_SLOW_RETRIES && pl && pl.reason === 'slow'; i++) {
        stageTrackerDelegatePlanSlowNotice();
        pl = await stageTrackerPostDelegatePlan(item, req, false);
      }
      return pl;
    }
    // The preview's server answers inside a budget (decisions.delegate.
    // preview_budget, 3s by default). When GitHub is slower than that the
    // answer is reason "slow" and the hive keeps reading: the dialog stays
    // on its skeleton, the caption changes to say what is going on, and the
    // request is repeated up to STAGE_TRACKER_PLAN_SLOW_RETRIES times before
    // the inline error with Retry takes over.
    const STAGE_TRACKER_PLAN_SLOW_RETRIES = 4;
    const STAGE_TRACKER_PLAN_SLOW_CAPTION = 'GitHub is answering slowly. The hive is still reading…';
    // Pure: the loading line once the preview is known to be slow.
    function stageTrackerDelegatePlanSlowHtml() {
      return '<span class="toast-spinner cue-acting-spin" aria-hidden="true"></span> ' + hiveDialogEscape(STAGE_TRACKER_PLAN_SLOW_CAPTION);
    }
    // Rewrites the loading line of every open preview skeleton; returns how
    // many it changed (0 when no preview is open, as for a prefetch).
    function stageTrackerDelegatePlanSlowNotice(root) {
      root = root || (typeof document !== 'undefined' ? document : null);
      if (!root || typeof root.querySelectorAll !== 'function') return 0;
      const lines = root.querySelectorAll('.ham-plan-skeleton .ham-plan-loading');
      let n = 0;
      for (const el of lines || []) { el.innerHTML = stageTrackerDelegatePlanSlowHtml(); n++; }
      return n;
    }
    // The preview opens at once as a skeleton (hivecommons/hive#15773):
    // the title, the subject the row already knows, "Asking the hive…" and
    // placeholder lines; Cancel works, Let hive do that waits for the plan.
    // The skeleton lines do not move under prefers-reduced-motion
    // (tracker.css). A failed plan reads inline with Retry, never a toast
    // over a dialog that already opened.
    const STAGE_TRACKER_PLAN_SKELETON_LINES = 3;
    const STAGE_TRACKER_PLAN_RETRY = 'Retry';
    const STAGE_TRACKER_PLAN_BUTTONS_OPEN = '<div class="hive-dialog-buttons">';
    // Pure: the title + subject + "Asking the hive…" skeleton body.
    function stageTrackerDelegatePlanSkeletonContent(subject, sentinel, caption, copy) {
      copy = copy || {};
      const esc = hiveDialogEscape;
      const lines = Array.from({ length: STAGE_TRACKER_PLAN_SKELETON_LINES }, () => '<span class="ham-plan-skeleton-line" aria-hidden="true"></span>').join('');
      return '<div id="hive-dialog-title" class="hive-dialog-title">' + esc(copy.title || STAGE_TRACKER_PLAN_TITLE) + '</div>'
        + '<div class="ham-plan-subject" title="' + esc(subject) + '">' + esc(subject) + '</div>'
        + '<div class="hive-dialog-body ham-plan-body ham-plan-skeleton" role="status" aria-live="polite">'
        + '<div class="ham-plan-eyebrow">' + esc(STAGE_TRACKER_PLAN_EYEBROW) + '</div>'
        + '<p class="ham-plan-loading"><span class="toast-spinner cue-acting-spin" aria-hidden="true"></span> ' + esc(caption || 'Asking the hive…') + '</p>'
        + lines + '</div>';
    }
    // Pure: the whole skeleton dialog — the content plus the buttons the
    // filled preview keeps: Cancel (focused, enabled), the merge button
    // (hidden until a plan offers it) and Let hive do that (disabled).
    // sheet (a phone, stageTrackerIsPhoneSheet) makes the content the
    // dialog's .modal-scroll body, so hiveWireDialog turns the preview into
    // the dashboard's full-screen sheet: ✕, the body the only scroller, the
    // buttons pinned to the bottom. Desktop keeps the centred dialog.
    function stageTrackerDelegatePlanSkeletonHtml(subject, sentinel, caption, sheet, copy) {
      const esc = hiveDialogEscape;
      copy = copy || {};
      return '<div class="ham-plan-content' + (sheet ? ' modal-scroll' : '') + '">' + stageTrackerDelegatePlanSkeletonContent(subject, sentinel, caption, copy) + '</div>'
        + STAGE_TRACKER_PLAN_BUTTONS_OPEN
        + '<button type="button" class="hv-btn btn-secondary hive-dialog-btn cancel" data-initial-focus>Cancel</button>'
        + '<button type="button" class="hv-btn btn-secondary hive-dialog-btn ham-plan-merge" hidden>' + esc(STAGE_TRACKER_PLAN_BUTTON_MERGE) + '</button>'
        + '<span class="ham-plan-owner-steps" hidden></span>'
        + '<button type="button" class="hv-btn ' + (sentinel ? 'btn-danger' : 'btn-primary') + ' hive-dialog-btn primary" disabled aria-disabled="true">' + esc(copy.primary || STAGE_TRACKER_PLAN_BUTTON_DELEGATE) + '</button>'
        + '</div>';
    }
    // Pure: the inline error that replaces the skeleton, with Retry. The
    // old one-liner — "Could not preview o/r#N (hive unavailable)" — told
    // the owner nothing (hivecommons/hive#16776: that message was a merged
    // PR once and a GitHub 500 the next time). Each failure now names the
    // hive that answered, says why in its own words, and the last line
    // says plainly that Let hive do that stays off until a preview loads —
    // the hive never records a decision it could not preview.
    const STAGE_TRACKER_PLAN_NO_PREVIEW_NO_DECISION = 'Let hive do that stays off until a preview loads — the hive never decides what it could not preview.';
    // Pure: which hive the failure came from, for the message — the
    // server's own name when it answered, else the host the page is on.
    function stageTrackerDelegatePlanHiveLabel(failed, host) {
      for (const pl of failed || []) if (pl && pl.hive) return String(pl.hive);
      host = host || (typeof location !== 'undefined' && location.host) || '';
      return host ? 'the hive at ' + host : 'the hive';
    }
    // Pure: the explanation lines for one failed plan: [what, why/do].
    function stageTrackerDelegatePlanFailureLines(pl, hive) {
      pl = pl || {};
      const ref = pl.ref || ('#' + pl.number);
      const err = String(pl.error || 'no plan');
      const tries = pl.attempts > 1 ? ' after ' + pl.attempts + ' attempts' + (pl.elapsed_ms ? ' over ' + Math.round(pl.elapsed_ms / 1000) + 's' : '') : '';
      switch (pl.reason) {
        case 'gateway':
          return ['Could not preview ' + ref + ': ' + hive + ' did not answer (HTTP ' + pl.status + ' from the gateway in front of it).', 'The hive is restarting or its API was briefly unreachable; the gateway replaced its reply with a generic page. Retry in a few seconds.'];
        case 'not-open':
          return ['Could not preview ' + ref + ': ' + hive + ' reports it is no longer open.', pl.hint || (ref + ' was merged or closed after this row loaded, so there is nothing left to decide. Refresh the activity monitor.')];
        case 'slow':
          return ['Could not preview ' + ref + ' yet: ' + hive + ' is still reading it from GitHub.', pl.hint || 'GitHub is answering slowly. The hive keeps the answer once it has it; Retry shows it.'];
        case 'github':
          return ['Could not preview ' + ref + ': ' + hive + ' could not read it from GitHub' + tries + '.', (pl.hint || err) + (pl.hint ? ' (' + err + ')' : '')];
        case 'config':
          return ['Could not preview ' + ref + ': ' + hive + ' has no GitHub client configured.', pl.hint || err];
        case 'network':
          return ['Could not preview ' + ref + ': could not reach ' + hive + ' (' + err + ').', 'Check your connection, then Retry.'];
        default:
          return ['Could not preview ' + ref + ': ' + hive + ' answered' + (pl.status ? ' HTTP ' + pl.status : '') + tries + ' — ' + err + '.', pl.hint || 'Retry once; report it if it persists.'];
      }
    }
    // Pure: does Retry stand a chance — any failure the server or the
    // transport marked retryable, or one with no word either way.
    function stageTrackerDelegatePlanRetryable(failed) {
      return (failed || []).some(pl => !pl || (pl.retryable !== false && pl.reason !== 'not-open' && pl.reason !== 'config'));
    }
    function stageTrackerDelegatePlanErrorContent(subject, failed, host, copy) {
      copy = copy || {};
      const esc = hiveDialogEscape;
      failed = (failed || []).map(pl => pl || { error: 'no plan' });
      const hive = stageTrackerDelegatePlanHiveLabel(failed, host);
      const blocks = failed.map(pl => {
        const lines = stageTrackerDelegatePlanFailureLines(pl, hive);
        return '<p class="ham-plan-error" role="alert">' + esc(lines[0]) + '</p>' + (lines[1] ? '<p class="ham-plan-error-why">' + esc(lines[1]) + '</p>' : '');
      }).join('');
      const retry = stageTrackerDelegatePlanRetryable(failed);
      return '<div id="hive-dialog-title" class="hive-dialog-title">' + esc(copy.title || STAGE_TRACKER_PLAN_TITLE) + '</div>'
        + '<div class="ham-plan-subject" title="' + esc(subject) + '">' + esc(subject) + '</div>'
        + '<div class="hive-dialog-body ham-plan-body">'
        + blocks
        + '<p class="ham-plan-error-rails">' + esc(STAGE_TRACKER_PLAN_NO_PREVIEW_NO_DECISION) + '</p>'
        + (retry ? '<button type="button" class="hv-btn btn-secondary hive-dialog-btn ham-plan-retry">' + esc(STAGE_TRACKER_PLAN_RETRY) + '</button>' : '')
        + '</div>';
    }
    // Pure: the subject line the skeleton shows before the plan names it.
    function stageTrackerDelegatePlanSubject(items) {
      items = items || [];
      if (items.length !== 1) return items.length + ' items';
      return stageTrackerRefOf(items[0]) + (items[0].title ? ' · ' + items[0].title : '');
    }
    // Pure: what the preview shows once load() settles, as { html } for the
    // content (the buttons stay put) plus { view, would } when there is a
    // plan to act on. Never throws: a failed or missing plan, or a reply
    // the preview cannot draw, reads as the inline error with Retry, never
    // a blank panel or a spinner that never ends.
    function stageTrackerDelegatePlanResult(subject, sentinel, plans, copy) {
      const list = Array.isArray(plans) ? plans : [];
      const failed = list.filter(pl => !pl || pl.error);
      if (failed.length || !list.length) return { html: stageTrackerDelegatePlanErrorContent(subject, failed.length ? failed : [{ ref: subject, error: 'no plan' }], '', copy) };
      try {
        const view = stageTrackerDelegatePlanView(list, sentinel, copy);
        const html = stageTrackerDelegatePlanHtml(view);
        const cut = html.indexOf(STAGE_TRACKER_PLAN_BUTTONS_OPEN);
        const would = list.map(pl => pl.would || '?').filter((v, i, a) => a.indexOf(v) === i).join('/');
        return { html: cut >= 0 ? html.slice(0, cut) : html, view, would };
      } catch (e) {
        return { html: stageTrackerDelegatePlanErrorContent(subject, [{ ref: subject, error: 'the preview could not be drawn (' + String(e && e.message || e) + ')' }], '', copy) };
      }
    }
    // The preview: resolves { chosen } for Let hive do that, { chosen,
    // merge: <action id> } for the merge button, null on Cancel. load()
    // resolves the plans (one per item); it runs again on Retry. opts:
    // { subject, caption, onSettled } — onSettled runs each time a load ends.
    function stageTrackerDelegatePlanDialog(load, sentinel, opts) {
      opts = opts || {};
      return new Promise(resolve => {
        const overlay = document.createElement('div');
        overlay.className = 'hive-dialog-overlay';
        hiveRememberModalOpen(overlay);
        const sheet = typeof stageTrackerIsPhoneSheet === 'function' && stageTrackerIsPhoneSheet();
        overlay.innerHTML = '<div class="hive-dialog ham-plan-dialog" role="dialog" aria-modal="true" aria-labelledby="hive-dialog-title" aria-busy="true">' + stageTrackerDelegatePlanSkeletonHtml(opts.subject || '', sentinel, opts.caption, sheet, opts.copy) + '</div>';
        document.body.appendChild(overlay);
        const dlg = overlay.querySelector('.ham-plan-dialog');
        const content = overlay.querySelector('.ham-plan-content');
        const primary = overlay.querySelector('.primary');
        const merge = overlay.querySelector('.ham-plan-merge');
        let view = null, would = '', loading = false;
        const close = hiveWireDialog(overlay, resolve, null, '.primary', '.cancel', done => {
          // Enter: Retry or Cancel when focused; Let hive do that only once the plan is in.
          const at = document.activeElement;
          if (at && at.classList && at.classList.contains('ham-plan-retry')) { run(); return; }
          if (at && at.classList && at.classList.contains('cancel')) { done(null); return; }
          if (view) done(Object.assign({ chosen: (view.primary || STAGE_TRACKER_PLAN_BUTTON_DELEGATE) + ' · previewed ' + would }, view.ownerAction ? { owner: view.ownerAction } : {}));
        });
        if (merge) merge.addEventListener('click', () => { if (view && view.mergeable) close({ chosen: view.mergeLabel + ' · previewed ' + would, merge: view.mergeAction }); });
        // The other ways out of something only a person can do
        // (hivecommons/hive#27810): each runs as the owner's step, like the
        // primary.
        const steps = overlay.querySelector('.ham-plan-owner-steps');
        const wireOwnerSteps = () => {
          if (!steps) return;
          const list = (view && view.ownerSteps) || [];
          steps.innerHTML = list.map(s => stageTrackerOwnerStepButtonHtml(s, hiveDialogEscape)).join('');
          steps.hidden = !list.length;
          steps.querySelectorAll('[data-owner-step]').forEach(b => b.addEventListener('click', () => {
            close({ chosen: b.textContent + ' · owner step', owner: { action: b.getAttribute('data-owner-step'), label: b.textContent } });
          }));
        };
        content.addEventListener('click', e => { if (e.target.closest && e.target.closest('.ham-plan-retry')) { e.preventDefault(); run(); } });
        async function run() {
          if (loading || view) return;
          loading = true;
          dlg.setAttribute('aria-busy', 'true');
          content.innerHTML = stageTrackerDelegatePlanSkeletonContent(opts.subject || '', sentinel, opts.caption, opts.copy);
          let plans;
          try { plans = await load(); } catch (e) { plans = [{ ref: opts.subject || '', error: String(e && e.message || e) }]; }
          loading = false;
          try { if (typeof opts.onSettled === 'function') opts.onSettled(); } catch (e) { /* the row caption only; the preview still fills */ }
          if (!overlay.parentNode) return;
          dlg.removeAttribute('aria-busy');
          const result = stageTrackerDelegatePlanResult(opts.subject || '', sentinel, plans, opts.copy);
          content.innerHTML = result.html;
          if (!result.view) {
            // Retry takes focus when it is offered; else Cancel, the one
            // button left that does anything.
            const retry = content.querySelector('.ham-plan-retry') || overlay.querySelector('.cancel');
            if (retry) retry.focus({ preventScroll: true });
            return;
          }
          view = result.view;
          would = result.would;
          wireOwnerSteps();
          if (merge && view.showMerge) {
            merge.hidden = false;
            merge.textContent = view.mergeLabel || STAGE_TRACKER_PLAN_BUTTON_MERGE;
            if (!view.mergeable) { merge.disabled = true; merge.setAttribute('aria-disabled', 'true'); merge.setAttribute('title', view.mergeWhy); }
          }
          primary.textContent = view.primary;
          primary.classList.toggle('btn-danger', !!view.danger);
          primary.classList.toggle('btn-primary', !view.danger);
          primary.disabled = false;
          primary.removeAttribute('aria-disabled');
          primary.focus({ preventScroll: true });
        }
        run();
      });
    }
    // Let hive decide → plan → preview → act. Returns the delegate payload,
    // or null when cancelled or when the operator took the merge
    // alternative (which runs as its own row action with the chosen button
    // recorded on the ledger).
    // The items whose preview is open or loading: a second click (the
    // button, the ⋯ entry, the popover) while one is up never opens another.
    const _stageTrackerDelegatePreviewing = new Set();
    async function stageTrackerDelegatePreview(items, rows) {
      const keys = items.map(stageTrackerItemKey);
      if (keys.some(k => _stageTrackerDelegatePreviewing.has(k))) return null;
      keys.forEach(k => _stageTrackerDelegatePreviewing.add(k));
      // The plan gathers the PR live (seconds): the row caption and its Let
      // hive decide button both read the preview's own caption ("Asking the
      // hive…", one phrase from STAGE_TRACKER_ACTING_CAPTIONS, distinct from
      // the confirmed action's "Hive deciding…") until the plan lands in the
      // skeleton preview, which opens at once. The pend is tagged with the
      // button it busies: a confirmed action's pend (or any other ⋯ action
      // on the row) leaves it alone.
      const caption = stageTrackerActingCaption('decide:delegate:preview');
      const pend = stageTrackerSetPending([].concat(...items.map(it => stageTrackerPendingKeys(it, rows))).filter((k, i, a) => a.indexOf(k) === i), caption, undefined, 'decide:delegate');
      let picked;
      try {
        // A batch where every head has a check actually failing is the
        // nudge, not a merge decision: the dialog says so and offers no
        // merge.
        const nudge = items.length > 0 && typeof stageTrackerCINudgeOffered === 'function' && items.every(stageTrackerCINudgeOffered);
        const nudgeLabel = nudge ? ((typeof stageTrackerCIVerbLabel === 'function' ? stageTrackerCIVerbLabel('decide:delegate', items[0]) : '')) : '';
        picked = await stageTrackerDelegatePlanDialog(() => Promise.all(items.map(it => stageTrackerFetchDelegatePlan(it).then(pl => stageTrackerPlanWithAdjudicator(pl, it)))), stageTrackerSentinelPreface(items), { subject: stageTrackerDelegatePlanSubject(items), caption, copy: nudge ? { nudge: true, title: nudgeLabel, primary: nudgeLabel } : null, onSettled: () => stageTrackerClearPending(pend) });
      } finally {
        stageTrackerClearPending(pend);
        keys.forEach(k => _stageTrackerDelegatePreviewing.delete(k));
      }
      if (!picked) return null;
      if (picked.merge) {
        await stageTrackerRunActions(items, picked.merge, { comment: '', chosen: picked.chosen }, rows || items);
        return null;
      }
      if (picked.owner) {
        await stageTrackerRunOwnerStep(items, picked.owner, picked.chosen);
        return null;
      }
      return { chosen: picked.chosen };
    }
    // The owner's step from the preview: a link opens, a step the click
    // already confirmed runs, any other goes through its own prompt.
    async function stageTrackerRunOwnerStep(items, step, chosen) {
      if (step.url) { window.open(step.url, '_blank', 'noopener'); return; }
      if (STAGE_TRACKER_PLAN_DIRECT_ACTIONS.indexOf(step.action) >= 0) { await stageTrackerRunActions(items, step.action, { comment: '', chosen }, items); return; }
      await runRowAction(step.action, items);
    }
    async function stageTrackerActionPayload(items, id, rows) {
      const refs = items.map(stageTrackerRefOf).join(', ');
      const who = window._hiveUser || 'you';
      const prs = items.length > 0 && items.every(it => it.kind === 'pr');
      const sentinel = id.indexOf('decide:') === 0 ? stageTrackerSentinelPreface(items) : '';
      const preface = sentinel ? sentinel + '\n\n' : '';
      switch (id) {
        case 'decide:delegate':
          // Preview first (hivecommons/hive#15126): nothing is written
          // until the operator picks a button.
          return stageTrackerDelegatePreview(items, rows);
        case 'decide:delegate-all': {
          // Confirms as Let hive decide (same opt-out key), naming each PR.
          const prs = [].concat(...items.map(stageTrackerNestedOpenPRs));
          return (await stageTrackerAsk('decide:delegate', 'confirm', stageTrackerDelegateConfirm(prs))) ? {} : null;
        }
        case 'decide:delegate:rerun':
          // Offered only from a "hasn't taken effect" toast the operator
          // has already read; no second confirmation.
          return {};
        case 'blocker:handoff':
        case 'blocker:recheck':
          return {};
        case 'blocker:close-partial':
          return (await stageTrackerAsk(id, 'confirm', { title: 'Close as partially addressed', message: 'Label ' + refs + ' hive/partially-addressed and close ' + (items.length > 1 ? 'them' : 'it') + ' as ' + who + '? The remaining work stays described in the closing comment; nothing is merged.', confirmLabel: 'Close as partial', danger: true })) ? {} : null;
        case 'decide:approve':
          if (prs) {
            return (await stageTrackerAsk(id, 'confirm', { title: 'Approve pull request' + (items.length > 1 ? 's' : ''), message: preface + 'Post "/lgtm" and "/approve" on ' + refs + ' as ' + who + '? The merge queue takes it from there — the dashboard does not merge.', confirmLabel: 'Post /lgtm + /approve', danger: !!sentinel })) ? {} : null;
          }
          return (await stageTrackerAsk(id, 'confirm', { title: 'Approve direction', message: 'Record "/hive approve" on ' + refs + ' as ' + who + '? The hive un-parks the issue' + (items.length > 1 ? 's' : '') + ' and carries on; nothing is merged.', confirmLabel: 'Approve' })) ? {} : null;
        case 'gate:decide': {
          // The reviewer's question leads the modal, pre-filled; the answer is required.
          const dec = typeof stageTrackerDecisionOf === 'function' ? stageTrackerDecisionOf(items[0]) : null;
          const q = (dec && dec.item && dec.item.decision_needed && dec.item.decision_needed.question) || (items[0] && items[0].human_attention && items[0].human_attention.reason) || '';
          const v = await hivePrompt({ title: 'Decide — ' + refs, label: preface + (q ? 'Question: ' + q + '\n\n' : '') + 'Your decision (posted as "/hive decision …"; the hive carries on with it)', placeholder: 'e.g. take option B and keep the API as is', validate: s => s ? true : 'A decision is required', confirmLabel: 'Send' });
          return v == null ? null : { comment: v };
        }
        case 'gate:request-changes': {
          const v = await hivePrompt({ title: 'Request changes — ' + refs, label: preface + 'What should change on ' + refs + '? (posted as "/hive decision …"; ' + stageTrackerDirectionCarrier(items) + ' pushes a new head)', placeholder: 'e.g. drop the retry loop and keep the flag', validate: s => s ? true : 'The requested change is required', confirmLabel: 'Send' });
          return v == null ? null : { comment: v };
        }
        case 'gate:confirm-sentinel': {
          const v = await stageTrackerAsk(id, 'prompt', { title: 'Confirm safe — ' + refs, label: preface + 'Confirm the sentinel finding is intended: this comments your confirmation on ' + refs + ' and removes the sentinel label so the lane may continue. Note (optional)', placeholder: 'e.g. the workflow edit is the point of this PR', confirmLabel: 'Confirm safe', danger: true });
          return v == null ? null : { comment: v };
        }
        case 'decide:direction': {
          // The direction is required, so this prompt is never skipped.
          const v = await hivePrompt(prs
            ? { title: 'Give direction', label: preface + 'What should the hive change on ' + refs + '? (recorded as "/hive decision …"; ' + stageTrackerDirectionCarrier(items) + ' pushes a new head)', placeholder: 'e.g. drop the retry loop and keep the flag', validate: s => s ? true : 'A direction is required', confirmLabel: 'Send' }
            : { title: 'Send back to the hive', label: 'Direction for the hive on ' + refs + ' (recorded as "/hive decision …")', placeholder: 'e.g. take option B and keep the API as is', validate: s => s ? true : 'A direction is required', confirmLabel: 'Send' });
          return v == null ? null : { comment: v };
        }
        case 'decide:close-superseded': {
          const options = stageTrackerSupersederOptions(_stageTracker, items);
          const sibling = stageTrackerSupersederDefault(items);
          const by = await hivePrompt({ title: 'Close as superseded by', label: 'Which pull request supersedes ' + refs + '? (#number, owner/repo#number or URL; leave empty if none)', placeholder: options.length ? options[0].value : '#123', defaultValue: sibling, options, validate: s => stageTrackerSupersederValid(s, items), confirmLabel: 'Next' });
          if (by == null) return null;
          const v = await stageTrackerAsk(id, 'prompt', { title: 'Close as superseded', label: 'Comment for ' + refs + ' (optional)', placeholder: 'Why this is closed', confirmLabel: 'Close' });
          return v == null ? null : { comment: v, supersededBy: by };
        }
        case 'decide:close-wontfix': {
          const v = await stageTrackerAsk(id, 'prompt', { title: stageTrackerActionLabel(id), label: 'Comment for ' + refs + ' (optional)', placeholder: 'Why this is closed', confirmLabel: 'Close' });
          return v == null ? null : { comment: v };
        }
        case 'decide:close-read':
          return (await stageTrackerAsk(id, 'confirm', { title: 'Close advisory', message: stageTrackerAdvisoryCloseMessage(items, refs, who), confirmLabel: 'Close' })) ? {} : null;
        case 'decide:release-filed-for-help':
          return (await stageTrackerAsk(id, 'confirm', stageTrackerFiledForHelpReleaseConfirm(items, who))) ? {} : null;
        case 'decide:give-back-to-agents':
          return (await stageTrackerAsk(id, 'confirm', stageTrackerGiveBackConfirm(items, who))) ? {} : null;
        case 'decide:close-deferred': {
          const v = await stageTrackerAsk(id, 'prompt', { title: 'Close deferred PR', label: stageTrackerDeferralCloseMessage(items, refs, who) + ' Comment (optional):', placeholder: 'Why this is closed', confirmLabel: 'Close', danger: true });
          return v == null ? null : { comment: v };
        }
        case 'decide:close-issue': {
          const item = items[0];
          // This destructive exact-issue action always asks; no confirmation opt-out.
          const v = await hivePrompt({ title: 'Close issue', label: 'Close ' + refs + ' — ' + (item.title || 'Untitled issue') + ' as completed, as ' + who + '? Only this issue closes; linked pull requests and other issues stay unchanged. An attributed closing note is posted. Additional comment (optional):', placeholder: 'Optional closing comment', confirmLabel: 'Close issue', danger: true });
          return v == null ? null : { comment: v };
        }
        case 'decide:merge-now': {
          const base = items.map(it => it.base_ref || '').filter(Boolean)[0] || 'its base branch';
          if (items.some(stageTrackerNeedsRebase)) {
            return (await stageTrackerAsk(id, 'confirm', { title: STAGE_TRACKER_REBASE_MERGE_LABEL, message: preface + refs + ' is behind ' + base + ' (needs a rebase), so GitHub would refuse a plain merge. Record your approval as ' + who + ' and have the hive rebase it onto ' + base + ', wait for CI, then merge it with your approval on record? You get a toast when it lands or if the rebase conflicts.' + stageTrackerDCOCaveat(items), confirmLabel: 'Approve & rebase-merge', danger: true })) ? {} : null;
          }
          return (await stageTrackerAsk(id, 'confirm', { title: 'Merge PR…', message: preface + 'Merge ' + refs + ' into ' + base + ' now, credited to ' + who + '? Hive left this merge to a person; this is you taking that call yourself instead of letting hive merge on its next tick. The version you see is the one that merges: if its head changed, or its checks could not be read, never ran, or are still running or failed (the DCO sign-off included), nothing is merged and you are told why.' + stageTrackerDCOCaveat(items), confirmLabel: 'Merge now', danger: true })) ? {} : null;
        }
        case 'decide:allow-ci':
          return (await stageTrackerAsk(id, 'confirm', { title: 'Allow CI to run', message: preface + 'Allow GitHub to run the checks of ' + refs + ' as ' + who + '? The runs execute the code of the commit you see here' + items.map(it => it.simple && it.simple.facts ? '. ' + it.simple.facts : '').join('') + ' Nothing is approved or merged; if a new commit was pushed since, nothing runs and you are told.', confirmLabel: 'Allow CI to run' })) ? {} : null;
        case 'decide:queue-merge':
          return (await stageTrackerAsk(id, 'confirm', { title: 'Approve and let hive merge', message: preface + 'Approve ' + refs + ' as ' + who + '? Your approval stands in for the author\'s trust on this version: hive merges it as-is through its own App on the next tick once CI is green, and will not adopt or re-author it.' + stageTrackerDCOCaveat(items), confirmLabel: 'Approve' })) ? {} : null;
        case 'decide:adopt': {
          const why = items.map(it => stageTrackerAdoptionTip(it)).filter(Boolean).join('\n');
          return (await hiveConfirm({ title: STAGE_TRACKER_ADOPT_LABEL + (items.length > 1 ? ' — ' + items.length + ' pull requests' : ''), message: (why ? why + '\n\n' : '') + 'Have the hive adopt ' + refs + '? The author\'s commits and sign-off are kept; the hive rebases and fixes CI (in place when GitHub allows, else on a superseding hive PR that closes this one when it merges). The hive takes the PR over, not you; only the decision is recorded as yours on the PR.', confirmLabel: STAGE_TRACKER_ADOPT_LABEL })) ? {} : null;
        }
        case 'claim:release': {
          // The reason is required and recorded in the claim ledger comment
          // and the audit log, so this prompt is never skipped; its
          // confirm button is the confirmation.
          const holders = items.map(it => {
            const c = it.claimant || {};
            const f = typeof stageTrackerClaimFacts === 'function' ? stageTrackerClaimFacts(it, Date.now()) : null;
            return f ? f.who + ' (' + f.kind + ')' + (f.age && f.age !== 'now' ? ', held for ' + f.age + ',' : '') : c.login || c.agent || c.session || c.kind || 'its holder';
          });
          const v = await hivePrompt({ title: 'Release claim — ' + refs, label: 'Release the claim of ' + holders.join(' and ') + ' on ' + refs + ' as ' + who + '? The issue becomes free for the next pass, and the claim ledger comment and the audit log record your reason. Reason', placeholder: 'e.g. the work merged in another PR', confirmLabel: 'Release claim', danger: true, validate: x => String(x || '').trim() ? true : 'A reason is required to release a claim.' });
          if (v == null) return null;
          const reason = String(typeof v === 'object' ? v.value : v).trim();
          return reason ? { comment: reason } : null;
        }
        case 'decide:release-queue': {
          const v = await stageTrackerAsk(id, 'prompt', { title: 'Release to the fix queue', label: 'Release ' + refs + ' to the unclaimed fix queue instead of having the hive take it over? Any relay, hive lane or person may pick it up; the author keeps the PR and their commits, and any adoption request or claim is cleared. Comment for the queue (optional):', placeholder: 'Why this is released', confirmLabel: 'Release' });
          return v == null ? null : { comment: v };
        }
        case 'needs-human': {
          const v = await stageTrackerAsk(id, 'prompt', { title: 'Mark needs-human', label: 'Why does ' + refs + ' need a human? (optional)', placeholder: 'Reason', confirmLabel: 'Mark' });
          return v == null ? null : { comment: v };
        }
        case 'decide:adopt-now': {
          const online = items.some(it => { const tk = stageTrackerTakeoverOf(it); return tk && tk.author_online; });
          return (await stageTrackerAsk(id, 'confirm', stageTrackerAdoptNowConfirm(refs, online, preface))) ? {} : null;
        }
        case 'decide:reroute': {
          // No target yet (the Needs-human popover's option): ask for one —
          // required, so this prompt is never skipped — then confirm.
          const tk = stageTrackerTakeoverOf(items[0]) || {};
          const options = stageTrackerRerouteOptions(tk, true, '').map(o => ({ value: stageTrackerRerouteTargetOf(o.id), label: o.label }));
          const to = await hivePrompt({ title: stageTrackerActionLabel(id), label: 'Which clanker takes ' + refs + ' over? (a login from the list, or "any")', placeholder: STAGE_TRACKER_REROUTE_ANY, defaultValue: STAGE_TRACKER_REROUTE_ANY, options, validate: v => stageTrackerRerouteTargetValid(v, tk), confirmLabel: 'Next' });
          if (to == null) return null;
          const target = String(typeof to === 'object' ? to.value : to).replace(/^@/, '').trim() || STAGE_TRACKER_REROUTE_ANY;
          return (await stageTrackerAsk(id, 'confirm', stageTrackerRerouteConfirm(refs, who, target, tk))) ? { to: target } : null;
        }
      }
      if (stageTrackerActionBase(id) === 'decide:reroute') {
        const target = stageTrackerRerouteTargetOf(id) || STAGE_TRACKER_REROUTE_ANY;
        return (await stageTrackerAsk('decide:reroute', 'confirm', stageTrackerRerouteConfirm(refs, who, target, stageTrackerTakeoverOf(items[0])))) ? { to: target } : null;
      }
      const verb = typeof stageTrackerModelReplyVerb === 'function' ? stageTrackerModelReplyVerb(id) : '';
      if (verb) {
        const v = await stageTrackerAsk(id, 'prompt', { title: stageTrackerActionLabel(id) + ' — ' + refs, label: 'Record "/hive ' + verb + '" on ' + refs + ' as ' + who + '? The hive un-parks the issue and applies the label the workflow model maps to this reply, if any. Note (optional)', placeholder: 'e.g. keep the shorter outline', confirmLabel: 'Send' });
        return v == null ? null : { comment: v };
      }
      return {};
    }
    // Pure: the Adopt now confirm — the consequence line is the message. The
    // hive is the one taking the PR over; the operator only decides, so no
    // login is interpolated into the wording.
    function stageTrackerAdoptNowConfirm(refs, authorOnline, preface) {
      const tail = authorOnline ? ' The author\'s clanker is online: the adoption comment tells it, politely, that the maintainer took the PR over.' : '';
      return { title: STAGE_TRACKER_ADOPT_LABEL, message: (preface || '') + 'Have the hive adopt ' + refs + ' now, without waiting for the offline grace window or the maintainer policy? This ' + STAGE_TRACKER_ADOPT_NOW_CONSEQUENCE + '. The hive takes the PR over, not you; only the decision is recorded as yours on the PR.' + tail, confirmLabel: STAGE_TRACKER_ADOPT_LABEL, danger: true };
    }
    // Pure: the Reroute confirm. Logins carry no at sign (hivecommons/hive#27736).
    function stageTrackerRerouteConfirm(refs, who, target, tk) {
      const any = !target || target === STAGE_TRACKER_REROUTE_ANY;
      const toWho = any ? 'any available clanker' : target + '\'s clanker';
      const author = tk && tk.author ? String(tk.author).replace(/^@/, '') : 'the author';
      return { title: stageTrackerActionLabel('decide:reroute'), message: 'Hand the reviewer\'s requested changes on ' + refs + ' to ' + toWho + ' as ' + who + '? ' + author + ' is told by comment; the target fixes the PR or opens a replacement carrying ' + author + '\'s commits and sign-off. If nobody picks it up within the pickup window the hive falls back to Adopt now.', confirmLabel: 'Reroute' };
    }
    // Pure: a reroute target is "any" or a clanker the row lists as online.
    function stageTrackerRerouteTargetValid(v, tk) {
      const t = String(v || '').replace(/^@/, '').trim();
      if (!t || t === STAGE_TRACKER_REROUTE_ANY) return true;
      const list = tk && Array.isArray(tk.clankers) ? tk.clankers : [];
      return list.some(c => String(c.login || '').toLowerCase() === t.toLowerCase()) ? true : t + ' is not online now — pick a listed clanker or "any"';
    }
    /* Every menu item goes through runRowAction(action, row): it asks what
       the action needs (in-app dialogs, each skippable per action), marks
       the affected row(s) as acting, runs the requests, and renders one
       persistent result toast per item from the server's shared `result`
       {action, target, outcome, next, rule?, applied_at?} — or from the
       legacy fields when an older hive answers without one. The toast and
       the acting state both leave when the tracker reports the target in a
       new state (stage, slug or caption), or when the result is a no-op. */
    const STAGE_TRACKER_ACTION_NOOP = 'noop-already-applied';
    // A recorded decision whose expected effect never showed (#14822): the
    // toast says why in plain words and carries the next actions.
    const STAGE_TRACKER_ACTION_NO_EFFECT = 'no-effect';
    // Polling gave up while the hive was still working the decision out.
    const STAGE_TRACKER_ACTION_DECIDING = 'deciding';
    const STAGE_TRACKER_RESULT_TOAST_MAX = 5;
    // Tracker toast lifetimes (hivecommons/hive#15813). An informational
    // result toast ("adopted", "/lgtm posted", a no-op) and the waiting-on-you
    // nudge close after the info duration; an
    // error result closes after the error duration (it keeps its × for an
    // earlier dismissal); a toast carrying next-action buttons is a prompt
    // and waits for the operator. Both durations are the hive's
    // dashboard.stage_tracker.toast_info_s / toast_error_s, read from the
    // tracker payload's settings block; this browser's localStorage copy
    // is only the fallback for when the server write was refused.
    const STAGE_TRACKER_TOAST_DEFAULT_S = Object.freeze({ info: 15, error: 30 });
    const STAGE_TRACKER_TOAST_MIN_S = 3;
    const STAGE_TRACKER_TOAST_MAX_S = 120;
    const STAGE_TRACKER_TOAST_KEY = 'hive.tracker.toastS';
    // The merge banner stays this many times longer than an info toast
    // (30 s at the default), so the two move together.
    const STAGE_TRACKER_MERGE_BANNER_FACTOR = 2;
    // Pure: a toast duration in seconds, or 0 when the value is not a
    // usable number (0 itself means "the default").
    function stageTrackerToastSecondsValid(v) {
      const n = Number(v);
      if (!isFinite(n) || n <= 0) return 0;
      return Math.max(STAGE_TRACKER_TOAST_MIN_S, Math.min(Math.round(n), STAGE_TRACKER_TOAST_MAX_S));
    }
    // Pure: the effective duration in seconds for kind ('info' | 'error').
    // This browser's fallback copy wins when present — it only exists when
    // the hive refused the write, so the payload still carries the old
    // value — then the server's settings block, then the default.
    function stageTrackerToastSeconds(kind, settings, local) {
      kind = kind === 'error' ? 'error' : 'info';
      const fromLocal = stageTrackerToastSecondsValid(local && local[kind]);
      if (fromLocal) return fromLocal;
      const fromServer = stageTrackerToastSecondsValid(settings && settings['toast_' + kind + '_s']);
      if (fromServer) return fromServer;
      return STAGE_TRACKER_TOAST_DEFAULT_S[kind];
    }
    function stageTrackerToastLocal() {
      try { const v = JSON.parse(localStorage.getItem(STAGE_TRACKER_TOAST_KEY) || 'null'); return v && typeof v === 'object' ? v : null; } catch { return null; }
    }
    function stageTrackerToastMs(kind) {
      return stageTrackerToastSeconds(kind, _stageTracker && _stageTracker.settings, stageTrackerToastLocal()) * 1000;
    }
    function stageTrackerMergeBannerMs() { return stageTrackerToastMs('info') * STAGE_TRACKER_MERGE_BANNER_FACTOR; }
    const STAGE_TRACKER_ACTING_MAX_MS = 180000;
    const STAGE_TRACKER_ACTING_CAPTIONS = {
      'hold': 'Holding…', 'release': 'Releasing hold…', 'watch': 'Watching…', 'unwatch': 'Unwatching…', 'sha-waive': 'Waiving SHA requirement…', 'sha-restore': 'Restoring SHA requirement…', 'retry': 'Re-evaluating…', 'wf-dispatch': 'Sending to the agent…', 'needs-human': 'Marking needs-human…', 'accept-triage': 'Accepting triage…', 'claim:release': 'Releasing claim…',
      'blocker:handoff': 'Handing to workflows lane…', 'blocker:recheck': 'Checking App permissions…', 'blocker:close-partial': 'Closing as partial…',
      'decide:delegate': 'Hive deciding…', 'decide:delegate:preview': 'Asking the hive…', 'decide:delegate-all': 'Hive deciding each PR…', 'decide:delegate:rerun': 'Hive deciding again…', 'decide:approve': 'Approving…', 'decide:direction': 'Recording direction…', 'decide:close-superseded': 'Closing…', 'decide:close-wontfix': 'Closing…', 'decide:close-read': 'Closing…', 'decide:close-deferred': 'Closing…', 'decide:close-issue': 'Closing…', 'decide:release-filed-for-help': 'Handing back to its filer…', 'decide:give-back-to-agents': 'Giving it back to agents…', 'decide:owner-will-do': 'Recording it…',
      'decide:merge-now': 'Merging…', 'decide:queue-merge': 'Recording approval…', 'decide:allow-ci': 'Allowing CI…',
      'decide:adopt': 'Adopting…', 'decide:adopt-now': 'Adopting now…', 'decide:reroute': 'Rerouting…', 'decide:release-queue': 'Releasing to the queue…',
      'gate:decide': 'Sending your decision…', 'gate:request-changes': 'Requesting changes…', 'gate:confirm-sentinel': 'Confirming safe…',
    };
    const STAGE_TRACKER_ACTION_WORDS = {
      adopted: 'adopted', approved: 'approved', dispatched: 'sent to its agent', recommended: 'recommendation only', closed: 'closed', directed: 'direction recorded', refused: 'refused', 'decided-each': 'decided per PR',
      'ci-allowed': 'CI allowed to run', merged: 'merged', 'queued-for-merge': 'queued for merge — hive merges it on its next pass once CI is green', [STAGE_TRACKER_ACTION_REBASE_QUEUED]: 'rebase queued, merge to follow',
      held: 'held', released: 'hold released', watched: 'watching', unwatched: 'no longer watching', 'released-to-queue': 'released to the fix queue (unclaimed)', 'sha-waived': 'SHA requirement waived', 'sha-restored': 'SHA requirement restored', 'sentinel-confirmed': 'sentinel confirmed safe', rescanned: 'rescanned', 'triage-accepted': 'triage accepted', 'needs-human': 'marked needs-human', rerouted: 'rerouted', 'given-back-to-agents': 'given back to agents', [STAGE_TRACKER_ACTION_NOOP]: 'no change',
      [STAGE_TRACKER_ACTION_NO_EFFECT]: 'no effect yet', 'released-to-filer': 'released to its filer',
    };
    // Once the server has answered, a terminal action's caption says so
    // until the tracker drops the row ("Closed · leaving list"); the row
    // cannot come back meanwhile because the server filters an
    // operator-closed item out of its next snapshots (hivecommons/hive#15436).
    const STAGE_TRACKER_TERMINAL_CAPTIONS = { closed: 'Closed · leaving list', merged: 'Merged · leaving list' };
    function stageTrackerTerminalCaption(result) {
      return STAGE_TRACKER_TERMINAL_CAPTIONS[result && result.action] || '';
    }
    // The ledger name of a row action id (the inverse of the badge's
    // STAGE_TRACKER_ACTED_OPTION_ID), for a failure noted on the client.
    const STAGE_TRACKER_ACTION_LEDGER_NAME = { 'decide:delegate': 'let-hive-decide', 'decide:approve': 'approve', 'decide:direction': 'give-direction', 'decide:close-superseded': 'close-superseded', 'decide:close-wontfix': 'wontfix', 'decide:close-deferred': 'wontfix', 'decide:close-read': 'close-read', 'decide:close-issue': 'close-issue', 'decide:release-filed-for-help': 'release-filed-for-help', 'decide:give-back-to-agents': 'give-back-to-agents', 'decide:owner-will-do': 'owner-will-do', 'accept-triage': 'accept-triage', hold: 'hold', release: 'release', watch: 'watch', unwatch: 'unwatch', 'needs-human': 'mark-needs-human', 'decide:merge-now': 'merge-now', 'decide:queue-merge': 'queue-merge', 'decide:allow-ci': 'allow-ci', 'decide:adopt': 'adopt', 'decide:adopt-now': 'adopt-now', 'decide:reroute': 'reroute', 'decide:release-queue': 'release-queue', 'gate:decide': 'give-direction', 'gate:request-changes': 'give-direction', 'gate:confirm-sentinel': 'confirm-sentinel' };
    // A failed or refused action is noted on the row at once, so the
    // history badge turns red and its hover's first line names the reason
    // — the server's ledger only sees 5xx and refused answers, and a
    // network error never reaches it (hivecommons/hive#15436). Keyed by
    // item; the next action on the row, or a newer server record, replaces it.
    var _stageTrackerActionFailures = {};
    function stageTrackerNoteActionFailure(item, id, why, now) {
      const key = stageTrackerItemKey(item);
      const at = new Date(typeof now === 'number' ? now : Date.now()).toISOString();
      _stageTrackerActionFailures[key] = { action: STAGE_TRACKER_ACTION_LEDGER_NAME[stageTrackerActionBase(id)] || stageTrackerActionBase(id), actor: (typeof window !== 'undefined' && window._hiveUser) || '', at, outcome: 'failed', detail: why, progress: why, state: 'failed' };
      return _stageTrackerActionFailures[key];
    }
    function stageTrackerClearActionFailure(item) { delete _stageTrackerActionFailures[stageTrackerItemKey(item)]; }
    // Pure: the client-noted failure for an item when it is newer than the
    // server's record (or there is none); null otherwise.
    function stageTrackerActionFailureOf(item) {
      const f = item ? _stageTrackerActionFailures[stageTrackerItemKey(item)] : null;
      if (!f) return null;
      const srv = item.last_operator_action;
      if (srv && (Date.parse(srv.at || '') || 0) >= (Date.parse(f.at) || 0)) return null;
      return f;
    }
    function stageTrackerActingCaption(id, item) {
      if (id === 'decide:merge-now' && item && stageTrackerNeedsRebase(item)) return 'Rebasing, then merging…';
      return STAGE_TRACKER_ACTING_CAPTIONS[stageTrackerActionBase(id)] || 'acting…';
    }
    // Pure: the state signature a toast / acting row waits to see change.
    function stageTrackerItemState(it) {
      if (!it) return '';
      return String(Number(it.stage) || 0) + '|' + (it.stage_slug || '') + '|' + (it.caption || '') + '|' + (Array.isArray(it.modifiers) ? it.modifiers.slice().sort().join(',') : '') + (it.state ? '|state:' + it.state : '') + (it.rebase_merge && it.rebase_merge.state ? '|rm:' + it.rebase_merge.state : '') + (it.rebase && it.rebase.text ? '|rb:' + it.rebase.text : '');
    }
    function stageTrackerTargetKey(target) {
      return target && target.number ? stageTrackerItemKey({ repo: target.repo, kind: target.kind === 'pr' ? 'pr' : 'issue', number: target.number }) : '';
    }
    // Pure: the server's result, or one assembled from the legacy fields
    // of an older hive's answer so the toast still says what happened.
    function stageTrackerResultOf(id, item, data) {
      data = data || {};
      if (data.result && typeof data.result === 'object') {
        const r = Object.assign({}, data.result);
        if (!r.target || !r.target.number) r.target = { repo: item.repo, kind: item.kind, number: item.number, url: item.url || '' };
        return r;
      }
      const target = { repo: item.repo, kind: item.kind, number: item.number, url: item.url || '' };
      if (data.status === 'debounced' || data.status === 'in-progress') return { action: STAGE_TRACKER_ACTION_NOOP, target, outcome: 'No change — a rescan ' + (data.status === 'debounced' ? 'finished moments ago' : 'is already running') + '.', next: '' };
      if (data.alreadyAccepted) return { action: STAGE_TRACKER_ACTION_NOOP, target, outcome: 'No change — triage was already accepted.', next: '' };
      const d = data.decision;
      if (d && typeof d === 'object') return { action: d.verdict || 'recommended', rule: d.rule || '', target, outcome: stageTrackerPlainWords(d.verdict || '?', false, item.kind) + (d.rule ? ' (' + stageTrackerPlainWords(d.rule, false, item.kind) + ')' : '') + (d.keeps_park ? ' — kept for the owner' : ''), next: '' };
      return { action: id, target, outcome: stageTrackerActionLabel(id) + ' done.', next: '' };
    }
    function stageTrackerErrorResult(id, item, error) {
      return { action: 'error', target: { repo: item.repo, kind: item.kind, number: item.number, url: item.url || '' }, outcome: error, next: '' };
    }
    // Pure: the toast's lines. "Hive decided on org/r#14938 → PR #14947:
    // adopted (contributor offline) — <outcome>" / "What next".
    function stageTrackerResultText(result, item, ctx) {
      ctx = ctx || {};
      const t = result.target || {};
      const rowRef = ctx.rowRef || stageTrackerRefOf(item);
      const tKey = stageTrackerTargetKey(t);
      const toward = tKey && tKey !== stageTrackerItemKey(item) ? ' → ' + (t.kind === 'pr' ? 'PR' : 'issue') + ' #' + t.number : '';
      const noop = result.action === STAGE_TRACKER_ACTION_NOOP;
      const noEffect = result.action === STAGE_TRACKER_ACTION_NO_EFFECT;
      const error = result.action === 'error';
      let head;
      const hiveDecided = !error && (result.rule || result.action === 'recommended' || (result.action === 'adopted' && ctx.id !== 'decide:adopt-now'));
      if (error) head = stageTrackerActionLabel(ctx.id || '') + ' failed on ' + rowRef + toward;
      else if (hiveDecided) head = 'Hive decided on ' + rowRef + toward;
      else if (result.action === STAGE_TRACKER_ACTION_REBASE_QUEUED || (ctx.id === 'decide:merge-now' && stageTrackerNeedsRebase(item))) head = STAGE_TRACKER_REBASE_MERGE_LABEL + ' on ' + rowRef + toward;
      else head = stageTrackerActionLabel(ctx.id || '') + ' on ' + rowRef + toward;
      const word = error ? '' : (STAGE_TRACKER_ACTION_WORDS[result.action] || result.action || '');
      // The rule in plain words from the glossary, never the bare slug.
      const tKind = t.kind === 'pr' || t.kind === 'issue' ? t.kind : item.kind;
      const rule = result.rule ? ' (' + stageTrackerPlainWords(result.rule, false, tKind) + ')' : '';
      if (word) head += ': ' + word + rule;
      const nowMs = ctx && typeof ctx.nowMs === 'number' ? ctx.nowMs : Date.now();
      const local = typeof stageTrackerLocalStamps === 'function' ? (x => stageTrackerLocalStamps(x, nowMs)) : (x => x);
      let outcome = local(result.outcome || '');
      // A decision's toast leads with its outcome in one line ("Adopted:
      // hive opened #15123 …"); who decided what, and under which rule, is
      // the second line (hivecommons/hive#15126).
      if (hiveDecided && !noop && !noEffect && outcome) { const lead = outcome; outcome = head; head = lead; }
      const warn = stageTrackerResultWarn(result, item);
      const posted = Array.isArray(result.posted) ? result.posted.filter(p => typeof p === 'string' && p.trim()).map(p => p.replace(/`/g, '')) : [];
      const refused = result.action === 'refused';
      // Options ride a no-effect / refused result, and an approval on a PR
      // that needs a rebase ("Rebase, then merge as maintainer").
      const options = (noEffect || refused || result.action === 'approved') && Array.isArray(result.options) ? result.options.filter(o => o && o.action && o.label) : [];
      return { head, outcome, next: local(result.next || ''), warn, posted: posted.length ? 'Posted: ' + posted.join(' · ') : '', options, why: noEffect ? stageTrackerPlainWords(result.why || 'no-effect', true, tKind) : '', type: error ? 'error' : (noEffect || refused ? 'warning' : (noop ? 'info' : 'success')), url: t.url || item.url || '', linkText: 'Open ' + (t.kind === 'pr' ? 'PR' : 'issue') + ' #' + (t.number || item.number) };
    }
    // Pure: the ⚠ sentinel paragraph a result toast carries. The row's
    // alert is what the action started from, so it is repeated only while
    // the alert is still open: a result that says it cleared the alert
    // (sentinel_cleared) drops the warning; one that says it is still on
    // (sentinel_open) keeps it, with Next saying what the person must do.
    function stageTrackerResultWarn(result, item) {
      if (result && result.sentinel_cleared) return '';
      return typeof stageTrackerSentinelPreface === 'function' ? stageTrackerSentinelPreface([item]) : '';
    }
    // Pure: RFC3339 stamps in a server sentence read as local clock time
    // ("at 11:40" today, "Oct 27, 11:40" otherwise), never raw ISO.
    const STAGE_TRACKER_RFC3339_RE = /\b\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}:\d{2})\b/g;
    function stageTrackerLocalStamps(text, nowMs) {
      nowMs = typeof nowMs === 'number' ? nowMs : Date.now();
      return String(text || '').replace(STAGE_TRACKER_RFC3339_RE, m => { const ms = Date.parse(m); return isNaN(ms) ? m : agentNowClockTime(ms, nowMs) + (formatDashboardDate(new Date(ms)) === formatDashboardDate(nowMs) ? ' today' : ''); });
    }
    let _stageTrackerResultToasts = [];
    // Build and show the result toast; it leaves on ×, when the tracker
    // reports the target in a new state (see stageTrackerResultToastsSync)
    // or, for a plain informational result, after the info toast duration
    // (see stageTrackerResultToastTimed); an error leaves after the error
    // toast duration.
    function stageTrackerResultToast(result, item, ctx) {
      const text = stageTrackerResultText(result, item, ctx);
      const container = document.getElementById('toast-container');
      const el = document.createElement('div');
      el.className = 'toast ' + text.type + ' ham-result-toast';
      // Simple view: one line, the rest of the text behind "details".
      const body = typeof stageTrackerSimpleOn === 'function' && stageTrackerSimpleOn() ? stageTrackerSimpleToastBody(el, stageTrackerSimpleToastLine(result, item)) : el;
      const head = document.createElement('div'); head.className = 'ham-result-head'; head.textContent = text.head; body.appendChild(head);
      if (text.outcome) { const o = document.createElement('div'); o.className = 'ham-result-outcome'; o.textContent = text.outcome; body.appendChild(o); }
      if (text.warn) { const w = document.createElement('div'); w.className = 'ham-result-warn'; w.textContent = text.warn; body.appendChild(w); }
      if (text.next) { const n = document.createElement('div'); n.className = 'ham-result-next'; n.textContent = text.next; body.appendChild(n); }
      if (text.posted) { const p = document.createElement('div'); p.className = 'ham-result-posted'; p.textContent = text.posted; body.appendChild(p); }
      if (text.options && text.options.length) {
        // The stuck decision's next actions (#14822): each runs the row
        // action on the toast's target; "open:github" is a link.
        const acts = document.createElement('div'); acts.className = 'ham-result-options';
        const target = { repo: (result.target || {}).repo || item.repo, kind: (result.target || {}).kind || item.kind, number: (result.target || {}).number || item.number, url: text.url, reason: item.reason || '', caption: item.caption || '', sentinel_reason: item.sentinel_reason || '' };
        for (const o of text.options) {
          const b = document.createElement('button'); b.type = 'button'; b.className = 'ham-decision-act'; b.textContent = typeof stageTrackerActionText === 'function' ? stageTrackerActionText(o) : o.label;
          if (o.enabled === false) { b.setAttribute('aria-disabled', 'true'); if (o.reason_if_disabled) b.title = o.reason_if_disabled; }
          b.addEventListener('click', e => {
            e.stopPropagation();
            if (o.enabled === false) return;
            if (o.action === 'open:github') { if (text.url) window.open(text.url, '_blank', 'noopener'); return; }
            if (o.action === 'open:app-settings') { if (o.url) window.open(o.url, '_blank', 'noopener'); return; }
            el.remove();
            runRowAction(o.action, [target]);
          });
          acts.appendChild(b);
        }
        body.appendChild(acts);
      }
      if (text.url) {
        const a = document.createElement('a'); a.className = 'ham-result-link'; a.href = text.url; a.target = '_blank'; a.rel = 'noopener'; a.textContent = text.linkText + ' ↗';
        a.addEventListener('click', e => e.stopPropagation());
        body.appendChild(a);
      }
      if (container) container.appendChild(el);
      makeToastSticky(el);
      if (text.type === 'error') toastCountdownBar(el, stageTrackerToastMs('error'), () => dismissToast(el, null, null, true));
      else if (stageTrackerResultToastTimed(text)) toastCountdownBar(el, stageTrackerToastMs('info'), () => dismissToast(el, null, null, true));
      const key = stageTrackerTargetKey(result.target) || stageTrackerItemKey(item);
      const entry = { el, key, state: stageTrackerItemState(stageTrackerItemByKey(_stageTracker, key)), result, text };
      if (text.type !== 'error') _stageTrackerResultToasts.push(entry);
      return entry;
    }
    // Pure: does a result toast close itself? Errors need acknowledging
    // and a toast offering next actions is a prompt, so both stay until
    // the operator answers; everything else is information and times out.
    function stageTrackerResultToastTimed(text) {
      return text.type !== 'error' && !(text.options && text.options.length);
    }
    // Pure: has the toast's target left the state it was shown in?
    function stageTrackerResultToastStale(entry, d) {
      const it = stageTrackerItemByKey(d, entry.key);
      if (!it) return true;
      return stageTrackerItemState(it) !== entry.state;
    }
    function stageTrackerResultToastsSync(d) {
      const keep = [];
      for (const e of _stageTrackerResultToasts) {
        if (!e.el.parentNode) continue;
        if (stageTrackerResultToastStale(e, d)) dismissToast(e.el, null, null, true); else keep.push(e);
      }
      _stageTrackerResultToasts = keep;
    }
    let _stageTrackerPending = [];
    // Keys that read "acting…": the clicked row(s) and the item acted on.
    function stageTrackerPendingKeys(item, rows) {
      const keys = [stageTrackerItemKey(item)];
      for (const r of (rows || [])) { const k = stageTrackerItemKey(r); if (keys.indexOf(k) < 0 && (k === keys[0] || stageTrackerDecisionTargetKey(r) === keys[0] || (typeof stageTrackerSimpleSpeaksFor === 'function' && stageTrackerSimpleSpeaksFor(r, keys[0])))) keys.push(k); }
      return keys;
    }
    function stageTrackerDecisionTargetKey(row) { const t = typeof stageTrackerDecisionTarget === 'function' ? stageTrackerDecisionTarget(row) : null; return t ? stageTrackerItemKey(t) : ''; }
    // Pure: is a row still waiting for the hive to decide (no verdict yet)?
    function stageTrackerRowDeciding(key) {
      return _stageTrackerPending.some(p => !p.decided && p.keys.indexOf(key) >= 0);
    }
    // Once the verdict is in, the caption names it ("Adopting · opening hive
    // copy…"); the ✓ badge may show from here on (#15126).
    function stageTrackerDecidePending(pend, result, item) {
      pend.decided = true;
      pend.caption = stageTrackerDecidedActing(result, item);
      stageTrackerPendingSync(document.getElementById('activity-monitor-panel'));
    }
    // busy: the data-ham-act of the row's lead button that reads busy while
    // this entry is pending ('' — the default — busies no button).
    function stageTrackerSetPending(keys, caption, now, busy) {
      const pend = { keys: keys.slice(), caption, key: '', state: null, decided: false, at: typeof now === 'number' ? now : Date.now(), busy: busy || '' };
      _stageTrackerPending.push(pend);
      stageTrackerPendingSync(document.getElementById('activity-monitor-panel'));
      return pend;
    }
    // After a result: wait for the target's state to change before clearing.
    function stageTrackerArmPending(pend, target) {
      pend.key = stageTrackerTargetKey(target) || pend.keys[0];
      pend.state = stageTrackerItemState(stageTrackerItemByKey(_stageTracker, pend.key));
      if (pend.keys.indexOf(pend.key) < 0) pend.keys.push(pend.key);
      stageTrackerPendingSync(document.getElementById('activity-monitor-panel'));
    }
    function stageTrackerClearPending(pend) {
      _stageTrackerPending = _stageTrackerPending.filter(p => p !== pend);
      stageTrackerPendingSync(document.getElementById('activity-monitor-panel'));
    }
    // Pure: the pending entries still waiting after payload d at time now.
    function stageTrackerPendingLive(pending, d, now) {
      return pending.filter(p => {
        if (now - p.at > STAGE_TRACKER_ACTING_MAX_MS) return false;
        if (!p.key) return true;
        const it = stageTrackerItemByKey(d, p.key);
        return !!it && stageTrackerItemState(it) === p.state;
      });
    }
    function stageTrackerPendingExpire(d, now) { _stageTrackerPending = stageTrackerPendingLive(_stageTrackerPending, d, typeof now === 'number' ? now : Date.now()); }
    // The row's lead button while a tagged pend (busyAct, its data-ham-act)
    // waits: busy, spinner, the pend's own caption (the same phrase the row
    // caption shows), not clickable again. The button's own aria-disabled /
    // title are kept and put back when the pend clears, so a lead the row
    // rendered disabled stays disabled.
    function stageTrackerLeadBusySync(lead, busyAct, caption) {
      if (!lead) return;
      const on = !!busyAct && lead.getAttribute('data-ham-act') === busyAct;
      const isBusy = lead.getAttribute('aria-busy') === 'true';
      if (on && !isBusy) {
        lead.setAttribute('data-ham-label', lead.textContent);
        lead.setAttribute('data-ham-was-disabled', lead.getAttribute('aria-disabled') === 'true' ? 'true' : '');
        lead.setAttribute('data-ham-title', lead.getAttribute('title') || '');
        lead.setAttribute('aria-busy', 'true'); lead.setAttribute('aria-disabled', 'true'); lead.removeAttribute('title');
        lead.textContent = '';
        const sp = document.createElement('span'); sp.className = 'toast-spinner cue-acting-spin'; lead.appendChild(sp);
        lead.appendChild(document.createTextNode(' ' + String(caption || 'acting…')));
      } else if (!on && isBusy) {
        lead.removeAttribute('aria-busy');
        if (lead.getAttribute('data-ham-was-disabled') === 'true') lead.setAttribute('aria-disabled', 'true'); else lead.removeAttribute('aria-disabled');
        const title = lead.getAttribute('data-ham-title');
        if (title) lead.setAttribute('title', title); else lead.removeAttribute('title');
        lead.textContent = lead.getAttribute('data-ham-label') || '';
        lead.removeAttribute('data-ham-label'); lead.removeAttribute('data-ham-was-disabled'); lead.removeAttribute('data-ham-title');
      }
    }
    // Mark rows / sub-rows acting; captions are real nodes so a kept row
    // keeps its caption and a re-rendered one gets it back.
    function stageTrackerPendingSync(el) {
      if (!el || typeof el.querySelectorAll !== 'function') return;
      const actingHover = typeof stageTrackerActingHover === 'function' ? stageTrackerActingHover : null;
      if (actingHover) actingHover(el.querySelectorAll('[data-ham-own-title]'), '');
      if (typeof stageTrackerDecisionMarkSync === 'function') stageTrackerDecisionMarkSync(el);
      const want = {}, busy = {};
      for (const p of _stageTrackerPending) for (const k of p.keys) { want[k] = p.caption; if (p.busy) busy[k] = p; }
      if (typeof stageTrackerDecisionMarkCaptions === 'function') stageTrackerDecisionMarkCaptions(want);
      const nodes = Array.from(el.querySelectorAll('[data-ham-key], [data-ham-sub-key]'));
      for (const n of nodes) {
        const key = n.getAttribute('data-ham-sub-key') || n.getAttribute('data-ham-key');
        stageTrackerLeadBusySync(n.querySelector(':scope > .ham-row-head .ham-lead-act[data-ham-act]'), busy[key] ? busy[key].busy : '', busy[key] ? busy[key].caption : '');
        // An issue drawn under its pull request has no strip: its caption stands
        // beside its title, unless it is the pull request's and so on that strip.
        const inGroup = n.classList.contains('ham-pr-group-issue');
        const strip = n.querySelector(inGroup ? ':scope > .ham-row-head > .ham-pr-group-marks' : ':scope > .ham-strip-row');
        const over = inGroup && n.getAttribute('data-ham-own') === null && n.parentNode.parentNode;
        const cap = over && want[over.getAttribute('data-ham-key')] ? '' : want[key];
        // The caption lives inside the lit chevron (the pill), never as a
        // separate element beside the ✓ badge (#15126); a row without a
        // lit chevron (a cap-only strip) falls back to the strip row.
        const host = strip ? (strip.querySelector(':scope > .ham-strip > .ham-seg.active:not(.cap)') || strip) : null;
        let capEl = strip ? (strip.querySelector(':scope > .cue-acting-cap') || (host !== strip ? host.querySelector(':scope > .cue-acting-cap') : null)) : null;
        if (cap) {
          n.classList.add('cue-acting');
          if (capEl && capEl.parentNode !== host) { capEl.remove(); capEl = null; }
          if (host && !capEl) { capEl = document.createElement('span'); capEl.className = 'cue-acting-cap'; capEl.setAttribute('role', 'status'); const sp = document.createElement('span'); sp.className = 'toast-spinner cue-acting-spin'; capEl.appendChild(sp); capEl.appendChild(document.createTextNode('')); host.appendChild(capEl); }
          if (actingHover && host && host !== strip) actingHover([host], cap);
          if (capEl) { capEl.lastChild.nodeValue = cap; capEl.setAttribute('data-short', (typeof stageTrackerChevronShort === 'function' && stageTrackerChevronShort(cap)) || cap); if (!actingHover) capEl.title = cap; capEl.setAttribute('aria-label', cap); capEl.setAttribute('tabindex', '0'); }
        } else {
          n.classList.remove('cue-acting');
          if (capEl) capEl.remove();
        }
      }
    }
    // Pure: the row's advisory block when it is one (tracker-row.js owns the
    // detection for the chevron; here only the server's flag counts).
    function stageTrackerAdvisoryOf(item) {
      return item && item.kind !== 'pr' && item.advisory && typeof item.advisory === 'object' ? item.advisory : null;
    }
    // Pure: the hive's standing deferral of a PR row's current head
    // (stage_tracker_deferral.go) while the PR in progress chevron reads
    // Deferred, else null.
    function stageTrackerDeferralOf(item) {
      if (!item || item.kind !== 'pr' || !item.deferral || typeof item.deferral !== 'object') return null;
      const code = item.code_activity;
      const head = String(item.head || '');
      if (!code || code.state !== 'deferred' || String(code.head || '') !== head || String(item.deferral.head || '') !== head) return null;
      return item.deferral;
    }
    // The Close-now hint and confirm text of a deferred PR row.
    function stageTrackerDeferralCloseHint(deferral) {
      const s = deferral && Array.isArray(deferral.successors) ? deferral.successors : [];
      return (s.length ? 'successor ' + s.join(', ') + ' · ' : '') + "closes as won't-fix";
    }
    function stageTrackerDeferralCloseMessage(items, refs, who) {
      const d = items && items.length === 1 ? stageTrackerDeferralOf(items[0]) : null;
      const s = d && Array.isArray(d.successors) && d.successors.length ? ' The work continues in ' + d.successors.join(', ') + '.' : '';
      return 'Close ' + refs + ' now, as ' + who + '? ' + (d && d.actor ? d.actor : 'The hive') + ' deferred it and says a maintainer may close it.' + s + " It closes as won't-fix with an attributed note.";
    }
    // A row action whose target mapping came up empty says so instead of
    // returning silently (hivecommons/hive#15436).
    function stageTrackerNothingToActOn(id, rows) {
      const refs = (rows || []).map(stageTrackerRefOf).filter(Boolean).join(', ');
      if (typeof showToast === 'function') showToast(((typeof stageTrackerCIVerbLabel === 'function' ? stageTrackerCIVerbLabel(id, (rows || [])[0]) : '') || stageTrackerActionLabel(id)) + ': nothing to act on' + (typeof stageTrackerGateStaleNote === 'function' ? stageTrackerGateStaleNote(rows) : (refs ? ' — ' + refs + ' is not waiting on that decision' : '')), 'warning'); if (typeof stageTrackerGateRefresh === 'function') stageTrackerGateRefresh();
    }
    // A copy must identify the selected item, not its parent issue or a
    // decision target. Keep the canonical URL (including its forge host).
    function stageTrackerCopyLink(item) {
      if (!item || (item.kind !== 'issue' && item.kind !== 'pr')) return '';
      const url = String(item.url || '');
      const m = /^https?:\/\/[^/]+\/[^/]+\/[^/]+\/(issues|pull)\/(\d+)(?:[?#].*)?$/.exec(url);
      return m && m[1] === (item.kind === 'pr' ? 'pull' : 'issues') && Number(m[2]) === Number(item.number) && Number(item.number) > 0 ? url : '';
    }
    async function runRowAction(action, row) {
      let items = Array.isArray(row) ? row.slice() : (row ? [row] : []);
      const id = action;
      const rows = items.slice();
      if (!items.length) return { toasts: [], pending: [] };
      // A Simple row's button acts on the item the row speaks for; the server
      // already said a decision is owed on it (tracker-row-simple.js).
      const simpleItems = typeof stageTrackerSimpleActionItems === 'function' ? stageTrackerSimpleActionItems(items, id) : null;
      if (simpleItems) items = simpleItems;
      if (id === 'decide:close-issue') {
        // Never remap an issue close through its covering PR or fan it out.
        if (items.length !== 1 || !stageTrackerActionRequest(items[0], id)) {
          stageTrackerNothingToActOn(id, rows);
          return { toasts: [], pending: [] };
        }
        const key = stageTrackerItemKey(items[0]);
        if (_stageTrackerCloseIssueBusy.has(key) || _stageTrackerPending.some(p => p.keys.indexOf(key) >= 0)) return { toasts: [], pending: [] };
        _stageTrackerCloseIssueBusy.add(key);
        try {
          const payload = await stageTrackerActionPayload(items, id, rows);
          if (payload == null) return { toasts: [], pending: [], cancelled: true };
          const results = await stageTrackerRunActions(items, id, payload, rows);
          return { toast: results.toasts[0] || null, toasts: results.toasts, pending: results.pending, results };
        } finally {
          _stageTrackerCloseIssueBusy.delete(key);
        }
      }
      if (id === 'open') {
        for (const it of items) if (it.url) window.open(it.url, '_blank', 'noopener');
        return { toasts: [], pending: [] };
      }
      if (id === 'open:triage-pr') {
        // The contributor PR on an untriaged issue (hivecommons/hive#19843).
        for (const it of items) { const a = stageTrackerTriagePRAction(it); if (a && a.url) window.open(a.url, '_blank', 'noopener'); }
        return { toasts: [], pending: [] };
      }
      if (id === 'open:review') {
        // The 090 row's diff on GitHub (hivecommons/hive#24141).
        for (const it of items) { const u = stageTrackerReviewUrl(it); if (u) window.open(u, '_blank', 'noopener'); }
        return { toasts: [], pending: [] };
      }
      if (id === 'open:filed-for-help-setting') {
        // Settings → Labels, at project.filed_for_help_release_after.
        location.hash = '#settings/' + encodeURIComponent('project.filed_for_help_release_after');
        return { toasts: [], pending: [] };
      }
      if (id === 'open:app-settings') {
        // The App settings page: the link the server put on the option.
        const url = stageTrackerBlockerOptionUrl(items[0], id);
        if (url) window.open(url, '_blank', 'noopener'); else showToast('No App settings link — the GitHub App slug is not configured', 'error');
        return { toasts: [], pending: [] };
      }
      if (id === 'blocker:wait' || id === 'blocker:patch') {
        showToast(id === 'blocker:wait' ? 'Left as is — the row stays blocked until the permission is granted or a person acts.' : 'Not available: the hive has no identity that may push workflow files.', 'info');
        return { toasts: [], pending: [] };
      }
      if (id === 'notes') {
        // The phone tier's way in (the row's 🗒 only shows there once the
        // item has notes): open the first selected row's expander.
        if (items[0]) hamNotesOpenFor(items[0]);
        return { toasts: [], pending: [] };
      }
      if (id === 'copy') {
        try {
          const links = items.map(stageTrackerCopyLink);
          if (links.some(url => !url)) throw new Error('No matching GitHub link for the selected item — refresh the tracker and try again');
          try {
            if (!navigator.clipboard) throw new Error('clipboard unavailable');
            await navigator.clipboard.writeText(links.join('\n'));
          } catch (e) {
            if (typeof stageTrackerCopyByHand === 'function' && stageTrackerCopyByHand(links)) return { toasts: [], pending: [] };
            throw e;
          }
          showToast(items.length > 1 ? 'Copied ' + items.length + ' links' : 'Link copied', 'success');
        } catch (e) { showToast('Could not copy: ' + (e && e.message ? e.message : 'clipboard unavailable'), 'error'); }
        return { toasts: [], pending: [] };
      }
      if (id === 'report') {
        // "Report this row" (hivecommons/hive#28749) opens the Report an
        // Issue form with the row's facts filled in; nothing is sent until
        // the person submits the form there.
        if (items[0] && typeof stageTrackerOpenRowReport === 'function') stageTrackerOpenRowReport(items[0]);
        return { toasts: [], pending: [] };
      }
      if (id === 'decide:adopt') {
        // Adopt acts on the nudged PR row itself (072, not a decision park)
        // or on the row whose decision card offers it.
        items = items.filter(it => stageTrackerAdoptOffered(it) || stageTrackerServerOption(it, 'decide:adopt'));
        if (!items.length) return { toasts: [], pending: [] };
      } else if (id === 'decide:release-queue') {
        // The release acts on the row that offers it: the adoption field's
        // affordance, the row whose decision card offers it, or the PR
        // waiting on its contributor (its takeover block).
        items = items.filter(it => stageTrackerReleaseOffered(it) || stageTrackerServerOption(it, 'decide:release-queue') || (it.takeover && (it.takeover.release || it.takeover.release_reason)));
        if (!items.length) return { toasts: [], pending: [] };
      } else if (id === 'decide:delegate-all') {
        // The issue row itself is the request; the server fans out per PR.
        items = items.filter(it => stageTrackerNestedOpenPRs(it).length >= STAGE_TRACKER_DELEGATE_ALL_MIN);
        // Every PR still mid-flight: nothing to send (the menu disables it).
        if (typeof stageTrackerMidFlightOf === 'function' && items.length && items.every(it => stageTrackerNestedOpenPRs(it).every(stageTrackerMidFlightOf))) {
          showToast('Let hive decide — all PRs: not yet, CI or review is still running on each', 'info');
          return { toasts: [], pending: [] };
        }
      } else if (id === 'decide:adopt-now' || stageTrackerActionBase(id) === 'decide:reroute') {
        // Adopt now / Reroute act on the PR waiting on its contributor (072 / 071).
        items = items.map(stageTrackerTakeoverTarget).filter(Boolean);
        if (!items.length) return { toasts: [], pending: [] };
      } else if (id === 'accept-triage') {
        // Accept triage acts on the issues waiting on it; a bulk selection
        // may carry PRs or issues past 015, which are skipped and counted
        // out in the menu label ("3 of 4").
        items = items.filter(stageTrackerTriageNeeded);
        if (!items.length) { stageTrackerNothingToActOn(id, rows); return { toasts: [], pending: [] }; }
      } else if (id === 'decide:close-read') {
        // Close (read) acts on the advisory row itself: an advisory is not
        // a decision park, so it has no decision target
        // (hivecommons/hive#15436 — the click used to map to nothing and
        // return without a request, a dialog or a toast).
        items = items.filter(stageTrackerAdvisoryOf);
        if (!items.length) { stageTrackerNothingToActOn(id, rows); return { toasts: [], pending: [] }; }
      } else if (id === 'decide:close-deferred') {
        // Close now acts on the deferred PR row itself: a deferral is not a
        // decision park, so it has no decision target.
        items = items.filter(it => { const d = stageTrackerDeferralOf(it); return !!(d && d.close_ok); });
        if (!items.length) { stageTrackerNothingToActOn(id, rows); return { toasts: [], pending: [] }; }
      } else if (id === 'release' || id === 'gate:confirm-sentinel') {
        // An issue row drawn through its one covering PR shows the PR's hold
        // or sentinel on its gate pill (stageTrackerHumanGateReasons reads
        // the PR's): Release hold / Confirm safe act on that PR, as Approve
        // does, unless the issue carries the hold or sentinel itself
        // (hivecommons/hive#17564 — the release ran on the issue and no-oped).
        const carries = x => !!x && (id === 'release' ? (!!x.hold || (Array.isArray(x.modifiers) && x.modifiers.indexOf('hold') >= 0)) : !!x.sentinel_alert);
        const seen = {};
        items = items.map(it => {
          if (!it || it.kind === 'pr' || carries(it)) return it;
          const here = (Array.isArray(it.linked_prs) ? it.linked_prs : []).filter(lp => lp && (!Number(lp.drawn_under) || Number(lp.drawn_under) === Number(it.number)) && stageTrackerLinkedPROpen(lp, it));
          return here.length === 1 && carries(here[0]) ? stageTrackerLinkedPRItem(it, here[0]) : it;
        }).filter(t => t && !seen[stageTrackerItemKey(t)] && (seen[stageTrackerItemKey(t)] = true));
      } else if (id === 'decide:release-filed-for-help') {
        // "Let <filer> work on this" acts on the item whose decision card
        // offers it, the same item the row's lead button is drawn from
        // (stageTrackerLeadActions). A stuck filed-for-help issue sits at
        // 010 with no decision target, so the generic decide:* mapping
        // below found nothing to act on (hivecommons/hive#25435).
        const seen = {};
        items = items.map(it => { const dec = stageTrackerServerOption(it, id) ? stageTrackerDecisionOf(it) : null; return dec ? dec.item : null; })
          .filter(t => t && !seen[stageTrackerItemKey(t)] && (seen[stageTrackerItemKey(t)] = true));
        if (!items.length) { stageTrackerNothingToActOn(id, rows); return { toasts: [], pending: [] }; }
      } else if (id === 'decide:give-back-to-agents') {
        // "Give it back to agents" acts on the churn-withheld issue whose
        // decision card offers it (hivecommons/hive#26501): like a stuck
        // filed-for-help issue it sits at 010 with no parked PR, so the
        // generic decide:* mapping finds nothing to act on.
        const seen = {};
        items = items.map(it => { const dec = stageTrackerServerOption(it, id) ? stageTrackerDecisionOf(it) : null; return dec ? dec.item : null; })
          .filter(t => t && !seen[stageTrackerItemKey(t)] && (seen[stageTrackerItemKey(t)] = true));
        if (!items.length) { stageTrackerNothingToActOn(id, rows); return { toasts: [], pending: [] }; }
      } else if (id.indexOf('decide:') === 0) {
        // A row decides its parked PR when it has one (the issue's stage is
        // only mirrored from it); dedupe when the PR row is selected too.
        const seen = {};
        // Bulk delegation expands a parent with no single target into the
        // same open PRs as delegate-all — before deduping, so a selected
        // parent and its sub-rows run each PR once, with every PR named in
        // the shared confirmation. A parent with one parked PR keeps
        // deciding just that PR ("Decide PR #N › Let hive decide").
        items = [].concat(...(simpleItems ? [items] : items.map(it => stageTrackerGateTargets(it, id))))
          .filter(t => t && !seen[stageTrackerItemKey(t)] && (seen[stageTrackerItemKey(t)] = true));
        if (!items.length) { stageTrackerNothingToActOn(id, rows); return { toasts: [], pending: [] }; }
        // A decision on a head whose CI or review is still running is not
        // sent (hivecommons/hive#18889): the menu draws it disabled, and a
        // click that beat the repaint is answered with the reason.
        if (typeof stageTrackerMidFlightApply === 'function' && STAGE_TRACKER_MIDFLIGHT_VERBS.indexOf(id) >= 0) {
          const ready = items.filter(t => !stageTrackerMidFlightOf(t));
          if (ready.length < items.length) {
            const held = items.filter(t => stageTrackerMidFlightOf(t));
            showToast(((typeof stageTrackerCIVerbLabel === 'function' ? stageTrackerCIVerbLabel(id, held[0]) : '') || stageTrackerActionLabel(id)) + ': not yet — ' + held.map(t => stageTrackerRefOf(t) + ' ' + stageTrackerMidFlightWhy(t)).join('; '), 'info');
            if (!ready.length) return { toasts: [], pending: [] };
            items = ready;
          }
        }
      }
      const payload = await stageTrackerActionPayload(items, id, rows);
      if (payload == null) return { toasts: [], pending: [], cancelled: true };
      const results = await stageTrackerRunActions(items, id, payload, rows);
      return { toast: results.toasts[0] || null, toasts: results.toasts, pending: results.pending, results };
    }
    // Pure: the PR a takeover action acts on — the PR row itself, or the
    // issue's nested PR waiting on its contributor.
    function stageTrackerTakeoverTarget(item) {
      if (!item) return null;
      if (item.kind === 'pr') return stageTrackerTakeoverOf(item) ? item : null;
      for (const lp of (Array.isArray(item.linked_prs) ? item.linked_prs : [])) {
        if (lp && lp.takeover) return stageTrackerItemByKey(_stageTracker, stageTrackerItemKey({ repo: item.repo, kind: 'pr', number: lp.number })) || stageTrackerLinkedPRItem(item, lp);
      }
      return null;
    }
    // Pure: the link a blocker option carries (decision_needed.options[].url).
    function stageTrackerBlockerOptionUrl(item, id) {
      const d = item && item.decision_needed;
      const opts = d && Array.isArray(d.options) ? d.options : [];
      for (const o of opts) if (o && o.action === id && o.url) return o.url;
      return (item && item.optionUrls && item.optionUrls[id]) || '';
    }
    // Menu / selection bar entry point: items are the clicked or selected rows.
    async function stageTrackerDoAction(items, id) { return runRowAction(id, items); }

    /* ---- Activity monitor sounds (#13275) ---------------------------------
       Opt-in "bug zapper" when a PR the tab was already watching merges,
       and a short bee-like buzz when an issue or PR first appears.
       The merge detector is pure (stageTrackerMergeState +
       stageTrackerCarryOpen + stageTrackerNewlyMerged, run under node by
       stage_tracker_merge_sound_test.go): a PR counts as newly merged when
       an earlier payload listed it open and a later one lists it merged —
       a stage at/after the terminal cap, or its key in recently_merged
       (the audit log's pr_merged entries, which is how a PR that simply
       dropped out of the open list is told apart from one closed
       unmerged). The open list and the audit entry do not always land in
       the same payload — a webhook-patched snapshot can drop the PR a poll
       before the poller records the merge — so a PR seen open is carried
       as "still open" after it vanishes until recently_merged settles it.
       recently_merged may name the repo by its short name; it is matched
       against the owner/name the items carry. First load has no previous
       payload, so it never fires; issues never fire; a per-PR "zapped" set
       stops replays; N merges in one refresh play at most
       STAGE_TRACKER_SOUND_MAX_PLAYS zaps. The new-item detector
       (stageTrackerOpenKeys + stageTrackerNewlyOpened) works the same way
       on every item's key with a per-key "buzzed" set and the same cap.
       Both sounds are synthesised with the Web Audio API (no asset, no
       URL — the CSP allows neither). Zap: a bug-zapper arc baked into one
       buffer — a ~4 ms broadband "snap", then a sizzle of bright noise
       and a 240 Hz square chopped by a 120 Hz rectified mains pulse
       train, with a random sputter gate (the arc drops out and
       re-strikes), under a fast-attack / ~80 ms-sustain / decaying
       envelope, high-passed at 700 Hz. Buzz: a sawtooth near 120 Hz with a ~30 Hz
       amplitude tremolo through a lowpass, quieter than the zap. The
       AudioContext is created lazily on a user gesture and resumed when
       suspended; a context the autoplay policy still holds suspended at
       play time re-arms the gesture listeners instead of queueing stale
       voices. A reload (the SPA reloads itself whenever the hive deploys
       a new version) is a fresh document with no user activation, so a
       context created for the first automatic play after it is suspended
       and every zap/buzz is dropped until the user clicks or presses a
       key on the page: the chip turns amber and a one-time toast with an
       "Enable sounds" action says so, instead of failing silently. Gesture
       plays (▶ Play, turning sound on) start their voices inside the
       gesture itself alongside resume() — WebKit unlocks the context on
       either, and only inside the gesture — and a resume() that resolves
       before the state has flipped waits for statechange rather than
       counting as blocked. */
    const STAGE_TRACKER_SOUND_KEY = 'hive.tracker.sound';
    const STAGE_TRACKER_SOUND_MAX_PLAYS = 2;
    const STAGE_TRACKER_SOUND_OFFSET_S = 0.26;
    const STAGE_TRACKER_SOUND_MASTER_GAIN = 0.5;
    const STAGE_TRACKER_ZAP_S = 0.45;
    const STAGE_TRACKER_ZAP_SNAP_DECAY = 900;
    const STAGE_TRACKER_ZAP_MAINS_HZ = 120;
    const STAGE_TRACKER_ZAP_PULSE_POW = 6;
    const STAGE_TRACKER_ZAP_SQUARE_HZ = 240;
    const STAGE_TRACKER_ZAP_NOISE_MIX = 0.75;
    const STAGE_TRACKER_ZAP_SQUARE_MIX = 0.25;
    const STAGE_TRACKER_ZAP_SPUTTER_P = 0.02;
    const STAGE_TRACKER_ZAP_RESTRIKE_P = 0.25;
    const STAGE_TRACKER_ZAP_ATTACK_S = 0.004;
    const STAGE_TRACKER_ZAP_SUSTAIN_S = 0.08;
    const STAGE_TRACKER_ZAP_DECAY = 7;
    const STAGE_TRACKER_ZAP_HIGHPASS_HZ = 700;
    const STAGE_TRACKER_GAIN_FLOOR = 0.0001;
    const STAGE_TRACKER_BUZZ_S = 0.18;
    const STAGE_TRACKER_BUZZ_MASTER_GAIN = 0.2;
    const STAGE_TRACKER_BUZZ_HZ = 120;
    const STAGE_TRACKER_BUZZ_DRIFT_HZ = 14;
    const STAGE_TRACKER_BUZZ_TREMOLO_HZ = 30;
    const STAGE_TRACKER_BUZZ_TREMOLO_DEPTH = 0.45;
    const STAGE_TRACKER_BUZZ_LOWPASS_HZ = 900;
    const STAGE_TRACKER_BUZZ_ATTACK_S = 0.015;
    // User-supplied clips (settings modal): one per event, kept in
    // IndexedDB as raw bytes and decoded on the AudioContext when it exists.
    const STAGE_TRACKER_VOLUME_KEY = 'hive.tracker.sound.volume';
    const STAGE_TRACKER_VOLUME_MAX = 100;
    const STAGE_TRACKER_VOLUME_DEFAULT = 100;
    const STAGE_TRACKER_CLIP_DB = 'hive-tracker-sounds';
    const STAGE_TRACKER_CLIP_STORE = 'clips';
    const STAGE_TRACKER_CLIP_MAX_BYTES = 4 * 1024 * 1024;
    const STAGE_TRACKER_CLIP_PREVIEW_GAP_S = 0.12;
    // AudioContext.resume() is asynchronous (and in Safari the context is
    // 'suspended' or 'interrupted' until it settles): a play inside a user
    // gesture waits this long for it; an automatic play waits only briefly so
    // voices never queue up and burst out together on a later gesture.
    const STAGE_TRACKER_GESTURE_RESUME_MS = 1000;
    const STAGE_TRACKER_AUTO_RESUME_MS = 250;
    const STAGE_TRACKER_SOUND_BLOCKED_MSG = 'The browser blocked audio for this page — click ▶ Play again, or allow sound/auto-play for this site in the browser\'s site settings.';
    const STAGE_TRACKER_SOUND_UNSUPPORTED_MSG = 'This browser has no Web Audio support, so the tracker sounds cannot play.';
    const STAGE_TRACKER_SOUND_PLAYING_LABEL = 'Playing…';
    // Autoplay-policy affordance: shown once per page load when sound is on
    // but the browser holds the audio engine back until a click or key press
    // on this page (every reload — including the automatic one on a new hive
    // version — starts without user activation).
    const STAGE_TRACKER_SOUND_HELD_MSG = 'Tracker sounds are on, but the browser holds audio back until you click or press a key on this page.';
    const STAGE_TRACKER_SOUND_HELD_SKIPPED_MSG = ' A zap or buzz was just skipped.';
    const STAGE_TRACKER_SOUND_HELD_ACTION = 'Enable sounds';
    const STAGE_TRACKER_SOUND_HELD_TOAST_MS = 60000;
    const STAGE_TRACKER_SOUND_HELD_CLASS = 'ham-sound-blocked';
    const STAGE_TRACKER_SOUND_HELD_TITLE = 'Sound on, but held back by the browser until you click or press a key on this page';
    // Gestures the autoplay policies count as user activation: WebKit does
    // not treat every pointerdown as one, so click and touchend are armed too.
    const STAGE_TRACKER_PRIME_EVENTS = Object.freeze(['pointerdown', 'keydown', 'click', 'touchend']);
    const STAGE_TRACKER_SOUND_KINDS = Object.freeze({
      open: { label: 'Open sound', builtin: 'Built-in (bee buzz)', event: 'a new issue or pull request appears' },
      merge: { label: 'Merge sound', builtin: 'Built-in (zapper)', event: 'a pull request merges' },
    });
    var _stageTrackerMergeState = null;
    var _stageTrackerZapped = {};
    var _stageTrackerOpenState = null;
    var _stageTrackerBuzzed = {};
    var _stageTrackerAudioCtx = null;
    var _stageTrackerSoundOn = false;
    var _stageTrackerSoundPrimed = false;
    var _stageTrackerSoundHeldShown = false;
    var _stageTrackerVolume = STAGE_TRACKER_VOLUME_DEFAULT;
    // kind → { name, bytes (ArrayBuffer), buffer (AudioBuffer|null), failed }
    var _stageTrackerClips = { open: null, merge: null };
    var _stageTrackerSettingsReturnFocus = null;
