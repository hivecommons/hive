    // ---- expanders that stay as the reader left them ----
    // A region the dashboard redraws while it polls is new markup each time,
    // and a <details> in it came back closed: the reader opened a report
    // and it closed again at once (hivecommons/hive#27841). Whether an
    // expander is open is the reader's, not the data's. A <details> in such a
    // region names itself:
    //
    //   data-keep="runs:history"    a key that does not change with the data
    //
    // and this file does the rest: it notes what the reader opens or closes,
    // opens the same one in whatever is drawn next, and keeps that in this
    // browser (hivePrefs), so a reload keeps it too.
    // stage_tracker_disclosure.test.js fails on a <details> with no name.
    // Each function stands alone: every painted region goes through them, and
    // the page's own tests lift the paint path function by function.
    function disclosureRules() {
      // most: the oldest choice is forgotten past this many.
      return { prefs: 'hive.dashboard.disclosures', version: 1, most: 200, selector: 'details[data-keep]' };
    }
    // [{ key, open }], oldest first.
    function disclosureStore() {
      if (disclosureStore.items) return disclosureStore.items;
      const rules = disclosureRules();
      const saved = typeof hivePrefs !== 'undefined' && hivePrefs ? hivePrefs.get(rules.prefs, null) : null;
      disclosureStore.items = saved && saved.v === rules.version && Array.isArray(saved.items) ? saved.items.filter(e => e && e.key) : [];
      return disclosureStore.items;
    }
    function disclosureSave() {
      const rules = disclosureRules(), items = disclosureStore();
      while (items.length > rules.most) items.shift();
      if (typeof hivePrefs !== 'undefined' && hivePrefs) hivePrefs.set(rules.prefs, { v: rules.version, items });
    }
    // The reader's own open or close, noted once.
    function disclosureNote(el) {
      const key = el.getAttribute('data-keep'), store = disclosureStore();
      if (!key) return;
      const known = store.find(e => e.key === key);
      if (known ? known.open === !!el.open : !!el.open === el.hasAttribute('data-keep-open')) return;
      if (known) store.splice(store.indexOf(known), 1);
      store.push({ key, open: !!el.open });
      disclosureSave();
    }
    // Put every named expander under root back as the reader left it. An
    // expander drawn open by default is marked, so closing it counts.
    function disclosureRestore(root) {
      if (!root || typeof root.querySelectorAll !== 'function') return;
      const list = Array.from(root.querySelectorAll(disclosureRules().selector));
      if (typeof root.matches === 'function' && root.matches(disclosureRules().selector)) list.unshift(root);
      for (const el of list) {
        if (el._disclosureSeen) continue;
        el._disclosureSeen = true;
        if (el.open) el.setAttribute('data-keep-open', '');
        if (!el.getAttribute('data-keep')) continue;
        const known = disclosureStore().find(e => e.key === el.getAttribute('data-keep'));
        if (known && el.open !== known.open) el.open = known.open;
      }
    }
    // Before a region is painted again: a click whose toggle event has not
    // been delivered yet still counts.
    function disclosureCapture(root) {
      if (!root || typeof root.querySelectorAll !== 'function') return;
      root.querySelectorAll(disclosureRules().selector).forEach(el => { if (el._disclosureSeen) disclosureNote(el); });
    }
    // Pure: markup without what this file and the reader add to a <details>,
    // so an opened expander is not read as changed data.
    function disclosureBare(html) {
      return String(html).replace(/<details\b[^>]*>/g, tag => tag.replace(/ (?:open|data-keep-open)(?:="")?(?=[ >])/g, ''));
    }
    // toggle does not bubble, so it is caught on the way down. Regions painted
    // without setIfChanged are seen by the observer, before the browser draws.
    (function disclosureWire() {
      if (typeof document === 'undefined' || typeof document.addEventListener !== 'function') return;
      document.addEventListener('toggle', e => {
        const el = e.target;
        if (el && el._disclosureSeen && typeof el.matches === 'function' && el.matches(disclosureRules().selector)) disclosureNote(el);
      }, true);
      if (typeof MutationObserver !== 'function' || !document.documentElement) return;
      new MutationObserver(records => {
        for (const r of records) r.addedNodes.forEach(n => { if (n.nodeType === 1) disclosureRestore(n); });
      }).observe(document.documentElement, { childList: true, subtree: true });
    })();
