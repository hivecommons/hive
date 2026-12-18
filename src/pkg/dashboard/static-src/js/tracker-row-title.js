    // Every hive-filed issue title leads with its filing agent in brackets
    // (`[scanner] …`, `[reviewer] Review backlog (security): …`). The tag is
    // drawn once, as a chip ahead of the title, and the title text that
    // follows no longer repeats it; the full title stays in the tooltip. A
    // bracket that is not an agent slug (`[ACMM L0]`, `[Tests]`) is part of
    // the subject and is left in the title.
    function stageTrackerSplitTitleTag(title) {
      const m = /^\s*\[([a-z0-9][a-z0-9_.-]*)\]\s*(.*)$/s.exec(String(title || ''));
      if (!m || !m[2]) return { tag: '', text: String(title || '') };
      return { tag: m[1], text: m[2] };
    }
    function stageTrackerTitleHtml(title, extraClass) {
      const full = String(title || '');
      const { tag, text } = stageTrackerSplitTitleTag(full);
      const cls = 'ham-title' + (extraClass ? ' ' + extraClass : '');
      const chip = tag ? `<span class="ham-badge ham-title-tag" title="${esc('Filed by [' + tag + ']')}">${esc(tag)}</span> ` : '';
      return `${chip}<span class="${cls}" title="${esc(full)}">${esc(text)}</span>`;
    }
    // Role credit (hivecommons/hive#23629): every role that worked a
    // hive-made item, in order, one badge each (`spektacular · decomposer:
    // scanner · consolidator: bundle`). A role keeps its own glyph so "when
    // did the decomposer work, when did the consolidator" reads at a glance;
    // an unknown role still draws, with a neutral glyph.
    const TRACKER_CREDIT_ROLES = {
      spektacular: { glyph: '\u2726', tip: 'spektacular produced the plan and task this came from' },
      decomposer: { glyph: '\u2442', tip: 'the decomposer split this out of its parent' },
      consolidator: { glyph: '\u2295', tip: 'the consolidator folded this into one work package' },
    };
    function stageTrackerCreditHtml(credits) {
      const list = Array.isArray(credits) ? credits.map(c => String(c || '').trim()).filter(Boolean) : [];
      if (!list.length) return '';
      const badges = list.map(entry => {
        const cut = entry.indexOf(':');
        const role = cut < 0 ? entry : entry.slice(0, cut);
        const who = cut < 0 ? '' : entry.slice(cut + 1);
        const known = Object.prototype.hasOwnProperty.call(TRACKER_CREDIT_ROLES, role) ? TRACKER_CREDIT_ROLES[role] : null;
        const glyph = known ? known.glyph : '\u2022';
        const tip = (known ? known.tip : 'credited role: ' + role) + (who ? ' (' + who + ')' : '');
        const slug = /^[a-z0-9_-]+$/.test(role) ? role : 'other';
        return `<span class="ham-badge ham-credit ham-credit-${esc(slug)}" data-credit-role="${esc(role)}" title="${esc(tip)}"><span class="ham-credit-ico" aria-hidden="true">${glyph}</span>${esc(role)}${who ? ': ' + esc(who) : ''}</span>`;
      });
      return `<span class="ham-credits" aria-label="${esc('Credited: ' + list.join(', '))}">${badges.join('<span class="ham-credit-sep" aria-hidden="true"> \u00b7 </span>')}</span>`;
    }
    // Actor trail (hivecommons/hive#22377 follow-up): the middle pipeline
    // stages the claim ledger records, as one read-only note on the row. A
    // consolidated PR says "consolidated 6 child issues filed by decomposer
    // scanner"; a child issue names its root RFC and consolidating PR. An
    // item outside a Spek pipeline has no pipeline object and draws nothing,
    // so its row is exactly what it was before.
    function stageTrackerPipelineNoteHtml(pipeline) {
      const p = pipeline && typeof pipeline === 'object' ? pipeline : null;
      const note = p && typeof p.note === 'string' ? p.note.trim() : '';
      if (!note) return '';
      const parts = [];
      if (p.root) parts.push('root: ' + p.root);
      if (p.filer) parts.push('filed by: ' + p.filer_role + (p.filer_role ? ' ' : '') + p.filer);
      else if (p.filer_role) parts.push('filed by: ' + p.filer_role);
      if (p.claimer) parts.push('claimed by: ' + p.claimer);
      if (p.consolidator) parts.push('consolidated by: ' + p.consolidator);
      if (p.pr) parts.push('PR: ' + p.pr);
      const tip = parts.length ? parts.join(' \u00b7 ') : note;
      return `<span class="ham-badge ham-pipeline" title="${esc(tip)}">${esc(note)}</span>`;
    }
