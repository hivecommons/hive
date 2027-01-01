// The Throughput section's Flow panel (hivecommons/hive#28692). The top level
// is four numbers, one sentence, one switch and the Your turn list, and works
// with nothing set. Everything else is in "Details", closed until somebody opens it.
//
// Served on its own and loaded by static-src/js/throughput.js when the section
// first comes into view. It draws `flow` of GET /api/stage-tracker, the hive's
// own reading of whichever forge the work is on, and counts nothing itself.
// Details also carries the adjudicator's track record, read from its own
// endpoint (#28825). The markup is built once and a refresh only changes
// texts, so it cannot move the page, take the focus or undo what somebody
// types.
(function (root) {
  'use strict';

  var API = '/api/config/governor/flow-balance';
  var WEIGHTS_API = '/api/producers/repo-weights';
  var TARGETS = ['merges_per_hour_min', 'merges_per_hour_max', 'in_work_max', 'waiting_for_person_max'];
  var TARGET_MAX = 10000; // config.FlowTargetMax
  var LINE_W = 240, LINE_H = 28;
  var WEIGHTS_EVERY_MS = 60000; // the weights are learned over hours
  var REPOS_SHOWN = 5; // #28989: the first five, then "and N more"
  var UNKNOWN = '–';
  var TURN_HEIGHT = 384, TURN_MIN = 72; // px, the list scrolls inside
  var TURN_RESULT_MS = 300000; // how long the result of an approval stays
  var RECOMMENDS = { 'approve': 'approve', 'send-back': 'send it back', 'hold': 'hold', 'close': 'close it', 'needs-owner': 'needs the owner' };
  // The Details line the panel builds from flow.control.not_moving (#28745).
  var notMovingPrefix = 'Not moving: ';

  // One colour per stage, in the monitor's column order. Neighbours in this
  // order stay apart in both modes, for colour-blind readers too.
  var BAND_COLORS = [8, 7, 3, 2, 4, 1, 6].map(function (n) { return 'var(--chart-' + n + ')'; });
  var BANDS_H = 200, BANDS_TOP = 8, BANDS_FOOT = 20, BANDS_LEFT = 34, BANDS_RIGHT = 8, BANDS_MIN_W = 240, BANDS_LABEL = 18;
  var GROWS = 'var(--status-attention)', SHRINKS = 'var(--status-info)';
  var NO_HISTORY = 'Not enough history yet';

  // The card narrowed (hivecommons/hive#28911). Repo is the section's own
  // choice; the hive keeps all four for the account and does the counting.
  var FILTER_API = '/api/stage-tracker/flow', FILTER_EVERY_MS = 10000;
  // The Start a fix button's endpoint (#28743): files or reuses the shared
  // tracking issue for the checks failing on the base branch and kicks the
  // agent it is routed to. The endpoint is the owner's.
  var FIX_API = '/api/stage-tracker/flow/base-red/start-fix';
  var STAGES_EVERY_MS = 60000; // the whole hive's stages and what is usual
  var FILTERS = ['repo', 'workflow', 'for', 'author'];
  var FILTER_WORDS = { 'end-user': 'end users', internal: 'internal work', hive: 'written by the hive', contributor: 'written by contributors' };
  // The adjudicator's half of Details (#28825): the track record of
  // GET /api/adjudicator/track-record, the endpoint #28817 added. The panel
  // counts nothing itself and decides nothing: it never turns shadow mode
  // off, and picking items stays a person's click (#28793). The window it
  // asks for, how often it asks again while the card is on the page, and the
  // least decided cases before a share is said out loud — the same 20 the
  // self-tuning rules hold themselves to (#28793).
  var ADJ_API = '/api/adjudicator/track-record';
  var ADJ_DAYS = 14, ADJ_REFRESH_MS = 60000, ADJ_MIN_DECIDED = 20;
  var ADJ_HEADERS = ['Made', 'Accepted', 'Overridden', 'Agreement', 'Refused by the fact check', 'Minutes to recommend'];
  // Why the fact check refused an approval, in the panel's words. The keys are
  // the facts pkg/adjudication names; one it does not know yet shows as its
  // own token, never as nothing.
  var ADJ_FACTS = {
    revision_unread: 'the version could not be read',
    item_closed: 'it was already closed',
    revision_moved: 'it changed after the adjudicator read it',
    checks_unread: 'the checks could not be read',
    no_checks: 'no check had reported',
    check_failed: 'a check failed',
    check_cancelled: 'a check was cancelled',
    check_running: 'a check was still running',
    required_checks_unread: 'the checks the target branch requires could not be read',
    required_check_not_reported: 'a check the target branch requires had not reported',
    review_unfinished: 'the review had not finished',
    review_blocks: 'the review did not approve',
    review_defect: 'the review named a defect',
    person_requested_changes: 'a person had asked for changes',
    commits_unread: 'the commits could not be read',
    ai_credit_in_commit: 'a commit credits an AI tool',
    changed_files_unread: 'the changed files could not be read',
    protected_path: 'a file only a person approves',
    adopters_change: 'the list of adopters',
    person_merges: 'a person must merge it',
    security_alert: 'a security alert was open',
    red_team_item: 'a red-team item',
    author_not_trusted: 'the author is not trusted',
    level_too_low: 'the ACMM level is too low',
    merging_switched_off: 'merging was switched off'
  };
  // The freeze switch's three states, as the panel words them (#28821).
  var ADJ_TUNING = {
    off: 'Self-tuning is frozen: nothing changes by itself.',
    observe: 'Self-tuning is in observe: it logs what it would change and changes nothing.',
    on: 'Self-tuning is on: it moves one step at a time, and every change is listed below.'
  };
  // A stance's words, in the record's own vocabulary (#28821): a neutral
  // kind guesses as the adjudicator always has, and the empty stance is that.
  var ADJ_STANCES = {
    cautious: 'needs the owner',
    confident: 'hedging less'
  };

  function known(v) { return typeof v === 'number' && isFinite(v); }
  function num(v) { return known(v) ? String(v) : UNKNOWN; }
  // An hour that is not known has no point in a line, and is not 0.
  function list(v) { return Array.isArray(v) ? v.filter(function (x) { return x != null; }).map(Number).filter(isFinite) : []; }
  function when(iso) {
    var at = new Date(iso);
    return isNaN(at) ? UNKNOWN : at.toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
  }

  // Pure: how long ago an ISO time was, in the panel's short words, measured
  // from the answer's own generated_at so a test can pin it.
  function ago(iso, now) {
    var at = new Date(iso), from = new Date(now || Date.now());
    if (isNaN(at.getTime()) || isNaN(from.getTime())) return UNKNOWN;
    var mins = Math.round((from.getTime() - at.getTime()) / 60000);
    if (mins < 0) return UNKNOWN;
    if (mins < 60) return mins + ' min ago';
    var hours = Math.round(mins / 60);
    if (hours < 48) return hours + ' h ago';
    return Math.round(hours / 24) + ' d ago';
  }

  // Pure: the Details line about the running build. Unknown is said as
  // unknown, never as up to date (#28744).
  function upgradeLine(u, now) {
    if (!u) return '';
    var line;
    switch (u.state) {
      case 'behind':
        line = 'Running build is ' + num(u.commits_behind) + ' commits behind';
        if (known(u.fixes_behind)) line += ', ' + u.fixes_behind + ' of them fixes';
        line += '.';
        break;
      case 'up_to_date': line = 'Running build is up to date.'; break;
      case 'paused': line = 'Upgrades are paused by the hub.'; break;
      case 'upgrading': line = 'An upgrade of the hive is being applied.'; break;
      case 'failed': line = 'The last upgrade failed, so the running build is still behind.'; break;
      default: line = 'How far the running build is behind is not known.';
    }
    if (u.state === 'upgrading') return line;
    return line + ' Last upgrade ' + (u.last_upgrade_at ? ago(u.last_upgrade_at, now) : 'is not known') + '.';
  }

  // Pure: the merge target in words, "" with none.
  function range(t) {
    var low = t.merges_per_hour_min, high = t.merges_per_hour_max;
    return low && high ? low + ' to ' + high : low ? 'at least ' + low : high ? 'at most ' + high : '';
  }

  // Pure: the Details line about the forge request budget, what is left and
  // when it resets (left out when the forge does not say); "" when the forge
  // reports none.
  function budgetLine(b) {
    if (!b) return '';
    var left = 'Forge requests: ' + num(b.remaining) + ' of ' + num(b.limit) + ' left';
    var at = b.reset_at ? new Date(b.reset_at) : null;
    return at && !isNaN(at) ? left + '. They go on at ' + when(b.reset_at) + '.' : left + '.';
  }

  // Pure: whether the Start a fix button shows (#28743): the sentence is
  // about the base branch and no fix is under way. A fix already filed or
  // opened hides it, so nothing is started twice.
  function startFixShows(c) {
    if (!c || (c.say || {}).about !== 'base') return false;
    var b = c.base_red || {}, f = b.fix || {};
    return !(f.issue || f.pr);
  }

  // Pure: the panel's one button beside the sentence, when the advice says to
  // move the producers and the hive gave the plan an id (plan step 2). The
  // words say what one click does; the sentence names the problem and the
  // button carries the suggestion.
  function applyView(advice) {
    if (!advice || !advice.id || !(advice.changes || []).length) return null;
    return { id: advice.id, words: advice.state === 'faster' ? 'Run producers more often' : 'Run producers less often' };
  }

  // Pure: one entry of the change log, in the panel's words: who asked for
  // it, what moved, from, to, when, and whether it was undone. The why the
  // hive recorded rides along whole.
  function changeView(e) {
    e = e || {};
    // A move of reviewer capacity (mode "reviewers", plan step 3) names the
    // most reviewers, not a governor mode.
    var what = (e.changes || []).map(function (x) { return x.mode === 'reviewers' ? 'the most reviewers from ' + x.from + ' to ' + x.to : x.agent + ' in ' + x.mode + ' from ' + x.from + ' to ' + x.to; }).join(', ');
    return {
      id: e.id || '',
      words: (e.who || 'someone') + ' changed ' + (what || 'nothing') + (e.at ? ', ' + when(e.at) : '') + '.',
      why: e.why || '',
      undone: !!e.undone, undoneBy: e.undone_by || '',
    };
  }

  // Pure: the Details lines about a red base branch (#28743): which checks
  // fail on it, since when, the likely cause and the fix under way. Each
  // part is left out when the hive does not know it, and with no base_red
  // there is nothing to say.
  function baseRedDetails(b) {
    if (!b) return [];
    var parts = [];
    var checks = (b.checks || []).join(', ');
    if (checks) parts.push('Failing on the base branch: ' + checks + '.');
    if (b.since && !isNaN(new Date(b.since))) parts.push('Red since ' + when(b.since) + '.');
    if (b.suspect) parts.push('Likely cause: ' + b.suspect + '.');
    var f = b.fix || {};
    var under = [];
    if (f.issue) under.push('tracking issue #' + f.issue);
    if (f.pr) under.push('change #' + f.pr);
    if (under.length) parts.push('Fix under way: ' + under.join(' and ') + '.');
    return parts;
  }

  // Pure: a duration the server sends as nanoseconds, in the panel's words:
  // "45 m", "2 h", "3 d". "" with none or 0.
  function age(ns) {
    var minutes = Math.floor(Number(ns) / 6e10);
    if (!isFinite(minutes) || minutes <= 0) return '';
    if (minutes < 60) return minutes + ' m';
    var hours = Math.floor(minutes / 60);
    if (hours < 48) return hours + ' h';
    return Math.floor(hours / 24) + ' d';
  }

  // Pure: the "Not moving" line's parts, in the order the panel words them
  // (#28745). A reason with 0 is not shown; with none, the line is not there.
  // Each part opens the activity monitor on the rows behind its number.
  function notMoving(nm) {
    if (!nm) return [];
    var n = function (k) { return Number(nm[k]) || 0; };
    var parts = [];
    if (n('ready_not_merging')) parts.push({ key: 'ready-not-merging', words: n('ready_not_merging') + ' ready but not merging' + (age(nm.oldest_ready) ? ', oldest ' + age(nm.oldest_ready) : '') });
    if (n('conflicts')) parts.push({ key: 'conflicts', words: n('conflicts') + (n('conflicts') === 1 ? ' conflict' : ' conflicts') });
    if (n('failed_checks')) parts.push({ key: 'failed-checks', words: n('failed_checks') + (n('failed_checks') === 1 ? ' failed check' : ' failed checks') });
    if (n('ai_credit_line')) parts.push({ key: 'ai-credit-line', words: n('ai_credit_line') + (n('ai_credit_line') === 1 ? ' AI credit line' : ' AI credit lines') });
    if (n('duplicates')) parts.push({ key: 'duplicates', words: n('duplicates') + (n('duplicates') === 1 ? ' duplicate change' : ' duplicate changes') });
    if (n('disconnected')) parts.push({ key: 'disconnected', words: n('disconnected') + (n('disconnected') === 1 ? ' parked after a worker disconnected' : ' parked after workers disconnected') });
    return parts;
  }

  // Pure: where a statement is from, and when it was read. Whatever says
  // too much, under, over or the limit goes through here.
  function sourceOf(source, at) { return source ? source + (at ? ' Read ' + when(at) + '.' : '') : ''; }

  // Pure: a time window the server sends as minutes, in the panel's words:
  // "45 minutes", "1 hour", "24 hours".
  function spanWords(minutes) {
    var m = Math.round(Number(minutes) || 0);
    if (m > 0 && m % 60 === 0) { var h = m / 60; return h === 1 ? '1 hour' : h + ' hours'; }
    return m === 1 ? '1 minute' : m + ' minutes';
  }

  // Pure: one input of a repository's weight, as a sentence with its source:
  // the measure, the time it covers, the sample size, the record it is from
  // and when it was worked out (#28911's rule). A figure the endpoint gives
  // no source for says so; the panel makes none up.
  function figureWords(f) {
    if (!f) return '';
    if (!f.record) return (f.measure || f.key || 'this figure') + ': source not given';
    var words = f.measure + ': ' + (f.value != null ? num(f.value) + (f.unit ? ' ' + f.unit : '') : 'at ' + when(f.at));
    if (f.window_minutes) words += ' over the last ' + spanWords(f.window_minutes);
    if (f.samples != null) words += ', ' + f.samples + (f.samples === 1 ? ' sample' : ' samples');
    return words + '. From ' + f.record + (f.as_of ? ', worked out at ' + when(f.as_of) : '') + '.';
  }

  // Pure: the source text of one repository's line. Every input is listed;
  // with none, the panel says so rather than staying quiet, so a line with a
  // reason never lacks source text (#28989).
  function repoSource(r) {
    var parts = ((r && r.inputs) || []).map(figureWords).filter(Boolean);
    return parts.length ? parts.join(' ') : 'source not given';
  }

  // Pure: a share in words. A repository held back keeps a small one, and "0%"
  // would read as paused.
  function percent(share) { return share > 0 && share < 0.01 ? 'under 1%' : Math.round(share * 100) + '%'; }

  // Pure: one repository's line for the list Producing opens (#28989): its
  // name, its share in words, the endpoint's own reason, and the source
  // behind it. The share is a share of the whole hive; when what was really
  // opened in the last hour differs from the aim, the line says both. The
  // panel works out no share, reason or rank of its own.
  function repoLine(r, on) {
    var share = '';
    if (r && r.share != null) {
      share = percent(r.share);
      var opened = r.issues_opened_share;
      if (on && opened != null && percent(opened) !== share)
        share = 'aims for ' + share + ', ' + percent(opened) + ' of the last hour\u2019s issues';
    }
    return { repo: (r && r.repo) || '', share: share, reason: (r && r.reason) || '', source: repoSource(r) };
  }

  // Pure: the texts of the list Producing opens (#28989). `a` is the last
  // answer of GET /api/producers/repo-weights: undefined while it is being
  // read, null when the hive gave none, the answer itself otherwise. The
  // order is the endpoint's, a share of 0 is listed, and with one repository
  // there is nothing to compare, so it does not open. `only` is the card's Repo
  // choice (#28911): that line alone, its share still of the whole hive.
  function reposView(a, only) {
    var none = a == null, repos = none ? [] : a.repos || [], on = !none && a.state === 'on';
    var lead;
    if (none) lead = a === undefined ? 'Reading where producers work\u2026' : 'The hive has not said where producers work yet.';
    else {
      lead = a.message || '';
      if (a.state === 'off') lead += ' The shares are what the weights would do.';
      if (a.as_of) lead += ' Worked out at ' + when(a.as_of) + '.';
    }
    var shown = !only ? repos : repos.filter(function (r) { return r && String(r.repo).toLowerCase() === only.toLowerCase(); });
    if (only && !none && !shown.length) lead += ' There is no line for ' + only.split('/').pop() + '.';
    else if (only && shown.some(function (r) { return r.share != null; })) lead += ' The share is of the whole hive.';
    return {
      canOpen: none || repos.length > 1,
      heading: 'Where producers work now',
      lead: lead,
      lines: shown.map(function (r) { return repoLine(r, on); }),
      more: Math.max(0, shown.length - REPOS_SHOWN),
    };
  }

  function esc(v) {
    return String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;');
  }

  // Pure: minutes as the panel words them: "28 m", "2 h", "3 d". "" with
  // none or 0.
  function adjMinutes(m) {
    var minutes = Math.floor(Number(m));
    if (!isFinite(minutes) || minutes <= 0) return '';
    if (minutes < 60) return minutes + ' m';
    var hours = Math.floor(minutes / 60);
    if (hours < 48) return hours + ' h';
    return Math.floor(hours / 24) + ' d';
  }

  // Pure: a wait the server sends as seconds, in words: "12 minutes", "3
  // hours", "2 days", "less than a minute".
  function adjWait(s) {
    var minutes = Math.floor(Number(s) / 60);
    if (!isFinite(minutes) || minutes < 1) return 'less than a minute';
    if (minutes < 60) return minutes + (minutes === 1 ? ' minute' : ' minutes');
    var hours = Math.floor(minutes / 60);
    if (hours < 48) return hours + (hours === 1 ? ' hour' : ' hours');
    return Math.floor(hours / 24) + ' days';
  }

  // Pure: how often people agreed, or "not enough yet" below ADJ_MIN_DECIDED
  // decided cases — a share of a handful says nothing (#28825).
  function adjAgreement(t) {
    var decided = (t.accepted || 0) + (t.overridden || 0);
    if (decided < ADJ_MIN_DECIDED) return 'not enough yet';
    return Math.round((t.accepted || 0) / decided * 100) + '%';
  }

  // Pure: the refusals behind one tally: "2 (a check failed 2)".
  function adjRefused(t) {
    var n = t.refused || 0;
    if (!n) return '0';
    var why = Object.keys(t.refused_facts || {}).sort().map(function (f) { return (ADJ_FACTS[f] || f) + ' ' + t.refused_facts[f]; });
    return n + (why.length ? ' (' + why.join(', ') + ')' : '');
  }

  // Pure: a kind's name: its type and the sentence that asked.
  function adjKindName(k) {
    var type = k && k.type ? String(k.type) : UNKNOWN;
    return k && k.ask ? type + ' \u2014 ' + k.ask : type;
  }

  // Pure: one stance as the panel words it; anything unread is a guess.
  function adjStance(s) { return ADJ_STANCES[s] || 'guessing'; }

  // Pure: one tally as a row of the adjudicator's tables.
  function adjRow(label, t) {
    t = t || {};
    return { label: label, cells: [num(t.made), num(t.accepted), num(t.overridden), adjAgreement(t), adjRefused(t), adjMinutes(t.median_wait_minutes) || UNKNOWN] };
  }

  // Pure: every text of the adjudicator's half for one track-record answer.
  // null is still reading; {unreadable: true} is an answer that could not be
  // read. The change log and the freeze switch ride on the same answer, in
  // its tuning object (#28821): the mode of hub.adjudicator_self_tuning, and
  // every tuned kind's newest step as one line of the change list.
  function adjView(a) {
    var v = { say: '', shadow: '', lane: '', kinds: [], days: [], tuning: '', changes: [] };
    if (a == null) { v.say = 'Reading how the adjudicator does\u2026'; return v; }
    if (a.unreadable) { v.say = 'The adjudicator\u2019s track record could not be read; the hive\u2019s log says why.'; return v; }
    var total = a.total || {}, decided = (total.accepted || 0) + (total.overridden || 0);
    v.shadow = a.shadow_mode === false
      ? 'Shadow mode is off: a recommendation reads as the adjudicator\u2019s own. A person still decides.'
      : 'Shadow mode is on: the adjudicator recommends, nothing acts on it, and a person decides.';
    v.say = !(total.made > 0)
      ? 'The adjudicator has no recommendations in the last ' + ADJ_DAYS + ' days yet.'
      : decided < ADJ_MIN_DECIDED
        ? 'Not enough decided recommendations yet: ' + decided + ' of the ' + ADJ_MIN_DECIDED + ' that say how often people agree.'
        : 'People accepted ' + total.accepted + ' of ' + decided + ' decided recommendations: ' + Math.round((total.accepted || 0) / decided * 100) + '%.';
    var lane = a.lane || {}, waiting = lane.waiting || 0;
    v.lane = waiting < 1 ? 'No item waits for a recommendation now.'
      : waiting + (waiting === 1 ? ' item waits' : ' items wait') + ' for a recommendation now'
        + (lane.oldest_wait_s > 0 ? '; the oldest has waited ' + adjWait(lane.oldest_wait_s) : '') + '.'
        + (lane.target_wait_s ? ' The target is ' + adjWait(lane.target_wait_s) + '.' : '');
    v.kinds = (a.kinds || []).map(function (k) { return adjRow(adjKindName(k), k); });
    v.days = (a.days || []).map(function (d) { return adjRow(d && d.day, d); });
    var tuning = a.tuning || {};
    v.tuning = ADJ_TUNING[tuning.mode] || '';
    v.changes = (tuning.kinds || []).filter(function (k) { return k && k.step; }).map(function (k) {
      var s = k.step, ev = s.evidence || {}, at = new Date(s.at), back = new Date(s.reverted_at);
      var why = known(ev.cases) && ev.cases > 0
        ? 'people agreed in ' + (ev.accepted || 0) + ' of ' + ev.cases + ' decided cases'
          + (known(ev.low_end) && ev.low_end > 0 ? ' (agreement at least ' + Math.round(ev.low_end * 100) + '%)' : '')
          + (ev.fell_back ? ', counted on the pool of its type and ask' : '')
        : '';
      return { words: adjKindName(s.kind || k.kind) + ': from ' + adjStance(s.from) + ' to ' + adjStance(s.to)
        + (why ? ', because ' + why : '') + (isNaN(at) ? '.' : '. ' + when(s.at) + '.')
        + (isNaN(back) ? '' : ' Put back ' + when(s.reverted_at) + '.') };
    });
    return v;
  }

  // Pure: the adjudicator's half as HTML. Everything the endpoint said is
  // escaped, and there is no box and no button in it: the panel never turns
  // shadow mode off and never selects items (#28825).
  function adjTable(title, first, rows) {
    var out = '<div class="flow-adj-caption">' + esc(title) + '</div><table class="flow-adj-table"><thead><tr><th scope="col">' + esc(first) + '</th>';
    ADJ_HEADERS.forEach(function (h) { out += '<th scope="col">' + esc(h) + '</th>'; });
    out += '</tr></thead><tbody>';
    rows.forEach(function (r) {
      out += '<tr><th scope="row">' + esc(r.label) + '</th>';
      r.cells.forEach(function (c) { out += '<td>' + esc(c) + '</td>'; });
      out += '</tr>';
    });
    return out + '</tbody></table>';
  }

  function adjHtml(v) {
    var parts = [];
    if (v.say) parts.push('<p>' + esc(v.say) + '</p>');
    if (v.shadow) parts.push('<p>' + esc(v.shadow) + '</p>');
    if (v.lane) parts.push('<p>' + esc(v.lane) + '</p>');
    if (v.kinds.length) parts.push(adjTable('By kind of item, last ' + ADJ_DAYS + ' days', 'Kind', v.kinds));
    if (v.days.length) parts.push(adjTable('By day', 'Day', v.days));
    if (v.tuning) parts.push('<p>' + esc(v.tuning) + '</p>');
    if (v.changes.length) {
      parts.push('<div class="flow-adj-caption">Changes the adjudicator made to itself</div>');
      v.changes.forEach(function (c) { parts.push('<p class="flow-adj-change">' + esc(c.words) + '</p>'); });
    }
    return parts.join('');
  }

  // Pure: every text of the panel for one stage-tracker answer. An answer
  // without the numbers gives dashes, never zeros.
  function view(d) {
    var flow = (d && d.flow) || {}, c = flow.control || {}, s = c.stages || {}, advice = c.advice || null, has = !!flow.control, target = c.targets_in_force || {};
    var upgrade = c.upgrade || null;
    var opened = has ? c.by_producers + c.by_people + c.by_unknown : null;
    var open = has && known(d.open_issues) && known(d.open_prs) ? d.open_issues + d.open_prs : null;
    var merged = has ? c.merged_hour : null;
    // The Throughput chip's own middle number and line (tracker-flow.js), so the
    // two cannot disagree.
    var working = d && d.health && known(d.health.moving) ? d.health.moving : null;
    var changes = ((advice && advice.changes) || []).map(function (x) { return x.agent + ' from ' + x.from + ' to ' + x.to; }).join(', ');
    var stuck = notMoving(c.not_moving);
    return {
      now: { produced: opened, open: open, working: working, merged: merged },
      produced: num(opened) + ' per hour',
      working: num(working) + ' in work',
      open: num(open) + ' items',
      // The queue history is about what is open, so its words stand under the
      // Open number (#28908 made Working the in-work count).
      net: open == null ? '' : netWords((c.queue || {}).change),
      netSource: open == null ? '' : netSource((c.queue || {}).change, open, d.generated_at),
      queue: c.queue || null,
      merged: num(merged) + ' per hour',
      mergedOutside: known(merged) && !!(target.merges_per_hour_min && merged < target.merges_per_hour_min || target.merges_per_hour_max && merged > target.merges_per_hour_max),
      mergedSource: has ? sourceOf(num(merged) + ' merged in the last hour, from the hive\u2019s record of merges.' + (range(target) ? ' The target is ' + range(target) + '.' : ''), d.generated_at) : '',
      say: has ? (c.say || {}).line || '' : 'Reading the numbers…',
      source: has ? sourceOf((c.say || {}).source, d.generated_at) : '',
      notMoving: stuck,
      // The base branch's own failure (#28743): the button beside the
      // sentence, and what Details says about it.
      startFix: has && startFixShows(c),
      baseRed: has ? c.base_red || null : null,
      // The advice's one button (plan step 2) and the change log it feeds.
      apply: has ? applyView(advice) : null,
      changes: has ? (c.changes || []).map(changeView) : [],
      details: !has ? [] : [
        (c.say || {}).source ? 'How we know: ' + sourceOf(c.say.source, d.generated_at) : '',
      ].filter(Boolean).concat(baseRedDetails(has ? c.base_red : null)).concat([
        open == null ? '' : netSource((c.queue || {}).change, open, d.generated_at),
        'Opened in the last hour: ' + c.by_producers + ' by producers, ' + c.by_people + ' by people' + (c.by_unknown ? ', ' + c.by_unknown + ' not known yet' : '') + '.',
        open == null ? '' : 'Open now: ' + d.open_issues + ' issues and ' + d.open_prs + ' changes, also those on hold or blocked. In work ' + num(working) + ': ready ' + num(s.ready) + ', being worked on ' + num(s.working) + ', in checks ' + num(s.ci) + ', in review ' + num(s.review) + ', merging ' + num(s.merging) + '. Not in work: waiting for a person ' + num(s.person) + ', stuck ' + num(s.stuck) + '.',
        stuck.length ? notMovingPrefix + stuck.map(function (p) { return p.words; }).join('. ') + '.' : '',
        'Merged: ' + c.merged_recent + ' in the last ' + c.recent_minutes + ' minutes. ' + c.merged_average + ' per hour on average ' + (c.average_since ? 'since ' + when(c.average_since) : 'over 24 hours') + '.',
        budgetLine(c.forge_budget),
        advice && advice.limit ? 'What limits the flow: ' + advice.limit.line : '',
        advice ? advice.line + (advice.until ? ' Until ' + when(advice.until) + '.' : '') : '',
        changes ? 'How often they would run: ' + changes + '.' : '',
        // Auto (plan step 3): one line saying it is on, or why it is held to
        // Advise, and one naming the producers it may move.
        has && c.mode === 'auto' ? (c.auto_held || 'Auto is on: the hive applies the advice itself, one step at a time, within the bounds below.') : '',
        has && c.mode === 'auto' ? boundsView(c.auto_bounds).words : '',
        upgradeLine(upgrade, d && d.generated_at),
        (c.hours || []).length ? 'Hour by hour, newest first:' : '',
      ].concat((c.hours || []).map(function (h) { return h.line || ''; })).filter(Boolean)),
      requestUpgrade: !!(upgrade && upgrade.request),
      lines: { produced: list(flow.produced_series), working: list(flow.moving_series).concat(working == null ? [] : [working]), open: list(c.open_series).concat(open == null ? [] : [open]), merged: list(((d && d.merged) || {}).velocity_series) },
      turn: Array.isArray(c.your_turn) ? c.your_turn : null,
      targets: c.targets || {}, target: target, targetWords: range(target), enabled: has ? c.enabled !== false : true,
      // The switch (plan step 3): what the owner set, why Auto may be held
      // to Advise, and what Auto last did where the button was. The bounds
      // are the form's minutes.
      mode: has ? (c.mode || (c.enabled === false ? 'off' : 'advise')) : 'advise',
      autoHeld: has ? c.auto_held || '' : '',
      autoNote: autoNote(has ? c.mode : '', has ? (c.changes || []) : []),
      bounds: boundsView(has ? c.auto_bounds : null),
    };
  }

  // Pure: the note that stands where the advice's button was in Auto: what
  // the flow controller last changed, newest first, not one already undone.
  // Empty in Advise and Off, and while Auto has changed nothing yet.
  function autoNote(mode, entries) {
    if (mode !== 'auto') return '';
    for (var i = 0; i < (entries || []).length; i++) {
      var e = entries[i] || {};
      if (e.who === 'flow controller' && !e.undone) {
        return changeView(e).words + ' Undo it in Details.';
      }
    }
    return '';
  }

  // Pure: how many dots ride a step. One for each 5 items an hour, from 1 to
  // 8, none at 0 or when the rate is not known. A drawing size only.
  function dotsFor(rate) { return known(rate) && rate > 0 ? Math.min(8, Math.max(1, Math.ceil(rate / 5))) : 0; }

  // Pure: how long a dot takes for its way: 3 seconds for a stage of a moment,
  // 9 for one of a day. 0 when the time is not known: it stands still.
  function dotSeconds(minutes) { return known(minutes) ? Math.round(2 * Math.min(9, 3 + 2 * Math.log10(1 + minutes))) / 2 : 0; }

  // Pure: the three steps of the track, Producing to Open, Open to Working and
  // Working to Merging (#28911). `answer` is the hive's answer for the card's
  // choice, `narrowed` whether one is made: the choice's own rates drive the
  // steps then, never the whole hive's. What is not measured has no dots, or
  // dots that stand still.
  function trackSteps(d, answer, narrowed) {
    var c = !narrowed && d && d.flow && d.flow.control, a = (narrowed && answer && answer.view) || {};
    var stops = (answer && answer.stages && answer.stages.stages) || [], first = stops[0], last = stops[stops.length - 1];
    var slow = stops.reduce(function (best, s) { return s.time && (!best || s.time.minutes > best.time.minutes) ? s : best; }, null);
    var old = function (list) { return list.reduce(function (n, s) { return n + (s.old_items || 0); }, 0); };
    var step = function (rate, words, ahead, stopped) {
      var dots = dotsFor(rate), secs = dots && ahead && ahead.time ? dotSeconds(ahead.time.minutes) : 0;
      var bunch = !!(secs && ahead.in > ahead.out), says = !known(rate) ? words.replace('{n}', 'Not known how many') : words.replace('{n}', rate) + (dots ? ' One dot for each 5.' : '');
      if (secs) says += ' Slower dots, longer time: ' + ahead.label + ' takes ' + timeSource(ahead.time);
      if (bunch) says += ' They bunch because more came to ' + ahead.label + ' than left it in the last hour, ' + ahead.in + ' and ' + ahead.out + ', from the hive\u2019s flow record.';
      if (stopped) says += (stopped === 1 ? ' The stopped square is an old item. Click Working to see where.' : ' Stopped squares are old items, ' + stopped + ' now. Click Working to see where.');
      return { dots: dots, seconds: secs, bunch: bunch, stopped: Math.min(3, stopped), title: says };
    };
    return [
      step(c ? c.by_producers + c.by_people + c.by_unknown : a.produced, '{n} issues opened in the last hour.', first, 0),
      step(first ? first.out : null, first ? '{n} items left ' + first.label + ' in the last hour, from the hive\u2019s flow record.' : '{n} items went on to work in the last hour.', slow, old(stops.slice(0, -1))),
      step(c ? c.merged_hour : a.merged, '{n} changes merged in the last hour.', last, old(stops.slice(-1))),
    ];
  }

  // Pure: a figure against what is usual at this time of day. The mark and the
  // words carry it, and it has no colour: above usual is not bad by itself.
  // '' while either is not known.
  function usualWords(now, u, minutes) {
    var usual = u && u.value;
    if (!known(now) || !known(usual)) return '';
    var gap = now - usual, up = gap > 0, mark = up ? '\u25B2 ' : '\u25BC ';
    if (usual < 5) {
      var n = Math.round(Math.abs(gap));
      var unit = minutes ? (n === 1 ? ' minute' : ' minutes') : '';
      return n ? mark + n + unit + (up ? ' more' : ' fewer') + ' than usual' : '\u25AC about usual';
    }
    return Math.abs(gap) <= usual / 10 ? '\u25AC about usual' : mark + Math.round(Math.abs(gap) / usual * 100) + '% ' + (up ? 'above' : 'below') + ' usual';
  }
  function usualSource(u, now, at, minutes) {
    if (!u || !known(u.value)) return '';
    var hour = new Date(now);
    hour.setUTCMinutes(0, 0, 0);
    var value = minutes ? r1(u.value) + ' min' : r1(u.value);
    var average = minutes ? 'average of ' + u.hours + ' hourly medians' : 'the average';
    return 'Usual: ' + value + ', ' + average + ' for ' + clock(+hour - 36e5) + ' to ' + clock(+hour + 72e5) + ' over the last 30 days, ' + u.days + ' days of data, from ' + u.record + '. Worked out ' + when(at) + '.';
  }

  // Pure: what Details says about usual, one line for each figure and one for
  // those it is not known for.
  function usualLines(figures, usual, at) {
    if (!usual) return [];
    var none = [], from = '', lines = [];
    [['Producing', 'produced'], ['Open', 'open'], ['Working', 'working'], ['Merging', 'merged']].forEach(function (f) {
      var u = usual[f[1]] || {}, words = usualWords(figures[f[1]], u);
      if (words) lines.push(f[0] + ', ' + words.slice(2) + '. ' + usualSource(u, at, usual.at));
      else if (!known(u.value)) { none.push(f[0]); if (u.from && u.from > from) from = u.from; }
    });
    if (none.length) lines.push('Not enough history yet to say what is usual for ' + none.join(', ') + '.' + (from ? ' It is known from ' + when(from) + '.' : ''));
    return lines;
  }
  // Both figures use the same working items. The server gives the median
  // timestamp, so the comparison uses the board's time, never the browser's.
  function ageComparison(label, since, count, usual, at, workedOut) {
    if (!since || !count) return '';
    // The median timestamp has minute precision. Compare on that same grid.
    var minutes = Math.floor((new Date(at) - new Date(since)) / 60000);
    if (!known(minutes) || minutes < 0) return '';
    var words = usualWords(minutes, usual, true);
    var line = label + ': ' + took(minutes) + ' for ' + count + (count === 1 ? ' item' : ' items');
    if (words) return line + ', ' + words + '. ' + usualSource(usual, at, workedOut, true);
    return line + '. Not enough history yet for this median.' + (usual && usual.from ? ' It is known from ' + when(usual.from) + '.' : '');
  }
  function ageWords(stages, at, workedOut) {
    var age = stages.age;
    if (!age) return '';
    var excluded = stages.excluded;
    var scope = 'Age of the ' + age.count + ' in work' + (excluded ? ', without ' + excluded + ' outside Working' : '') + '.';
    if (excluded) scope += ' This leaves out items on hold, blocked, stuck or waiting for a person.';
    var oldest = 'The oldest, ' + age.item + ', is open ' + sinceWords(age.opened, at) + '.';
    var median = ageComparison('Median age since opening', age.half_opened, age.count, age.usual, at, workedOut);
    return sourceOf(scope + ' ' + oldest + ' From the activity monitor. ' + median, at);
  }

  // Pure: minutes in words, as the server words them in its sentence.
  function took(minutes) {
    var m = Math.round(minutes), of = function (n, unit) { return n + ' ' + unit + (n === 1 ? '' : 's'); };
    return !(m >= 1) ? 'under 1 minute' : m < 60 ? of(m, 'minute') : m < 2880 ? of(Math.round(m / 60), 'hour') : of(Math.round(m / 1440), 'day');
  }
  function sinceWords(iso, now) { return took((new Date(now) - new Date(iso)) / 60000); }
  function spanSource(h) { return !h ? '' : h > 24 && h % 24 === 0 ? ' over ' + h / 24 + ' days' : ' in the last ' + h + ' hours'; }
  // Pure: a median time, and where it is from.
  function timeSource(t) {
    if (!t) return '';
    return took(t.minutes) + ', ' + (t.samples ? 'the median of ' + t.samples + (t.samples === 1 ? ' stay' : ' stays') : 'a median')
      + spanSource(t.window_hours) + ', from ' + t.record + '.';
  }

  // Pure: the stages Working opens into (#28911), as the hive's answer has
  // them: which is slow, and what is old, are the server's to say. `a` is
  // undefined while it is being read and null when it could not be.
  function stagesView(a) {
    var s = a && a.stages, at = a && a.generated_at;
    if (!s) return { lead: a === null ? 'The stages could not be read. The next refresh tries again.' : 'Reading the stages\u2026', source: '', lines: [] };
    var lines = (s.stages || []).map(function (st) {
      var o = st.oldest, says = [], from = ['Now: ' + st.count + ', the rows the hive can move, from the activity monitor.'], many = usualWords(st.count, st.usual_count);
      if (many) from.push('That is ' + many.slice(2) + '. ' + usualSource(st.usual_count, at, a.usual && a.usual.at));
      if (known(st.in) && known(st.out)) from.push('In the last hour ' + st.in + ' came and ' + st.out + ' left.');
      if (st.time) { says.push((st.time.minutes < 0.5 ? '' : 'about ') + took(st.time.minutes) + ' each'); from.push('Time there: ' + timeSource(st.time)); }
      if (st.usual) { says.push('usual is ' + took(st.usual.minutes)); from.push('Usual: ' + timeSource(st.usual)); }
      if (o) {
        says.push('oldest ' + (o.at_least ? 'at least ' : '') + sinceWords(o.since, at));
        from.push('Oldest there: ' + o.item + (o.opened ? ', opened ' + sinceWords(o.opened, at) + ' ago' : '') + '. From the hive\u2019s flow record.');
      }
      var workedOut = a.usual && a.usual.at;
      if (st.half_since) {
        from.push(ageComparison('Median time here now', st.half_since, st.standing_count || st.count, st.usual_standing, at, workedOut));
      }
      if (st.age) {
        from.push('Oldest since opening: ' + st.age.item + ', open ' + sinceWords(st.age.opened, at) + '.');
        from.push(ageComparison('Median age since opening', st.age.half_opened, st.age.count, st.age.usual, at, workedOut));
      }
      // The split of a change's time in checks, where the measured repository
      // reports it, takes the per-job wait's place. The two parts need not sum
      // to the whole, so the source says so.
      var split = st.ci_split;
      if (split) {
        says.push(took(split.waiting_minutes) + ' waiting for a runner, ' + took(split.running_minutes) + ' running');
        from.push('In ' + split.repo + ' a change spends ' + took(split.wall_minutes) + ' in checks: ' + took(split.waiting_minutes) + ' waiting for a runner and ' + took(split.running_minutes) + ' running, the medians of ' + split.changes + (split.changes === 1 ? ' change' : ' changes') + spanSource(split.window_hours) + ', from ' + split.record + '. The two need not sum to the whole.');
      } else {
        var wait = st.runner_wait;
        if (wait) from.push('A job in ' + wait.repo + ' waits ' + took(wait.minutes) + ' for a runner, the median of ' + wait.jobs + (wait.jobs === 1 ? ' job' : ' jobs') + spanSource(wait.window_hours) + ', from ' + wait.record + '.');
      }
      if (st.count && !st.time) says.push('time not known yet');
      return { label: st.label, count: st.count, words: says.join(' \u00b7 '), mark: [st.slow ? '\u25CE slowest' : '', !st.old ? '' : st.old_items > 1 ? '\u25A0 ' + st.old_items + ' are old' : '\u25A0 one is old'].filter(Boolean).join(' \u00b7 '), slow: !!st.slow, old: !!st.old, source: sourceOf(from.join(' '), at) };
    });
    return {
      lead: s.line || 'No stage holds enough items to be called slow.', lines: lines,
      source: sourceOf((s.source ? s.source + ' ' : '') + 'Time on hold, blocked or waiting for a person does not count.' + (s.usual_from ? ' What is usual is known from ' + when(s.usual_from) + '.' : ''), at),
    };
  }

  // Pure: what the card is narrowed to, in words; '' for all of it.
  function filterWords(f) {
    return FILTERS.map(function (n) {
      var v = (f || {})[n];
      return !v ? '' : n === 'repo' ? v.split('/').pop() : FILTER_WORDS[v] || v;
    }).filter(Boolean).join(', ');
  }

  // Pure: the card's texts for a filter. What the hive does not know for it is
  // a dash and is said. The numbers without the filter never stand in: `whole`
  // gives only what no filter narrows, Your turn, the targets and the switch.
  function filtered(whole, answer, filter, failed) {
    var v = view(whole), a = (answer && answer.view) || null, words = filterWords(filter), s = (a && a.series) || {}, at = a && answer.generated_at;
    var short = a && (a.produced == null || a.merged == null || (a.queue || {}).change == null);
    var history = !a ? '' : NO_HISTORY + ' for ' + words + '. ' + (a.began ? 'The record that tells these apart began ' + when(a.began) + '.' : 'The record that tells these apart has not begun.');
    var of = ' for ' + words + ', from the hive\u2019s record of ';
    v.now = a ? { produced: a.produced, open: a.open, working: a.working, merged: a.merged } : {};
    v.produced = num(a && a.produced) + ' per hour';
    v.open = num(a && a.open) + ' items';
    v.working = num(a && a.working) + ' in work';
    v.merged = num(a && a.merged) + ' per hour';
    v.mergedOutside = false;
    v.mergedSource = !a ? '' : known(a.merged) ? sourceOf(a.merged + ' merged in the last hour' + of + 'merges.', at) : history;
    v.net = a ? netWords((a.queue || {}).change) : '';
    v.netSource = v.net ? sourceOf('Open items' + of + 'what came onto the board and left it in the last hour.', at) : '';
    v.queue = a ? a.queue : null;
    v.say = a ? a.say.line : failed ? 'The numbers for ' + words + ' could not be read. The next refresh tries again.' : 'Reading the numbers for ' + words + '…';
    v.source = a ? sourceOf(a.say.source, at) : '';
    v.notMoving = [];
    // A narrowed card says its own sentence about a stage, so the base-red
    // sentence and its button are the whole card's (#28743), and so is the
    // advice's button: the plan it would apply is the whole hive's.
    v.startFix = false;
    v.baseRed = null;
    v.apply = null;
    v.details = !a ? [] : [
      'How we know: ' + v.source,
      known(a.produced) ? 'Opened in the last hour: ' + a.produced + '.' : '',
      v.netSource ? v.netSource : '',
      v.mergedSource,
      a.untold ? a.untold + ' more opened or merged in the last hour cannot be told apart, so they are in none of these numbers.' : '',
      short ? history : '',
    ].filter(function (line, i, all) { return line && all.indexOf(line) === i; });
    v.short = !!a;
    v.lines = { produced: list(s.produced), working: list(s.working), open: list(s.open), merged: list(s.merged) };
    return v;
  }

  // Pure: the form's texts as targets, or what is wrong with them.
  function targetsOf(values) {
    var out = {};
    for (var i = 0; i < TARGETS.length; i++) {
      var raw = String(values[TARGETS[i]] || '').trim(), n = raw === '' ? 0 : Number(raw);
      if (!Number.isInteger(n) || n < 0 || n > TARGET_MAX) return { error: 'Use whole numbers from 0 to ' + TARGET_MAX + '. Empty means the default.' };
      out[TARGETS[i]] = n;
    }
    if (out.merges_per_hour_max && out.merges_per_hour_max < out.merges_per_hour_min) return { error: 'The higher number of merges per hour is below the lower one.' };
    return { targets: out };
  }

  // Pure: whether the open work grew. The mark and the words carry it, so the
  // colour in the chart is never the only sign.
  function netWords(change) {
    if (!known(change)) return '';
    return change > 0 ? '\u25B2 up ' + change + ' in the last hour' : change < 0 ? '\u25BC down ' + -change + ' in the last hour' : '\u25AC the same as an hour ago';
  }
  function netSource(change, open, at) {
    return known(change) ? sourceOf('Open items: ' + open + ' now, ' + (open - change) + ' an hour ago, from the hive\u2019s own readings of the board, one every 15 minutes.', at) : '';
  }
  function r1(v) { return Math.round(v * 10) / 10; }
  // esc is the one shared helper near the top of this closure: it escapes
  // quotes too, so every text the panel draws — the bands and the adjudicator
  // half alike — goes out through the same named entities.

  // Pure: the faint line of what is usual behind a figure's line. Only where
  // that line covers the whole day, so both stand on the same hours.
  function usualLine(name, series, narrowed, usual) {
    var out = { svg: '', key: '', max: undefined }, day = narrowed || name === 'produced' || name === 'merged' ? 24 : 90;
    if (!usual || usual.length < 2 || !usual.every(known) || series.length < day) return out;
    out.max = Math.max.apply(null, series.concat(usual, 1));
    out.svg = '<polyline class="flow-usual-line" fill="none" points="' + usual.map(function (v, i) { return r1(i * LINE_W / (usual.length - 1)) + ',' + r1(LINE_H - 1 - v / out.max * (LINE_H - 2)); }).join(' ') + '"/>';
    out.key = '|' + usual.map(r1).join();
    return out;
  }

  // Pure: the stretches of hours with a number, as [first, last]. A line never
  // crosses an hour nobody recorded.
  function runs(ok) {
    var out = [], from = -1;
    for (var i = 0; i <= ok.length; i++) {
      if (i < ok.length && ok[i]) { if (from < 0) from = i; } else if (from >= 0) { out.push([from, i - 1]); from = -1; }
    }
    return out;
  }

  // Pure: what comes in against what leaves, with the space between filled in
  // one colour where the queue grows and another where it shrinks. '' without
  // two hours in a row to draw.
  function gapSvg(queue, w, h) {
    var a = (queue && queue.arriving) || [], b = (queue && queue.leaving) || [];
    var ok = a.map(function (v, i) { return known(v) && known(b[i]); });
    var parts = runs(ok).filter(function (r) { return r[1] > r[0]; });
    if (!parts.length) return '';
    // As the lines beside it are drawn: from 0, with the same margin, and from
    // the first hour on record at the left edge to the last at the right.
    var first = parts[0][0], end = parts[parts.length - 1][1], top = Math.max.apply(null, a.concat(b).filter(known).concat(1));
    var x = function (i) { return (i - first) * w / (end - first); }, y = function (v) { return h - 1 - v / top * (h - 2); };
    var up = '', down = '', lineA = '', lineB = '';
    var shape = function (pts) { return 'M' + pts.map(function (p) { return r1(p[0]) + ' ' + r1(p[1]); }).join('L') + 'Z'; };
    parts.forEach(function (r) {
      for (var i = r[0]; i <= r[1]; i++) {
        var pen = i === r[0] ? 'M' : 'L';
        lineA += pen + r1(x(i)) + ' ' + r1(y(a[i]));
        lineB += pen + r1(x(i)) + ' ' + r1(y(b[i]));
        if (i === r[1]) break;
        var d0 = a[i] - b[i], d1 = a[i + 1] - b[i + 1], p0 = [x(i), y(a[i])], q0 = [x(i), y(b[i])], p1 = [x(i + 1), y(a[i + 1])], q1 = [x(i + 1), y(b[i + 1])];
        if (d0 * d1 < 0) {
          // The lines cross: one side of the crossing grows, the other shrinks.
          var t = d0 / (d0 - d1), c = [x(i + t), y(a[i] + (a[i + 1] - a[i]) * t)], left = shape([p0, c, q0]), right = shape([c, p1, q1]);
          if (d0 > 0) { up += left; down += right; } else { down += left; up += right; }
        } else if (d0 + d1 > 0) up += shape([p0, p1, q1, q0]);
        else if (d0 + d1 < 0) down += shape([p0, p1, q1, q0]);
      }
    });
    return '<svg class="flow-gap" viewBox="0 0 ' + w + ' ' + h + '" preserveAspectRatio="none" role="img" aria-label="Coming in and leaving per hour, last ' + (end - first + 1) + ' hours. Latest recorded hour: ' + a[end] + ' came in, ' + b[end] + ' left.">'
      + '<title>Solid line: came in. Dashed line: left. Filled between them: growing or shrinking.</title>'
      + '<path class="flow-gap-up" d="' + up + '" fill="' + GROWS + '" fill-opacity="0.45"/><path class="flow-gap-down" d="' + down + '" fill="' + SHRINKS + '" fill-opacity="0.45"/>'
      + '<path class="flow-gap-line" d="' + lineA + '"/><path class="flow-gap-line is-leaving" d="' + lineB + '"/></svg>';
  }

  // Pure: where each band is. at(i) is the x of hour i.
  function bandsOf(queue, width) {
    var hours = (queue && queue.hours) || [], names = (queue && queue.stages) || [];
    var ok = hours.map(function (hour) { return Array.isArray(hour.counts); });
    var totals = hours.map(function (hour, i) { return ok[i] ? hour.counts.reduce(function (n, v) { return n + v; }, 0) : 0; });
    var top = Math.max(1, Math.max.apply(null, totals.concat(0))), step = (width - BANDS_LEFT - BANDS_RIGHT) / Math.max(1, hours.length - 1), room = BANDS_H - BANDS_TOP - BANDS_FOOT;
    return {
      hours: hours, names: names, ok: ok, top: top, step: step, width: width, recorded: ok.filter(Boolean).length, runs: runs(ok).filter(function (r) { return r[1] > r[0]; }),
      at: function (i) { return BANDS_LEFT + i * step; },
      y: function (v) { return BANDS_TOP + room - v / top * room; },
      // The count below band n in hour i. The first stage is at the top.
      below: function (i, n) { return hours[i].counts.slice(n + 1).reduce(function (sum, v) { return sum + v; }, 0); },
    };
  }
  function clock(iso) { var at = new Date(iso); return isNaN(at) ? UNKNOWN : at.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }); }

  // Pure: the stacked bands at a width, '' without two hours in a row.
  function bandsSvg(queue, width) {
    var m = bandsOf(queue, width);
    if (!m.runs.length) return '';
    var bands = m.names.map(function (name, n) {
      var d = m.runs.map(function (r) {
        var upper = [], lower = [];
        for (var i = r[0]; i <= r[1]; i++) {
          var under = m.below(i, n);
          upper.push(r1(m.at(i)) + ' ' + r1(m.y(under + m.hours[i].counts[n])));
          lower.unshift(r1(m.at(i)) + ' ' + r1(m.y(under)));
        }
        return 'M' + upper.concat(lower).join('L') + 'Z';
      }).join('');
      return '<path class="flow-band" data-band="' + n + '" d="' + d + '" fill="' + BAND_COLORS[n % BAND_COLORS.length] + '"/>';
    }).join('');
    // The name stands in a band where the last hour leaves room for it.
    var end = m.runs[m.runs.length - 1][1], labels = m.names.map(function (name, n) {
      var under = m.below(end, n), upper = m.y(under + m.hours[end].counts[n]), lower = m.y(under);
      return lower - upper < BANDS_LABEL ? '' : '<text class="flow-band-name" x="' + r1(m.at(end) - 6) + '" y="' + r1((upper + lower) / 2 + 4) + '" text-anchor="end">' + esc(name) + ' ' + m.hours[end].counts[n] + '</text>';
    }).join('');
    var ticks = [0, Math.floor((m.hours.length - 1) / 2), m.hours.length - 1].map(function (i, k) {
      return '<text x="' + r1(m.at(i)) + '" y="' + (BANDS_H - 5) + '" text-anchor="' + ['start', 'middle', 'end'][k] + '">' + esc(clock(m.hours[i].at)) + '</text>';
    }).join('');
    var grid = [0, m.top].map(function (v) { return '<line class="flow-grid" x1="' + BANDS_LEFT + '" x2="' + (width - BANDS_RIGHT) + '" y1="' + r1(m.y(v)) + '" y2="' + r1(m.y(v)) + '"/><text x="' + (BANDS_LEFT - 6) + '" y="' + r1(m.y(v) + 4) + '" text-anchor="end">' + v + '</text>'; }).join('');
    return '<svg class="flow-bands" width="' + width + '" height="' + BANDS_H + '" viewBox="0 0 ' + width + ' ' + BANDS_H + '" role="group" tabindex="0" aria-label="Open rows at each stage, by hour. Arrow keys: left and right change the hour, up and down the stage.">' + grid + bands + labels + ticks
      + '<line class="flow-cursor" y1="' + BANDS_TOP + '" y2="' + (BANDS_H - BANDS_FOOT) + '" visibility="hidden"/></svg>';
  }

  // Pure: the hour and stage under a point of the drawing. Every point belongs
  // to the nearest hour, so there is no gap between two of them.
  function bandAt(queue, width, px, py) {
    var m = bandsOf(queue, width), i = Math.max(0, Math.min(m.hours.length - 1, Math.round((px - BANDS_LEFT) / m.step)));
    if (!m.hours.length || !m.ok[i]) return { hour: i, stage: -1 };
    for (var n = 0; n < m.names.length; n++) if (m.hours[i].counts[n] && py <= m.y(m.below(i, n))) return { hour: i, stage: n };
    return { hour: i, stage: -1 };
  }
  // Pure: what the box above the bands says.
  function bandWords(queue, spot) {
    var hour = spot && queue && (queue.hours || [])[spot.hour];
    if (!hour) return 'Point at a band to see its stage and count. A band that gets thicker is where work piles up.';
    if (!hour.counts) return clock(hour.at) + ': not recorded.';
    var total = hour.counts.reduce(function (n, v) { return n + v; }, 0);
    return clock(hour.at) + ': ' + (spot.stage < 0 ? '' : queue.stages[spot.stage] + ' ' + hour.counts[spot.stage] + ', of ') + total + ' rows.';
  }
  function legendHtml(queue) {
    return queue.stages.map(function (name, n) { return '<li><svg width="10" height="10" aria-hidden="true"><rect width="10" height="10" rx="2" fill="' + BAND_COLORS[n % BAND_COLORS.length] + '"/></svg> ' + esc(name) + '</li>'; }).join('');
  }
  // Pure: the same numbers as a table, newest hour first.
  function bandsTable(queue) {
    return '<table><thead><tr><th scope="col">Hour</th>' + queue.stages.map(function (name) { return '<th scope="col">' + esc(name) + '</th>'; }).join('') + '</tr></thead><tbody>'
      + queue.hours.slice().reverse().map(function (hour) {
        return '<tr><th scope="row">' + esc(clock(hour.at)) + '</th>' + (hour.counts ? hour.counts.map(function (v) { return '<td>' + v + '</td>'; }).join('') : '<td colspan="' + queue.stages.length + '">not recorded</td>') + '</tr>';
      }).join('') + '</tbody></table>';
  }

  // Pure: how long since, in the largest unit that fits.
  function waited(iso, now) {
    var min = Math.floor((now - new Date(iso)) / 60000);
    if (!isFinite(min) || min < 0) return '';
    return 'waiting ' + (min < 60 ? min + ' min' : min < 2880 ? Math.floor(min / 60) + ' h' : Math.floor(min / 1440) + ' days');
  }

  // Pure: the texts of one Your turn row.
  function turnView(row, now) {
    var rec = row.recommendation;
    return {
      name: row.repo + '#' + row.id, title: row.title || '',
      about: [row.author ? row.author + (row.author_trusted ? '' : ', not trusted') : '', row.since ? waited(row.since, now) : ''].filter(Boolean).join(' · '),
      flags: (row.flags || []).join(' · '), why: row.why || '',
      said: rec ? (rec.says || 'Adjudicator: ' + (RECOMMENDS[rec.recommendation] || 'needs the owner') + '.') + ' ' + (rec.reason || '') : 'Waiting for the adjudicator.',
      selectable: !!row.selectable, flagged: !!(row.flags || []).length, revision: row.revision || '',
    };
  }

  // Pure: why a tick does not hold any more, or ''. It was given for one
  // version with the flags shown then.
  function tick(v) { return { revision: v.revision, flags: v.flags }; }
  function untick(ticked, v) {
    if (ticked.revision !== v.revision) return 'Not selected any more: there are new commits.';
    if (!v.selectable) return 'Not selected any more: the recommendation changed.';
    return ticked.flags !== v.flags && v.flags ? 'Not selected any more: look at its flags again.' : '';
  }

  // Pure: whether Select all recommended ticks the row: only what the
  // adjudicator recommends and nothing flags is ticked for you.
  function selectAllTicks(v) { return v.selectable && !v.flagged; }

  // Pure: what one approval of several sends. The revision is the one shown
  // when it was ticked, and the hive refuses any other.
  function approval(row, revision, bulk) {
    var at = row.repo.indexOf('/');
    return {
      url: '/api/repos/' + encodeURIComponent(row.repo.slice(0, at)) + '/' + encodeURIComponent(row.repo.slice(at + 1)) + '/items/' + encodeURIComponent(row.id) + '/decision',
      body: { decision: 'approve', type: 'pr', comment: '', head: revision, bulk: bulk },
    };
  }

  function number(title, name, tip, open) {
    // The queue history's words stand under the Open number, whose count they
    // are about (#28908 made Working the in-work count).
    return '<div title="' + tip + '"' + (open ? ' data-flow-open="' + open + '" role="button" tabindex="0" aria-expanded="false"' : '') + '><div class="flow-name">' + title + '</div><div class="flow-big" data-flow="' + name + '"></div><div class="flow-usual" data-flow-usual="' + name + '"></div><div class="flow-net"' + (name === 'open' ? ' data-flow="net"' : '') + '></div><div class="flow-line" data-flow-line="' + name + '"></div></div>';
  }
  function choice(value, label, tip) { return '<label title="' + tip + '"><input type="radio" name="flow-mode" value="' + value + '"> ' + label + '</label>'; }
  function field(name, label) { return '<label>' + label + ' <input type="number" min="0" max="' + TARGET_MAX + '" step="1" inputmode="numeric" name="' + name + '"></label>'; }
  // Auto's bounds (plan step 3): minutes on the card, seconds in the config.
  var BOUNDS = [
    { name: 'cadence_min_s', label: 'At least every', tip: 'The least time between turns Auto leaves in place', def: 30 },
    { name: 'cadence_max_s', label: 'at most every', tip: 'The most time between turns Auto leaves in place', def: 480 },
    { name: 'wait_after_change_s', label: 'Wait after a change', tip: 'How long Auto waits after a change before another', def: 60 },
  ];
  function boundField(b) { return '<label title="' + b.tip + '">' + b.label + ' <input type="number" min="1" max="1440" step="1" inputmode="numeric" name="' + b.name + '" placeholder="' + b.def + '"> minutes</label>'; }
  // Pure: the bounds the card sends, from the form's minutes. An error words
  // itself for the note.
  function boundsOf(values) {
    var out = { producers: [] };
    for (var i = 0; i < BOUNDS.length; i++) {
      var b = BOUNDS[i], raw = values[b.name];
      if (raw === '' || raw == null) { out[b.name] = 0; continue; }
      var n = Number(raw);
      if (!isFinite(n) || n < 1 || n > 1440) return { error: b.label + ' must be a number of minutes from 1 to 1440.' };
      out[b.name] = Math.round(n) * 60;
    }
    var names = String(values.producers || '').split(',').map(function (s) { return s.trim(); }).filter(Boolean);
    out.producers = names;
    out.reviewers = !!values.reviewers;
    return { bounds: out };
  }
  // Pure: the bounds in force, as the form's minutes and the producers line.
  function boundsView(b) {
    b = b || {};
    var mins = function (s) { var n = Math.round(Number(s) / 60); return isFinite(n) && n > 0 ? n : ''; };
    return {
      producers: (b.producers || []).join(', '),
      words: ((b.producers || []).length ? 'Auto may move ' + (b.producers || []).join(', ') + '.' : 'Auto may move every producer the advice names.')
        + (b.reviewers ? ' It may also add a reviewer above the most the reviewers may run while review is the limit, and take it back when nothing waits.' : ''),
      cadence_min_s: mins(b.cadence_min_s), cadence_max_s: mins(b.cadence_max_s), wait_after_change_s: mins(b.wait_after_change_s),
      reviewers: !!b.reviewers,
    };
  }
  function filterBox(name, label, tip) { return '<label title="' + tip + '" data-flow-filter-box="' + name + '" hidden>' + label + ' <select data-flow-filter="' + name + '"></select></label>'; }
  function markup() {
    return '<div class="flow-head"><h3 class="flow-title">Flow</h3><fieldset class="flow-switch" aria-label="What the panel does">'
      + choice('off', 'Off', 'Show how things are and suggest nothing') + choice('advise', 'Advise', 'Suggest what to change. Nothing changes by itself')
      + choice('auto', 'Auto', 'The hive applies the advice itself, one step at a time, within bounds. Only at level 5 and 6')
      + '</fieldset></div><div class="flow-filters" role="group" aria-label="Show only">'
      + filterBox('repo', 'Repo', 'Also narrows the rest of Throughput') + filterBox('workflow', 'Workflow', 'The workflow the repository uses')
      + filterBox('for', 'For', 'End users: opened by a person Customers tags end-user, or a change that closes such an issue') + filterBox('author', 'Author', 'Hive: opened by the hive\u2019s own agents, also under a person\u2019s account')
      + '<div class="flow-shown"><span role="status" data-flow-showing></span> <button type="button" class="hv-btn btn-secondary btn-sm" data-flow-all hidden>Show all</button></div>'
      + '</div><div class="flow-numbers">'
      + number('Producing', 'produced', 'Issues opened in the last hour. Opens where producers work now, per repository', 'producing')
      // In the order work goes through the hive.
      + number('Open', 'open', 'Every open issue and change, also those on hold, blocked or waiting for a person')
      + number('Working', 'working', 'What the hive can move now: ready for a worker, claimed, in progress, in checks, in review or about to merge. The Throughput menu shows the same number. Opens its stages', 'working')
      + number('Merging', 'merged', 'Changes merged in the last hour')
      + '</div><div class="flow-track" data-flow-track aria-hidden="true">' + [0, 1, 2].map(function (i) { return '<span class="flow-step" data-flow-step="' + i + '"></span>'; }).join('') + '</div>'
      // The lists Working (#28911) and Producing (#28989) open: closed until
      // the figure is clicked, and one at a time.
      + '<div class="flow-repos" data-flow-stages hidden></div><div class="flow-repos" data-flow-repos hidden></div><p class="flow-say" role="status" data-flow="say"></p>'
      // The advice's one button (plan step 2): applies what the advice says
      // with one click, by the id the hive gave the plan. It shows only while
      // the advice moves producers, and only the owner's click is accepted.
      + '<button type="button" class="hv-btn btn-primary btn-sm" data-flow-apply title="Changes how often the producers run, one step, as the advice says. It is recorded and can be undone" hidden></button>'
      // An action beside the sentence (#28743), beside the upgrade button:
      // starts the fix for a red base branch while no fix is under way. It
      // never reverts or merges anything, and only the owner's click is
      // accepted.
      + '<button type="button" class="hv-btn btn-primary btn-sm" data-flow-start-fix title="Files the shared tracking issue for the failing checks and kicks the agent that fixes CI" hidden>Start a fix</button>'
      + '<span class="flow-fix-note" role="status" data-flow-fix></span>'
      // The upgrade button shares the place under the sentence (issue 28744;
      // the number is bare: the panel's theme-variable test reads any
      // hex-looking # as a color).
      + '<button type="button" class="hv-btn btn-primary btn-sm flow-upgrade" data-flow-upgrade hidden title="Ask for one upgrade of the hive itself. It restarts when the upgrade lands">Request upgrade</button>'
      + '<section class="flow-turn" aria-label="Your turn"><div class="flow-head"><h4 class="flow-title" data-turn-title>Your turn</h4><span>'
      + '<button type="button" class="hv-btn btn-secondary btn-sm" data-turn-all title="Ticks what the adjudicator recommends and nothing flags" disabled>Select all recommended</button> '
      + '<button type="button" class="hv-btn btn-primary btn-sm" data-turn-approve disabled>Approve</button></span></div>'
      + '<ul class="flow-turn-list" data-turn-list tabindex="0"></ul></section>'
      + '<details class="flow-details"><summary>Details</summary>'
      + '<div data-flow-details></div>'
      + '<h4 class="flow-title">Where the open work stands, by hour</h4><p class="flow-spot" role="status" data-flow-spot></p><div class="flow-bands-box" data-flow-bands></div>'
      + '<ul class="flow-legend" data-flow-legend></ul><details class="flow-data"><summary>Show as a table</summary><div class="flow-table" tabindex="0" data-flow-table></div></details>'
      + '<form class="flow-form" novalidate>'
      + field('merges_per_hour_min', 'Merges per hour, from') + field('merges_per_hour_max', 'to')
      + field('in_work_max', 'In work, at most') + field('waiting_for_person_max', 'Waiting for a person, at most')
      + '<button type="submit" class="hv-btn btn-primary btn-sm">Save targets</button>'
      + '<button type="button" class="hv-btn btn-secondary btn-sm" data-flow-since title="Count the average merge rate from this moment on">Start the average now</button>'
      + '</form>'
      // Auto's bounds (plan step 3): what Auto may change, in Details and
      // only while the switch is on Auto. An empty box uses the default it
      // shows; one step at a time is fixed, not a setting.
      + '<form class="flow-form flow-auto-form" novalidate hidden>'
      + '<label title="The producers Auto may move, by name. Empty is every one the advice names">Producers Auto may move <input type="text" name="producers" placeholder="all"></label>'
      + BOUNDS.map(boundField).join('')
      + '<label title="Add a reviewer above the most the reviewers may run while review is the limit, and take it back when nothing waits. Off by default"><input type="checkbox" name="reviewers"> Reviewers may change too</label>'
      + '<button type="submit" class="hv-btn btn-primary btn-sm">Save Auto\u2019s bounds</button>'
      + '</form><p class="flow-note" role="status" data-flow-note></p>'
      // The change log (plan step 2): what the panel's Apply moved, who asked
      // and why, newest first, each entry undone in one click unless somebody
      // changed a value since. Hidden while nothing was applied.
      + '<div class="flow-changes" data-flow-changes-box hidden><div class="flow-adj-title">Changes</div><ul class="flow-change-list" data-flow-changes></ul></div>'
      // The adjudicator's track record (#28825): read-only, no control in it.
      + '<div class="flow-adj"><div class="flow-adj-title">The adjudicator</div><div data-flow-adj-body></div></div></details>';
  }

  function setText(el, text) { if (el && el.textContent !== text) el.textContent = text; }

  function send(card, body, done) {
    var state = card._flow;
    if (state.busy) return;
    state.busy = true;
    state.ok = false;
    say(card, 'Saving…');
    fetch(API, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (answer) {
        if (!r.ok) throw new Error(answer.error || 'the hive answered ' + r.status);
        done(answer);
        state.ok = true;
        say(card, 'Saved. The numbers follow with the next refresh.');
      });
    }).catch(function (err) {
      say(card, 'Not saved: ' + err.message);
      // The note is in Details, and the switch is not.
      card.querySelector('details').open = true;
    }).then(function () { state.busy = false; });
  }
  function say(card, text) { card._flow.said = text; note(card); }

  // The one button: asks the hive's existing upgrade endpoint for one upgrade
  // of the hive itself. It shows only when the hive says it may (#28744).
  function requestUpgrade(card) {
    var state = card._flow;
    if (state.busy) return;
    state.busy = true;
    say(card, 'Requesting the upgrade…');
    fetch('/api/self-upgrade', { method: 'POST' }).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (answer) {
        if (!r.ok) throw new Error(answer.error || 'the hive answered ' + r.status);
        say(card, 'Requested. The hive restarts when the upgrade lands, and the numbers settle within 20 minutes.');
        state.requested = true;
      });
    }).catch(function (err) {
      say(card, 'Not requested: ' + err.message);
      card.querySelector('details').open = true;
    }).then(function () { state.busy = false; });
  }
  function note(card) {
    var st = card._flow;
    setText(card.querySelector('[data-flow-note]'), st.said || (st.owner ? 'An empty box uses the default it shows.' : 'Only the owner can change this.'));
  }

  function turnButtons(card) {
    var st = card._flow, n = st.turn.filter(function (t) { return t.box.checked && !t.box.disabled; }).length;
    var approve = card.querySelector('[data-turn-approve]'), all = card.querySelector('[data-turn-all]');
    setText(approve, n ? 'Approve ' + n : 'Approve');
    approve.disabled = !n || st.approving;
    all.disabled = st.approving || !st.turn.some(function (t) { return selectAllTicks(t.view) && !t.done; });
  }

  // One row, made once. A refresh changes its texts only.
  function turnRow(card, row) {
    var t = { key: row.key, el: document.createElement('li'), parts: {} };
    var part = function (tag, name, to) { var el = document.createElement(tag); el.className = 'flow-turn-' + name; t.parts[name] = el; to.appendChild(el); return el; };
    t.box = document.createElement('input');
    t.box.type = 'checkbox';
    t.box.addEventListener('change', function () { t.ticked = t.box.checked ? tick(t.view) : null; turnButtons(card); });
    t.el.appendChild(t.box);
    var text = document.createElement('div');
    text.className = 'flow-turn-text';
    t.el.appendChild(text);
    var link = part('a', 'link', text);
    link.target = '_blank';
    link.rel = 'noopener noreferrer';
    ['about', 'flags', 'why', 'said', 'result'].forEach(function (name) { part('div', name, text); });
    t.parts.result.setAttribute('role', 'status');
    t.decide = document.createElement('button');
    t.decide.type = 'button';
    t.decide.className = 'hv-btn btn-secondary btn-sm';
    t.decide.textContent = 'Decide';
    t.decide.title = 'Go to this row in the activity monitor, where every choice is';
    t.decide.addEventListener('click', function () {
      var monitor = document.getElementById('activity-monitor-panel');
      var found = monitor && typeof root.stageTrackerScrollToRow === 'function' && root.stageTrackerScrollToRow(monitor, t.key, t.row.under);
      if (!found && link.href) root.open(link.href, '_blank', 'noopener');
    });
    t.el.appendChild(t.decide);
    return t;
  }

  function drawTurn(card, rows) {
    var st = card._flow, now = Date.now(), list = card.querySelector('[data-turn-list]'), seen = {};
    rows.forEach(function (row) {
      seen[row.key] = true;
      var t = st.turn.find(function (x) { return x.key === row.key; });
      if (!t) {
        // At the end, so nothing above it moves.
        t = turnRow(card, row);
        st.turn.push(t);
        list.appendChild(t.el);
      }
      var v = turnView(row, now), p = t.parts;
      t.row = row;
      t.view = v;
      setText(p.link, v.name + '  ' + v.title);
      if (/^https?:\/\//.test(row.url || '')) p.link.href = row.url; else p.link.removeAttribute('href');
      ['about', 'flags', 'why', 'said'].forEach(function (name) { setText(p[name], v[name]); });
      t.box.setAttribute('aria-label', 'Approve ' + v.name);
      if (t.done && t.done.revision !== v.revision) t.done = null;
      var gone = t.ticked && untick(t.ticked, v);
      if (gone) { setText(p.result, gone); t.ticked = null; }
      t.box.checked = !!t.ticked;
      t.box.disabled = !v.selectable || !!t.done || !!st.approving;
      t.box.style.visibility = v.selectable ? '' : 'hidden';
    });
    st.turn = st.turn.filter(function (t) {
      // An approved row leaves the board at once. Its result stays a while.
      if (seen[t.key] || t.done && now - t.done.at < TURN_RESULT_MS) return true;
      if (t.el.contains(document.activeElement)) list.focus({ preventScroll: true });
      t.el.remove();
      return false;
    });
    setText(card.querySelector('[data-turn-title]'), 'Your turn (' + rows.length + ')' + (isFiltered(st.filter) ? ', all repos' : ''));
    if (!st.turnHeight) {
      // Set once, at the first answer that has rows: later ones scroll in here
      // and move nothing below.
      if (rows.length) st.turnHeight = Math.max(TURN_MIN, Math.min(list.scrollHeight, TURN_HEIGHT));
      list.style.height = (st.turnHeight || TURN_MIN) + 'px';
    }
    turnButtons(card);
  }

  // One after another, each with its own answer. One refusal stops nothing.
  function approveTicked(card) {
    var st = card._flow, bulk = 'flow-' + Date.now().toString(36);
    var todo = st.turn.filter(function (t) { return t.ticked && !t.box.disabled; });
    if (st.approving || !todo.length) return;
    st.approving = true;
    todo.forEach(function (t) { t.box.disabled = true; setText(t.parts.result, 'Waiting…'); });
    turnButtons(card);
    todo.reduce(function (before, t) {
      return before.then(function () {
        // A refresh took the tick while it waited its turn. The row says why.
        if (!t.ticked) return null;
        var revision = t.ticked.revision, req = approval(t.row, revision, bulk);
        setText(t.parts.result, 'Approving…');
        return fetch(req.url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(req.body) }).then(function (r) {
          return r.json().catch(function () { return {}; }).then(function (answer) {
            if (!r.ok) throw new Error(answer.error || 'Not approved: the hive answered ' + r.status + '.');
            t.done = { at: Date.now(), revision: revision };
            setText(t.parts.result, (answer.result && answer.result.outcome) || 'Approved.');
          });
        }).catch(function (err) { setText(t.parts.result, err.message); }).then(function () { t.ticked = null; t.box.checked = false; });
      });
    }, Promise.resolve()).then(function () {
      st.approving = false;
      st.turn.forEach(function (t) { t.box.disabled = !t.view.selectable || !!t.done; });
      turnButtons(card);
    });
  }

  // The Start a fix button (#28743): one click asks the hive to file or
  // reuse the shared tracking issue for the checks failing on the base
  // branch and kick the agent it is routed to. The answer's line stays
  // beside the button until the next refresh shows the fix under way; the
  // endpoint refuses a caller who is not the owner, and the button is
  // hidden for one anyway.
  function startFix(card) {
    var st = card._flow, btn = card.querySelector('[data-flow-start-fix]'), out = card.querySelector('[data-flow-fix]');
    if (st.fixing || !st.owner) return;
    st.fixing = true;
    btn.disabled = true;
    setText(out, 'Starting a fix…');
    root.fetch(FIX_API, { method: 'POST' }).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (answer) {
        if (!r.ok) throw new Error(answer.error || 'the hive answered ' + r.status);
        setText(out, answer.line || 'Done.');
        // The next refresh shows the fix under way and hides the button.
      });
    }).catch(function (err) {
      setText(out, err.message);
    }).then(function () {
      st.fixing = false;
      btn.disabled = false;
    });
  }

  // The advice's one button (plan step 2): one click applies the plan the
  // hive stands behind, by its id. A stale id is refused — the advice changed
  // since the answer was read — and the next refresh shows the new one. The
  // change is recorded in Details and can be undone there; the cool-down then
  // holds the advice for an hour, as it does a change made by hand.
  function applyAdvice(card) {
    var st = card._flow, btn = card.querySelector('[data-flow-apply]'), out = card.querySelector('[data-flow-fix]');
    if (st.applying || !st.owner || !st.apply) return;
    st.applying = true;
    btn.disabled = true;
    setText(out, 'Changing how often producers run…');
    root.fetch('/api/flow-balance/apply', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ id: st.apply.id }) }).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (answer) {
        if (!r.ok) throw new Error(answer.error || 'the hive answered ' + r.status);
        setText(out, 'Changed how often ' + (answer.applied || 0) + (answer.applied === 1 ? ' producer runs' : ' producers run') + '. Details says what, and it can be undone.');
      });
    }).catch(function (err) {
      setText(out, err.message);
    }).then(function () {
      st.applying = false;
      btn.disabled = false;
    });
  }

  // Puts one change of the log back. The hive refuses when somebody changed a
  // value since, and the reason it gives stays in the note until the next
  // refresh brings the log as it stands.
  function undoChange(card, id) {
    var st = card._flow;
    if (!st.owner || st.undoing) return;
    st.undoing = id;
    say(card, 'Putting back what ran before…');
    root.fetch('/api/flow-balance/undo', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ id: id }) }).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (answer) {
        if (!r.ok) throw new Error(answer.error || 'the hive answered ' + r.status);
        say(card, 'Undone. The numbers follow with the next refresh.');
      });
    }).catch(function (err) {
      say(card, 'Not undone: ' + err.message);
    }).then(function () { st.undoing = ''; });
  }

  // Draws the change log in Details. Only when the answer changed, so a
  // refresh cannot move the page, and an Undo button keeps its place while
  // the click is on its way.
  function drawChanges(card) {
    var st = card._flow, box = card.querySelector('[data-flow-changes-box]'), el = card.querySelector('[data-flow-changes]');
    if (!box || !el) return;
    var rows = st.changeList || [];
    box.hidden = !rows.length;
    var html = rows.map(function (v) {
      return '<li class="flow-change"><span class="flow-change-text">' + esc(v.words) + (v.why ? ' ' + esc(v.why) : '')
        + (v.undone ? ' Undone' + (v.undoneBy ? ' by ' + esc(v.undoneBy) : '') + '.' : '')
        + '</span>'
        + (v.undone ? '' : ' <button type="button" class="hv-btn btn-secondary btn-sm" data-flow-undo="' + esc(v.id) + '" title="Puts back what ran before. The hive refuses if somebody changed a value since"' + (st.owner && st.undoing !== v.id ? '' : ' disabled') + '>Undo</button>')
        + '</li>';
    }).join('');
    if (st.changesHtml === html) return;
    st.changesHtml = html;
    el.innerHTML = html;
  }

  // Each number of the "Not moving" line opens the activity monitor on the
  // rows behind it, the same way the health line's counts do. No button here
  // fixes anything: the hive's own paths own every reason, so the number only
  // says where to look (#28745).
  function showInMonitor(card, key) {
    var refs = ((card._flow && card._flow.notMovingRefs) || {})[key] || [];
    if (!refs.length || typeof root.ocNavigate !== 'function' || typeof root.hamFilter !== 'function') return;
    root.ocNavigate('activity-monitor-section');
    root.hamFilter('reset');
    root.hamFilter('q', refs.join(' '));
  }

  // The list Producing opens (#28989). Read-only: no switch, no box, no
  // button in it changes a weight. It is read again only while it is open,
  // riding the page's own refresh, and a refresh changes its texts only,
  // never whether it is open.
  function renderRepos(card) {
    var st = card._flow, el = card.querySelector('[data-flow-repos]'), tile = card.querySelector('[data-flow-open="producing"]');
    if (!el || !tile) return;
    var v = reposView(st.weights, st.filter.repo);
    // One repository is nothing to compare: what is open closes, and the
    // figure does not open again.
    if (st.producingOpen && st.weights && (st.weights.repos || []).length < 2) st.producingOpen = false;
    el.hidden = !st.producingOpen;
    tile.setAttribute('aria-expanded', st.producingOpen ? 'true' : 'false');
    tile.classList.toggle('flow-openable', v.canOpen);
    tile.title = v.canOpen ? 'Issues opened in the last hour. Opens where producers work now, per repository' : 'Issues opened in the last hour. One repository is nothing to compare';
    if (!st.producingOpen) { st.reposKey = ''; return; }
    var key = JSON.stringify(v) + (st.reposMore ? '+' : '-');
    if (st.reposKey === key) return;
    st.reposKey = key;
    el.textContent = '';
    var head = document.createElement('p');
    head.className = 'flow-repos-head';
    head.textContent = v.heading;
    el.appendChild(head);
    if (v.lead) {
      var lead = document.createElement('p');
      lead.className = 'flow-repos-lead';
      lead.textContent = v.lead;
      el.appendChild(lead);
    }
    var list = document.createElement('ol');
    v.lines.slice(0, st.reposMore ? v.lines.length : REPOS_SHOWN).forEach(function (line) {
      var li = document.createElement('li');
      // The source is in the hover and as text, so it is also there on a
      // phone and with a keyboard.
      li.title = line.source;
      var main = document.createElement('p');
      main.className = 'flow-repo-line';
      var repo = document.createElement('strong');
      repo.textContent = line.repo;
      main.appendChild(repo);
      main.appendChild(document.createTextNode((line.share ? ' ' + line.share : '') + (line.reason ? ' \u00b7 ' + line.reason : '')));
      // Folded: four or five figures for each repository are hard to scan.
      var source = document.createElement('details'), name = document.createElement('summary'), text = document.createElement('p');
      source.className = 'flow-repo-source';
      name.textContent = 'How we know';
      text.textContent = line.source;
      source.appendChild(name);
      source.appendChild(text);
      source.open = !!st.reposSource[line.repo];
      source.addEventListener('toggle', function () { st.reposSource[line.repo] = source.open; });
      li.appendChild(main);
      li.appendChild(source);
      list.appendChild(li);
    });
    el.appendChild(list);
    if (v.more > 0) {
      var more = document.createElement('button');
      more.type = 'button';
      more.className = 'flow-notmoving-part';
      more.setAttribute('data-flow-more', '');
      more.setAttribute('aria-expanded', st.reposMore ? 'true' : 'false');
      more.textContent = st.reposMore ? 'Show fewer' : 'and ' + v.more + ' more';
      more.addEventListener('click', function () {
        card._flow.reposMore = !card._flow.reposMore;
        renderRepos(card);
      });
      el.appendChild(more);
    }
  }

  // Reads the weights endpoint, one request at a time. The answer is kept
  // while the list is closed, so opening it again shows the last one at once.
  function fetchWeights(card) {
    var st = card._flow;
    if (st.weightsBusy || Date.now() - st.weightsAt < WEIGHTS_EVERY_MS) return;
    st.weightsBusy = true;
    st.weightsAt = Date.now();
    fetch(WEIGHTS_API).then(function (r) {
      if (!r.ok) throw new Error('the hive answered ' + r.status);
      return r.json();
    }).then(function (a) {
      if (!a || !Array.isArray(a.repos)) throw new Error('no repositories');
      st.weights = a;
    }).catch(function () {
      // The last answer stands. It says when it was worked out.
      st.weights = st.weights || null;
    }).then(function () {
      st.weightsBusy = false;
      renderRepos(card);
    });
  }

  function toggleProducing(card) {
    var st = card._flow;
    if (st.producingOpen) st.producingOpen = false;
    else {
      if (!reposView(st.weights).canOpen) return;
      st.producingOpen = true;
      st.stagesOpen = false;
      fetchWeights(card);
    }
    renderRepos(card);
    renderStages(card);
  }

  // The stages Working opens into. A refresh changes the texts only.
  function toggleStages(card) {
    var st = card._flow;
    st.stagesOpen = !st.stagesOpen;
    if (st.stagesOpen) {
      st.producingOpen = false;
      if (!st.asking && Date.now() - st.askedAt > FILTER_EVERY_MS) askFiltered(card, false);
    }
    renderRepos(card);
    renderStages(card);
  }
  function renderStages(card) {
    var st = card._flow, el = card.querySelector('[data-flow-stages]'), tile = card.querySelector('[data-flow-open="working"]');
    el.hidden = !st.stagesOpen;
    tile.setAttribute('aria-expanded', st.stagesOpen ? 'true' : 'false');
    if (!st.stagesOpen) { st.stagesKey = ''; return; }
    var v = stagesView(st.answer || (st.failed ? null : undefined)), key = JSON.stringify(v);
    if (st.stagesKey === key) return;
    st.stagesKey = key;
    var add = function (to, tag, cls, text) { var n = document.createElement(tag); if (cls) n.className = cls; n.textContent = text; to.appendChild(n); return n; };
    var had = el.querySelector('summary'), focused = had && document.activeElement === had;
    el.textContent = '';
    add(el, 'p', 'flow-repos-head', v.lead).title = v.source;
    if (!v.lines.length) return;
    var list = add(el, 'ol', '', '');
    v.lines.forEach(function (line) {
      var li = add(list, 'li', line.slow ? 'flow-stop is-slow' : 'flow-stop', ''), main = add(li, 'p', 'flow-repo-line', '');
      li.title = line.source;
      add(main, 'strong', '', line.label + ' ' + line.count);
      if (line.words) main.appendChild(document.createTextNode(' \u00b7 ' + line.words));
      if (line.mark) add(main, 'span', 'flow-stop-mark', ' ' + line.mark);
    });
    var source = add(el, 'details', 'flow-repo-source', ''), name = add(source, 'summary', '', 'How we know');
    v.lines.forEach(function (line) { add(source, 'p', '', line.label + '. ' + line.source); });
    add(source, 'p', '', v.source);
    source.open = !!st.stagesSource;
    source.addEventListener('toggle', function () { st.stagesSource = source.open; });
    if (focused) name.focus({ preventScroll: true });
  }

  // The adjudicator's half is asked for on its own, at most once a minute
  // while the card is on the page: the stage tracker's answers say nothing
  // about it. An answer the hive could not read is shown as that; a request
  // that never arrived leaves the last answer standing and tries again on the
  // next refresh.
  function adjRefresh(card) {
    var st = card._flow;
    if (!st || st.adjBusy) return Promise.resolve();
    var now = Date.now();
    if (st.adjAt && now - st.adjAt < ADJ_REFRESH_MS) return Promise.resolve();
    st.adjAt = now;
    st.adjBusy = true;
    return fetch(ADJ_API + '?days=' + ADJ_DAYS).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (a) {
        st.adj = r.ok ? a : { unreadable: true };
      });
    }).catch(function () { /* keep the last answer; the next refresh asks again */ })
      .then(function () { st.adjBusy = false; adjDraw(card); });
  }

  // Draws the adjudicator's half, and only when the answer changed, so a
  // refresh cannot move the page.
  function adjDraw(card) {
    var st = card._flow;
    if (!st) return;
    var el = card.querySelector('[data-flow-adj-body]');
    if (!el) return;
    var html = adjHtml(adjView(st.adj));
    if (st.adjHtml === html) return;
    st.adjHtml = html;
    el.innerHTML = html;
  }

  // Marks one stage in one hour and says it. The box has a fixed height, so
  // nothing moves.
  function showSpot(card, spot) {
    var st = card._flow, svg = card.querySelector('.flow-bands');
    st.spot = spot;
    setText(card.querySelector('[data-flow-spot]'), bandWords(st.queue, spot));
    if (!svg) return;
    svg.querySelectorAll('.flow-band').forEach(function (p) { p.classList.toggle('is-on', !!spot && Number(p.dataset.band) === spot.stage); });
    var line = svg.querySelector('.flow-cursor'), m = spot && bandsOf(st.queue, st.bandsWidth);
    line.setAttribute('visibility', spot ? 'visible' : 'hidden');
    if (spot) { line.setAttribute('x1', r1(m.at(spot.hour))); line.setAttribute('x2', r1(m.at(spot.hour))); }
  }

  // Only drawn while Details is open: a closed one has no width.
  function drawBands(card) {
    var st = card._flow, box = card.querySelector('[data-flow-bands]'), q = st.queue;
    if (!q && st.bandsKey) {
      // Another filter was chosen and its numbers are not here yet.
      st.bandsKey = '';
      box.textContent = '';
      card.querySelector('[data-flow-table]').textContent = '';
    }
    if (!q || !card.querySelector('.flow-details').open) return;
    var width = Math.max(BANDS_MIN_W, Math.floor(box.clientWidth)), key = width + JSON.stringify([q.hours, q.stages]);
    if (st.bandsKey === key) return;
    st.bandsKey = key;
    st.bandsWidth = width;
    var focused = box.contains(document.activeElement), svg = bandsSvg(q, width);
    if (svg) box.innerHTML = svg; else box.textContent = NO_HISTORY + '. The hive records it from now on, every 15 minutes.';
    card.querySelector('[data-flow-legend]').innerHTML = legendHtml(q);
    var table = card.querySelector('[data-flow-table]'), top = table.scrollTop;
    table.innerHTML = bandsTable(q);
    table.scrollTop = top;
    showSpot(card, st.spot);
    if (focused && svg) box.firstChild.focus({ preventScroll: true });
  }

  function listenBands(card) {
    var box = card.querySelector('[data-flow-bands]'), st = card._flow;
    box.addEventListener('pointermove', function (e) {
      var svg = box.querySelector('svg');
      if (!svg) return;
      var at = svg.getBoundingClientRect();
      showSpot(card, bandAt(st.queue, st.bandsWidth, (e.clientX - at.left) * st.bandsWidth / at.width, (e.clientY - at.top) * BANDS_H / at.height));
    });
    box.addEventListener('pointerleave', function () { showSpot(card, null); });
    box.addEventListener('focusin', function () { if (!st.spot && st.queue) showSpot(card, { hour: st.queue.hours.length - 1, stage: 0 }); });
    box.addEventListener('focusout', function () { showSpot(card, null); });
    box.addEventListener('keydown', function (e) {
      var move = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }[e.key];
      if (!move || !st.queue || !box.querySelector('svg')) return;
      e.preventDefault();
      var spot = st.spot || { hour: st.queue.hours.length - 1, stage: 0 }, clamp = function (v, n) { return Math.max(0, Math.min(n - 1, v)); };
      showSpot(card, { hour: clamp(spot.hour + move[0], st.queue.hours.length), stage: clamp(spot.stage + move[1], st.queue.stages.length) });
    });
    card.querySelector('.flow-details').addEventListener('toggle', function () { drawBands(card); });
    root.addEventListener('resize', function () { drawBands(card); });
  }

  function build(card) {
    card.innerHTML = markup();
    card._flow = { section: { repo: '', repos: [] }, filter: {}, drawn: {}, asks: 0, askedAt: 0, turn: [], lines: {}, dirty: false, busy: false, fixing: false, said: '', owner: false, saved: null, weights: undefined, weightsBusy: false, weightsAt: 0, reposSource: {}, producingOpen: false, stagesOpen: false, reposMore: false, requested: false, reposKey: '', apply: null, applying: false, undoing: '', changeList: [], changesHtml: '' };
    card.querySelector('[data-flow-details]').addEventListener('click', function (e) {
      var b = e.target.closest ? e.target.closest('[data-flow-notmoving]') : null;
      if (b) showInMonitor(card, b.getAttribute('data-flow-notmoving'));
    });
    card.querySelectorAll('[data-flow-open]').forEach(function (tile) {
      var toggle = tile.getAttribute('data-flow-open') === 'working' ? toggleStages : toggleProducing;
      tile.addEventListener('click', function () { toggle(card); });
      tile.addEventListener('keydown', function (e) {
        if (e.key !== 'Enter' && e.key !== ' ') return;
        e.preventDefault();
        toggle(card);
      });
    });
    card.querySelector('[data-flow-open="working"]').classList.add('flow-openable');
    listenBands(card);
    card.querySelectorAll('[data-flow-filter]').forEach(function (el) {
      el.addEventListener('change', function () {
        var next = Object.assign({}, card._flow.filter);
        next[el.getAttribute('data-flow-filter')] = el.value;
        choose(card, next);
      });
    });
    card.querySelector('[data-flow-all]').addEventListener('click', function () {
      choose(card, {});
      card.querySelector('[data-flow-filter="repo"]').focus({ preventScroll: true });
    });
    var form = card.querySelector('form');
    form.addEventListener('input', function () { card._flow.dirty = true; });
    form.addEventListener('submit', function (e) {
      e.preventDefault();
      var values = {};
      TARGETS.forEach(function (n) { values[n] = form.elements[n].validity && form.elements[n].validity.badInput ? 'x' : form.elements[n].value; });
      var got = targetsOf(values);
      if (got.error) { say(card, got.error); return; }
      send(card, { targets: got.targets }, function (answer) { card._flow.dirty = false; card._flow.saved = { targets: answer.targets || got.targets }; });
    });
    // Auto's bounds (plan step 3): a form of its own, so the targets' dirty
    // tracking and saved state stay theirs.
    var autoForm = card.querySelector('form.flow-auto-form');
    autoForm.addEventListener('input', function () { card._flow.autoDirty = true; });
    autoForm.addEventListener('submit', function (e) {
      e.preventDefault();
      var values = { producers: autoForm.elements.producers.value, reviewers: autoForm.elements.reviewers.checked };
      BOUNDS.forEach(function (b) { values[b.name] = autoForm.elements[b.name].validity && autoForm.elements[b.name].validity.badInput ? 'x' : autoForm.elements[b.name].value; });
      var got = boundsOf(values);
      if (got.error) { say(card, got.error); return; }
      send(card, { bounds: got.bounds }, function (answer) { card._flow.autoDirty = false; card._flow.autoSaved = boundsView(answer.bounds || got.bounds); });
    });
    card.querySelectorAll('[name="flow-mode"]').forEach(function (el) {
      el.addEventListener('change', function () {
        // The switch's three positions (plan step 3): off, advise and auto.
        send(card, { mode: el.value }, function () { card._flow.mode = el.value; });
      });
    });
    card.querySelector('[data-turn-approve]').addEventListener('click', function () { approveTicked(card); });
    card.querySelector('[data-turn-all]').addEventListener('click', function () {
      card._flow.turn.forEach(function (t) {
        if (!selectAllTicks(t.view) || t.box.disabled) return;
        t.box.checked = true;
        t.ticked = tick(t.view);
      });
      turnButtons(card);
    });
    card.querySelector('[data-flow-since]').addEventListener('click', function () {
      // The hive refuses a start in its own future, and the clocks may differ.
      send(card, { average_since: new Date(Date.now() - 60000).toISOString().replace(/\.\d+Z$/, 'Z') }, function () {});
    });
    card.querySelector('[data-flow-start-fix]').addEventListener('click', function () { startFix(card); });
    card.querySelector('[data-flow-apply]').addEventListener('click', function () { applyAdvice(card); });
    card.querySelector('[data-flow-changes]').addEventListener('click', function (e) {
      var b = e.target.closest ? e.target.closest('[data-flow-undo]') : null;
      if (b) undoChange(card, b.getAttribute('data-flow-undo'));
    });
    card.querySelector('[data-flow-upgrade]').addEventListener('click', function () {
      requestUpgrade(card);
    });
  }

  function isFiltered(f) { return FILTERS.some(function (n) { return !!f[n]; }); }

  // The four choices. One that could choose nothing is not shown.
  function drawFilters(card) {
    var st = card._flow, f = st.filter, have = st.options || {}, words = filterWords(f), gone = (st.gone || []).map(function (g) { return g.split('/').pop(); }).join(', ');
    var choices = {
      repo: [['', 'All repos']].concat(st.section.repos.map(function (r) { return [r, r]; })),
      workflow: [['', 'All workflows']].concat((have.workflows || []).map(function (w) { return [w, w]; })),
      'for': [['', 'Everyone'], ['end-user', 'End users'], ['internal', 'Internal']],
      author: [['', 'Everyone'], ['hive', 'Hive'], ['contributor', 'Contributors']],
    };
    var show = { repo: st.section.repos.length > 1, workflow: (have.workflows || []).length > 1, 'for': !!have.end_users, author: !!st.options };
    FILTERS.forEach(function (n) {
      var box = card.querySelector('[data-flow-filter-box="' + n + '"]'), el = box.querySelector('select'), key = JSON.stringify(choices[n]);
      box.hidden = !show[n] && !f[n];
      if (st.drawn[n] !== key && document.activeElement !== el) {
        st.drawn[n] = key;
        el.textContent = '';
        choices[n].forEach(function (c) { var o = document.createElement('option'); o.value = c[0]; o.textContent = c[1]; el.appendChild(o); });
      }
      if (document.activeElement !== el || !st.asking) el.value = f[n] || '';
    });
    setText(card.querySelector('[data-flow-showing]'), (words ? 'Showing: ' + words : '') + (gone ? (words ? '. ' : '') + 'Not here any more: ' + gone : '') + (st.unsaved ? '. Not kept: ' + st.unsaved : ''));
    card.querySelector('[data-flow-all]').hidden = !words;
  }

  // Asks the hive for the filter's numbers. An answer to an older choice is
  // dropped. Somebody who may not save still sees what they chose.
  function askFiltered(card, save) {
    var st = card._flow, ask = ++st.asks, body = {}, query = '';
    FILTERS.forEach(function (n) { body[n] = st.filter[n] || ''; query += (query ? '&' : '?') + n + '=' + encodeURIComponent(body[n]); });
    st.asking = true;
    st.askedAt = Date.now();
    var get = function (why) { st.unsaved = why; return root.fetch(FILTER_API + query, { cache: 'no-store' }); };
    // What somebody chose before the saved choice was read wins.
    var first = !st.started && !save;
    if (save) st.started = true;
    (first ? root.fetch(FILTER_API, { cache: 'no-store' }) : !save ? get(st.unsaved) : root.fetch(FILTER_API, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }).then(function (r) {
      if (r.ok || r.status === 404 || r.status === 400) { st.unsaved = ''; return r; }
      return get('the hive answered ' + r.status);
    })).then(function (r) {
      if (!r.ok) throw new Error('' + r.status);
      return r.json();
    }).then(function (answer) {
      if (ask !== st.asks) return;
      st.asking = false;
      st.failed = false;
      st.options = answer.options;
      if (first) {
        st.started = true;
        st.gone = answer.gone;
        if (answer.saved || !st.section.repo) {
          st.filter = answer.filter || {};
          st.answer = answer;
          pickRepo(card);
        } else {
          // Chosen in this browser before the hive kept it.
          st.filter = { repo: st.section.repo };
          askFiltered(card, true);
          return;
        }
      } else {
        st.filter = answer.filter || {};
        st.answer = answer;
      }
      redraw(card);
    }).catch(function () {
      if (ask !== st.asks) return;
      st.asking = false;
      st.failed = true;
      // Without a filter the last stages stand, with the time they were read.
      if (isFiltered(st.filter)) st.answer = null;
      redraw(card);
    });
  }

  // The section's Repo choice and the card's are one.
  function pickRepo(card) {
    var st = card._flow, repo = st.filter.repo || '';
    if (repo.toLowerCase() === (st.section.repo || '').toLowerCase()) return;
    st.section.repo = repo;
    if (st.section.pick) st.section.pick(repo);
  }

  function choose(card, filter) {
    var st = card._flow;
    st.filter = filter;
    st.answer = null;
    st.gone = null;
    askFiltered(card, true);
    pickRepo(card);
    redraw(card);
  }

  function redraw(card) { update(card, card._flow.whole, null); }

  // Draws one answer; null draws dashes. Called on every refresh, with the
  // section's Repo choice: { repo, repos, pick }.
  function update(card, d, section) {
    if (!card._flow) build(card);
    var st = card._flow, form = card.querySelector('form'), refreshed = d && d !== st.whole;
    if (d) st.whole = d; else d = st.whole;
    if (section) {
      var was = st.section.repo;
      st.section = { repo: section.repo || '', repos: section.repos || [], pick: section.pick };
      // Chosen in the section, not here.
      if (st.started && was !== st.section.repo && st.section.repo.toLowerCase() !== (st.filter.repo || '').toLowerCase()) {
        choose(card, Object.assign({}, st.filter, { repo: st.section.repo }));
        return;
      }
    }
    if (d && !st.started && !st.asking && Date.now() - st.askedAt > FILTER_EVERY_MS) askFiltered(card, false);
    else if (refreshed && st.started && !st.asking && Date.now() - st.askedAt > (isFiltered(st.filter) ? FILTER_EVERY_MS : STAGES_EVERY_MS)) askFiltered(card, false);
    drawFilters(card);
    var v = isFiltered(st.filter) ? filtered(d, st.answer, st.filter, st.failed) : view(d);
    ['produced', 'working', 'open', 'net', 'merged', 'say'].forEach(function (n) { setText(card.querySelector('[data-flow="' + n + '"]'), v[n]); });
    var merged = card.querySelector('[data-flow="merged"]');
    merged.classList.toggle('is-outside', v.mergedOutside);
    merged.title = v.mergedSource;
    card.querySelector('[data-flow="say"]').title = v.source;
    card.querySelector('[data-flow="net"]').title = v.netSource;
    var usual = (st.answer && st.answer.usual) || {}, stages = (st.answer && st.answer.stages) || {}, at = st.answer && st.answer.generated_at;
    ['produced', 'open', 'working', 'merged'].forEach(function (n) {
      var el = card.querySelector('[data-flow-usual="' + n + '"]');
      setText(el, usualWords(v.now[n], usual[n]));
      el.title = el.textContent ? usualSource(usual[n], at, usual.at) : '';
    });
    var age = ageWords(stages, at, usual.at);
    card.querySelector('[data-flow="open"]').title = age;
    card.querySelector('[data-flow="working"]').title = age;
    if (v.details.length && st.answer) {
      v.details = v.details.concat(usualLines(v.now, st.answer.usual, at));
      if (age) v.details.push(age);
    }
    var gap = gapSvg(v.queue, LINE_W, LINE_H);
    Object.keys(v.lines).forEach(function (n) {
      var series = v.lines[n], short = v.short && series.length < 2, often = usualLine(n, series, v.short, (usual[n] || {}).series), key = short ? NO_HISTORY : series.join() + often.key;
      // The queue chart takes Open's line once two hours in a row are on
      // record. Until then it is the open count.
      if (n === 'open' && gap) {
        if (st.lines[n] !== gap) card.querySelector('[data-flow-line="open"]').innerHTML = gap;
        st.lines[n] = gap;
        return;
      }
      if (st.lines[n] === key) return;
      st.lines[n] = key;
      card.querySelector('[data-flow-line="' + n + '"]').innerHTML = short ? NO_HISTORY : series.length > 1 && root.renderSparkline
        ? root.renderSparkline(null, series, { width: LINE_W, height: LINE_H, min: 0, max: often.max, before: often.svg, color: 'var(--text-muted)', dot: false, id: 'flow-panel:' + n, label: n + ', last 24 hours' }) : '';
    });
    trackSteps(d, st.answer, isFiltered(st.filter)).forEach(function (t, i) {
      var step = card.querySelector('[data-flow-step="' + i + '"]'), drawn = t.dots + '+' + t.stopped;
      step.title = t.title;
      step.classList.toggle('is-moving', t.seconds > 0);
      step.classList.toggle('is-bunched', t.bunch);
      var fresh = step.getAttribute('data-dots') !== drawn;
      if (fresh) {
        step.setAttribute('data-dots', drawn);
        step.innerHTML = new Array(t.dots + 1).join('<i></i>') + (t.stopped ? '<span class="flow-stopped">' + new Array(t.stopped + 1).join('<b></b>') + '</span>' : '');
      }
      // The same dots go on where they are.
      if (!fresh && step.getAttribute('data-seconds') === String(t.seconds)) return;
      step.setAttribute('data-seconds', String(t.seconds));
      step.querySelectorAll('i').forEach(function (dot, k) {
        dot.style.animationDuration = t.seconds + 's';
        dot.style.animationDelay = -k * t.seconds / t.dots + 's';
      });
    });
    if (v.queue || isFiltered(st.filter)) st.queue = v.queue;
    drawBands(card);
    var details = card.querySelector('[data-flow-details]'), text = v.details.join('\n');
    if (st.details !== text) {
      st.details = text;
      details.textContent = '';
      v.details.forEach(function (line) {
        var p = document.createElement('p');
        if (line.indexOf(notMovingPrefix) === 0) {
          p.className = 'flow-notmoving';
          p.appendChild(document.createTextNode(notMovingPrefix));
          v.notMoving.forEach(function (part, i) {
            if (i) p.appendChild(document.createTextNode('. '));
            var b = document.createElement('button');
            b.type = 'button';
            b.className = 'flow-notmoving-part';
            b.setAttribute('data-flow-notmoving', part.key);
            b.textContent = part.words;
            p.appendChild(b);
          });
          p.appendChild(document.createTextNode('.'));
        } else {
          p.textContent = line;
        }
        details.appendChild(p);
      });
    }
    var upgradeBtn = card.querySelector('[data-flow-upgrade]');
    if (upgradeBtn) upgradeBtn.hidden = !v.requestUpgrade || !!st.requested;
    var nm = (d && d.flow && d.flow.control && d.flow.control.not_moving) || {};
    st.notMovingRefs = v.notMoving.length ? nm.refs || {} : {};
    st.owner = root._hiveRole === 'owner';
    // The Start a fix button shows only while the sentence is about the base
    // branch and no fix is under way (#28743), and only for the owner: the
    // endpoint is the owner's, so nothing offers a click it would refuse.
    var fixBtn = card.querySelector('[data-flow-start-fix]');
    fixBtn.hidden = !v.startFix || !st.owner;
    fixBtn.disabled = !!st.fixing;
    // The advice's button (plan step 2) shows while the advice moves
    // producers. It never shows beside Start a fix: that sentence is about
    // the base branch, and this one about the work in progress. In Auto it
    // never shows at all: the hive applies the advice itself, and the note
    // of what it did stands here instead (plan step 3).
    st.apply = v.apply;
    var applyBtn = card.querySelector('[data-flow-apply]');
    applyBtn.hidden = !v.apply || !st.owner || v.mode === 'auto';
    applyBtn.disabled = !!st.applying;
    if (v.apply) setText(applyBtn, v.apply.words);
    // The change log follows the same answer, newest first.
    st.changeList = v.changes;
    drawChanges(card);
    if (v.baseRed && v.baseRed.fix) setText(card.querySelector('[data-flow-fix]'), '');
    // Who may approve is the decision endpoint's to say, not only the owner.
    card.querySelectorAll('.flow-switch input, .flow-form input, .flow-form button').forEach(function (el) { el.disabled = !st.owner; });
    // The Request upgrade button is the panel's own ask: only the owner may press it.
    if (upgradeBtn) upgradeBtn.disabled = !st.owner;
    if (v.turn) drawTurn(card, v.turn);
    // The boxes follow the hive until somebody types in them. An answer built
    // before a save still has the old targets, so the saved ones stand until
    // an answer agrees.
    var active = document.activeElement, same = function (a, b) { return TARGETS.every(function (n) { return (a[n] || 0) === (b[n] || 0); }); };
    var sameBounds = function (a, b) { return BOUNDS.every(function (x) { return (a[x.name] || 0) === (b[x.name] || 0); }) && (a.producers || '') === (b.producers || '') && !!a.reviewers === !!b.reviewers; };
    if (st.saved && same(st.saved.targets, v.targets)) st.saved = null;
    if (st.mode === v.mode) st.mode = undefined;
    if (d && st.ok && !st.saved && !st.autoSaved && st.mode === undefined) { st.ok = false; st.said = ''; }
    if (d && !st.dirty && !form.contains(active)) {
      var shown = st.saved ? st.saved.targets : v.targets;
      TARGETS.forEach(function (n) {
        var el = form.elements[n], text = shown[n] ? String(shown[n]) : '', hint = v.target[n] ? String(v.target[n]) : '';
        if (el.value !== text) el.value = text;
        if (el.placeholder !== hint) el.placeholder = hint;
      });
    }
    if (d && !st.busy) {
      var mode = st.mode === undefined ? v.mode : st.mode;
      card.querySelectorAll('[name="flow-mode"]').forEach(function (el) { if (el.checked !== (el.value === mode)) el.checked = el.value === mode; });
    }
    // Auto's bounds (plan step 3): the form shows only while the switch is on
    // Auto, and its boxes follow the hive like the targets' do.
    var autoForm = card.querySelector('form.flow-auto-form');
    autoForm.hidden = v.mode !== 'auto';
    if (v.mode === 'auto' && d && !st.autoDirty && !autoForm.contains(active)) {
      var shownBounds = st.autoSaved || v.bounds;
      BOUNDS.forEach(function (b) {
        var el = autoForm.elements[b.name], text = shownBounds[b.name] ? String(shownBounds[b.name]) : '', hint = v.bounds[b.name] ? String(v.bounds[b.name]) : '';
        if (el.value !== text) el.value = text;
        if (el.placeholder !== hint) el.placeholder = hint;
      });
      var p = autoForm.elements.producers, words = shownBounds.producers || '';
      if (p.value !== words) p.value = words;
      var rv = autoForm.elements.reviewers;
      if (rv.checked !== !!shownBounds.reviewers) rv.checked = !!shownBounds.reviewers;
    }
    if (st.autoSaved && sameBounds(st.autoSaved, v.bounds)) st.autoSaved = null;
    // In Auto the button becomes a note of what was done, with Undo in
    // Details (plan step 3): nothing offers a click that would double the
    // hive's own. Leaving Auto clears its note; in Advise the place keeps
    // what the owner's own click said.
    if (v.mode === 'auto') {
      setText(card.querySelector('[data-flow-fix]'), v.autoNote || '');
      st.autoNoted = true;
    } else if (st.autoNoted) {
      setText(card.querySelector('[data-flow-fix]'), '');
      st.autoNoted = false;
    }
    // The list under Producing follows the same answers. While it is open it
    // is read again; closed, nothing about it moves.
    if (st.producingOpen) fetchWeights(card);
    renderRepos(card);
    renderStages(card);
    adjRefresh(card);
    adjDraw(card);
    note(card);
  }

  var api = { filterWords: filterWords, filtered: filtered, netWords: netWords, gapSvg: gapSvg, bandsSvg: bandsSvg, bandAt: bandAt, bandWords: bandWords, bandsTable: bandsTable, turnView: turnView, untick: untick, selectAllTicks: selectAllTicks, approval: approval, view: view, trackSteps: trackSteps, dotSeconds: dotSeconds, usualWords: usualWords, usualLines: usualLines, usualLine: usualLine, ageWords: ageWords, stagesView: stagesView, dotsFor: dotsFor, notMoving: notMoving, startFixShows: startFixShows, baseRedDetails: baseRedDetails, applyView: applyView, changeView: changeView, targetsOf: targetsOf, boundsOf: boundsOf, boundsView: boundsView, reposView: reposView, figureWords: figureWords, update: update, markup: markup, adjView: adjView, adjHtml: adjHtml, adjRefresh: adjRefresh, adjDraw: adjDraw };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.HiveFlowPanel = api;
})(typeof window !== 'undefined' ? window : this);
