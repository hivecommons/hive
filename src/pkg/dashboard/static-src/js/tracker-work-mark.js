    /* ---- Is somebody on it? ------------------------------------------------
       Asked of the lit "Claimed", "PR in progress" and "Review" chevrons, and
       answered by the server's `work` field (stage_tracker_work.go) and its
       `review` (who is reviewing). In the Simple row the answer on PR in
       progress and Review is the chevron itself: a solid fill and the face of
       whoever is on it, or a dimmed fill and the word "waiting"
       (stageTrackerSimpleLabel); Claimed is solid with its holder's face. The
       Detailed strip carries one small still mark instead: a filled dot while
       somebody is on it, pause bars when nobody is. Who, or why nobody, is
       the hover. */
    // Pure: 'hold' or 'blocked' on a row nobody is meant to be on (the server's
    // simple.marker / simple.blocked, what the pill and the On hold chip read),
    // else ''. A hold is a person's decision, so it outranks blocked.
    function stageTrackerParkedWord(item) {
      const s = item && item.simple;
      return !s ? '' : s.marker === 'hold' ? 'hold' : s.marker === 'blocked' || s.blocked ? 'blocked' : '';
    }
    // Pure: why a parked row is parked, in one sentence; '' on any other.
    function stageTrackerParkedLine(item) {
      const word = stageTrackerParkedWord(item);
      if (word !== 'hold') return word ? String(item.simple.why || '') : '';
      // Who held it: the hold record, else the newest "Put on hold" of the row's
      // history, which also has the reason given with it.
      const put = (Array.isArray(item.action_history) ? item.action_history : []).filter(e => e && e.action === 'Put on hold' && !e.on).pop() || {};
      const h = item.hold || { by: put.by, since: put.at, reason: put.note };
      const why = String(h.reason || '').trim();
      const since = Date.parse(h.since || '');
      const day = !since ? '' : typeof formatDashboardDate === 'function'
        ? formatDashboardDate(since, { day: 'numeric', month: 'short', year: 'numeric' }) : new Date(since).toISOString().slice(0, 10);
      if (!h.by && !day) return 'On hold: a person parked this; the hive leaves it alone.';
      return 'On hold' + (day ? ' since ' + day : '') + (h.by ? ' by ' + (h.by === 'hive' ? 'the hive' : String(h.by).replace(/^@/, '')) : '') + (why ? ': ' + why.replace(/\.$/, '') : '') + '.';
    }
    // ---- who holds a Claimed row, and for how long ----
    // What holds an item, in words, by the server's work.via / simple.actor.kind
    // (stage_tracker_chevron_actor.go), and the badge its face wears. A session
    // under somebody's login cannot be told from the person, so it wears theirs.
    const STAGE_TRACKER_VIA_WORDS = { agent: 'hive agent', worker: 'ClankeR worker', relay: 'contributor relay', session: 'person, or a session under their login', person: 'person', clanker: 'clanker', you: 'person' };
    const STAGE_TRACKER_VIA_BADGES = { agent: 'hive', worker: 'clanker', clanker: 'clanker', relay: 'relay', session: 'human', person: 'human' };
    const STAGE_TRACKER_CLAIM_KINDS = { person: 'person', clanker: 'clanker', 'hive-agent': 'hive agent' };
    // Pure: { who, kind, age }: age counts from when the claim was taken
    // (claimant.since); a renewal does not move it. null when nobody is named.
    function stageTrackerClaimFacts(item, nowMs) {
      const c = item && item.claimant;
      const who = c && String((c.kind === 'hive-agent' ? c.agent || c.login : c.login) || '').replace(/^@/, '');
      if (!who) return null;
      const since = Date.parse(c.since || '');
      const actor = ((item.simple || {}).actor) || {};
      const via = String(actor.login || '').toLowerCase() === who.toLowerCase() ? STAGE_TRACKER_VIA_WORDS[actor.kind] : '';
      return { who, kind: via || STAGE_TRACKER_CLAIM_KINDS[c.kind] || String(c.kind || ''), age: since ? stageTrackerShortAgo((Number(nowMs) || Date.now()) - since) : '' };
    }
    // Pure: "Claimed by sam (clanker) 3h ago. No pull request yet."
    function stageTrackerClaimLine(item, nowMs) {
      const f = stageTrackerClaimFacts(item, nowMs);
      return f ? 'Claimed by ' + f.who + (f.kind ? ' (' + f.kind + ')' : '') + (f.age ? ' ' + (f.age === 'now' ? 'just now' : f.age + ' ago') : '') + '. No pull request yet.' : '';
    }
    // ---- when a chevron is too narrow for its words ----
    // "<Stage> · <qualifier>" never loses the qualifier: a chevron that cannot
    // hold all of it shows the qualifier alone, since its place in the strip and
    // the column header already name the stage. The browser decides which fits
    // (.ham-chevron-fit, tracker.css); the hover has the whole text.
    const STAGE_TRACKER_CHEVRON_STAGES = ['Open', 'Actionable', 'Claimed', 'PR in progress', 'PR', 'CI', 'Review', 'Merge queue'];
    // Words too long for a narrow chevron, said shorter. The facts are the
    // server's (simpleFact* in stage_tracker_consistency.go and
    // stage_tracker_recorded_decision.go).
    const STAGE_TRACKER_CHEVRON_SHORT = {
      'waits for merge train slot': 'Waiting', 'released to agents': 'Released', 'claim released': 'Released', 'hive is deciding': 'Deciding',
      'decision not applied': 'Not applied', 'owner must decide': 'Decide', 'owner must choose an option': 'Choose', 'Queued for merge': 'Queued',
      'PR in progress': 'PR', 'PR waiting': 'Waiting', 'changes requested': 'Changes', 're-running a check': 'Re-running',
      'Hive deciding…': 'Deciding', 'Asking the hive…': 'Asking…', 'Hive deciding each PR…': 'Deciding', 'Hive deciding again…': 'Deciding', 'Releasing claim…': 'Releasing…', 'Releasing hold…': 'Releasing…',
    };
    // Pure: what a narrow chevron shows instead of `words`; '' when they have no
    // shorter form. parked: the row's hold or blocked, which outranks the rest.
    // live: the qualifier is a countdown that ticks in place, so the words before
    // it stand in.
    function stageTrackerChevronShort(words, parked, live) {
      const cap = t => t.charAt(0).toUpperCase() + t.slice(1);
      if (parked) return cap(parked);
      const text = String(words || '').trim();
      const count = /^(?:CI|Review) (\d+\/\d+)/.exec(text);
      if (count) return count[1];
      const parts = text.split(' · ');
      const staged = parts.length > 1 && !live && STAGE_TRACKER_CHEVRON_STAGES.indexOf(parts[0]) >= 0;
      const said = staged ? parts[1] : parts[0];
      if (said.indexOf('decided, still held') === 0) return 'Held';
      // A train member keeps its place beside its count: "85/86 · 1st".
      const place = staged && /^\d+(?:st|nd|rd|th)$/.test(parts[2] || '') ? ' · ' + parts[2] : '';
      const short = (STAGE_TRACKER_CHEVRON_SHORT[said] || cap(said)) + place;
      return short === text ? '' : short;
    }
    // Pure: chevron markup that gives way to its short form. words is the plain
    // text of html. The short form is an attribute, so whatever reads the
    // chevron's text (hover, screen reader, motion) keeps reading all of it.
    function stageTrackerChevronFitHtml(words, html, parked) {
      const short = stageTrackerChevronShort(words, parked, /data-ham-until/.test(html));
      return short ? `<span class="ham-chevron-fit" data-short="${esc(short)}"><span class="ham-chevron-full">${html}</span></span>` : html;
    }
    // The holder's face for the chevron: a person's or a clanker's GitHub
    // avatar with the badge of its kind on the corner, the hive's own mark for its
    // agent. The chevron's hover names them, so the face has no title.
    function stageTrackerClaimFaceHtml(item) {
      const c = item && item.claimant;
      const f = stageTrackerClaimFacts(item, 0);
      if (!f) return '';
      return stageTrackerWhoFaceHtml({ clanker: 'clanker', 'hive-agent': 'hive' }[c.kind] || 'human', f.who, f.kind);
    }
    // The face on a Simple row's lit chevron, whatever its stage: whoever the
    // server names there (simple.actor), at work or waited for. '' for nobody.
    function stageTrackerChevronFaceHtml(state) {
      const a = (state && state.actor) || {};
      // "You" is the reader: their own face, or a person's mark when the page
      // does not know them.
      const you = a.kind === 'you', me = typeof window !== 'undefined' ? window._hiveGitHubLogin : '';
      const who = String((you ? me : a.login) || '').trim().replace(/^@/, '');
      if (you && !who) return `<span class="ham-claim-who" data-claim-kind="human">${stageTrackerIcon('human', 'ham-ico', 'You (waiting for your decision)')}</span>`;
      return who ? stageTrackerWhoFaceHtml(STAGE_TRACKER_VIA_BADGES[a.kind] || 'human', who, (a.waiting ? 'waiting for this ' : '') + (STAGE_TRACKER_VIA_WORDS[a.kind] || 'person')) : '';
    }
    // The face itself, the one component behind every chevron's. kind is its
    // badge: 'clanker' (a worker), 'relay', 'human' or 'hive', whose mark is the
    // face; it is recorded on data-claim-kind. word: the kind in words.
    function stageTrackerWhoFaceHtml(kind, who, word) {
      const label = who + ' (' + word + ')';
      const face = kind !== 'hive' && typeof clankerFace === 'function'
        ? clankerFace(kind, who, 'ham-claim-face', label, STAGE_TRACKER_CLAIM_FACE_PX, true).replace(/ title="[^"]*"/, '').replace(' alt=""', ' alt="' + esc(label) + '"')
        : stageTrackerIcon(kind, 'ham-ico', label);
      return `<span class="ham-claim-who" data-claim-kind="${esc(String(kind || ''))}">${face}${kind !== 'hive' ? stageTrackerIcon(kind, 'ham-ico ham-claim-bot', '') : ''}</span>`;
    }
    // ---- working or waiting, said by the chevron itself (Simple row) ----
    const STAGE_TRACKER_WORK_WORKING = 'working';
    const STAGE_TRACKER_WORK_WAITING = 'waiting';
    // Nobody is named on it, and it is not idle either: its checks or a review
    // are running, or it was just pushed (work.moving). It is not dimmed.
    const STAGE_TRACKER_WORK_MOVING = 'moving';
    // Pure: the server's answer for this chevron, or null without the field (an
    // older server) or on a row on hold or blocked.
    function stageTrackerWorkAnswer(item, review) {
      const w = item && item.work && (review ? item.work.review : item.work);
      return !w || stageTrackerParkedWord(item) ? null : w;
    }
    // Pure: 'working', 'moving', 'waiting', or '' when there is no answer. A
    // finished review waits for no reviewer, so its chevron is never dimmed.
    function stageTrackerWorkState(item, review) {
      const w = stageTrackerWorkAnswer(item, review);
      return !w || (review && !w.active && w.finished) ? '' : w.active ? STAGE_TRACKER_WORK_WORKING : w.moving ? STAGE_TRACKER_WORK_MOVING : STAGE_TRACKER_WORK_WAITING;
    }
    // The face of whoever is working, as the Claimed chevron draws its holder;
    // '' when nobody is, or when the server named nobody.
    function stageTrackerWorkFaceHtml(item, review) {
      const w = stageTrackerWorkAnswer(item, review);
      const who = w && w.active ? String(w.login || '').trim().replace(/^@/, '') : '';
      if (!who) return '';
      return stageTrackerWhoFaceHtml({ clanker: 'clanker', hive: 'hive' }[w.kind] || 'human', who, String(w.kind || 'person'));
    }
    // Pure: what a screen reader hears in place of the fill: "Working: …" or
    // "Waiting: …" and the hover's line. '' when there is no answer.
    function stageTrackerWorkSayHtml(item, nowMs, review) {
      const state = stageTrackerWorkState(item, review);
      const line = state ? stageTrackerWorkLine(item, nowMs, review) : '';
      if (!line) return '';
      const lead = state.charAt(0).toUpperCase() + state.slice(1);
      return `<span class="ham-work-say" role="img" aria-label="${esc(line.indexOf(lead) === 0 ? line : lead + ': ' + line)}"></span>`;
    }
    const STAGE_TRACKER_CLAIM_FACE_PX = 14;
    // The hover of a chevron, in lines. It opens with the chevron's own text at
    // full length, from the very string the chevron draws, so text the strip
    // cut off can be read; the detail follows.
    function stageTrackerChevronHover(words, details) {
      const lines = [String(words || '').trim()];
      (details || []).forEach(d => { const line = String(d || '').trim(); if (line && lines.indexOf(line) < 0) lines.push(line); });
      return lines.filter(Boolean).join('\n');
    }
    // While a chevron reads "Hive deciding…", its hover opens with that; ''
    // gives the chevron its own hover back.
    function stageTrackerActingHover(chevrons, cap) {
      for (const li of Array.from(chevrons)) {
        const own = cap ? li.getAttribute('title') || '' : li.getAttribute('data-ham-own-title');
        const title = cap ? stageTrackerChevronHover(cap, own.split('\n')) : own;
        if (cap) li.setAttribute('data-ham-own-title', own); else li.removeAttribute('data-ham-own-title');
        if (title) li.setAttribute('title', title); else li.removeAttribute('title');
      }
    }
    // Pure: that hover as a title attribute's value: esc() folds line breaks.
    function stageTrackerHoverAttr(text) { return String(text || '').split('\n').map(line => esc(line)).join('&#10;'); }
    // Pure: that hover as tooltip markup; the detail is its own element, so a
    // line about a decision can stand between the two.
    function stageTrackerChevronTipHtml(text) {
      const at = text.indexOf('\n');
      return at < 0 ? esc(text) : `<span class="ham-tip-first">${esc(text.slice(0, at))}&#10;</span><span class="ham-tip-rest">${stageTrackerHoverAttr(text.slice(at + 1))}</span>`;
    }
    // Pure: the plain text of chevron markup, without its icons. The entities are
    // the ones esc() writes (debug-logs.js); keep the two lists the same.
    function stageTrackerChevronText(html) {
      const text = String(html || '').replace(/<(svg)\b[\s\S]*?<\/\1>/g, '').replace(/<[^>]+>/g, '');
      const entity = { amp: '&', lt: '<', gt: '>', quot: '"', '#39': "'", '#96': '`' };
      return text.replace(/&(amp|lt|gt|quot|#39|#96);/g, (m, name) => entity[name]).replace(/\s+/g, ' ').trim();
    }
    // Pure: the hover's one plain line. review: the Review chevron's. '' without
    // the field (an older server).
    function stageTrackerWorkLine(item, nowMs, review) {
      const w = item && item.work && (review ? item.work.review : item.work);
      if (!w || stageTrackerParkedWord(item)) return '';
      const ago = at => { const ms = Date.parse(at || ''); return ms ? stageTrackerShortAgo((Number(nowMs) || Date.now()) - ms) : ''; };
      const since = ago(w.since), push = ago(w.last_push_at), progress = ago(w.last_progress_at);
      const kind = STAGE_TRACKER_VIA_WORDS[w.via] || w.kind;
      const who = String(w.login || '') + (kind ? ' (' + kind + ')' : '');
      const lasting = since && since !== 'now' ? ', for ' + since : '';
      if (review) return w.active ? 'Reviewing it now: ' + who + lasting + '.' : stageTrackerReviewIdleLine(w, since);
      const last = push ? ' Last push ' + push + ' ago.' : progress ? ' Last activity ' + progress + ' ago.' : '';
      // The server's sentence on what happens next and when (work.next).
      const nextText = String(w.next || '').trim().replace(/\.$/, '');
      const next = nextText ? ' ' + nextText.charAt(0).toUpperCase() + nextText.slice(1) + '.' : '';
      if (w.active) return 'Working on it now: ' + who + lasting + '.' + last + next;
      const draft = (Array.isArray(item.modifiers) ? item.modifiers : []).indexOf('draft') >= 0 ? 'Draft. ' : '';
      const moving = String(w.moving || '').trim();
      const lead = moving ? 'Moving: ' + moving + '. ' : '';
      // The push is already what a just-pushed row says it is moving by.
      const tail = (moving.indexOf('pushed ') === 0 ? '' : last) + next;
      // The server names who or what it waits for (work.waiting_for); without
      // a name the general sentence stands.
      const forWhat = String(w.waiting_for || '').trim().replace(/\.$/, '');
      if (w.idle !== 'no-push') return lead + draft + (forWhat ? 'Waiting for ' + forWhat + '.' : 'Waiting for a worker: no one is working on this.') + tail;
      // A push made since the worker took it: held, but gone quiet.
      const moved = push && Date.parse(w.last_push_at) > Date.parse(w.since || '');
      return lead + draft + 'Waiting on ' + who + ': held' + (since ? ' for ' + since : '') + (moved ? '.' + tail : ' with no push.' + next);
    }
    // Pure: why nobody is reviewing, in one line.
    function stageTrackerReviewIdleLine(w, since) {
      const nobody = 'No reviewer is on this. ';
      const checks = Array.isArray(w.checks) ? w.checks : [];
      const finished = 'Review is finished' + (Number(w.total) ? ' (' + (Number(w.done) || 0) + '/' + Number(w.total) + ')' : '') + '. ';
      switch (w.idle) {
        case 'decision': return (w.finished ? finished : nobody) + 'Waiting on your decision.';
        case 'reviewed': return (finished + (w.why ? String(w.why).replace(/\.$/, '') + '.' : '')).trim();
        case 'red-check': return 'Reviewers will not take this head: ' + (checks.length === 1 ? 'check ' + checks[0] + ' is red.' : 'checks ' + checks.join(', ') + ' are red.');
        case 'ci': return nobody + 'Reviewers start once CI reports.';
        case 'person': return nobody + 'A person must review it.';
      }
      if (w.login) return nobody + String(w.login) + ' was asked' + (since && since !== 'now' ? ' ' + since + ' ago' : '') + ' and has not started.';
      return nobody + 'Waiting for a free reviewer' + (since && since !== 'now' ? ' for ' + since : '') + '.';
    }
    // Pure: the mark, '' without the field. The dot and the bars are CSS
    // (.ham-work-mark in tracker.css), so the page gains no hand-written chart
    // markup and the colours stay design tokens.
    function stageTrackerWorkMarkHtml(item, nowMs, review) {
      const line = stageTrackerWorkLine(item, nowMs, review);
      if (!line) return '';
      // A row that is moving does not look idle.
      const w = review ? item.work.review : item.work;
      const active = !!(w.active || w.moving);
      return `<span class="ham-work-mark ${active ? 'ham-work-active' : 'ham-work-idle'}" role="img" aria-label="${esc(line)}"></span>`;
    }
