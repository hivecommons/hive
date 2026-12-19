    /* ---- actor card: ONE hover for every face in the dashboard -------------
       Every avatar the dashboard draws opens the same card, so the answer to
       "who is this and what have they done?" does not depend on which surface
       the face happens to be on (operator, 2026-12).

       Content, by actor kind:
         human   @login · c-<hex> | human contributor · tier | N working · M completed
         clanker @login · c-<hex> | clanker · role · admitted · relay c-<hex> | stats
         hive    agent@hive · role | hive agent · model backend | N tasks (when known)
         bot     login | bot account / app account (no stats: the hive keeps none)

       Two rules are load-bearing:
       - NEVER invent a value. A fact the payload does not carry is omitted, and
         a value of zero is only shown when a source actually reported zero.
       - The STABLE ID of the identity being shown always leads the second
         position, because that is what ties a face to a relay.
       The card is a string only; attaching it to markup is actorCardAttach, so
       an image face and an SVG glyph get it the one correct way each. */

    // Kinds the card knows how to describe; anything else is treated as a
    // plain identity (login only), never guessed.
    const ACTOR_CARD_KIND_HUMAN = 'human';
    const ACTOR_CARD_KIND_CLANKER = 'clanker';
    const ACTOR_CARD_KIND_HIVE = 'hive';
    const ACTOR_CARD_KIND_BOT = 'bot';
    // GitHub Apps log in with this suffix; it is a factual marker of an App
    // account, not an inference about the person behind it.
    const ACTOR_CARD_APP_SUFFIX = '[bot]';

    function actorCardLogin(s) {
      return String(s || '').trim().replace(/^@/, '');
    }

    // The card's actor kind: an explicit kind wins, else the person block's
    // clanker flag, else the GitHub App suffix, else human.
    function actorCardKind(a) {
      const explicit = String((a && a.kind) || '').toLowerCase();
      if (explicit === ACTOR_CARD_KIND_CLANKER) return ACTOR_CARD_KIND_CLANKER;
      // 'hive-agent' is the claimant marker for a resident hive agent
      // (claimantKindHiveAgent), so it is a hive card, never a clanker one.
      if (explicit === ACTOR_CARD_KIND_HIVE || explicit === 'agent' || explicit === 'hive-agent') return ACTOR_CARD_KIND_HIVE;
      if (explicit === ACTOR_CARD_KIND_BOT) return ACTOR_CARD_KIND_BOT;
      if (explicit === ACTOR_CARD_KIND_HUMAN || explicit === 'person') return ACTOR_CARD_KIND_HUMAN;
      if (a && a.clanker) return ACTOR_CARD_KIND_CLANKER;
      const login = actorCardLogin(a && a.login);
      if (login && login.slice(-ACTOR_CARD_APP_SUFFIX.length) === ACTOR_CARD_APP_SUFFIX) return ACTOR_CARD_KIND_BOT;
      return ACTOR_CARD_KIND_HUMAN;
    }

    // Who is being shown, in the surface's own words: "@login" for a person,
    // "agent@hive" for a resident agent, the bare login for a bot.
    function actorCardName(a, kind) {
      if (kind === ACTOR_CARD_KIND_HIVE) {
        const agent = String((a && a.agent) || actorCardLogin(a && a.login) || '');
        const hive = String((a && a.hive) || '');
        return agent + (hive ? '@' + hive : '');
      }
      const login = actorCardLogin(a && a.login);
      if (kind === ACTOR_CARD_KIND_BOT) return login;
      // No login means nothing to describe: the shared builder never invents
      // an identity ("@unknown"), so the surface keeps its plain glyph.
      return login ? '@' + login : '';
    }

    // The stable id of THIS identity. A relay identity (c-<hex>) is preferred
    // for a contributor because that is what names the relay; the login is the
    // stable id otherwise. For a resident agent the identity is agent@hive, so
    // the id is that pair, never a synthesized contributor id.
    function actorCardID(a, kind, name) {
      if (kind === ACTOR_CARD_KIND_HIVE) return name;
      const id = String((a && a.id) || '').trim();
      if (id) return id;
      return actorCardLogin(a && a.login);
    }

    function actorCardStats(a, kind) {
      if (kind === ACTOR_CARD_KIND_BOT) return '';
      const parts = [];
      const working = a && a.working;
      const completed = a && a.completed;
      if (Number.isFinite(Number(working)) && working !== null && working !== undefined) parts.push(Number(working) + ' working');
      if (Number.isFinite(Number(completed)) && completed !== null && completed !== undefined) parts.push(Number(completed) + ' completed');
      if (kind === ACTOR_CARD_KIND_HIVE) {
        if (Number.isFinite(Number(a && a.tasks))) parts.push(Number(a.tasks) + ' tasks');
      }
      return parts.join(' · ');
    }

    // Pure: the card text for one actor. '' when there is nothing to say.
    function actorCardText(a) {
      if (!a || typeof a !== 'object') return '';
      const kind = actorCardKind(a);
      const name = actorCardName(a, kind);
      if (!name) return '';
      const id = actorCardID(a, kind, name);
      // The id is only worth a second position when it says something the name
      // does not: a relay identity or a different stable key. Repeating the
      // login as its own id would be noise, not identity.
      const idDiffers = id && id !== name &&
        id.replace(/^@/, '').toLowerCase() !== actorCardLogin(a.login).toLowerCase();
      const lines = [name + (idDiffers ? ' · ' + id : '')];

      if (kind === ACTOR_CARD_KIND_CLANKER) {
        const facts = ['clanker'];
        if (a.tier) facts.push('tier ' + a.tier);
        if (a.role) facts.push('role ' + a.role);
        if (a.admitted) facts.push('admitted');
        if (id && /^c-/.test(id)) facts.push('relay ' + id);
        lines.push(facts.join(' · '));
      } else if (kind === ACTOR_CARD_KIND_HIVE) {
        if (a.role) lines.push('hive agent · role ' + a.role);
        else lines.push('hive agent');
      } else if (kind === ACTOR_CARD_KIND_BOT) {
        const app = actorCardLogin(a.login).slice(-ACTOR_CARD_APP_SUFFIX.length) === ACTOR_CARD_APP_SUFFIX;
        lines.push(app ? 'app account' : 'bot account');
      } else {
        // Only say "human" when a source said so. An identity the hive knows
        // nothing about is a "contributor", never a claim about who is behind it.
        const declared = String(a.kind || '').toLowerCase();
        const who = declared === ACTOR_CARD_KIND_HUMAN || declared === 'person' ? 'human contributor' : 'contributor';
        lines.push(who + (a.tier ? ' · ' + a.tier : ''));
      }

      const tech = [String(a.model || ''), String(a.backend || '')].filter(Boolean).join(' ');
      if (tech && kind !== ACTOR_CARD_KIND_BOT) lines.push(tech);

      const stats = actorCardStats(a, kind);
      if (stats) lines.push(stats);
      // Caller-supplied context (a claim's "held by … since …", a plan actor's
      // last action) rides the same card rather than a second ad-hoc title.
      if (a.extra) lines.push(String(a.extra));
      return lines.filter(Boolean).join('\n');
    }

    // Attach the card to either kind of face: an image carries it as its own
    // title attribute (an image cannot hold a title element), an SVG glyph as
    // that element's title child. One hover either way, and no second title is
    // left behind.
    function actorCardAttach(html, a) {
      const card = actorCardText(a);
      if (!card || !html) return html || '';
      const s = String(html);
      if (/^<img\b/.test(s)) {
        if (/\stitle="/.test(s)) return s.replace(/^(<img\b[^>]*?\s)title="[^"]*"/, (m, head) => head + 'title="' + esc(card) + '"');
        return s.replace(/^<img\b/, '<img title="' + esc(card) + '"');
      }
      // A glyph: the caller hands this an SVG element, whose opening tag is the
      // first tag in the string, so the card goes in as its title child.
      if (s.charAt(0) !== '<') return s;
      const open = s.indexOf('>');
      if (open < 0) return s;
      return s.slice(0, open + 1) + '<title>' + esc(card) + '</title>' + s.slice(open + 1);
    }

    // Resolve one login against the tracker's People block (the identity facts
    // the server projects once per build), with the caller's own facts winning.
    // Everything is optional: a login outside the block still produces the card
    // for whatever the caller passed, and omits the rest rather than guessing.
    function actorCardForLogin(login, over) {
      const a = Object.assign({}, over || {});
      if (!a.login) a.login = login;
      const key = typeof stageTrackerPersonKey === 'function'
        ? stageTrackerPersonKey(login)
        : String(login || '').trim().replace(/^@/, '').toLowerCase();
      const people = typeof _stageTracker !== 'undefined' && _stageTracker && _stageTracker.people;
      const person = key && people && typeof people === 'object' ? people[key] : null;
      if (person && typeof person === 'object') {
        if (!a.kind && person.kind) a.kind = person.kind;
        if (a.clanker === undefined && person.clanker) a.clanker = person.clanker;
        if (!a.id && person.contributor_id) a.id = person.contributor_id;
        if (!a.tier && person.tier) a.tier = person.tier;
        if (!a.role && person.role) a.role = person.role;
        if (a.admitted === undefined && person.admitted) a.admitted = person.admitted;
        if (a.working === undefined && Number.isFinite(Number(person.working))) a.working = person.working;
        const all = person.all_time || {};
        if (a.completed === undefined && Number.isFinite(Number(all.prs_merged))) a.completed = all.prs_merged;
        if (!a.agent && person.agent) a.agent = person.agent;
        if (!a.model && person.model) a.model = person.model;
        if (!a.backend && person.backend) a.backend = person.backend;
      }
      return a;
    }
