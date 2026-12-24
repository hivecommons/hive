# RFC #21408: Betty's audio and turn-taking, with parts borrowed from Meetily and Pipecat

Status: accepted with changes on [#21408](https://github.com/hivecommons/hive/issues/21408) (decisions 2026-12-04, direction update and correction 2026-12-05). Spike A and the Discord noise suppression have shipped; the smart-turn sidecar (C1) is merged as tooling but not wired in, because its first scorecard was negative. Spike B has a first scorecard (2026-12-08): Parakeet beats `base.en` in noise and through laptop speakers, as an opt-in server that needs no quorum change. Spike C's Q2 placement costs are measured (2026-12-20) and Q2 is decided (2026-12-23, on [#21411](https://github.com/hivecommons/hive/issues/21411)): smart-turn stays in quorum-companion for companion calls, off by default, and nothing is added for Discord until real speech has been scored. See [Status by spike](#status-by-spike).
Target: Hive v5 meetings. Most of the code lands in [hivecommons/quorum](https://github.com/hivecommons/quorum) and [hivecommons/quorum-companion](https://github.com/hivecommons/quorum-companion), not in this repository.
Scope: the audio front end (voice activity detection, noise suppression), the transcription model, end-of-turn detection and barge-in.
Out of scope: Betty's policy (consent first, voice rules, chat rate limits, research caps, the meeting budget); Vexa and its Meet, Teams and Zoom bots; replacing Quorum or Betty with a framework or hosted voice platform; any code, prompt or config from Natively.
Refs: spikes [#21409](https://github.com/hivecommons/hive/issues/21409) (A), [#21410](https://github.com/hivecommons/hive/issues/21410) (B), [#21411](https://github.com/hivecommons/hive/issues/21411) (C); follow-ups [#21472](https://github.com/hivecommons/hive/issues/21472) (C2), [#21473](https://github.com/hivecommons/hive/issues/21473) (barge-in), [#21487](https://github.com/hivecommons/hive/issues/21487) (Discord RNNoise); meetings [#18284](https://github.com/hivecommons/hive/issues/18284), Betty [#18391](https://github.com/hivecommons/hive/issues/18391), Zoom without a Zoom app [#18596](https://github.com/hivecommons/hive/issues/18596), companion speech [#20615](https://github.com/hivecommons/hive/issues/20615).

> **The decision lives on [#21408](https://github.com/hivecommons/hive/issues/21408).**
> This page collects it in one place, because it is spread over several
> comments and one of them corrects another. If this page and the issue
> disagree, the issue wins. How Betty works today is in
> [`meetings.md`](../src/docs/meetings.md).

## Summary

- **Parts, not a rewrite.** Betty, Quorum and the desktop companion already
  work. The RFC compared them with [Meetily](https://github.com/Zackriya-Solutions/meetily),
  Natively and the hosted voice platforms, and found three narrow things
  worth taking: Meetily's audio front end (Silero voice activity detection
  and RNNoise), Meetily's on-device Parakeet transcription, and Pipecat's
  smart-turn end-of-turn model.
- **Spikes ship on the normal line.** The RFC proposed one-week spikes with
  nothing merged until maintainers had read the scorecards. Maintainers
  chose instead to ship spikes A and C as ordinary PRs (CI, review, merge),
  with the scorecard as evidence in the PR, because Betty is not in
  production yet; B stays an issue (Q6).
- **Betty is not a desktop app.** Her capability work is judged on the
  server paths (Quorum and the shared meeting services). The desktop
  companion is on her path only as the Zoom transport, because Zoom refuses
  web-client bots ([direction](#direction-betty-is-cloud-first-the-companion-is-her-zoom-transport)).
- **Natively is clean room.** Nobody working on meetings reads its source.

## What the RFC measured

Measured on `v5` at `d2a9631`, quorum at `0e50fb6` and quorum-companion at
`8b79f67` (2026-12-03 and 04). These are the baselines the spikes are scored
against.

- **Segmentation is a level threshold.** Quorum's companion segmenter
  (`src/companion/segmenter.ts`) counts a 16 kHz frame as speech when its RMS
  reaches 500 on the int16 scale (`QUORUM_COMPANION_VAD_THRESHOLD`), ends an
  utterance after 500 ms below it (`QUORUM_COMPANION_SILENCE_MS`) and drops
  utterances with less than 300 ms of speech. Discord trims segments with the
  same RMS threshold (`QUORUM_DISCORD_VAD_THRESHOLD`). Noise above the
  threshold keeps an utterance open, and quiet speakers below it are cut. The
  companion did no noise suppression before upload.
- **Transcription is server-side and small.** The shared transcription
  service's realtime tier on hive-oke is faster-whisper `base.en`; the batch
  tier is `small`. A companion meeting needs `meetings.transcribe_url`.
  `QUORUM_TRANSCRIBE_HOTWORDS` and Betty's mishearing table ("hive queue"
  heard as "high school") work around model accuracy, not only vocabulary.
- **Turn-taking runs on timers.** Betty answers a spoken request from the
  *final* segment, which arrives only after the silence window ends; partial
  segments only trigger an early acknowledgement (`onUpdate` in
  `src/pkg/meetings/live/session.go`). The heard-to-answer budgets are in
  [`meetings.md`](../src/docs/meetings.md#betty-the-meeting-attendee)
  ("Speed"), and a room question waits
  `meetings.persona.unprompted.answer_wait_s` (8 s).
- **No barge-in.** Nothing stops Betty's speech when a person starts
  talking; Quorum plays queued clips to the end.

## What the other projects offer, and what we may take

| Source | License | Usable in hive? | Worth having |
|---|---|---|---|
| Meetily (`2166bc6`, 2026-11-14) | MIT | Yes, keeping the copyright notice | Silero VAD (`silero-rs`, MIT), RNNoise (`nnnoiseless`, BSD-3), high-pass filter and loudness normalisation; Parakeet TDT transcription through `ort`; the macOS Core Audio process tap (`cidre`, MIT); six note templates |
| Natively | Natively Personal Use Source License v1.0 (since 2026-06-24) | **No** | Non-commercial only, derivatives must keep the license, and its definition of "Software" covers prompts and config too. Nothing from it can enter an Apache-2.0 CNCF project. |
| Pipecat, smart-turn v3 | BSD-2-Clause (code and weights) | Yes | An open end-of-turn model; SIP and Twilio transports |
| LiveKit Agents | Apache-2.0; its `turn-detector` model has a separate non-OSI license | Framework yes, model not without legal review | SIP telephony and turn handling |
| Vapi, Retell, Bland, ElevenLabs, Cartesia, Inworld, Deepgram Voice Agent, Daily | Hosted services | Not as a runtime | They would own the policy point (consent first, budgets, voice rules) and cannot be self-hosted. Reference only. |
| Parakeet TDT 0.6B v3 (weights) | CC-BY-4.0 | Yes, with attribution | 25 languages, expected to beat `base.en` |

Anything copied keeps its upstream header and gets a `NOTICE` entry in the
repository it lands in. So far no Meetily source has been copied: Spike A
depends on the crates directly and lists them in the companion's `NOTICE`,
and C1 downloads the pinned model instead of committing it.

## Decisions

Recorded by a maintainer on
[#21408](https://github.com/hivecommons/hive/issues/21408#issuecomment-7425351234)
(2026-12-04), with the reasoning in the comment. Q2 was decided on
[#21411](https://github.com/hivecommons/hive/issues/21411) (2026-12-23);
see its row.

| | Question | Decision |
|---|---|---|
| Q1 | Natively | **Clean room.** Contributors working on meetings do not read Natively's source; its license is incompatible with an Apache-2.0 CNCF project. |
| Q2 | Where smart-turn runs | **Not in the quorum bundle.** ONNX Runtime must not become a second native dependency of the single-file `quorum.mjs` (the opusscript bundle bug fixed in quorum v0.7.1 is the class of failure it would bring back). Run it in quorum-companion (Rust, `ort`) first, with a sidecar next to the transcription service as the fallback. The [direction](#direction-betty-is-cloud-first-the-companion-is-her-zoom-transport) below then makes the sidecar (C1) the cloud path and the companion port (C2) the Zoom path. **Decided 2026-12-23 on [#21411](https://github.com/hivecommons/hive/issues/21411):** smart-turn runs only in quorum-companion for companion calls, off by default, and nothing is added for Discord until real speech has been scored, so the sidecar stays merged as tooling, undeployed. |
| Q3 | Text-segment route for on-device transcription | **Additive, `quorum.contract/v1.x`.** A route that posts text segments, with Quorum still owning consent and attribution, does not change the security model. |
| Q4 | The scoring fixture | Public consented community recordings plus our own consented sessions, with identities scrubbed. The betty-sim Discord rig (scripted speakers through Kokoro TTS over noise beds) gives the quiet, noisy, laptop-speaker and overlapping-speech cases deterministically; real sessions give the word error rate ground truth. |
| Q5 | Barge-in | **In C's scope.** Quorum cancels a queued clip when the turn model detects a new speaker. |
| Q6 | Reviewers and time box | Meetings maintainers review. No one-week gate: A and then C ship on the normal line with the scorecard as evidence. B stays an issue. |

## Direction: Betty is cloud-first; the companion is her Zoom transport

Two later maintainer comments narrow where the work counts:

1. [2026-12-05, binding](https://github.com/hivecommons/hive/issues/21408#issuecomment-7428039724):
   Betty is not a desktop app. Her capability work lives in the server path
   (Quorum and the shared meeting services) and is judged on Discord, Meet and
   Teams. For noisy rooms that meant RNNoise in Quorum for the Discord receive
   path ([#21487](https://github.com/hivecommons/hive/issues/21487)), with the
   energy gate kept as the cheap floor; for B, the server-side variant
   (Parakeet in the realtime tier instead of `base.en`) is the one that
   matters for Betty, and on-device companion transcription is out of scope
   for her.
2. [Correction, same day](https://github.com/hivecommons/hive/issues/21408#issuecomment-7429417364):
   the desktop companion is **Betty's Zoom transport**, not a separate
   product, because Zoom refuses web-client bots (see
   [Desktop companion](../src/docs/meetings.md#desktop-companion)). So
   companion work does improve Betty on Zoom. The correction did not revisit
   B.

Which work covers which path, following the correction:

| Path | Audio reaches hive through | Noise and speech detection | End of turn | Barge-in |
|---|---|---|---|---|
| Discord | Quorum's Discord receive path | RNNoise then the energy gate, in Quorum ([#21487](https://github.com/hivecommons/hive/issues/21487)) | Quorum's silence window; the RFC names the Discord segmenter as a first consumer of C once it clears the bar | [#21473](https://github.com/hivecommons/hive/issues/21473) |
| Meet, Teams | Vexa bots (Vexa segments) | Inside Vexa, out of scope | would be the C1 sidecar, undeployed ([#21411](https://github.com/hivecommons/hive/issues/21411)) | [#21473](https://github.com/hivecommons/hive/issues/21473) |
| Zoom | The desktop companion | Silero VAD and RNNoise in the companion (Spike A) | C2 in the companion ([#21472](https://github.com/hivecommons/hive/issues/21472)) | [#21473](https://github.com/hivecommons/hive/issues/21473) |

## Status by spike

### A: Silero VAD and RNNoise in the companion (shipped)

[hivecommons/quorum-companion#73](https://github.com/hivecommons/quorum-companion/pull/73),
merged 2026-12-04; [#21409](https://github.com/hivecommons/hive/issues/21409)
is closed as completed. It is on the companion's `main`; the latest companion
release, v0.2.0 (2026-11-18), predates it.

- **What it does.** On `mic`: an 80 Hz first-order high-pass, then RNNoise
  (`nnnoiseless`, BSD-3) at 48 kHz, then Silero VAD (`silero-vad-crs`, MIT,
  weights embedded, no ONNX Runtime). On `call`: Silero VAD only. Non-speech
  32 ms windows, plus a two-window hangover, are sent as digital silence.
- **Contract impact: none.** The frame format, sample count and the audio
  route are unchanged, so Quorum's segmenter works as before.
- **Defaults.** On by default, with a switch and a speech-detection
  threshold in the companion's Settings. If the model cannot load, the
  filter fails open and audio goes out unfiltered.
- **Scorecard** (synthetic fixture: real TTS speech over generated noise
  beds, scored with a port of Quorum's segmenter defaults):

  | Case | Today and the quorum v0.7.2 gate | Spike A |
  |---|---|---|
  | Noisy room | 1 utterance, 4 merges | 5 utterances, 0 merges |
  | Soft speaker | 1 utterance, 4 merges | 5 utterances, 0 merges |

  The quiet, laptop-speaker and overlap cases are unchanged. Echo is not
  cancelled (delayed speech is still speech), as the RFC predicted. About
  1 ms of CPU per second of audio; the harness binary with both crates is
  2.08 MB. Word error rate is the one row not measured: it needs the Q4
  fixture and a transcription service.

### Discord noise suppression in Quorum (shipped)

[#21487](https://github.com/hivecommons/hive/issues/21487), closed as
complete on 2026-12-06. This is the cloud-path counterpart of Spike A for
Betty on Discord.

- [quorum#114](https://github.com/hivecommons/quorum/pull/114) bundles RNNoise
  (`@shiguredo/rnnoise-wasm`, BSD-3, about 4.8 MB added to `quorum.mjs`, its
  notice kept and checked by the smoke test) and makes
  `QUORUM_NOISE_SUPPRESSION=rnnoise` the default, falling back to the
  energy gate if RNNoise cannot load. It shipped in quorum v0.7.3; hive
  bundles v0.7.4 (`QUORUM_VERSION` in `src/Dockerfile`). How to change the
  mode is in [`meetings.md`](../src/docs/meetings.md#discord).
- [quorum#121](https://github.com/hivecommons/quorum/pull/121) measures an
  8 dB SNR fixture offline: the gate alone leaves 6.9 dB output SNR and
  passes every noise-only frame; RNNoise reaches 34.1 dB, keeps 48 of 50
  speech frames and lets no non-silent noise-only audio through.
- [quorum#153](https://github.com/hivecommons/quorum/pull/153) adds a
  `noisy-room` scenario with a white-noise bed to betty-sim, for live runs.

### C1: smart-turn sidecar (merged as tooling, not wired in)

[hivecommons/quorum#111](https://github.com/hivecommons/quorum/pull/111),
merged 2026-12-04, under `tools/smart-turn/` in quorum. Tracked by
[#21411](https://github.com/hivecommons/hive/issues/21411).

- A small HTTP service next to the transcription service:
  `POST /turn-complete` takes the turn so far as 16 kHz s16le PCM (the last
  8 s are used) and returns `{complete, probability, latency_ms}`; `GET
  /healthz` for probes. It runs `smart-turn-v3.2-cpu.onnx` (BSD-2) through
  `onnxruntime` with a Whisper feature extractor. `fetch-model.sh` downloads
  the pinned model and checks its SHA-256; no weights are committed.
  `score.py` scores any phrase fixture.
- Nothing in Quorum calls it, and the contract is unchanged.
- **Scorecard: negative** (five synthetic TTS phrases, scored at the
  early-pause point, turn audio plus 100 ms of silence):

  | Threshold | False early ends | True ends |
  |---|---|---|
  | 0.5 to 0.7 | 5 of 15 (33%) | 4 of 5 (80%) |
  | 0.8 | 4 of 15 (27%) | 4 of 5 (80%) |
  | 0.9 | 3 of 15 (20%) | 3 of 5 (60%) |

  Median inference 93 ms on one CPU thread, feature extraction included
  (42 ms for the model alone). The int8 model scores 0.987 on pure silence
  against 0.462 for the 32 MB fp32 export, so fp32 is the safer one. Upstream
  left-pads the input to 8 s; right padding makes almost every input look
  complete.
- **Verdict.** A third of mid-sentence pauses are called complete at every
  sensible threshold, which fails the RFC's bar ("clearly lowers time to
  answer without more false cut-ins"). The additive turn route and barge-in
  are held until the Q4 consented fixture and a live
  `live.persona_timings` run are scored with the same `score.py`.

### C2: smart-turn in the companion (merged, off by default)

[#21472](https://github.com/hivecommons/hive/issues/21472) is closed: the
port it asked for is merged, and it is the Q2-decided placement. The model
runs in quorum-companion in Rust (`ort`, with the ONNX Runtime library
bundled and loaded on macOS, Windows and Linux), merged as
[quorum-companion#94](https://github.com/hivecommons/quorum-companion/pull/94),
hooked at the companion's early transcription point
(`QUORUM_COMPANION_EARLY_MS`) behind the off-by-default `smart_turn` toggle
([quorum-companion#100](https://github.com/hivecommons/quorum-companion/pull/100)).
Whether the hive acts on the hint waits on the consented real-speech
scorecard
([quorum-companion#194](https://github.com/hivecommons/quorum-companion/issues/194)).
It matters for Betty on Zoom.

### C: Q2 placement costs (measured)

The maintainer's 2026-12-12 decision on
[#21411](https://github.com/hivecommons/hive/issues/21411) ruled that the Q2
production host is chosen from a measured cost comparison, run on a branch or
draft PR that is never merged. That comparison exists:
[hivecommons/quorum#197](https://github.com/hivecommons/quorum/pull/197)
(`spike/21411-smart-turn-cost`), whose `smart-turn-cost` workflow benches all
three Q2 placements on the same deterministic synthetic fixture (eight
phrases, 240 calls each) and uploads the raw JSON as artifacts. The numbers
below are from its run of 2026-12-20 (`ubuntu-latest` x64, head `c6f858ba`);
the methodology and reading guide are in `tools/smart-turn/cost/README.md` on
that branch, and the packaging half of the comparison in the Q2 section of
`tools/smart-turn/README.md` in quorum.

| Placement | Startup | Per-call p50 | Per-call p95 | CPU per call | Peak RSS |
|---|---|---|---|---|---|
| C1 sidecar (Python `onnxruntime` 1.32.0, HTTP) | 765 ms to the first `/healthz` (model load 30 ms of it) | 38 ms round trip; 36 ms server-side | 45 ms | 154 ms | 171 MB |
| `onnxruntime-node@1.31.1` in quorum | 7 ms `require()` plus 41 ms session create | 23 ms, inference only | 25 ms | 23 ms | 164 MB |
| Companion `ort` (`=2.0.0-rc.15`, ONNX Runtime 1.24.4, one thread) | 102 ms | 108 ms (front end 32 ms plus inference 76 ms) | 109 ms | 109 ms | 74 MB |

Reading it: the Node bench scores inference only, because the Whisper front
end has no JavaScript port in the spike — porting it is extra, unmeasured work
that only that placement needs. The sidecar's per-call is an HTTP round trip;
the server-side figure beside it is the comparable one. The companion numbers
are the companion's own `smart_turn.rs` and `ort_runtime.rs` at a pinned
commit, so they are its real code. One x64 runner, so differences under about
20% are noise. The workflow also builds the sidecar's Docker image
(`python:3.12-slim` plus the pinned model and `onnxruntime`/`transformers`)
and records its size in the job step summary.

- **Verdict.** The measurements keep the Q2 ruling. Per-call latency does not
  separate the placements — 23 to 108 ms, against the 500 ms silence window
  the classifier would replace — but packaging and process placement do. The
  companion `ort` is the cheapest to ship on the Zoom path: 74 MB peak RSS,
  less than half either alternative, no new service, no quorum change, and
  the in-process inference already exists
  ([quorum-companion#94](https://github.com/hivecommons/quorum-companion/pull/94)).
  Its 108 ms per call is the slowest — mostly int8 inference through the
  older pinned ONNX Runtime 1.24.4 build — but the same front end plus
  inference takes 36 ms through the sidecar's newer runtime, so there is
  measured headroom if that figure ever matters. The sidecar would be the
  cloud path: no quorum bundle cost and the transcription box's Python
  dependencies reused, at the price of one more always-on service and the
  highest CPU per call of the three. `onnxruntime-node` is the fastest and
  leanest on CPU, and the only option that changes quorum's packaging —
  about 48 MB of glibc-only native binaries per platform beside
  `quorum.mjs`, outside the single-file bundle, as a second native
  exception — so it stays out, as Q2 already ruled.
- **Decision (2026-12-23, on [#21411](https://github.com/hivecommons/hive/issues/21411),
  approved).** Smart-turn stays in quorum-companion for companion calls,
  off by default (its `smart_turn` Settings toggle,
  [quorum-companion#100](https://github.com/hivecommons/quorum-companion/pull/100)),
  and nothing is added for Discord until real speech has been scored, so the
  sidecar stays merged as tooling, undeployed. It adds no service and is easy
  to reverse. Accuracy on real speech is still unmeasured under every option.
- **Nothing is wired.** The quality gate is unchanged: the additive turn
  route and barge-in wait on the Q4 consented fixture scored with `score.py`
  and a live `persona_timings` run, because C1's synthetic scorecard was
  negative.

### Barge-in (blocked)

[#21473](https://github.com/hivecommons/hive/issues/21473). When the turn
model reports a new speaker, Quorum settles the pending `say` as cancelled
and emits an additive outbox signal so the companion stops the clip; queued
clips that have not started are cancelled on every platform whose adapter
supports it. Additive `quorum.contract/v1.x`. Waits on a turn detector that
has passed the bar.

### B: Parakeet transcription (scored, server variant)

[#21410](https://github.com/hivecommons/hive/issues/21410). The owner lifted
the hold on 2026-12-08, after the decisions above. For Betty, the version that
matters is Parakeet TDT in the shared realtime transcription tier instead of
`base.en`, which needs no client change. The on-device companion variant is
out of scope for Betty. If it is ever built, its text-segment route is
additive `quorum.contract/v1.x` (Q3).

[hivecommons/quorum#175](https://github.com/hivecommons/quorum/pull/175)
adds opt-in tooling under `tools/parakeet/` in quorum:

- a fixture builder;
- a scorer;
- an OpenAI-compatible Parakeet server that quorum's existing transcription
  client talks to unchanged;
- the scorecard README.

Nothing in quorum calls it.

- **Scorecard.** Synthetic fixture: 20 meeting lines, 11 of them addressed to
  Betty, in Kokoro TTS voices; four conditions, 80 clips. Linux x64, two CPUs.
  Both models ran on sherpa-onnx with greedy decoding and no prompt.

  | | Parakeet TDT 0.6B v3 int8 | Whisper `base.en` |
  |---|---|---|
  | Word error rate, all clips | 8.0% | 9.9% |
  | Clean / noisy / soft / laptop speakers | 7.2 / 11.3 / 6.7 / 6.7% | 5.7 / 15.5 / 7.7 / 10.8% |
  | Hotword recall | 74.3% | 69.4% |
  | "hive queue" | 7 of 12 | 1 of 12 |
  | "Betty" on addressed lines | 44 of 44 | 44 of 44 |
  | Decode per utterance, p50 | 809 ms | 1,305 ms |
  | CPU seconds per second of audio | 0.43 | 0.70 |
  | Peak memory | about 1.0 GB | about 0.7 GB |
  | Download | 487 MB | 209 MB |

- **Not yet measured.** The baseline is the ONNX `base.en` without quorum's
  prompt, not the deployed faster-whisper tier. Real speech needs the Q4
  fixture. `speech_start_ms` needs a live hive. Apple silicon, Windows and
  battery were not measured. Parakeet ignores the prompt; hotword biasing
  would need the model's `bpe.vocab`.
- **Verdict.** Parakeet is the better model in noise and through laptop
  speakers, and the cheaper one per second of audio. It is worse on clean
  speech. Before the realtime tier switches, score the deployed `base.en`,
  with its prompt, against Parakeet on the Q4 fixture. If Parakeet still wins,
  add it to the shared transcription service as a realtime model rather than
  deploy the spike server. The on-device companion variant is not worth
  building for Betty on this evidence.

## What unblocks the rest

The consented scoring fixture from Q4: quiet room, noisy room, laptop
speakers without headphones, two people talking over each other, and the
moments Betty was addressed, with a hand-corrected transcript. With it:

1. Spike A gets its word error rate row.
2. C1 is re-scored with `tools/smart-turn/score.py` and a live
   `live.persona_timings` run. If it clears the bar, the additive turn route
   lands, then barge-in (#21473); the companion port (C2, #21472) is already
   merged behind its off-by-default `smart_turn` toggle.
3. B's server variant is scored against the deployed `base.en`, with its prompt
   (`tools/parakeet/bench-http.js` in quorum).

## Smaller follow-ups the RFC proposed (not filed)

- **macOS Core Audio process tap** (from Meetily, through `cidre`): narrowed
  to the meeting app's process, it could replace ScreenCaptureKit and swap
  the "Screen & System Audio Recording" prompt for the narrower system-audio
  one. File it only if companion issues show that prompt is what users
  stumble on.
- **Note templates for Spek:** Meetily's six JSON templates are short
  section lists. Worth a look when Spek grows per-meeting-type notes.
- **Zoom phone dial-in**
  ([option 2.1](../src/docs/design/meetings-without-a-zoom-app.md#21-phone-dial-in-pstn-through-a-telephony-provider)):
  if it is ever funded, build it on Pipecat's or LiveKit's SIP and Twilio
  transports rather than a hand-written Media Streams bridge. It still needs
  a telephony account and paid-plan Zoom hosts, so it stays deferred.
