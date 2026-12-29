    /* ---- "Copy link" in the row menu (hivecommons/hive#28014) -------------
       The first entry of the menu, however the menu's list was made: the
       server's short list (simple.surface.menu) names decisions only, and a
       link is not one. It copies the address of the item the menu is open on,
       which is the item its header line names. */
    // Pure: the item a number link in a row's head points at, as
    // { key, item }, or null when the event was not on such a link. A Simple
    // row draws an issue and its pull request in one head, so the row alone
    // does not say which was clicked. A #N inside a sentence or a chip is not
    // one of the row's items.
    function stageTrackerMenuLinkItem(target) {
      const a = target && target.closest ? target.closest('.ham-row-head a.ham-ref, .ham-row-head a.ham-pr-ref, .ham-phone-line a.ham-ref') : null;
      if (!a || a.closest('.ham-badges, .ham-pr-group-marks')) return null;
      const url = String(a.getAttribute('href') || '');
      const m = /^https?:\/\/[^/]+\/([^/]+\/[^/]+)\/(issues|pull)\/(\d+)(?:[?#].*)?$/.exec(url);
      if (!m) return null;
      const item = { repo: m[1], kind: m[2] === 'pull' ? 'pr' : 'issue', number: Number(m[3]), url, link_only: true };
      return { key: stageTrackerItemKey(item), item };
    }
    // Pure: one item's menu with Copy link first. An item the board only links
    // to (a closed issue) has nothing else to offer.
    function stageTrackerMenuCopyFirst(item, actions) {
      const ok = !!stageTrackerCopyLink(item);
      const copy = { id: 'copy', label: STAGE_TRACKER_ACTION_LABELS.copy, enabled: ok, why: ok ? '' : 'No GitHub link' };
      return [copy].concat(item.link_only ? [] : (actions || []).filter(a => a && a.id !== 'copy'));
    }
    // The browser has no clipboard here, or refused it: show the text in the
    // dashboard's own viewer, to copy by hand.
    function stageTrackerCopyByHand(links) {
      if (typeof hiveExportViewer !== 'function') return false;
      hiveExportViewer({ title: links.length > 1 ? links.length + ' links' : 'Link', text: links.join('\n'), sourceURL: links.length > 1 ? '' : links[0], allowOpen: true, note: 'The browser did not allow copying. Select the text and copy it from here.' });
      return true;
    }
