    // Keep complete issue/PR row units together in recorded preparation order.
    // This changes display order only, never admission or pipeline stage.
    var _stageTrackerPreparationShown = new Map();
    var _stageTrackerPreparationRendered = new Map();
    var _stageTrackerPreparationInline = [];
    // How each base's merge train is merging right now, as the server
    // resolved it from the merge engine (merge_train_modes,
    // hivecommons/hive#27656): one at a time, or a batch tested together on a
    // temporary branch. Every merge train header prints it, always.
    var _stageTrackerMergeTrainModes = [];
    const STAGE_TRACKER_TRAIN_ONE_AT_A_TIME = 'one at a time';
    const STAGE_TRACKER_TRAIN_MODE_ONE = 'one-at-a-time';
    const STAGE_TRACKER_TRAIN_MODE_BATCH = 'batch';
    const STAGE_TRACKER_TRAIN_BATCH_LINK = 'combined CI run';
    // Pure: the lead word of a merge train header — "Merge queue" when the
    // base merges one at a time, so with trains off no word points at a
    // combined branch that is not there (hivecommons/hive#28786). A base the
    // payload does not name merges one at a time, like
    // stageTrackerMergeTrainMode's fallback.
    function stageTrackerMergeTrainLead(m) {
      return !m || m.mode === STAGE_TRACKER_TRAIN_MODE_ONE ? 'Merge queue' : 'Merge train';
    }
    // Pure: the mode entry of repo's base; a base the payload does not name
    // merges one at a time.
    function stageTrackerMergeTrainMode(repo, base) {
      const r = String(repo || '').toLowerCase();
      return _stageTrackerMergeTrainModes.find(m => m && String(m.repo || '').toLowerCase() === r && m.base_ref === base)
        || { mode: 'one-at-a-time', text: STAGE_TRACKER_TRAIN_ONE_AT_A_TIME };
    }
    // The header's sparkline: the train's length over the last day
    // (merge_train_modes[].history, hivecommons/hive#27656), so a reader sees
    // whether the line is growing or draining. Its box has a fixed size and
    // is drawn before any data exists, so the header never changes width or
    // height when the chart appears or updates; the trend is also a word.
    const STAGE_TRACKER_TRAIN_SPARK_W = 72, STAGE_TRACKER_TRAIN_SPARK_H = 14;
    const STAGE_TRACKER_TRAIN_SPARK_NO_SAMPLE = -1;
    const STAGE_TRACKER_TRAIN_TRENDS = { rising: '↑ rising', falling: '↓ falling', flat: '→ flat' };
    // Pure: the fixed-size sparkline box and trend word of a mode entry. The
    // chart is the dashboard's own renderSparkline; the server's alt is its
    // text alternative and its title the hover.
    function stageTrackerMergeTrainSparkHtml(m) {
      const h = m && m.history;
      const values = h && Array.isArray(h.n) ? h.n.map(Number).filter(v => Number.isFinite(v) && v > STAGE_TRACKER_TRAIN_SPARK_NO_SAMPLE) : [];
      const drawn = values.length > 0 && typeof renderSparkline === 'function';
      const svg = drawn ? renderSparkline(null, values, { width: STAGE_TRACKER_TRAIN_SPARK_W, height: STAGE_TRACKER_TRAIN_SPARK_H, min: 0,
        label: 'Merge queue length', ariaLabel: String(h.alt || ''), title: String(h.title || h.alt || ''), id: 'train-length:' + m.repo + '|' + m.base_ref, wrapper: false }) : '';
      const trend = values.length ? STAGE_TRACKER_TRAIN_TRENDS[h.trend] || '' : '';
      // No hover of its own: the pill's popover leads with the same summary
      // (stageTrackerMergeTrainPopHtml), so two hovers never fight on one
      // pill; the pill's label carries it for a screen reader.
      return `<span class="ham-train-spark" aria-hidden="true">${svg}</span><span class="ham-train-trend" aria-hidden="true">${esc(trend)}</span>`;
    }
    // The pill's popover (hivecommons/hive#27656): the length summary, then
    // the files more than one pull request of the train changes
    // (merge_train_modes[].overlap), one per line with the pull requests
    // that change it. Opening and closing it is tracker-train-pop.js; this
    // file only makes its words.
    const STAGE_TRACKER_TRAIN_POP_FILES = 30;
    const STAGE_TRACKER_TRAIN_POP_NONE = 'These pull requests share no files.';
    // train is the id of a train of overlapping pull requests; without it the
    // key names the base's own line.
    function stageTrackerMergeTrainKey(m, train) {
      return String((m && m.repo) || '').toLowerCase() + '|' + String((m && m.base_ref) || '') + (train ? '|' + train : '');
    }
    // Pure: the base branch of a row's train; the train's id opens with it
    // ("<base>#<front>") where the row is an issue.
    function stageTrackerTrainBase(item, id) {
      return item && item.kind === 'pr' && item.base_ref ? item.base_ref : String(id || '').replace(/#\d+$/, '');
    }
    // Pure: the shared files of the group a key names: the base's line, or one
    // train on it. The server compared exactly the members it drew.
    function stageTrackerMergeTrainOverlap(m, train) {
      if (!train) return (m && m.overlap) || null;
      const t = (m && Array.isArray(m.trains) ? m.trains : []).find(e => e && e.id === train);
      return (t && t.overlap) || null;
    }
    // Pure: { m, train } behind a pill's key; m is null when no entry matches.
    function stageTrackerMergeTrainByKey(key) {
      for (const m of _stageTrackerMergeTrainModes) {
        if (stageTrackerMergeTrainKey(m) === key) return { m, train: '' };
        const t = (Array.isArray(m && m.trains) ? m.trains : []).find(e => e && stageTrackerMergeTrainKey(m, e.id) === key);
        if (t) return { m, train: t.id };
      }
      return { m: null, train: '' };
    }
    // Pure: everything that waits to merge on the base, split into the trains
    // it really forms (merge_train_modes[].waiting, hivecommons/hive#28277),
    // for the header above the base's own line; null for one train's header.
    function stageTrackerMergeWaiting(m, train) {
      const w = !train && m && m.waiting;
      return w && Array.isArray(w.trains) ? w : null;
    }
    // Pure: "7 PRs waiting to merge · 3 of 6 refreshing · 2 trains (2, 2)".
    // A train is a group that shares files; the others are in none. With
    // trains off (one at a time) the groups are called what they are —
    // "2 groups share files (2, 2)" — so no reader looks for a combined
    // branch that is not there (hivecommons/hive#28786).
    function stageTrackerMergeWaitingWords(w, m) {
      const on = (Array.isArray(w.refreshing) ? w.refreshing : []).length, slots = Number(w.slots) || 0;
      const sizes = w.trains.map(t => (Array.isArray(t.prs) ? t.prs : []).length);
      const known = (Array.isArray(w.unread) ? w.unread : []).length ? ' known' : '';
      const one = stageTrackerMergeTrainLead(m) === 'Merge queue';
      return Number(w.prs) + ' PRs waiting to merge · ' + on + (slots ? ' of ' + Math.max(slots, on) : '') + ' refreshing · '
        + (sizes.length ? sizes.length + (one ? (sizes.length === 1 ? ' group shares files' : ' groups share files') : sizes.length === 1 ? ' train' : ' trains') + known + ' (' + sizes.join(', ') + ')'
          : (one ? 'no groups share files' : 'no trains') + known);
    }
    function stageTrackerTrainPopFilesHtml(files) {
      return `<ul class="ham-train-pop-files">${files.map(f => `<li><code class="ham-train-pop-path">${esc(f.path)}</code><span class="ham-train-pop-prs">${esc(stageTrackerPRRefs(f.prs))}</span></li>`).join('')}</ul>`;
    }
    function stageTrackerPRRefs(prs) {
      return (Array.isArray(prs) ? prs : []).map(n => '#' + Number(n)).join(' ');
    }
    // Pure: the hover's body for the base's line: one block a train with the
    // files it shares, then the pull requests that are in none. With trains
    // off the blocks say "group", never "train"
    // (hivecommons/hive#28786).
    function stageTrackerMergeWaitingHtml(m, w) {
      const line = text => `<div class="ham-train-pop-more">${esc(text)}</div>`;
      const title = text => `<div class="ham-train-pop-head">${esc(text)}</div>`;
      const refs = stageTrackerPRRefs, on = refs(w.refreshing), alone = Array.isArray(w.alone) ? w.alone : [];
      const one = stageTrackerMergeTrainLead(m) === 'Merge queue', noun = one ? 'group' : 'train';
      return (m.mode === STAGE_TRACKER_TRAIN_MODE_BATCH ? line('Tested together now: ' + refs(m.members)) : '')
        + (on ? line('Refreshing on the new base now: ' + on) : '')
        + w.trains.map(t => {
          const files = (Array.isArray(t.files) ? t.files : []).filter(f => f && f.path), total = Math.max(Number(t.total) || 0, files.length);
          return title((one ? 'Group' : 'Train') + ' of ' + (Array.isArray(t.prs) ? t.prs : []).length + ': ' + refs(t.prs) + ' · ' + total + (total === 1 ? ' shared file' : ' shared files'))
            + stageTrackerTrainPopFilesHtml(files) + (total > files.length ? line('and ' + (total - files.length) + ' more') : '');
        }).join('')
        + (alone.length ? title('In no ' + noun + ', no shared files (' + alone.length + ')') + line(refs(alone)) : '')
        + (Array.isArray(w.unread) ? w.unread : []).filter(u => u && u.pr).map(u => line('Files of #' + Number(u.pr) + ' not known: ' + (u.why || 'no reason given') + '.')).join('');
    }
    // Pure: what a screen reader hears for the pill: the mode, the size of
    // the line, how many files more than one member changes, and the length
    // summary.
    function stageTrackerMergeTrainLabel(m, text, train) {
      if (stageTrackerMergeWaiting(m, train)) return [String(text).replace(/ · /g, ', '), m.history && m.history.alt].filter(Boolean).join(', ');
      const o = stageTrackerMergeTrainOverlap(m, train), lead = stageTrackerMergeTrainLead(m);
      const parts = o ? [lead, String(m.text || ''), Number(o.members) + ' pull requests', Number(o.total) + ' files changed by more than one pull request'] : [String(text || lead).replace(/ · /g, ', ')];
      if (m && m.history && m.history.alt) parts.push(String(m.history.alt));
      return parts.filter(Boolean).join(', ');
    }
    // Pure: the popover's content for a mode entry, or for one train on it.
    // With trains off the words say "group", never "train"
    // (hivecommons/hive#28786).
    function stageTrackerMergeTrainPopHtml(m, train) {
      const h = m && m.history, o = stageTrackerMergeTrainOverlap(m, train);
      const one = stageTrackerMergeTrainLead(m) === 'Merge queue', noun = one ? 'group' : 'train';
      // Why the base merges in trains or one at a time now, in the engine's
      // words (merge_train_modes[].choice, hivecommons/hive#28920).
      const top = (m && m.choice ? `<div class="ham-train-pop-length">${esc(m.choice)}</div>` : '')
        + (h && (h.title || h.alt) ? `<div class="ham-train-pop-length">${esc(h.title || h.alt)}</div>` : '');
      let body;
      const waiting = stageTrackerMergeWaiting(m, train);
      if (waiting) {
        body = stageTrackerMergeWaitingHtml(m, waiting);
      } else if (!o) {
        body = `<div class="ham-train-pop-none">This ${noun} changed since the page loaded; its files come with the next refresh.</div>`;
      } else {
        const files = (Array.isArray(o.files) ? o.files : []).filter(f => f && f.path).slice(0, STAGE_TRACKER_TRAIN_POP_FILES);
        const total = Math.max(Number(o.total) || 0, files.length);
        // A member the hive could not read is named with the reason; "share
        // no files" is then said of the others only, if two are left.
        const unread = (Array.isArray(o.unread) ? o.unread : []).filter(u => u && u.pr);
        const read = Number(o.members) - unread.length;
        const none = !unread.length ? STAGE_TRACKER_TRAIN_POP_NONE : read >= 2 ? 'The other ' + read + ' pull requests share no files.' : '';
        body = `<div class="ham-train-pop-head">Files changed by more than one PR in this ${noun} (${total}${unread.length ? ' known' : ''})</div>`
          + (total ? stageTrackerTrainPopFilesHtml(files) + (total > files.length ? `<div class="ham-train-pop-more">and ${total - files.length} more</div>` : '')
            : none ? `<div class="ham-train-pop-none">${esc(none)}</div>` : '')
          + unread.map(u => `<div class="ham-train-pop-more">Files of #${Number(u.pr)} not known: ${esc(u.why || 'no reason given')}.</div>`).join('');
      }
      return `<div class="ham-train-pop" role="dialog" aria-label="${esc(stageTrackerMergeTrainLead(m))}: length and shared files" tabindex="-1">${top}${body}</div>`;
    }
    // Pure: the pill as a button that owns the popover, then the batch link
    // (a link cannot sit inside a button). icon is the train icon's html.
    function stageTrackerMergeTrainPillHtml(head, icon) {
      return `<button type="button" class="ham-train-chip ham-train-pop-trigger" data-ham-train-pop="${esc(head.key)}" data-stop="1" aria-haspopup="dialog" aria-expanded="false" aria-label="${esc(head.label)}">${icon} ${esc(head.text)}${head.spark}</button>${head.link}`;
    }
    // Pure: the combined change request as its own row
    // (hivecommons/hive#28786): with trains on and a batch under test, the
    // train pull request that carries the batch is a change request in its
    // own right, so the board draws it under the header — linked, with the
    // members it is testing — and a reader finds it without knowing the
    // header's "combined CI run" link is it. '' with trains off, no batch
    // open, or no https link to it.
    function stageTrackerCombinedRowHtml(m) {
      const n = Number(m && m.train_pr) || 0;
      if (!n || m.mode !== STAGE_TRACKER_TRAIN_MODE_BATCH || !/^https:\/\//.test(String(m.url || ''))) return '';
      const members = (Array.isArray(m.members) ? m.members : []).map(x => '#' + Number(x)).join(' + ');
      const icon = typeof stageTrackerTrainIconHtml === 'function' ? stageTrackerTrainIconHtml('ham-train-icon', 'Merge queue') : '';
      return `<div class="ham-train-head ham-train-combined" role="row">${icon}<a class="ham-train-link" href="${esc(m.url)}" target="_blank" rel="noopener" data-stop="1">Combined change request #${n}${members ? ' · testing ' + esc(members) : ''}</a></div>`;
    }
    // Pure: a merge train header's words, for a batch under test the link to
    // the train pull request where its combined CI run reports, and the
    // length sparkline. rest is the count and front of a one-at-a-time train
    // ("8 PRs · front #7"); a batch names its own members instead.
    // train names a train of overlapping pull requests on the base.
    function stageTrackerMergeTrainHead(repo, base, rest, train) {
      const m = stageTrackerMergeTrainMode(repo, base);
      // A train on the base that the batch under test takes nobody from is
      // not what the batch's words are about.
      const own = train && stageTrackerMergeTrainOverlap(m, train);
      const elsewhere = !!(own && Array.isArray(own.prs) && Array.isArray(m.members)) && !own.prs.some(n => m.members.includes(n));
      const batch = m.mode === STAGE_TRACKER_TRAIN_MODE_BATCH && !elsewhere;
      const waiting = stageTrackerMergeWaiting(m, train);
      const words = waiting ? stageTrackerMergeWaitingWords(waiting, m) : batch ? '' : rest;
      const text = waiting && m.mode === STAGE_TRACKER_TRAIN_MODE_ONE ? 'Merge queue · ' + words
        : stageTrackerMergeTrainLead(m) + ' · ' + (elsewhere ? STAGE_TRACKER_TRAIN_ONE_AT_A_TIME : m.text) + (words ? ' · ' + words : '');
      return { text, key: stageTrackerMergeTrainKey({ repo, base_ref: base }, train), label: stageTrackerMergeTrainLabel(m, text, train),
        spark: stageTrackerMergeTrainSparkHtml(m),
        link: batch && /^https:\/\//.test(String(m.url || ''))
          ? ` <a class="ham-train-link" href="${esc(m.url)}" target="_blank" rel="noopener" data-stop="1">${esc(STAGE_TRACKER_TRAIN_BATCH_LINK)}</a>` : '' };
    }
    var _stageTrackerPreparationNow = 0;
    const STAGE_TRACKER_PREPARATION_ACCENT = 3;
    function stageTrackerPreparationKey(repo, number) {
      return String(repo || '').trim().toLowerCase() + '/pr#' + Number(number);
    }
    function stageTrackerPreparationRows(rows, stages) {
      const byKey = new Map();
      const items = (Array.isArray(rows) ? rows : []).map(e => e && e.item ? e.item : e && !e.group ? e : null);
      const adopted = stageTrackerAdoptOrphanPRs(items);
      for (const it of adopted) {
        if (!it) continue;
        const put = pr => {
          const key = stageTrackerPreparationKey(pr.repo || it.repo, pr.number);
          if (it.kind === 'pr' || !byKey.has(key)) byKey.set(key, { item: pr, host: it, nested: it.kind === 'issue' });
        };
        if (it.kind === 'pr') put(it);
        else if (it.kind === 'issue') {
          for (const lp of stageTrackerLinkedSorted(it, stages)) {
            if (stageTrackerLinkedPROpen(lp, it)) put(stageTrackerLinkedPRItem(it, lp));
          }
        }
      }
      return byKey;
    }
    function stageTrackerPreparationContiguous(items, entryOf) {
      const groups = new Map(), membership = new Map();
      items.forEach((item, index) => {
        const entry = item && entryOf(item);
        if (!entry) return;
        if (!groups.has(entry.groupIndex)) groups.set(entry.groupIndex, []);
        groups.get(entry.groupIndex).push({ item, index, sequence: entry.sequence });
        membership.set(index, entry.groupIndex);
      });
      for (const members of groups.values()) members.sort((a, b) => a.sequence - b.sequence || a.index - b.index);
      const emitted = new Set(), out = [];
      items.forEach((item, index) => {
        if (!membership.has(index)) { out.push(item); return; }
        const group = membership.get(index);
        if (emitted.has(group)) return;
        emitted.add(group);
        out.push(...groups.get(group).map(member => member.item));
      });
      return out;
    }
    function stageTrackerPreparationOrderRows(data, items, stages) {
      const byHost = new Map();
      stageTrackerPreparationVisualModel(data, items, items, stages).forEach((group, groupIndex) => {
        for (const entry of group.members) {
          if (!entry.row || entry.location !== 'page') continue;
          const host = entry.row.host;
          if (typeof stageTrackerTrainKey === 'function' && stageTrackerTrainKey(host)) continue;
          const key = stageTrackerItemKey(host), prior = byHost.get(key);
          if (!prior || (prior.groupIndex === groupIndex && entry.sequence < prior.sequence)) {
            byHost.set(key, { groupIndex, sequence: entry.sequence });
          }
        }
      });
      return stageTrackerPreparationContiguous(items, item => byHost.get(stageTrackerItemKey(item)));
    }
    function stageTrackerPreparationOrderLinked(linked, issue) {
      return stageTrackerPreparationContiguous(linked, lp => stageTrackerPreparationEntry(stageTrackerLinkedPRItem(issue, lp)));
    }
    function stageTrackerPreparationVisualModel(data, listedRows, pageRows, stages) {
      const known = stageTrackerPreparationRows(data && data.items, stages);
      const listed = stageTrackerPreparationRows(listedRows, stages);
      const page = stageTrackerPreparationRows(pageRows, stages);
      return (Array.isArray(data && data.base_preparation) ? data.base_preparation : []).map(q => {
        const out = { queue: q, owner: null, waiting: [], unverified: [], members: [], inactive: 0 };
        let uncertainAhead = false;
        let position = 0;
        const member = (p, role) => {
          if (!p || p.state === 'inactive') { if (p) out.inactive++; return null; }
          // The server lists the tickets that wait to merge (train): one still
          // in CI holds a ticket and is no member (hivecommons/hive#27841).
          if (Array.isArray(q.train) && !q.train.includes(p.number)) { out.inactive++; return null; }
          const key = stageTrackerPreparationKey(q.repo, p.number);
          const found = known.get(key);
          const here = page.get(key);
          if (found && (!stageTrackerLinkedPROpen(found.item, found.host) || found.item.hold
            || (Array.isArray(found.item.modifiers) ? found.item.modifiers : []).some(m => m === 'held' || m === 'draft'))) { out.inactive++; return null; }
          const exact = p.state === 'current' && found && stageTrackerLinkedPROpen(found.item, found.host)
            && found.item.head && found.item.head === p.head_sha
            && (!p.current_head || p.current_head === found.item.head) && found.item.base_ref === q.base_ref
            && (!here || (here.item.head === p.head_sha && here.item.base_ref === q.base_ref));
          const drawable = here && stageTrackerLinkedPROpen(here.item, here.host) && here.item.base_ref === q.base_ref;
          const row = drawable ? here : found;
          const entry = { ticket: p, role, position: 0, state: exact ? 'current' : 'unverified',
            sequence: out.members.length, location: drawable ? 'page' : listed.has(key) ? 'offpage' : 'filtered',
            row, head: row && row.item.head || '', base: q.base_ref, ticketHead: p.head_sha, ticketState: p.state };
          out.members.push(entry);
          if (!exact) {
            out.unverified.push(entry);
            if (role === 'waiting') uncertainAhead = true;
            return null;
          }
          if (role === 'waiting') {
            position++;
            entry.position = uncertainAhead ? 0 : position;
          }
          return entry;
        };
        if (q.state === 'observed') {
          out.owner = member(q.owner, 'owner');
          for (const p of (Array.isArray(q.waiting) ? q.waiting : [])) {
            const entry = member(p, 'waiting');
            if (entry) out.waiting.push(entry);
          }
        }
        // One term on the board (hivecommons/hive#26259): every confirmed
        // member of the destination reads as its place in one merge train
        // ("merge train · 2nd of 4"), so each entry carries the train's
        // confirmed size next to its own position.
        // A front still in the train holds 1st place even when it is
        // unconfirmed, so a waiter's place is position + 1. One that left
        // (merged, expired, held) holds none and everyone moves up. The
        // total never reads smaller than the last confirmed place.
        const ahead = out.members.some(m => m.role === 'owner') ? 1 : 0;
        out.members.forEach(m => { m.place = m.role === 'owner' ? 1 : m.position > 0 ? m.position + ahead : 0; });
        const total = Math.max(out.members.filter(m => m.state === 'current').length,
          ...out.members.filter(m => m.state === 'current' && m.role === 'waiting').map(m => m.place));
        // seat: the place among the members with a row, as the Simple view
        // counts them (stageTrackerSimpleTrain).
        let seat = 0;
        out.members.forEach(m => { m.total = total; m.seat = m.row ? ++seat : 0; });
        return out;
      });
    }
    // Pure: how a train's header names who is next (hivecommons/hive#27841).
    // "Front" is the pull request that can merge now. While the hive re-checks
    // the first one on its update of the base, the header says that instead,
    // and names the ready one after it.
    function stageTrackerTrainFrontWords(members, frontLead) {
      const first = members[0] && members[0].ticket;
      if (!first) return '';
      if (!first.refreshing) return ' · ' + frontLead + '#' + Number(first.number);
      const next = members[1] && members[1].ticket;
      return ' · #' + Number(first.number) + ' re-checked before it merges' + (next ? ' · next #' + Number(next.number) : '');
    }
    // Operator-readable words for a ticket's place: the scheduler's
    // "unverified"/"preparation" vocabulary stays in the data, not the row
    // (hivecommons/hive#17335: "Recorded preparation owner · unverified ·
    // Head changed; current preparation unverified" read as jargon).
    // One term only — merge train (hivecommons/hive#26259): the front is a
    // train member in its first place with the refresh as its step, a
    // waiter reads "merge train · k of n", never a second queue's name.
    function stageTrackerPreparationPlace(entry) {
      if (entry.state === 'unverified') return entry.role === 'owner' ? 'Recorded first for the base refresh' : 'Recorded base-refresh ticket';
      if (entry.role === 'owner') return 'merge train · 1st' + (entry.total >= 2 ? ' of ' + entry.total : '') + ' · refreshing on the new base';
      if (entry.place > 0) return 'merge train · ' + stageTrackerOrdinal(entry.place) + (entry.total >= 2 ? ' of ' + entry.total : '');
      // Behind a ticket whose head just changed: the place the Simple row
      // shows, and that it is not settled.
      return 'merge train · ' + (entry.seat > 0 ? stageTrackerOrdinal(entry.seat) + ', ' : '') + 'position not yet confirmed';
    }
    // Why a recorded ticket is not (yet) confirmed, in plain language. The
    // server's Detail strings are the signal; this is their wording. '' when
    // the server only says that it does not know something: the board states
    // facts and leaves an unknown out (hivecommons/hive#26485).
    function stageTrackerPreparationPlainDetail(entry) {
      const d = String(entry.ticket && entry.ticket.detail || '').trim();
      const head7 = entry.head ? String(entry.head).slice(0, 7) : '';
      if (/^Head changed/i.test(d)) return 'ticket issued for an earlier head' + (head7 ? ' · re-checked on ' + head7 : '');
      if (/absent from current open snapshot/i.test(d)) return 'PR missing from the latest snapshot';
      if (/^(Current head|Ticket age) unknown/i.test(d)) return '';
      if (!d) return 'not yet confirmed for the current head';
      return d.replace(/\bunverified\b/gi, 'not yet confirmed').replace(/\bpreparation\b/gi, 'base refresh');
    }
    function stageTrackerPreparationIssued(ticket) {
      const age = stageTrackerPreparationAge(ticket, _stageTrackerPreparationNow);
      return age === 'age unknown' ? '' : 'ticket issued ' + age + ' ago';
    }
    // The pushed row's caption in operator words: who pushed what, and what
    // runs next on it. Anything that is not the server's push caption passes through.
    function stageTrackerPreparationCaption(item) {
      const caption = item.caption || item.reason || '';
      const push = item && item.push;
      if (!push || push.state !== 'pushed' || !/^(push seen|new head observed)\b/i.test(caption)) return caption;
      const sha7 = push.sha ? String(push.sha).slice(0, 7) : '';
      const ago = /^push seen (.+?) ago → /.exec(caption);
      const when = ago ? ago[1] + ' ago' : /just now/.test(caption) ? 'just now' : '';
      const ci = item.ci_activity && item.ci_activity.state === 'running' && (!item.head || !item.ci_activity.head || item.ci_activity.head === item.head);
      const rereview = push.next === 're-review' || /re-review/.test(caption);
      return ['New push' + (sha7 ? ' ' + sha7 : '') + (push.login ? ' by @' + push.login : '') + (when ? ' ' + when : '')
        + ' → ' + (ci ? 'CI running' : 'CI queued') + (rereview ? ', review will rerun' : '')]
        .concat(rereview ? ['previous review no longer applies'] : []).join(' · ');
    }
    function stageTrackerPreparationVisualSync(data, listedRows, pageRows, stages, nowMs) {
      _stageTrackerPreparationShown = new Map();
      _stageTrackerPreparationRendered = new Map();
      _stageTrackerPreparationNow = nowMs;
      _stageTrackerMergeTrainModes = data && Array.isArray(data.merge_train_modes) ? data.merge_train_modes : [];
      if (typeof stageTrackerTrainPopWire === 'function') stageTrackerTrainPopWire();
      _stageTrackerPreparationInline = data && Array.isArray(data.items)
        ? stageTrackerPreparationVisualModel(data, listedRows, pageRows, stages)
        : [{ queue: { state: 'unavailable', message: 'Waiting for a current tracker snapshot' }, members: [], unverified: [] }];
      _stageTrackerPreparationInline.forEach((group, index) => {
        for (const e of group.members) {
          e.groupIndex = index;
          if (e.location === 'page' && e.row) _stageTrackerPreparationShown.set(stageTrackerPreparationKey(group.queue.repo, e.ticket.number), e);
        }
      });
    }
    function stageTrackerPreparationEntry(item) {
      if (!item || (item.kind !== 'pr' && !item.via_pr)) return null;
      const number = item.via_pr && item.preparation ? item.preparation.number : item.number;
      const e = _stageTrackerPreparationShown.get(stageTrackerPreparationKey(item.repo, number));
      return e && e.head === item.head && (!item.base_ref || item.base_ref === e.base) ? e : null;
    }
    function stageTrackerPreparationRowInfo(item, stages) {
      if (!item || (typeof stageTrackerTrainKey === 'function' && stageTrackerTrainKey(item))) return null;
      const prs = item.kind === 'pr' ? [item] : item.kind === 'issue'
        ? stageTrackerPreparationOrderLinked(stageTrackerLinkedSorted(item, stages), item).map(lp => stageTrackerLinkedPRItem(item, lp)) : [];
      const members = prs.map(pr => stageTrackerPreparationEntry(pr));
      if (!members.length || members.some(e => !e) || members.some(e => e.groupIndex !== members[0].groupIndex)) return null;
      const ordered = members.every((e, i) => !i || e.sequence > members[i - 1].sequence);
      return { groupIndex: members[0].groupIndex, members, ordered };
    }
    function stageTrackerPreparationAdjacent(a, b) {
      return !!(a && b && a.groupIndex === b.groupIndex);
    }
    function stageTrackerPreparationHelp(group) {
      const q = group.queue;
      const details = [[q.repo, q.base_ref].filter(Boolean).join(' → ') || 'Merge train',
        q.message || 'FIFO follows first qualifying admission, not PR age or guaranteed merge order.',
        'The recorded front is first, then waiting tickets in merge-train FIFO. Complete issue/PR row units stay together; ticket positions remain explicit when related PRs share one issue.',
        'The base refresh is the front\'s step on the merge train, not CI, review approval, readiness, or native queue membership.'];
      if (q.observed_at) details.push('Snapshot ' + q.observed_at);
      for (const e of group.members) {
        details.push(['#' + e.ticket.number, stageTrackerPreparationPlace(e),
          e.location === 'page' ? '' : e.location === 'offpage' ? 'another page or collapsed repo' : 'hidden by filters or absent from snapshot',
          e.state === 'unverified' ? stageTrackerPreparationPlainDetail(e) : '',
          stageTrackerPreparationIssued(e.ticket),
          e.ticketHead ? 'ticket head ' + e.ticketHead : '',
          e.head ? 'current head ' + e.head : ''].filter(Boolean).join(' · '));
      }
      return details.join(' — ');
    }
    function stageTrackerPreparationTooltip(id, text, cls) {
      return `<span class="config-info ${cls}" tabindex="0" data-stop="1" aria-label="${esc(text)}" aria-describedby="${esc(id)}"><span class="config-tooltip" id="${esc(id)}" role="tooltip">${esc(text)}</span></span>`;
    }
    function stageTrackerPreparationHeaderHtml(group, suffix, continuation) {
      const current = group.members.filter(e => e.state === 'current');
      const shown = current.filter(e => e.location === 'page');
      const q = group.queue;
      const count = group.unverified.length ? current.length + ' confirmed PRs'
        : shown.length === current.length ? current.length + ' PRs' : shown.length + ' of ' + current.length + ' PRs here';
      const front = q.owner && q.owner.state !== 'inactive' && (!Array.isArray(q.train) || q.train.includes(q.owner.number))
        ? ' · ' + (group.owner ? 'front: #' : 'recorded front: #') + q.owner.number
        : current.length && current[0].place === 1 ? ' · front: #' + current[0].ticket.number : '';
      const recheck = group.owner && group.owner.ticket.refreshing ? stageTrackerTrainFrontWords(current, '') : '';
      const lead = stageTrackerMergeTrainLead(stageTrackerMergeTrainMode(q.repo, q.base_ref));
      const head = q.state !== 'observed' ? { text: lead + ' · unavailable', link: '', spark: stageTrackerMergeTrainSparkHtml(null), key: '', label: lead + ', unavailable' }
        : stageTrackerMergeTrainHead(q.repo, q.base_ref, count + (recheck || front));
      head.text += continuation ? ' · continuation' : '';
      const id = 'ham-prep-head-' + encodeURIComponent((q.repo || '') + '|' + (q.base_ref || '') + '|' + suffix);
      // The combined change request is a row of its own under the header,
      // once: a continuation repeats the header, never the row.
      const combined = continuation ? '' : stageTrackerCombinedRowHtml(stageTrackerMergeTrainMode(q.repo, q.base_ref));
      return `<div class="ham-train-head${stageTrackerTrainAccentClass(STAGE_TRACKER_PREPARATION_ACCENT)} ham-preparation-head">${stageTrackerMergeTrainPillHtml(head, stageTrackerTrainIconHtml('ham-train-icon', lead))}${stageTrackerPreparationTooltip(id, stageTrackerPreparationHelp(group), 'ham-preparation-help')}</div>${combined}`;
    }
    // A lone ticket is the base-refresh lock holder, not a train: its row
    // comment already says owner/waiting and verified/unverified. The header
    // (count + front) only earns its line once two recorded tickets share it.
    function stageTrackerPreparationHeaderShown(group) {
      return group.queue.state !== 'observed' || group.members.length >= 2;
    }
    // A train header earns its line only above members the page draws
    // (hivecommons/hive#26491): an observed group with zero members on the
    // page draws no header at all, never a floating count — the board drew
    // "Merge train · 0 of 9 PRs here" over an issue with no PR. Where some
    // members are on the page, stageTrackerPreparationInlineRows draws the
    // header in front of the first member and its help says where the rest
    // are. Only the snapshot that cannot be read ("Merge train ·
    // unavailable") still explains itself here.
    function stageTrackerPreparationMissingRows() {
      return _stageTrackerPreparationInline.flatMap((group, index) => stageTrackerPreparationHeaderShown(group)
        && group.queue.state !== 'observed'
        ? [{ key: 'preparation-missing:' + index, html: stageTrackerPreparationHeaderHtml(group, 'missing', false) }] : []);
    }
    function stageTrackerPreparationInlineRows(rows, pageItems, stages) {
      const byKey = new Map(pageItems.filter(Boolean).map(item => [stageTrackerItemKey(item), item]));
      let prev = null;
      const seen = new Set(), out = stageTrackerPreparationMissingRows();
      for (const row of rows) {
        const item = byKey.get(row.key);
        const info = stageTrackerPreparationRowInfo(item, stages);
        if (info && !stageTrackerPreparationAdjacent(prev, info) && stageTrackerPreparationHeaderShown(_stageTrackerPreparationInline[info.groupIndex])) {
          out.push({ key: 'preparation:' + row.key, html: stageTrackerPreparationHeaderHtml(
            _stageTrackerPreparationInline[info.groupIndex], row.key, seen.has(info.groupIndex)) });
        }
        if (info) seen.add(info.groupIndex);
        out.push(row);
        prev = info;
      }
      return out;
    }
    function stageTrackerPreparationRowClass(item, stages, ctx) {
      const info = ctx && ctx.preparationInfo || stageTrackerPreparationRowInfo(item, stages);
      if (!info || ctx && ctx.preparationParent) return '';
      const prev = ctx && ctx.preparationPrev !== undefined ? ctx.preparationPrev : stageTrackerPreparationRowInfo(ctx && ctx.prevRow, stages);
      const next = ctx && ctx.preparationNext !== undefined ? ctx.preparationNext : stageTrackerPreparationRowInfo(ctx && ctx.nextRow, stages);
      const trail = stageTrackerPreparationAdjacent(prev, info)
        ? [prev.members[prev.members.length - 1]].concat(info.members) : info.members;
      const gap = trail.some((e, i) => i && Math.abs(e.sequence - trail[i - 1].sequence) > 1);
      return ' ham-train' + stageTrackerTrainAccentClass(STAGE_TRACKER_PREPARATION_ACCENT) + ' ham-preparation-member'
        + (info.members.some(e => e.role === 'owner' && e.state === 'current') ? ' ham-train-front' : '')
        + (!stageTrackerPreparationAdjacent(info, next) ? ' ham-train-last' : '')
        + (gap ? ' ham-preparation-gap' : '')
        + (info.members.some(e => e.state === 'unverified') ? ' ham-preparation-unverified' : '');
    }
    function stageTrackerPreparationNodeHtml(item, stages, ctx) {
      const info = ctx && ctx.preparationInfo || stageTrackerPreparationRowInfo(item, stages);
      if (!info || ctx && ctx.preparationParent) return '';
      const group = _stageTrackerPreparationInline[info.groupIndex];
      const text = info.members.map(e => '#' + e.ticket.number + ' · ' + stageTrackerPreparationPlace(e)).join(' · ')
        + (!info.ordered ? ' · linked row order differs from FIFO' : '') + ' — ' + stageTrackerPreparationHelp(group);
      return stageTrackerPreparationTooltip('ham-prep-node-' + encodeURIComponent(stageTrackerItemKey(item)), text, 'ham-preparation-node');
    }
    function stageTrackerPreparationMark(item) {
      const e = stageTrackerPreparationEntry(item);
      if (e) _stageTrackerPreparationRendered.set(stageTrackerPreparationKey(item.repo, e.ticket.number), e);
    }
    function stageTrackerPreparationCommentHtml(item, ctx, key) {
      const e = stageTrackerPreparationEntry(item);
      if (!e) return typeof stageTrackerEventHtml === 'function' ? stageTrackerEventHtml(key, ctx) : '';
      stageTrackerPreparationMark(item);
      const event = ctx && ctx.events && ctx.events[key];
      const eventHtml = typeof stageTrackerEventHtml === 'function' ? stageTrackerEventHtml(key, ctx) : '';
      const rawCaption = item.caption || item.reason || (e.state === 'current' ? e.ticket.pipeline : '') || '';
      const caption = stageTrackerPreparationCaption(item) || rawCaption;
      const captionVisible = rawCaption && event && event.text && event.text.includes(rawCaption)
        && eventHtml && !eventHtml.includes('cue-event-tucked');
      const parts = caption && !captionVisible ? [caption] : [];
      const preparation = e.state === 'unverified'
        ? [stageTrackerPreparationPlace(e), stageTrackerPreparationPlainDetail(e)].filter(Boolean).join(' · ')
        : e.role === 'owner' ? 'refreshing on the new base' : 'queued for base refresh' + (e.ticket.behind ? ' behind PR #' + e.ticket.behind : '');
      if (!caption.split(/\s+[·—]\s+/).includes(preparation)) parts.push(preparation);
      parts.push(stageTrackerPreparationIssued(e.ticket));
      if (e.row.nested) parts.push('shown under issue #' + e.row.host.number);
      return eventHtml + `<div class="cue-event ham-preparation-comment"><span class="cue-event-body">${esc(parts.filter(Boolean).join(' · '))}</span></div>`;
    }
    function stageTrackerPreparationSubRows(linked, issue, stages, nowMs, ctx) {
      linked = stageTrackerPreparationOrderLinked(linked, issue);
      const parent = stageTrackerPreparationRowInfo(issue, stages);
      const infos = linked.map(lp => stageTrackerPreparationRowInfo(stageTrackerLinkedPRItem(issue, lp), stages));
      const seen = new Set();
      return linked.map((lp, i) => {
        const info = infos[i];
        const near = Object.assign({}, ctx, { preparationParent: parent, preparationInfo: info,
          preparationPrev: infos[i - 1] || null, preparationNext: infos[i + 1] || null });
        const heading = !parent && info && !stageTrackerPreparationAdjacent(infos[i - 1], info)
          && stageTrackerPreparationHeaderShown(_stageTrackerPreparationInline[info.groupIndex])
          ? stageTrackerPreparationHeaderHtml(_stageTrackerPreparationInline[info.groupIndex], 'nested-' + issue.number + '-' + lp.number, seen.has(info.groupIndex)) : '';
        if (info) seen.add(info.groupIndex);
        return heading + stageTrackerSubRowHtml(lp, issue, stages, nowMs, near);
      }).join('');
    }
    function stageTrackerPreparationRepresented(item) {
      const p = item && item.preparation;
      if (!p || p.state === 'inactive') return false;
      if (item.kind === 'pr' ? Number(item.number) !== Number(p.number) : !item.via_pr) return false;
      const shown = _stageTrackerPreparationRendered.get(stageTrackerPreparationKey(item.repo, p.number));
      return !!(shown && item.head === shown.head && p.head_sha === shown.ticketHead && p.state === shown.ticketState
        && p.role === shown.role && (!item.base_ref || item.base_ref === shown.base));
    }
