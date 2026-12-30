    /* ---- "Report this row" in the row menu (hivecommons/hive#28749) -----
       When a row in the activity monitor says the wrong thing or lacks the
       button it should have, judging that stays with a person; writing down
       the facts does not have to. The entry opens the dashboard's Report an
       Issue form (feedback.js) with the row's facts filled in — item, stage,
       the sentence shown, the state and reason behind it, the actions the
       menu offered, the head and the running build. The person adds what
       they expected and can remove anything before sending; closing the
       form sends nothing. A private repository's own words stay out unless
       the person puts them in: its title and sentence, its reason token,
       its failing check names and its CI caption (the payload's per-item
       `private` flag, stamped server-side from the same public set the hub
       activity digest trusts — on a nested sub-row too, whose linked entry
       carries the same flag). */
    // Pure: the menu entry, however the menu's list was made — the server's
    // short list (simple.surface.menu) names decisions only, and a report is
    // not one, so it is appended after that list the way Copy link is
    // prepended before it.
    function stageTrackerReportMenuItem() {
      return { id: 'report', label: 'Report this row\u2026', enabled: true, why: '' };
    }
    // Pure: one item's menu with Report this row last. An item the board
    // only links to (a closed issue) is not a row of the board: it has no
    // facts to report, so its menu keeps Copy link alone.
    function stageTrackerMenuReportLast(item, actions) {
      if (!item || item.link_only) return actions;
      const out = (Array.isArray(actions) ? actions : []).filter(a => a && a.id !== 'report');
      out.push(stageTrackerReportMenuItem());
      return out;
    }
    // Pure: the running build's words — the CI activity on the head, as the
    // row reads it: state, the counted checks, the failing names, the
    // caption and the link. '' when the row carries none. A private
    // repository keeps its failing names and caption out: both quote the
    // repository's own check names (the caption embeds them server-side),
    // so only the state, the counts and the link stay.
    function stageTrackerRowReportBuild(ci, priv) {
      if (!ci) return '';
      return [
        String(ci.state || ''),
        Number(ci.checks_total) > 0 ? (Number(ci.checks_passed) || 0) + '/' + ci.checks_total + ' checks' : '',
        !priv && Array.isArray(ci.checks_failing) && ci.checks_failing.length ? 'failing: ' + ci.checks_failing.join(', ') : '',
        !priv && ci.caption ? '\u201c' + ci.caption + '\u201d' : '',
        String(ci.url || ''),
      ].filter(Boolean).join(' \u00b7 ');
    }
    // Pure: the row's facts as the report form shows them, one line each.
    // Every fact the issue names is always a line, so a reader can see the
    // row had none to give ('none') rather than wonder whether the form
    // dropped it. A private repository's own words are left out (the person
    // can put them in): the title and sentence, and the reason token, the
    // failing check names and the CI caption too, which embed that
    // repository's check names rather than the hive's vocabulary. The ref,
    // stage, state, offered actions, head and the running build's state and
    // counts stay, so the report still names what the row does.
    function stageTrackerRowReportFacts(item, actions) {
      const it = item || {};
      const priv = !!it.private;
      const ref = typeof stageTrackerRefOf === 'function' ? stageTrackerRefOf(it) : String(it.repo || '') + '#' + (Number(it.number) || 0);
      const kind = it.kind === 'pr' ? 'pull request' : 'issue';
      const simple = it.simple || {};
      const stage = [String(simple.stage || ''), String(it.stage_label || '')].filter(Boolean).join(' \u00b7 ');
      const state = [
        simple.fact ? 'fact \u201c' + simple.fact + '\u201d' : '',
        !priv && it.reason ? 'reason \u201c' + it.reason + '\u201d' : '',
        it.actor ? 'next: ' + it.actor : '',
      ].filter(Boolean).join(' \u00b7 ');
      const offered = (Array.isArray(actions) ? actions : [])
        .filter(a => a && a.id !== 'report')
        .map(a => String(a.label || a.id || '') + (a.enabled === false && a.why ? ' (not available: ' + a.why + ')' : ''))
        .filter(Boolean).join(' \u00b7 ');
      const title = priv ? '' : String(it.title || '').trim();
      const lines = [
        'Item: ' + ref + ' (' + kind + ')' + (title ? ' \u2014 ' + title : priv ? ' \u2014 title left out (private repository)' : '') + (it.url ? ' \u00b7 ' + it.url : ''),
        'Stage: ' + (stage || 'none'),
        'Sentence shown: ' + (priv ? 'left out (private repository)' : (it.caption ? '\u201c' + it.caption + '\u201d' : 'none')),
        'State and reason: ' + (state || 'none'),
        'Actions offered: ' + (offered || 'none'),
        'Head: ' + (String(it.head || '') || 'none'),
        'Running build: ' + (stageTrackerRowReportBuild(it.ci_activity, priv) || 'none'),
      ];
      const description = 'A row in the Activity monitor, reported with its facts as the dashboard shows them. Remove anything you would rather not send.\n\n'
        + lines.join('\n')
        + '\n\nWhat did you expect the row to say, or offer?';
      return { title: 'Activity monitor row ' + ref, description };
    }
    // Opens the Report an Issue form with the row's facts filled in. Nothing
    // is sent here: the person edits the form and submits it there.
    function stageTrackerOpenRowReport(item) {
      if (!item || typeof openFeedbackModal !== 'function') return;
      const ctx = typeof stageTrackerActionCtx === 'function' ? stageTrackerActionCtx(item.repo) : {};
      // Which actions the row's ⋯ menu offered, as that menu builds them:
      // the row's own list, the phone sheet's extras folded in on the phone
      // tier, Copy link first — exactly the list the entry was picked from.
      const build = typeof stageTrackerRowMenu === 'function' ? stageTrackerRowMenu : (typeof stageTrackerRowActions === 'function' ? stageTrackerRowActions : null);
      let actions = build ? build(item, ctx) : [];
      if (typeof stageTrackerPhoneMenuExtras === 'function' && typeof stageTrackerPhoneLayout === 'function' && stageTrackerPhoneLayout()) {
        actions = stageTrackerPhoneMenuExtras(item, ctx, actions);
      }
      if (typeof stageTrackerMenuCopyFirst === 'function') actions = stageTrackerMenuCopyFirst(item, actions);
      if (typeof stageTrackerMenuReportLast === 'function') actions = stageTrackerMenuReportLast(item, actions);
      const facts = stageTrackerRowReportFacts(item, actions);
      openFeedbackModal('submit', facts);
    }
