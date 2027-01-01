    // ---- Hive News: start an RFC (hivecommons/hive#28900) ---------------
    // An RFC is a written proposal people discuss before code is written. A
    // story has a button and a tick box; the bar at the bottom starts one RFC
    // from every ticked story, also of different days. The hive words a
    // draft, a person reads it, picks the repository and presses Publish.
    // Nothing is filed before that. Only a reader who may file issues from
    // the dashboard sees any of this: GET /api/news/rfc says so once, before
    // the first story is drawn, so nothing appears late and moves the page.
    var _hiveNewsRFC = { asked: null, allowed: false, repos: [], picked: new Set() };

    function hiveNewsRFCReady() {
      if (!_hiveNewsRFC.asked) {
        _hiveNewsRFC.asked = hiveNewsFetch('/api/news/rfc').then(function(a) {
          _hiveNewsRFC.allowed = a.allowed === true;
          _hiveNewsRFC.repos = a.repos || [];
          hiveNewsRFCBar();
        }).catch(function() { /* no answer: the stories are read without it */ });
      }
      return _hiveNewsRFC.asked;
    }

    // Pure: how the hive names a story (hivenews.ParseStoryRef). A card of the
    // Feed carries the day and the id in its key. An edition on demand also
    // carries when it was made, so the hive reads the window again as the
    // reader saw it, however late the request comes.
    function hiveNewsStoryRef(edition, id) {
      if (!edition.on_demand) return edition.date + '|' + id;
      return edition.start + '|' + edition.end + (edition.generated_at ? '|' + edition.generated_at : '') + '|' + id;
    }
    function hiveNewsCardRef(key) {
      const m = /^story:(\d{4}-\d{2}-\d{2}):(.+)$/.exec(String(key || ''));
      return m ? m[1] + '|' + m[2] : '';
    }

    function hiveNewsRFCControls(ref, headline) {
      if (!_hiveNewsRFC.allowed || !ref) return '';
      return '<div class="news-rfc"><button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="hiveNewsRFCStart" data-arg0="' + esc(ref) + '" aria-label="Start an RFC from: ' + esc(headline) + '">Start an RFC</button>'
        + '<label><input type="checkbox" data-ux-tier="beginner" data-change-action="hiveNewsRFCPick" data-arg0="' + esc(ref) + '" data-news-pick="' + esc(ref) + '" aria-label="Select: ' + esc(headline) + '"' + (_hiveNewsRFC.picked.has(ref) ? ' checked' : '') + '> Select</label></div>';
    }

    // The bar keeps its place under the news whether or not anything is
    // ticked, so ticking a story moves nothing.
    function hiveNewsRFCBar() {
      const feed = document.getElementById('hive-news-feed');
      let bar = document.getElementById('hive-news-rfc-bar');
      if (!bar) {
        if (!_hiveNewsRFC.allowed || !feed) return;
        feed.insertAdjacentHTML('afterend', '<div id="hive-news-rfc-bar" class="news-rfc-bar"><span role="status"></span>'
          + '<button type="button" class="hv-btn btn-primary btn-sm" data-ux-tier="beginner" data-action="hiveNewsRFCStart">Start an RFC from them</button>'
          + '<button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="hiveNewsRFCClear">Clear</button></div>');
        bar = document.getElementById('hive-news-rfc-bar');
        if (!bar) return;
      }
      const n = _hiveNewsRFC.picked.size;
      bar.classList.toggle('on', n > 0);
      bar.querySelector('[role="status"]').textContent = n ? hiveNewsPlural(n, 'story', 'stories') + ' selected' : '';
    }

    // The same story can be on the page twice, in the Newspaper and the Feed.
    function hiveNewsRFCSync() {
      document.querySelectorAll('[data-news-pick]').forEach(function(box) { box.checked = _hiveNewsRFC.picked.has(box.getAttribute('data-news-pick')); });
      hiveNewsRFCBar();
    }
    function hiveNewsRFCPick(ref) {
      if (!_hiveNewsRFC.picked.delete(ref)) _hiveNewsRFC.picked.add(ref);
      hiveNewsRFCSync();
    }
    function hiveNewsRFCClear() {
      _hiveNewsRFC.picked.clear();
      hiveNewsRFCSync();
    }

    function hiveNewsRFCPost(path, body) {
      return hiveNewsFetch('/api/news/rfc' + path, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
    }

    // Pure: what the dialog says about stories the draft does not carry.
    function hiveNewsRFCLeftOut(draft) {
      if (!draft.left_out) return '';
      const what = draft.left_out === 1 ? '1 story from a private project is' : draft.left_out + ' stories from private projects are';
      return what + ' left out: ' + (draft.repo ? 'people outside that project may be able to read ' + draft.repo + '.' : 'pick a repository to see if it may be shown there.');
    }

    // Pure: what the text box holds after the person picked a repository.
    // Their own words stay unless the draft under them now leaves out more.
    function hiveNewsRFCNext(now, before, after) {
      const edited = now.title !== before.title || now.body !== before.body;
      if (!edited || after.left_out > before.left_out) return { title: after.title, body: after.body, replaced: edited };
      return { title: now.title, body: now.body, replaced: false };
    }

    function hiveNewsRFCDialog() {
      const overlay = document.createElement('div');
      overlay.id = 'news-rfc';
      overlay.className = 'hive-dialog-overlay';
      hiveRememberModalOpen(overlay);
      overlay.innerHTML = '<div class="hive-dialog hive-dialog-wide news-settings news-rfc-dialog" role="dialog" aria-modal="true" aria-labelledby="news-rfc-title">'
        + '<h3 id="news-rfc-title" class="hive-dialog-title">Start an RFC</h3>'
        + '<div class="news-rfc-form"><p>An RFC is a written proposal that people discuss before any code is written. Read this draft and change what you like. Nothing is filed until you press Publish.</p>'
        + '<label>Repository to file it in <select id="news-rfc-repo" data-initial-focus data-ux-tier="beginner"><option value="">Pick a repository</option>'
        + _hiveNewsRFC.repos.map(function(r) { return '<option value="' + esc(r) + '">' + esc(r) + '</option>'; }).join('') + '</select></label>'
        + '<label>Title <input type="text" id="news-rfc-name" data-ux-tier="beginner" maxlength="200"></label>'
        + '<label>Text (Markdown) <textarea id="news-rfc-text" data-ux-tier="beginner" rows="16"></textarea></label></div>'
        + '<p class="news-status" role="status"></p>'
        + '<div class="hive-dialog-buttons"><button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary hive-dialog-btn cancel">Cancel</button>'
        + '<button type="button" data-ux-tier="beginner" class="hv-btn btn-primary hive-dialog-btn primary">Publish</button></div></div>';
      document.body.appendChild(overlay);
      return overlay;
    }

    // ref is one story; without it the ticked ones are used.
    async function hiveNewsRFCStart(ref) {
      const stories = ref ? [ref] : Array.from(_hiveNewsRFC.picked);
      if (!_hiveNewsRFC.allowed || !stories.length || document.getElementById('news-rfc')) return;
      let draft;
      try { draft = await hiveNewsRFCPost('/draft', { stories }); } catch (err) {
        showToast('The draft could not be made: ' + err.message, 'error');
        return;
      }
      if (document.getElementById('news-rfc')) return;
      const overlay = hiveNewsRFCDialog();
      const at = function(q) { return overlay.querySelector(q); };
      const repo = at('#news-rfc-repo'), title = at('#news-rfc-name'), text = at('#news-rfc-text'), status = at('.news-status'), publish = at('.primary');
      const say = function(line) { status.textContent = line; };
      title.value = draft.title;
      text.value = draft.body;
      say(hiveNewsRFCLeftOut(draft));
      let seq = 0, done = false;
      publish.disabled = true;
      repo.addEventListener('change', async function() {
        const mine = ++seq;
        publish.disabled = true;
        if (!repo.value) return;
        say('Checking the draft for ' + repo.value + '…');
        try {
          const next = await hiveNewsRFCPost('/draft', { stories, repo: repo.value });
          if (mine !== seq) return;
          const put = hiveNewsRFCNext({ title: title.value, body: text.value }, draft, next);
          title.value = put.title;
          text.value = put.body;
          draft = next;
          say((put.replaced ? 'Your changes were replaced, because the text may not name a private project there. ' : '') + hiveNewsRFCLeftOut(next));
          publish.disabled = false;
        } catch (err) {
          if (mine === seq) say('The draft could not be checked: ' + err.message);
        }
      });
      hiveWireDialog(overlay, function() {}, null, '.primary', '.cancel', async function() {
        if (done || publish.disabled || !repo.value) return;
        publish.disabled = repo.disabled = true;
        say('Publishing…');
        let filed;
        try {
          filed = await hiveNewsRFCPost('', { stories, repo: repo.value, title: title.value, body: text.value });
        } catch (err) {
          publish.disabled = repo.disabled = false;
          say(err.message);
          return;
        }
        done = true;
        const href = hiveNewsHref(filed.url), name = esc(filed.repo + ' #' + filed.number);
        at('.news-rfc-form').innerHTML = '<p>' + (filed.existed ? 'An open issue with this title was there already, so no new one was filed: ' : 'Your RFC is filed: ')
          + (href ? '<a href="' + esc(href) + '" target="_blank" rel="noopener noreferrer">' + name + '</a>' : name) + '</p>';
        say('');
        publish.hidden = true;
        at('.cancel').textContent = 'Close';
        at('.cancel').focus({ preventScroll: true });
        if (!ref) hiveNewsRFCClear();
      }, false);
    }
    // ---- end Hive News: start an RFC ------------------------------------
