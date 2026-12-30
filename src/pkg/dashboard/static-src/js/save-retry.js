    // ── Saving a personal choice without bothering the person ────────────
    // A dismissed banner or a star takes effect on the click. The save behind
    // it can meet a hive that is restarting, a gateway error, or a reply that
    // never arrives (hivecommons/hive#28262), so it is tried again quietly and
    // only a save that keeps failing is reported. Use it only for a save that
    // is the same however often it is sent.
    // The waits add up to one minute, longer than a hive takes to change over.
    var HIVE_SAVE_RETRY_MS = [1000, 2000, 4000, 8000, 15000, 30000];
    var HIVE_SAVE_TIMEOUT_MS = 15000;
    var HIVE_SAVE_NO_ANSWER = 'the hive did not answer. Try again in a minute.';

    // A refusal (signed out, read-only, a bad request) is final.
    function hiveSaveRetryable(status) {
      return status === 408 || status === 429 || status >= 500;
    }
    // Resolves once saved. Rejects with a message fit to show a person.
    async function hiveSaveWithRetry(url, opts) {
      for (var attempt = 0; ; attempt++) {
        var r = null;
        try {
          // Fresh headers each time: the page's fetch adds the token to them.
          var send = Object.assign({}, opts, { headers: Object.assign({}, opts.headers) });
          if (typeof AbortSignal !== 'undefined' && AbortSignal.timeout) send.signal = AbortSignal.timeout(HIVE_SAVE_TIMEOUT_MS);
          r = await fetch(url, send);
        } catch (e) { r = null; }
        if (r && r.ok) return r;
        if (r && !hiveSaveRetryable(r.status)) {
          var said = await r.json().catch(function () { return null; });
          throw new Error((said && (said.detail || said.error)) || ('HTTP ' + r.status));
        }
        if (attempt >= HIVE_SAVE_RETRY_MS.length) throw new Error(HIVE_SAVE_NO_ANSWER);
        await new Promise(function (done) { setTimeout(done, HIVE_SAVE_RETRY_MS[attempt]); });
      }
    }
