// Stub meetings services for the Quorum pod validation runbook
// (hivecommons/hive#27251, slice 6; run by src/deploy/quorum-pod-validate.sh).
//
// One zero-dependency Node process stands in for the three upstream services
// the meeting persona and Quorum call, so the runbook needs no model key, no
// transcription service and no TTS service:
//
//   POST */chat/completions    OpenAI-compatible chat completion whose content
//                              is a fixed JSON answer shaped like the persona
//                              model's (pkg/meetings/betty ParseAnswer), so
//                              Betty always answers and always speaks.
//   POST */audio/speech        raw 24 kHz s16le mono PCM (a soft two-note tone,
//                              ~1s), the response_format quorum asks for.
//   POST */audio/transcriptions  {"text": "..."} for the multipart transcription
//                              request quorum sends; the fixed line addresses
//                              Betty so a spoken reply follows.
//   GET  /healthz              liveness for the runbook's wait.
//   GET  /stats                how many requests each route served, so the
//                              runbook can prove the listen path (a
//                              transcription request arrived) and the speak
//                              path (a speech synthesis request arrived)
//                              without reading anything else.
//
// PORT (default 8000) picks the listen port. It never reads a credential: the
// requests arrive with a dummy bearer, which is ignored.
import { createServer } from "node:http";

const PORT = Number(process.env.PORT ?? 8000);
const stats = { chat: 0, speech: 0, transcriptions: 0 };

// The persona answer: high confidence, no research, short enough to speak.
const ANSWER = JSON.stringify({
  answer:
    "Hello from the Quorum pod validation stub model: I heard you through the Quorum pod and this reply is spoken through it too.",
  confidence: 0.99,
  topic: "validation",
});

// ~1s of a soft two-note tone (G5 then C6) as 24 kHz s16le mono PCM, the same
// shape the listening tone uses, so the clip quorum hands back has a real
// duration without any audio dependency.
function tonePCM() {
  const samples = [];
  const note = (freq, seconds) => {
    const n = Math.floor(24000 * seconds);
    for (let i = 0; i < n; i++) {
      const t = i / 24000;
      const attack = Math.min(1, t / 0.008);
      const release = Math.min(1, (seconds - t) / 0.025);
      samples.push(Math.round(0.18 * 32767 * attack * release * Math.sin(2 * Math.PI * freq * t)));
    }
  };
  note(784, 0.45);
  note(1046.5, 0.45);
  return Buffer.from(Int16Array.from(samples).buffer);
}

const PCM = tonePCM();

const server = createServer((req, res) => {
  const path = (req.url ?? "/").split("?")[0];
  if (req.method === "GET" && path === "/healthz") {
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end('{"ok":true}');
    return;
  }
  if (req.method === "GET" && path === "/stats") {
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify(stats));
    return;
  }
  if (req.method !== "POST") {
    res.writeHead(405).end();
    return;
  }
  let body = "";
  req.on("data", (c) => (body += c));
  req.on("end", () => {
    if (path.endsWith("/chat/completions")) {
      stats.chat++;
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(
        JSON.stringify({
          id: "stub-chat",
          object: "chat.completion",
          created: Math.floor(Date.now() / 1000),
          model: "quorum-validation-stub",
          choices: [{ index: 0, message: { role: "assistant", content: ANSWER }, finish_reason: "stop" }],
          usage: { prompt_tokens: 1, completion_tokens: 1, total_tokens: 2 },
        }),
      );
      return;
    }
    if (path.endsWith("/audio/speech")) {
      stats.speech++;
      res.writeHead(200, { "Content-Type": "audio/pcm" });
      res.end(PCM);
      return;
    }
    if (path.endsWith("/audio/transcriptions")) {
      stats.transcriptions++;
      // The request is multipart; the fixed answer needs nothing from it.
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ text: "Betty, this is the validation runbook speaking." }));
      return;
    }
    res.writeHead(404, { "Content-Type": "application/json" });
    res.end('{"error":{"message":"not found"}}');
  });
});

server.listen(PORT, "0.0.0.0", () => {
  console.log(`quorum-stub-model listening on 0.0.0.0:${PORT}`);
});
