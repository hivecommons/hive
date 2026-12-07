const http = require('http');

// Bot-side half of the Discord ask channel (#22139, part of #22099). Watches
// a configured channel and answers each question through the dashboard's
// ask route, which calls the same askai.Asker the Ask Hive panel uses. The
// bot never talks to the vendor directly and never holds the Kapa key.

const ASK_ROUTE_PATH = '/api/ask/discord';
const ASK_REQUEST_TIMEOUT_MS = 15000;
const DISCORD_MSG_LIMIT = 1900;
// Bounds the in-memory thread id -> conversation handle map so a long-lived
// bot process cannot grow it without limit.
const MAX_TRACKED_CONVERSATIONS = 500;

// unavailableResult mirrors the shape of the dashboard's askai.Result for the
// cases where the bot cannot even reach the route (network error, timeout,
// non-200, unparsable body). It carries no docs_url because, unlike the
// server's own non-OK outcomes, the bot has no server-provided link to show.
function unavailableResult() {
  return {
    outcome: 'upstream_error',
    message: 'Could not reach the dashboard ask service. Try again later.',
  };
}

// askDashboard calls the dashboard's ask-channel route. It never throws: any
// transport failure resolves to unavailableResult() so callers always get a
// Result-shaped object back.
function askDashboard(config, payload) {
  return new Promise((resolve) => {
    let url;
    try {
      url = new URL(ASK_ROUTE_PATH, config.dashboardUrl);
    } catch (_) {
      resolve(unavailableResult());
      return;
    }
    const body = JSON.stringify(payload);
    const options = {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'Content-Length': Buffer.byteLength(body),
      },
      timeout: ASK_REQUEST_TIMEOUT_MS,
    };
    const req = http.request(url, options, (res) => {
      let data = '';
      res.on('data', (chunk) => { data += chunk; });
      res.on('end', () => {
        if (res.statusCode !== 200) {
          resolve(unavailableResult());
          return;
        }
        try {
          resolve(JSON.parse(data));
        } catch (_) {
          resolve(unavailableResult());
        }
      });
    });
    req.on('error', () => resolve(unavailableResult()));
    req.on('timeout', () => { req.destroy(); resolve(unavailableResult()); });
    req.write(body);
    req.end();
  });
}

// shouldHandle is the gate: off when there is no configured ask channel,
// never for a bot author, and only for the configured channel itself or a
// thread (forum post) parented to it. Kept pure so it is testable without a
// real discord.js Message.
function shouldHandle({ askChannelId, channelId, parentId, authorIsBot }) {
  if (!askChannelId) return false;
  if (authorIsBot) return false;
  return channelId === askChannelId || parentId === askChannelId;
}

function capReply(text) {
  return text.length > DISCORD_MSG_LIMIT ? text.slice(0, DISCORD_MSG_LIMIT) + '…' : text;
}

// formatAnswer renders an OK result: the answer, a numbered Sources list
// (titles and URLs exactly as the server sent them), and the server's own
// AI-generated label — the bot never writes or rewrites any of these.
function formatAnswer(result) {
  const lines = [result.answer || ''];
  const sources = Array.isArray(result.sources) ? result.sources : [];
  if (sources.length > 0) {
    lines.push('', '**Sources**');
    sources.forEach((source, i) => {
      lines.push(`${i + 1}. [${source.title}](${source.url})`);
    });
  }
  if (result.ai_label) {
    lines.push('', `_${result.ai_label}_`);
  }
  return capReply(lines.join('\n').trim());
}

// formatRefusal renders a non-OK result: the server's own message plus its
// docs link, with no answer or sources shown.
function formatRefusal(result) {
  const lines = [result.message || 'Ask is unavailable right now.'];
  if (result.docs_url) lines.push(result.docs_url);
  return capReply(lines.join('\n'));
}

// formatAskResponse picks the right rendering for a Result-shaped object.
function formatAskResponse(result) {
  if (!result || result.outcome !== 'ok') return formatRefusal(result || {});
  return formatAnswer(result);
}

class AskChannelHandler {
  constructor(config) {
    this.config = config;
    this.conversations = new Map();
  }

  isEnabled() {
    return Boolean(this.config.askChannelId);
  }

  _matches(message) {
    const channel = message.channel;
    const isThread = typeof channel.isThread === 'function' && channel.isThread();
    return shouldHandle({
      askChannelId: this.config.askChannelId,
      channelId: channel.id,
      parentId: isThread ? channel.parentId : null,
      authorIsBot: Boolean(message.author && message.author.bot),
    });
  }

  // handleMessage answers one question if it belongs to the ask channel.
  // Returns false when the message was not handled (wrong channel, bot
  // author, or feature off), true once a reply has been sent.
  async handleMessage(message) {
    if (!this.isEnabled() || !this._matches(message)) return false;

    const question = String(message.content || '').trim();
    if (!question) return false;

    const channel = message.channel;
    const isThread = typeof channel.isThread === 'function' && channel.isThread();
    const conversationKey = isThread ? channel.id : null;
    const conversation = conversationKey ? this.conversations.get(conversationKey) : undefined;

    const result = await askDashboard(this.config, {
      question,
      conversation,
      discord_user_id: message.author.id,
    });

    if (conversationKey && result && result.conversation) {
      this._rememberConversation(conversationKey, result.conversation);
    }

    await message.reply(formatAskResponse(result));
    return true;
  }

  _rememberConversation(key, handle) {
    if (this.conversations.size >= MAX_TRACKED_CONVERSATIONS && !this.conversations.has(key)) {
      const oldestKey = this.conversations.keys().next().value;
      this.conversations.delete(oldestKey);
    }
    this.conversations.set(key, handle);
  }
}

module.exports = {
  AskChannelHandler,
  shouldHandle,
  formatAnswer,
  formatRefusal,
  formatAskResponse,
  askDashboard,
};
