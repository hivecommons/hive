    // ── Keep the rows a re-render did not change ────────────────────────
    // A list whose rows skip drawing while off screen (css/knowledge.css,
    // .kb-fact-item { content-visibility: auto; contain-intrinsic-size: auto
    // 80px }) stands every row at an 80px placeholder until it is drawn, but
    // a drawn row is 150px or more. A re-render that replaces the whole list
    // (a selection, a timed refresh) replaces every node, so the list
    // collapses to placeholders for a moment — measured in Chrome: the
    // content went from 2177px to 1555px for about 50ms, the browser pulled
    // the section's scroll position from 1418 to 995, and nothing put it
    // back (hivecommons/hive#27798). Keeping the node of every row whose
    // html did not change keeps its height with it: the list never gets
    // shorter, so the position is never pulled.
    // Used by the Inbox (js/inbox.js) and the Knowledge facts
    // (js/knowledge.js), which render their rows as one html string and
    // paint it with innerHTML.
    // How far below the sheet's 80px placeholder a remembered height has to
    // be before it is worth an inline style: smaller differences are left to
    // the sheet.
    const LIST_ROW_REMEMBER_MIN_PX = 1;
    // The row's own style attribute is not part of what a re-render decides:
    // the height remembered below lives there, and a row kept for its html
    // must not be dropped for it. Only the element's own opening tag is
    // normalized, never the html inside it.
    function listRowHtmlNormalized(node) {
      return String(node && node.outerHTML || '').replace(/^(<[^>]*?)\sstyle="[^"]*"/, '$1');
    }
    // True when two list children are the same row: the html a re-render
    // would paint for it is the html that is already there.
    function listRowSameHtml(oldNode, freshNode) {
      return !!oldNode && !!freshNode && listRowHtmlNormalized(oldNode) === listRowHtmlNormalized(freshNode);
    }
    // Remember each row's drawn height on the node itself. A node that is
    // detached and put back stands at its contain-intrinsic-size placeholder
    // while it is off screen, and the browser's own memory of the drawn size
    // does not survive every such move: the remembered height makes the
    // placeholder the height the row had, so a kept row never changes the
    // list's height at all.
    function listRowRememberSizes(node) {
      if (!node) return;
      const rows = node.classList && node.classList.contains('kb-fact-item')
        ? [node]
        : (node.querySelectorAll ? Array.prototype.slice.call(node.querySelectorAll('.kb-fact-item')) : []);
      for (let i = 0; i < rows.length; i++) {
        const r = rows[i].getBoundingClientRect();
        if (r && r.height >= LIST_ROW_REMEMBER_MIN_PX) {
          try { rows[i].style.setProperty('contain-intrinsic-size', 'auto ' + Math.round(r.height) + 'px'); } catch (e) { /* a stand-in without CSSOM */ }
        }
      }
    }
    // Paint a list-bearing container while keeping the node of every child
    // row whose html did not change. The list is the container itself when
    // it carries the selector (the Knowledge facts list), else its first
    // descendant that does (the Inbox's list inside the panel). keyOf(child)
    // is the child's stable key (its data-inbox-key, its thread id, its fact
    // slug and layer), or null for a child that is not a row (a heading, a
    // pagination bar) and is always painted fresh. paint() does the actual
    // innerHTML write; the nodes to keep are taken out of its way first, by
    // reference, and put back into the painted list afterwards.
    function listKeepRowsList(container, listSelector) {
      if (!container || !container.querySelectorAll) return null;
      if (container.matches && container.matches(listSelector)) return container;
      return container.querySelector ? container.querySelector(listSelector) : null;
    }
    function listKeepRowsPaint(container, listSelector, keyOf, paint) {
      if (typeof paint !== 'function') return;
      const oldList = listKeepRowsList(container, listSelector);
      const stash = {};
      if (oldList && oldList.children) {
        Array.prototype.forEach.call(oldList.children, function(c) {
          const k = keyOf(c);
          if (k != null && !(k in stash)) {
            listRowRememberSizes(c);
            stash[k] = c;
          }
        });
      }
      paint();
      const freshList = listKeepRowsList(container, listSelector);
      if (!freshList || !freshList.children || !freshList.replaceChild || !Object.keys(stash).length) return;
      // The list may paint itself around the children as they are replaced.
      Array.prototype.forEach.call(Array.prototype.slice.call(freshList.children), function(c) {
        const k = keyOf(c);
        const old = k != null ? stash[k] : null;
        if (old && old !== c && listRowSameHtml(old, c)) {
          try { freshList.replaceChild(old, c); } catch (e) { /* the fresh child went away */ }
        }
      });
    }
