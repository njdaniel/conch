# Design: push-to-dictate in the chat composer

- **Status:** Proposed for Nick's review, issue [#2625](https://github.com/njdaniel/conch/issues/2625). This is a design only: it authorizes no code, no dependency, no schema change and no ADR text. §10 lists what Nick decides, each with a recommendation. *Revised after the security review of PR #2911: main owns the desktop session (§4.1), WebRTC is closed in the engine (§4.1), coexistence is watched for the whole clip (§4.3), unknown bindings fail closed (§5.6), and the conchd provider's security rules are explicit (§7.1).*
- **Owner direction (Nick, 2026-12-14, on #2625):** Claude Code-style **hold Space to dictate** when the composer is empty. Release transcribes into the editable draft and never sends. Configurable; ordinary spaces, IME and accessibility preserved; no conflict with voice push-to-talk, and another binding offered when Space is taken. A hold-to-dictate microphone button on mobile and the PWA. Desktop first, mobile after, translation integration later. Normal pace and review gates; Dec 19 is not a deadline.
- **Builds on:** [ADR-002](../adr/ADR-002-single-binary-sqlite.md) (optional integrations degrade gracefully), [ADR-001](../adr/ADR-001-mcp-native-architecture.md) (API first), [ADR-006](../adr/ADR-006-rust-voice-client.md) (the Rust voice helper), [ADR-007](../adr/ADR-007-client-interfaces.md) (web and Electron), [ADR-016](../adr/ADR-016-mobile-app.md) (the phone app), [ADR-021](../adr/ADR-021-optional-translation-providers.md) and its open amendment PR #2860 (provider seam, locality, on-device translation), [chat-translation.md](chat-translation.md) §2.3 (the provider seam #784 is told to reuse), [desktop-on-device-translation.md](desktop-on-device-translation.md) §4–§5 (the sandboxed engine renderer and consented, pinned model downloads).
- **Related, context only:** #784 (optional speech providers, planning), #786 (translated captions), #672 (distributed AI RFC), #2641 (voice and streaming freeze). None has produced STT code.
- **Current-code baseline:** main `1914b6f9`, read 2026-12-14. Facts below cite file:line at that revision. Figures marked *(estimate)* or *(from memory)* were not measured or fetched for this note; Phase 0 (§9) measures or verifies each one before anything is pinned.

## 1. Decisions in one page

| Question | Recommendation |
| --- | --- |
| Desktop engine | **whisper.cpp (MIT) with Whisper weights (MIT), on the computer.** Built to WebAssembly and run in a **hidden, sandboxed dictation engine renderer**, the same kind of process the on-device translation design chose (desktop-on-device-translation §5.2): HTTP, WebSocket and WebTransport refused, WebRTC removed (§4.1), its own partition, model bytes handed in by main after a sha256 check. Default model `base` (multilingual, quantized, about 57 MB *(from memory)*); `small` (about 180 MB *(from memory)*) offered. Phase 0 decides wasm against a native sidecar on measured latency (§3.1). |
| Desktop microphone | Captured **inside the dictation engine renderer**, not the chat window and not the voice helper. **Main owns each session's lifetime** from input events it sees itself (a held Space, a held pointer, one toggle press used up like `take`), enforces the cap and focus loss, and shows a recording indicator the chat window cannot hide (§4.1). The engine's HTTP, WebSocket and WebTransport are refused, but WebRTC is not blocked by CSP or main's filter, so the transcriber runs in a Worker and the capture document deletes `RTCPeerConnection` before anything else loads; a packaged TURN-over-TCP smoke proves it (§4.1). The chat window keeps its "microphone stays denied" rule (`desktop/main/guards.ts:100-109`). The voice helper is not touched. |
| Browser and PWA engine | **An optional STT provider in conchd**, the ADR-021 shape for speech: conchd forwards a clip to an operator-run, self-hosted transcription server over HTTP (stdlib only, no new Go module), keeps nothing, and answers `404 dictation_unavailable` with none configured, **after** authentication and a named capability. Flag-only URL, a server-wide concurrency cap, bounded body and response, ADR-021's outbound rules (§7.1). The browser's Web Speech API only as a **per-person, explicit opt-in** that names the vendor who receives the audio. |
| Android app | The platform's **on-device recognizer** (`SpeechRecognizer.createOnDeviceSpeechRecognizer`, API 31+, no new dependency), once the app has a chat composer. It has none today (§3.3). |
| Rollout | Phase 0 spike → Phase 1 desktop (on-device, Space + button, channel and DM composers) → Phase 2 conchd provider (browser, PWA, mobile browser) → Phase 3 Web Speech opt-in (if Nick wants it) → Phase 4 Android app. §9. |
| Space | In the composer only, empty draft only, no modifiers, not composing. The first press **types its space as normal**; if the key is still held at the threshold (400 ms default), that space is taken back and recording starts. A tap is an ordinary space, IME output included. §5. |
| Talk-key conflict | Space-to-dictate is off, and says why, whenever Space is the talk, mute or deafen key, **or whenever the desktop bindings cannot be read** (fail closed). The dictation binding refuses any voice key. §5.6. |
| Voice while dictating | Dictation never opens, holds or asks the transmit gate. You keep hearing the call. With an **open microphone** in voice, dictation is refused until you mute (one "Mute and dictate" action; never an automatic unmute). **Any change during a clip that makes transmitting possible cancels it**: the gate opening, an unmute, a switch to open mode, joining voice or a call. §4.3. |
| Audio retention | None, anywhere. Audio lives in memory for one clip and is dropped after transcription or cancel; never written to disk, IndexedDB, logs or SQLite. The transcript is kept exactly as typed text is (the draft store). §8. |
| Freeze #2641 | Outside the freeze if Phase 1 changes no file under `voice/`, `web/src/voice/` or `desktop/main/voice/`, and the PTT and share real-path jobs stay green on every dictation PR. Recommend landing it **off by default** until the freeze lifts. §9.6, Q8. |
| New dependencies | Phase 1: a pinned whisper.cpp wasm build and its glue (MIT), Whisper model files (MIT, downloaded on consent), and a pinned Emscripten toolchain *if* the wasm is built in CI (§2.1). Each needs Nick's sign-off. Phases 2–4 add none. §10. |

## 2. Audit: what exists today

### 2.1 Speech-to-text

- **None in this repository.** No STT engine, model, provider seam or wire type exists. A search for `stt`, `speech-to-text`, `SpeechRecognition`, `dictat`, `whisper.cpp`, `onnx` and the model runtimes finds only design text (chat-translation, desktop-on-device-translation, ADR-021) and the RFC issues.
- **"Whisper" in Conch is not Whisper the model.** ADR-005's whispers are audience-scoped messages (`web/src/Composer.tsx:16`, `whisperNotice`), and #1079 (on hold) is about showing who a whisper went to. Nothing about speech. This note says **dictation** throughout to keep the names apart, and settings must never call the model "Whisper" without "speech model" beside it.
- **Daemon's speech crate.** ADR-006 line 13 records that the private `njdaniel/daemon` repository has a speech-to-text crate. It is not a dependency of Conch, and Conch is public: using it would mean extracting it to a public repository first, as `dmn-audio` was (ADR-006 line 32). This note does not assume that; Q9 asks.
- **The provider seam to reuse** is ADR-021's, for translation: an operator-configured HTTP endpoint, a declared `self_hosted`/`hosted` locality shown to members, nothing changes when unset (ADR-021 Decision 1–2; chat-translation.md:57 says #784's speech providers "should reuse ... the same settings shape (URL, key file, locality, limits) and the same locality rule"). §3.2 uses it.

### 2.2 The on-device translation runtime

- **Designed and approved, not built.** desktop-on-device-translation.md (merged in #2853; Nick's decisions 2026-12-13) chooses Bergamot (Marian NMT, wasm) in a hidden, sandboxed engine renderer, with packs downloaded from a constant host only after a consent dialog main draws, sha256- and size-pinned, re-hashed on every load (§4.2, §5.2, §5.3). The ADR-021 amendment is PR #2860, open. On main there is no `desktop/translation/`, no engine host and no `'wasm-unsafe-eval'` anywhere.
- **What dictation can reuse:** not the model (Bergamot translates text; it does not hear), but the **process and supply-chain design**: the `conch-app://engine` host with its own manifest and CSP (§5.3), the hidden `BrowserWindow` with `sandbox: true` and its own in-memory partition, the main ↔ engine `MessagePort` protocol with size limits, the lazy start and idle teardown, the crash budget, and D4's consented, pinned, verified download. Whichever of translation D2 or dictation Phase 1 lands first builds the parameterized engine host; the other adds a second entry. §4.1.
- **What it rules out for the browser:** the translation design pins that conchd's `webCSP` (`internal/server/static.go:31`) never gains `'wasm-unsafe-eval'`, with a Go test (§5.3). So a whisper wasm in the browser `/app/` is ruled out unless Nick reverses that; §3.2 does not propose it.

### 2.3 Microphone capture per client

| Client | Where the microphone is captured | Notes for dictation |
| --- | --- | --- |
| Browser (`/app/`) | `web/src/voice/sdk.ts:445-449` `microphoneOptions` (echo cancellation, noise suppression, AGC on by default), `:475-480` `captureMicrophone` for voice, `:495-503` `captureTest` for the private microphone test (#846, `MicTest.tsx`), all through `livekit-client`'s `createLocalAudioTrack`. Share sound asks `restrictOwnAudio: true` (`:722`). | `captureTest` is the precedent: "a capture that belongs to no room: nothing here connects, publishes or records" (`sdk.ts:482-486`). Dictation's browser capture follows it with plain `getUserMedia`, not the LiveKit helper, so no LiveKit object ever holds the dictation track. |
| Desktop (Electron) | **Not in Chromium.** `guardSession` denies every permission to the chat window; "Microphone and camera stay denied" (`desktop/main/guards.ts:100-123`). Voice audio is the native helper's: PipeWire through `dmn-audio` on Linux (`voice/conch-voice/src/audio_linux.rs`), WASAPI on Windows (`audio_wasapi.rs`). The helper never captures a monitor source (`audio_linux.rs:216-218`). | Dictation needs a new capture path. §4.1 puts it in the engine renderer, so the chat window's denial stands. |
| Android app | `spikes/mobile/android` (shipped as the release APK, `.github/workflows/release.yml:534-539`): `RECORD_AUDIO` in the manifest (`android/app/src/main/AndroidManifest.xml:5`), a foreground service for voice (`ConchVoiceModule.kt`, `VoiceService.kt`) and the LiveKit React Native SDK. | **The app has no chat composer.** Its screens are `SignIn`, `Channels`, `Voice` and `Diagnostics` (`src/app/ui/`). Android dictation waits for a composer. |
| Mobile browser / PWA | The browser path above. | The web composer and its button serve it. |

### 2.4 Space and the talk keys today

- **Browser talk key.** Default `Backquote` (`web/src/voice/keys.ts:4`), kept per tab in `sessionStorage` (`useVoice.ts:37-43`). `useTalkKeys` listens on `window` and **ignores any key whose target is a text field**, repeats and modified keys (`talkKeys.ts:24-26`; `isTyping` at `keys.ts:8-11`). Used by channel voice (`useVoice.ts:670`) and browser calls (`calls/BrowserCallControls.tsx:26`). So in the browser, a talk key never fires while the composer has focus, Space included.
- **Desktop talk key.** Read by the helper itself, **globally and whatever has focus**: the keyboard's event device (`voice/conch-voice/src/keydev.rs`), XInput 2 raw events on the root window under XWayland (`keys_x11.rs:1-27`; "nothing is grabbed"), or Raw Input with `RIDEV_INPUTSINK` on Windows (`keys_windows.rs:896`). The renderer only chooses the binding (`web/src/platform/desktop/evdev.ts`, Space is row `:56`; `saveTalkBinding` in `platform/types.ts:268`) and keeps its label (`web/src/api.ts:3140-3158`). So **on desktop a Space talk key already opens the gate on every space typed into the composer**. That is today's behaviour, and it is why §5.6 switches Space-to-dictate off in that case rather than trying to share the key.
- **What opens the gate.** Only the talk key (push-to-talk) or an onset of sound (open microphone); "No condition clearing, no reconnection, no change of mode and no timer opens it" (`voice/crates/conch-voice-control/src/ptt.rs:10-15`). The gate's forcing reasons are `voice/crates/conch-voice-audio/src/gate.rs:12-27`. The browser's gate is `web/src/voice/gate.ts` (modes `ptt` and `open`, `:12`); the page shuts it on `blur`, `pagehide` and hidden (`useVoice.ts:654-660`).
- **The composer.** `web/src/Composer.tsx`: one `onKeyDown` chain on the textarea (`:598-664`) ending in `key()` (`:351-367`), which already respects IME (`isComposing` or the `composing` ref, `:192`, `:352`, `:364`; composition events `:594-595`). The closest precedent for "a key that means something else only when the draft is empty" is ArrowUp-to-edit-last (`:650`), guarded by `editable && draft === ''`, no popups, not composing and no modifiers. Text insertion uses `insertAt` (`web/src/emoji/emoji.ts:255-259`) and `caretAfter` (`Composer.tsx:183`). The DM composer is a separate component (`web/src/dm/DmComposer.tsx:91-97`).

## 3. Engine options per client

Each option is rated on the axes the issue names. Whisper's quality figures are word error rates on LibriSpeech test-clean from the Whisper paper for the English-only models, about 5.6 % (tiny.en), 4.3 % (base.en) and 3.0 % (small.en) *(from memory)*; real speech at a desk with a game running is worse, and Phase 0 records our own clips.

### 3.1 Desktop

| | **A. whisper.cpp wasm in a sandboxed engine renderer** (recommended, subject to Phase 0) | **B. whisper.cpp native in a new Rust sidecar** (`conch-dictate`, via `whisper-rs`) | **C. Inside the voice helper `conch-voice`** | **D. Chromium's Web Speech API in Electron** | **E. Reuse the translation runtime** |
| --- | --- | --- | --- | --- | --- |
| Quality | Whisper's, same model as B | Whisper's | Whisper's | Google's, if it worked | n/a: Bergamot translates text, it has no speech model |
| Latency, 10 s clip, `base` | about 1–3 s on an 8-core desktop with wasm SIMD and threads *(estimate)*; single-threaded several times slower | about 0.3–1 s on CPU with AVX2 *(estimate)*; faster with Vulkan or CUDA | as B | network round trip | — |
| Model size | `tiny` ~31 MB, `base` ~57 MB, `small` ~180 MB quantized (q5_1) *(from memory)* | same files | same | none | — |
| CPU / GPU | CPU only (WebGPU later, unproven) | CPU; GPU optional, a build flag each | as B, in the voice process | none locally | — |
| Memory | model plus ~100–300 MB working set in its own process *(estimate)* | similar, own process | in the voice process, beside LiveKit | — | — |
| Licence | whisper.cpp MIT, weights MIT | the same plus `whisper-rs` (Unlicense) *(from memory)* | the same | Google's terms | — |
| New dependencies needing sign-off | a pinned wasm build and its JS glue; **if built in CI**, a pinned Emscripten SDK (a new toolchain); model files | `whisper-rs`, `whisper-rs-sys` in `voice/deps-allowlist.txt`; a C++ build of whisper.cpp (CMake) in the pinned toolchain, which touches `scripts/voice-pins.sh`; **a new binary**, so an ADR-006 / ADR-000 D1 amendment | as B, minus the new binary | none | none |
| Privacy | audio stays in a process with `connect-src 'none'` and main's request filter cancelling everything but its own assets; **WebRTC is outside both** (TURN over TCP works under `disable_non_proxied_udp`, translation §5.4), so it is closed by construction instead (§4.1) | audio stays on the computer; the process is unsandboxed, links no network code | audio in the process that **links LiveKit and holds the transmit gate** | audio to Google | — |
| Fit | reuses the engine host, sandbox and download rules Nick approved for translation; same artifact on Linux, Windows and macOS; nothing under `voice/` | fastest; reuses `dmn-audio` and WASAPI capture, which already refuse monitors | **rejected**: it couples dictation to the voice process, its release cycle and the freeze, and loses the property that the dictation process cannot transmit | **rejected**: Electron ships no Google speech key, so `webkitSpeechRecognition` fails with a network error *(from memory)*; even if it worked, it is external | **not applicable**; its infrastructure is reused (§2.2) |

**Why A first.** It keeps the microphone in a process whose HTTP, WebSocket and WebTransport are refused and whose WebRTC is removed by construction (§4.1), it needs no change under `voice/` (so the freeze question is narrow, §9.6), and it is the architecture Nick approved for translation five days ago, so its review, tests and threat rows carry over. **Its risks are real:** whisper.cpp publishes no prebuilt wasm release asset *(from memory)*, so we either build it in CI with a pinned Emscripten (a new toolchain) or vendor a third party's build (a supply-chain question, as `@mkljczk/bergamot-translator` was for translation); and wasm threads need `SharedArrayBuffer`, so the engine document must be cross-origin isolated (COOP/COEP on `conch-app://engine`), which the translation engine does not need. **B is the named fallback**: if Phase 0 measures a 10 s clip at more than 3 s on Nick's PC or 6 s on a 4-core laptop with `base`, B replaces A and Phase 1 becomes a voice-workspace change with its ADR amendment.

### 3.2 Browser and PWA

| | **F. Optional STT provider in conchd** (recommended) | **G. Web Speech API** (opt-in only) | **H. whisper wasm in the browser** |
| --- | --- | --- | --- |
| Where audio goes | to conchd, then to the operator's transcription server; never stored | to the browser vendor: Google for Chrome, Microsoft for Edge, Apple for Safari; Firefox has no recognition by default *(from memory)*. Recent Chrome can recognise on the device for some languages (`processLocally`) *(from memory; Phase 0 checks)* | stays in the tab |
| Quality / latency | the operator's model; a CPU VPS with `base` or `small` about 1–4 s per 10 s clip *(estimate)*, plus upload (16 kHz mono PCM, 320 KB per 10 s) | good, streaming, low latency | as A, slower on phones |
| Dependency-free core | **Yes, because optional**: conchd speaks HTTP with `net/http` and `mime/multipart` (stdlib), links nothing, ships nothing. No provider: the route answers `404 dictation_unavailable` and clients draw the button only for an engine they have. Chat, voice and audit never call it. This is exactly ADR-002's "optional integrations degrade gracefully" and ADR-021 Decision 1, applied to audio. | nothing in conchd | nothing in conchd |
| What the operator runs | any server speaking the OpenAI-compatible `POST /v1/audio/transcriptions` multipart form: whisper.cpp's own `whisper-server`, or faster-whisper based servers *(from memory)*. Conch neither ships nor links it | — | — |
| New dependencies | none in Conch; a wire shape in `pkg/schema` (additive) | none | **ruled out by policy**: needs `'wasm-unsafe-eval'` in `webCSP`, which the translation design pins never to happen (§2.2), and a 57 MB download per browser |
| Privacy | the operator already holds plaintext (ADR-021's threat model); audio is a new kind of data, so the locality rule and an explicit per-person first-use notice apply; a `hosted` provider is refused at start until a later slice, as ADR-021 Q1 did for translation | **external by definition**: needs a per-person opt-in naming the vendor, every time the browser could change it | best |

**Recommendation: F as the browser engine, G as an opt-in the person turns on knowingly** (Q4 asks whether G is wanted at all). F is also what makes the API parity rule hold (ADR-001): any client, the `conch` CLI included, can POST a clip.

### 3.3 Android

- **The app.** `SpeechRecognizer.createOnDeviceSpeechRecognizer` (API 31, which is ADR-016's Android 12 floor) and `isOnDeviceRecognitionAvailable`, behind a small Kotlin module like `ConchVoiceModule.kt`. No new dependency: a platform API. On Pixel devices the on-device service is Google's and may need a language pack downloaded by the OS *(from memory)*. Where on-device recognition is unavailable, the conchd provider (F) is the fallback; the network recognizer (`createSpeechRecognizer`) is external, like G, and only an opt-in.
- **Concurrent capture.** If the person is in a voice session, LiveKit's capture holds the microphone in the app while the recognizer captures in the OS service. Android's concurrent-capture rules decide who is silenced; this is an M-row to test on a real phone, not something to promise.
- **Blocked:** the app has no chat composer (§2.3). Phase 4 starts after it has one.
- **The PWA on Android** uses the web composer: F, or G with Chrome's disclosure.

### 3.4 Rollout in one line

Desktop on-device first (A, B as fallback), then conchd's optional provider for every browser (F), then the Web Speech opt-in if Nick wants it (G), then the Android app's on-device recognizer (§9).

## 4. Microphone lifecycle and isolation from voice

### 4.1 Desktop: a capture of its own, owned by main, in a process with no way out

- **A separate engine.** Main creates the dictation engine as desktop-on-device-translation §5.2 creates the translation engine: a hidden `BrowserWindow`, `sandbox: true`, context isolation, no Node, its own in-memory partition `conch-dictate-<generation>`, a ~20-line preload that only receives a `MessagePort`, CSP `default-src 'none'; script-src 'self' 'wasm-unsafe-eval'; worker-src 'self'; connect-src 'none'; media-src 'none'` and the rest `'none'`, served for host `dictate` only, plus COOP/COEP if threads are used. Its partition's request filter cancels everything but its own assets; `setWebRTCIPHandlingPolicy('disable_non_proxied_udp')` is set as for translation (WebRTC is handled below). It is a separate engine from translation's so that **only the dictation partition ever gets the microphone**.
- **WebRTC, honestly.** The engine is **not** "no network" by CSP and filter alone. Translation's design records that WebRTC (ICE, STUN, TURN) reaches neither the CSP nor main's `onBeforeRequest`, and that TURN over TCP still works under `disable_non_proxied_udp` (desktop-on-device-translation §5.4). Translation accepted that residual for an engine holding text the chat window already had; here the engine would hold live microphone audio, and its partition is granted the microphone, which also changes which local addresses WebRTC would expose. So dictation **closes the gap by construction** rather than accepting it:
  - the whisper wasm and its glue run in a **dedicated Worker**, which has no `RTCPeerConnection`; the Worker receives PCM frames and model bytes over its `MessagePort` and returns text only;
  - the engine document's only script is a minimal capture script, loaded first, whose first statements delete `RTCPeerConnection`, `webkitRTCPeerConnection`, `RTCDataChannel`, `RTCRtpSender` and `RTCRtpReceiver` from `window` before any other code runs; it holds the `getUserMedia` track and an `AudioWorklet` and nothing else;
  - **a packaged smoke test** (as translation's D2) attempts an `RTCPeerConnection` from the engine document and from the Worker against a local STUN and TURN listener over UDP and over TCP, and asserts that both are unavailable and that no packet arrives on either.
  - **What each control is worth.** Deleting the WebRTC classes from `window` only protects code that is not compromised: a compromised script in that document can get fresh ones from an `about:blank` iframe it creates. The **Worker boundary is the real control**: the transcriber, which parses model files and runs native-compiled code, never has a window. So the **Worker leg of the smoke test is the required one**; the document leg is a regression check of the capture script.
  - If Phase 0 finds the deletion cannot be made reliable, §10 Q12 asks Nick to accept the residual again, stated in terms of audio; until he does, Phase 1 does not ship.
- **Main owns the session.** A dictation session exists only while **main** has observed the person's input itself, through the chat window's `input-event`, the source `desktop/main/gestures.ts:7-10` already trusts because a page cannot fake it. `gestures.recent` is **not** used: it passes after any mouse release, Ctrl/Meta chord, Enter or Space in the last 1.5 s (`gestures.ts:20-28`), which is nearly always true while chatting, so a script in the chat window could otherwise record after ordinary typing and send the transcript out over its own network access.
  - **Space path:** main starts a session only while it has seen a non-repeat `Space` keydown with no keyup since, and ends it on the `Space` keyup it sees. The renderer's start request must arrive while that key is down; the renderer can end a session early, never extend it.
  - **Button path:** start only on a pointer-down main has seen in the chat window and not yet released; end on that pointer-up or a pointer cancel.
  - **Toggle path** (a click on the button, or Ctrl+Shift+Space): one such act starts exactly one session and is used up the way `take` is (`gestures.ts:134-137`); the next such act ends it.
  - **Main enforces** the 60 s cap, the chat window losing focus (`blur` on the `BrowserWindow`), sign-out, profile switch and the window closing, whatever the renderer says.
  - **An indicator the chat window cannot hide:** while a session runs, main prefixes the window title with "● Recording · ", sets a taskbar overlay icon on Windows, and switches the tray icon to its recording variant. The composer's own state is a convenience; main's indicator is the one that still holds if the chat window is compromised. **The title is the indicator that must hold**, because a Linux desktop may show no overlay and no tray (COSMIC has neither by default): during a session main calls `preventDefault` on the chat window's `page-title-updated` and keeps setting the prefixed title itself, so a page changing `document.title` cannot remove the prefix.
- **The one permission.** The dictation partition's permission handler answers `media` **yes only when** the request is from the dictation engine's own `webContents`, main frame, `conch-app://dictate/`, `mediaTypes` is exactly `['audio']`, and a main-owned session (above) is active. When the session ends, main tells the engine to stop the track, and destroys the engine's capture document if the track has not reported `ended` within 500 ms. Everything else, video and display capture included, is no. The chat window's handler is unchanged: it still never gets a microphone.
- **The capture.** The engine calls `getUserMedia({ audio: { deviceId, echoCancellation: true, noiseSuppression: true, autoGainControl: true, channelCount: 1 } })`, reads it with an `AudioWorklet` into a Float32 ring at 16 kHz mono, and sends the chat window only a level (one number, 10 per second) and, at the end, text. The device is the person's dictation microphone (default: the system default), chosen from `enumerateDevices` in the engine; a device whose label marks it as a monitor or loopback (`Monitor of …` on PipeWire/Pulse, "Stereo Mix" on Windows) is refused with "That device records your speakers, not your voice." Phase 0 checks whether Chromium lists monitors at all.
- **Lifetime.** The track is started at the hold threshold (§5.2), never before, and stopped at release, cancel, error, a 60 s cap, focus loss, sign-out, profile switch or engine teardown. Stopping the track is what turns off the OS microphone indicator; a test asserts the track's `readyState` is `ended` after every exit path. The engine itself lives on (model loaded) for 5 minutes idle, then is destroyed, as translation's is.
- **Why the voice helper is not used.** It owns the transmit gate and links LiveKit; dictation must not be one bug away from either. The cost is that the helper's monitor refusal and WASAPI handling are not reused (option B would reuse them).

### 4.2 Browser

The composer's dictation hook calls `navigator.mediaDevices.getUserMedia` itself (not `livekit-client`), with the constraints above, reads PCM through an `AudioWorklet` (allowed by `script-src 'self'` as a module from the app's origin; Phase 0 confirms against `webCSP`), and on release encodes 16 kHz mono PCM WAV for the provider (F). Nothing is uploaded before release, so a cancelled clip never leaves the tab. G (Web Speech) captures by itself: Conch cannot choose its device or see its audio, and the disclosure says so.

### 4.3 Coexistence with an active voice session or call

| Situation | What happens | Why |
| --- | --- | --- |
| In voice, push-to-talk, gate shut | Dictation records. You keep hearing the call. Nothing is sent to the room. | The gate opens only on the talk key (`ptt.rs:10-15`); dictation never touches it. |
| Talk key pressed while dictating | **Dictation is cancelled** (nothing inserted, "Dictation stopped: you started talking"), and the talk key works as always. | Talking is real time and the person meant it. The renderer learns of it from the transmit state it already shows; no voice code changes. **Which talk keys can reach this:** on desktop, the helper's global key (§2.4) and its mouse buttons; in the browser, **only the mouse talk key**, because the keyboard talk key never fires while focus is in the composer (`talkKeys.ts:25`). A browser dictation started from the button with focus elsewhere sees the keyboard key too. |
| **Anything during a clip that makes transmitting possible** | **Dictation is cancelled at once**, nothing inserted ("Dictation stopped: your microphone went live in voice"). The triggers: the gate opening for any reason; an unmute (strip button, the desktop's global mute key `desktop/main/voice/mute-key.ts`, or any other client of the same person); a change from push-to-talk to open microphone; joining voice or a call, or a call connecting. | The refusal and the cancel in this table are **not** checked once at start: they are watched for the whole clip. Otherwise an unmute or a mode switch mid-clip would let the room hear the dictated words. The hook subscribes to the voice state it already renders (browser `useVoice`, desktop `NativeVoiceView`) and cancels on the first transition into any of these. If that state cannot be read (no snapshot, helper starting or failed), dictation is refused while a voice session or call exists. |
| In voice, **open microphone**, unmuted | **Dictation is refused**: "Your microphone is open in voice, so the room would hear you dictate." One action, **Mute and dictate**, mutes through the existing mute and starts. Dictation **never unmutes** afterwards; the strip keeps saying you are muted. | In open mode the voice capture transmits whatever it hears; dictating would broadcast the words. Auto-unmuting would be a timer opening the gate, which `ptt.rs` forbids by rule. |
| In voice, muted or deafened | Dictation records. | Nothing transmits. |
| Talk key bound to Space, or bindings unknown | Space-to-dictate is off (§5.6). The button still works. | The helper reads Space globally (§2.4); an unknown binding might be Space. |

**Not recommended for Phase 1:** a new `ShutReason::Dictating` in the helper (it would hold the gate shut while dictating, so a talk-key press would not transmit). It changes `voice/`, falls under the freeze, and cancel-on-talk already gives the safe outcome. Q7 records it as a later option.

### 4.4 Echo and playback exclusion

- **What is never captured:** system or application playback. Dictation asks for an audio *input* device only, refuses monitor and loopback devices (§4.1), and never calls `getDisplayMedia` or any share-sound path.
- **What can still reach the microphone acoustically:** the call's voices from speakers. In the browser, Chromium's echo canceller uses the page's own playback as its reference, so voice played by the same page is cancelled. **On desktop, voice is played by the helper, not by Chromium, so Chromium's canceller has no reference for it** and a speaker setup will put other people's words into the clip. The result only reaches the person's own draft, which they read before sending, so this is a quality problem, not a leak. Phase 1 shows a hint when in voice without headphones is likely ("Other people's voices may be picked up; headphones help"). Q7 asks whether to add "lower call volume while dictating" later.
- **Whisper on silence.** Whisper is known to invent text ("Thank you.") on silence. A clip whose level never crosses a speech threshold is reported "No speech heard" and nothing is sent to the engine; bracketed non-speech tokens (`[BLANK_AUDIO]`, `(music)`) are stripped from results.

## 5. The Space interaction

### 5.1 When Space can start dictation

All of these, checked at the first keydown:

1. The setting "Hold Space to dictate" is on, and a dictation engine is **ready** on this client (§6.1). With no engine, Space is only a space and a one-time hint says where to set dictation up.
2. Focus is in a composer textarea (channel, thread or DM), it is editable (`Composer.tsx:248`), and the draft is **exactly empty** (`draft === ''`, as ArrowUp-to-edit does at `:650`).
3. `event.code === 'Space'`, `!event.repeat`, no Ctrl, Alt, Meta or Shift.
4. Not composing: `!event.nativeEvent.isComposing`, the `composing` ref is false, and `event.key !== 'Process'` (keyCode 229).
5. No suggestion list, mention list, emoji picker or whisper picker is open.
6. Space is not a voice key (§5.6), and no voice rule refuses dictation (§4.3).

### 5.2 Type first, take back on hold

- **Keydown:** nothing is prevented. The browser or the input method types its space as it always does (a full-width space under a Japanese IME, for example). The hook notes "armed", the time, and that the draft was empty.
- **Repeats while armed or recording:** `event.repeat` Space keydowns are `preventDefault`ed, so a held key does not fill the box with spaces before the threshold.
- **Keyup before the threshold:** disarm. The space typed at keydown stays. **A tap is exactly an ordinary space**, IME output included, with nothing synthesized.
- **Threshold reached (400 ms default) while still held:** if the draft is still exactly the one whitespace character that keydown produced and no other input arrived, set the draft back to `''` and start recording. Otherwise (anything else was typed) disarm and do nothing.
- **Keyup while recording:** stop and transcribe.
- **Why a timer and not repeats:** key repeat may be off, and its delay varies (about 500 ms by default on GNOME and Windows *(from memory)*), so counting repeats would make the threshold the OS's. 400 ms is long enough not to catch a deliberate space and short enough to feel immediate; configurable 250–1000 ms.
- **Native undo:** taking the space back goes through `onDraft`, so the textarea's undo stack may lose that one step. Acceptable, and noted in the test plan.

### 5.3 Focus loss and other exits

- `blur` on the textarea, window `blur`, `visibilitychange` to hidden, `pagehide`, a change of channel, thread or DM, sign-out: armed → disarm (the space stays); recording → **cancel** (discard the clip, insert nothing, "Dictation cancelled"). Cancel rather than transcribe, because a keyup that never arrives cannot be told from a release.
- **Escape** while recording or processing cancels.
- **60 s cap** stops and transcribes, with a countdown in the last 10 s.
- A clip shorter than 300 ms is cancelled as "Too short".

### 5.4 IME

Covered by §5.1 rule 4 and by never preventing the first keydown (§5.2): an input method that converts on Space (Japanese, Chinese) is composing at that moment, so dictation does not arm; one that is idle types its own space, which a tap keeps and a hold takes back. The tests run with a composition in progress and with a full-width space.

### 5.5 Accessibility and the button

- **A microphone button** beside the emoji button in both composers, `aria-label="Dictate"`, with `aria-keyshortcuts="Space"` on the textarea only while Space-to-dictate is live.
- **Two ways to use it**, so nobody has to hold: press and hold (pointer, touch, or Space/Enter held on the focused button) records until release; a **click** (press shorter than the threshold) toggles recording on, and a second click or Escape stops it. Screen-reader and switch users get the toggle naturally.
- **A keyboard toggle that is not Space:** Ctrl+Shift+Space (Cmd+Shift+Space on macOS) toggles dictation from the composer whether or not it is empty. Configurable, and refused if it is a voice key.
- **Announcements** in one polite live region: "Recording", "Transcribing", "Inserted 12 words", "Dictation cancelled", each error's sentence. The button's `aria-pressed` reflects recording.
- **Slow keys and sticky keys:** a person who holds keys long could trigger dictation by accident on an empty composer. The setting is per device, the threshold is adjustable, and the first time dictation starts from Space a one-line note says how to turn it off.
- **Touch (PWA, mobile browser):** `pointerdown` starts, `pointerup` stops, `pointercancel` cancels, sliding more than 48 px off the button cancels (shown as "Release to cancel"). The long-press menu and text selection are suppressed on the button. A 44 px target (mobile-browser-layout §2).

### 5.6 Conflicts with voice keys and configuration

- **Conflict rule.** Space-to-dictate is unavailable while Space is the talk, mute or deafen key: in the browser the `sessionStorage` talk key (`useVoice.ts:37-43`); on desktop the helper's bindings, read through the existing key-binding bridge (`saveTalkBinding`, `keyDevices`), mapped back through `evdev.ts`/`windows-keys.ts`. Settings say "Space is your talk key, so it can't also start dictation" and offer the toggle shortcut instead. Binding the talk key to Space while Space-to-dictate is on turns it off and says so.
- **Fail closed.** If the desktop bindings cannot be read (no helper installed or running, `keyDevices` or the binding read fails, a code that maps to no DOM key, a Windows binding the table does not know), Space-to-dictate is **off** and says "Conch can't tell whether Space is your talk key, so hold-Space dictation is off." It comes back on only after a successful read shows Space is none of the voice keys. The button and the toggle shortcut still work. The same holds in the browser if `sessionStorage` cannot be read: `readKey` then answers the default (`useVoice.ts:37-43`), which is not proof, so Space-to-dictate stays off.
- **The dictation binding** may be Space (hold, empty composer only) or another key (hold, any composer state); it refuses any voice key and any key the composer already uses (Enter, Escape, Tab, arrows, the formatting shortcuts at `Composer.tsx:353-361`).
- **Settings** (per device, non-secret preferences like the talk-key label, `api.ts:3140`): Hold Space to dictate (on/off; default in Q6); hold threshold; toggle shortcut; engine (on desktop: on this computer / this server's speech service if offered); model (`base`, `small`); language (automatic, or one fixed language, which is faster and more accurate for short clips); microphone (dictation's own choice, default the system default). Removing the model deletes its files and its consent, as translation packs are removed.
- **Global shortcuts** (dictating while Conch is not focused) are out of scope; on Wayland they would need the portal work of #2659. Phase 1 is in-app only.

## 6. States, errors and insertion

### 6.1 States

| State | Shown | Exit |
| --- | --- | --- |
| Unavailable | no button, Space is a space; Settings explains (no engine, not set up, browser without provider) | set up an engine |
| Needs model (desktop) | button shows "Set up dictation"; pressing it opens main's download dialog (§8.2) | consent and verified download |
| Idle | button | press, click, Space hold |
| Armed | nothing visible (it lasts under 400 ms) | threshold, keyup, any input |
| Starting | button pulses, "Starting microphone…" | track live → Recording; error |
| Recording | red button, level meter, elapsed time, "Release to insert · Esc to cancel"; announced | release → Processing; cancel; cap; error |
| Processing | spinner on the button, "Transcribing…", Cancel; the composer stays editable | text → Inserted; cancel; error; 30 s timeout |
| Inserted | the text in the draft, caret after it; "Inserted 12 words" announced | — |
| Cancelled | "Dictation cancelled" for 3 s; nothing inserted, nothing sent | — |

### 6.2 Errors, each with its sentence

| Error | Sentence | Notes |
| --- | --- | --- |
| Permission denied | "Conch can't use your microphone. Allow it in your browser's site settings." Desktop: "…Allow microphone access for desktop apps in your system's privacy settings." (Windows) | `NotAllowedError`. Never asked again automatically. |
| No microphone | "No microphone found." | `NotFoundError` / empty list |
| Device busy | "Your microphone is in use by another app." | `NotReadableError` |
| Device removed mid-clip | "Microphone disconnected. Nothing was inserted." | track `ended`; the clip is discarded, not half-transcribed |
| Monitor device chosen | "That device records your speakers, not your voice." | §4.1 |
| No engine | "Dictation isn't available here." with a Settings link | browser without provider |
| Engine failed / crashed | "Dictation stopped working. Try again." After three crashes in 10 minutes: off for this run, Settings says why | translation's crash budget |
| Provider unreachable / timeout / 5xx | "The server's speech service didn't answer. Nothing was inserted." | F only; no retry with audio, no fallback to another engine |
| Too long for provider | "That was longer than 60 seconds." | 413 |
| No speech | "No speech heard." | level gate, §4.4 |
| Open microphone in voice | §4.3's sentence and "Mute and dictate" | |

**No silent fallback.** An engine failing never sends the clip to another engine (#784: "No silent remote fallback").

### 6.3 Inserting the text without destroying the draft

- The result is trimmed; a space is added before it if the character before the insertion point is not whitespace, and after it if the next character is a letter or digit.
- **Space path:** the draft was empty, so the text becomes the draft and the caret goes to its end.
- **Button or toggle path:** the insertion point is the caret **at the moment the result arrives**, read from the textarea (`selectionStart`/`selectionEnd`). If there is a selection, the text goes at its **end**, and the selection is not replaced: typed text is never removed by dictation. If focus left the composer, the text goes at the end of the draft.
- Insertion goes through `insertAt` and `caretAfter`, like emoji and mentions (`Composer.tsx:313-329`), so the composer's existing draft-per-target state (`state/drafts.ts`) holds it.
- **Never sent.** No dictation path calls `submit()` or `onSend`. A test asserts it for every exit.
- The person's own typing during Processing is kept; the result is placed by the rule above.

## 7. Engine interface (shape only)

One client-side seam so the composer does not care which engine runs, in `web/src/platform/types.ts` beside `Services`:

```ts
interface DictationEngine {
  readonly kind: 'device' | 'server' | 'browser-vendor';
  readonly disclosure: string;               // §8.3, shown in Settings and at first use
  status(): Promise<'ready' | 'needs-model' | 'unavailable'>;
  start(options: { device?: string; language?: string }): Promise<DictationSession>;
}
interface DictationSession {
  readonly levels: (listener: (rms: number) => void) => () => void;
  stop(): Promise<{ text: string }>;          // transcribe what was heard
  cancel(): void;                             // discard; no text, no upload
}
```

Desktop implements it over new bridge calls checked like every other (`ipc.ts`: sender, frame, origin, generation, schema, size, rate); the browser implements `server` over a new REST route and, if Q4 says yes, `browser-vendor` over Web Speech. The REST route (Phase 2) is additive and goes through the `schema-change` skill: `GET /api/v1/dictation` (is a provider configured, its locality, endpoint, retention statement, limits) and `POST /api/v1/dictation/transcribe` (`audio/wav`, 16 kHz mono PCM16, at most 60 s, optional `language`) → `{ text, language, provider }`. Limits and security rules are §7.1. No audit row per clip for a person (it would put private speech on the audit log, as ADR-021 Decision 4 reasoned for translation), while an agent's use is audited without content (§7.1); provider settings changes are audited as settings.

### 7.1 The conchd provider: security rules

- **Authentication first.** Both routes require an authenticated principal and are checked **before** the provider's presence is revealed: an unauthenticated request gets `401`, never `404 dictation_unavailable`, so outsiders cannot probe whether a server runs a speech service. Then a named capability, **`dictation.transcribe`**, granted by default to members and the operator. **Guests do not have it** (guest audio is not something the operator agreed to process). **Agents follow the member default**: Nick decided on 2026-12-08 that agents are first-class, with the same rights as people, marked and audited, and never a narrowed class, so an agent principal is granted `dictation.transcribe` exactly as a member is. Every agent use is audited and marked as an agent's (an audit row with the principal, the token, the duration and the outcome; never the audio or the text), as other agent actions are. A principal without it gets `403 dictation_not_allowed` and clients draw no button.
- **Limits.** A **server-wide concurrency cap** on calls in flight to the provider (default 2, `--dictation-max-concurrent`); past it, requests get `503 dictation_busy` at once rather than queueing behind a CPU-bound transcriber. A per-principal limit (default 30 clips and 15 minutes of audio a day) **and** a per-token limit (half that), so a leaked token cannot spend a person's whole allowance, and many members or agents each under their own limit still cannot swamp the operator's server. Counters survive a restart, as ADR-021 Decision 7's do.
- **The inbound body.** `http.MaxBytesReader` at 1,920,044 bytes (60 s of 16 kHz mono PCM16 plus a 44-byte header). The body is `audio/wav`, read straight into a bounded buffer. conchd **never** calls `ParseMultipartForm` or `FormFile`: they spill large parts to temporary files, which would break "never to disk". The WAV header is checked: RIFF/WAVE, `fmt ` PCM (format 1), 16 bits, 16,000 Hz, one channel. The duration is computed from the data bytes actually received, never from the header's declared length. Anything else is `415` or `413`. conchd builds the outbound multipart body itself, in memory.
- **The outbound client follows ADR-021's provider-client rules:** its own `http.Client` that follows **no redirect** (`CheckRedirect` returns an error), takes **no proxy from the environment** (`Proxy: nil`), has a total timeout (30 s), caps the response with `io.LimitReader` (64 KiB), and reads only `text` (and `language`) from the JSON; `text` is capped at 8,000 characters. **A provider's error body is never passed to clients or logs**: clients get `502 dictation_failed`, logs get the status code and duration only. The key file's contents never appear in `GET /api/v1/dictation`, errors or logs.
- **The URL is flag-only.** `--dictation-url`, `--dictation-key-file`, `--dictation-locality` and `--dictation-retention` are set at start and cannot be changed at run time through any API, admin console or agent; the admin console row is **read-only** (endpoint, locality, retention). This keeps the route from being an SSRF primitive: an admin principal, agents included, could otherwise point conchd at loopback or a metadata address and read parts of the reply through `text` or an error. If the URL ever becomes editable at run time, that needs its own security design first.
- **Consent is bound to the provider id**, as ADR-021 binds translation's. The provider id is derived from the endpoint, locality and retention statement. A person's consent is stored per provider id, and any change (a new id) asks again. Consent is shown **before the microphone starts**: the first press of the button, or the first Space hold, opens the disclosure instead of recording, and only a press after "Use it" records.

## 8. Privacy

### 8.1 Where audio goes

| Engine | Audio goes to | Kept by Conch | Kept by others |
| --- | --- | --- | --- |
| Desktop on-device (A/B) | nowhere: the engine process, whose HTTP, WebSocket and WebTransport are refused and whose WebRTC is removed (§4.1) | no audio; the ring buffer is zeroed and dropped after stop or cancel | nobody (WebRTC removed, §4.1) |
| conchd provider (F) | conchd (in memory, never to disk, never logged), then the operator's transcription server at the endpoint shown to members | nothing: no row, no file, no log line with audio or text; the request body is read into a bounded buffer and dropped | what the operator's server keeps; the operator states it (`provider_retention`, as ADR-021 Decision 5), shown verbatim |
| Web Speech (G) | the browser vendor | nothing | under the vendor's terms; Conch cannot see or limit it |
| Android on-device | the OS recognition service on the phone | nothing | per the OS; on-device by API contract |

Transcripts enter only the draft, and from then on are **kept exactly as typed text is**: the draft store writes drafts to `sessionStorage` (`web/src/state/drafts.ts:1-5`), which an Electron profile can keep on disk (Session Storage). Nothing else holds the transcript. Diagnostics hold counts and timings (clips, durations, engine latency, errors by code), never audio or text. (`desktop/main` configures no `crashReporter`; if one is ever added, the engine's process is excluded.)

### 8.2 The model download (desktop)

Translation's D4 rules apply unchanged: main alone downloads, from a constant host, `https` only, after a dialog main draws; each file pinned by sha256 and size in a manifest compiled into the app; re-hashed on every load; one download at a time; removable in Settings. **One difference to settle (Q3):** the usual host for whisper.cpp's model files is Hugging Face, whose download URLs **redirect** to a CDN, and translation's rule follows no redirect. The options are pinning the final CDN host (it can change), allowing one redirect to a pinned host list, mirroring the files as release assets of this repository (GitHub also redirects), or bundling `base` in the installer (~57 MB, no third party, every install larger).

Because every file is pinned by sha256 and size, one redirect does not weaken integrity. If Q3 chooses Hugging Face, the rules are:
- the first URL names a **pinned commit**, `https://huggingface.co/<repo>/resolve/<commit-sha>/<file>`, never `main`;
- **at most one redirect**, and only to a host on a pinned list compared by **exact host match** (not a suffix match): `https` only, port 443, no userinfo in the URL, no credentials or cookies sent on either request;
- the consent dialog names **both** hosts (huggingface.co and the CDN host);
- Phase 0 records the hosts the redirect goes to today, and that list is what gets pinned. A change of CDN host is a failed download until a release updates the list.

Dialog text (Hugging Face case): "To dictate on this computer, Conch downloads a 57 MB speech model from Hugging Face (huggingface.co, delivered by ⟨CDN host⟩). They see your IP address and which model, not your voice. After this, dictation works offline."

### 8.3 Disclosure text

- **On this computer:** "Dictation runs on this computer. Your voice is not sent anywhere and is not saved. The text goes into your message box for you to edit; nothing is sent until you send it."
- **This server's speech service (self-hosted):** "When you let go, your recording is sent to this server's speech service at ⟨endpoint⟩, run by your server's operator, to be turned into text. Conch keeps neither the recording nor the text. The operator says: ⟨retention⟩." Shown **before the microphone first starts** for this provider id, with "Use it" / "Not now", and again whenever the provider id changes (§7.1).
- **Browser speech (opt-in):** "Your browser's own speech service turns your voice into text. Your voice leaves this computer and goes to your browser's maker (probably ⟨detected name⟩) under their terms. Conch can't see or control what they keep." The detected name says "probably" because the user agent is unreliable (Brave, Opera, Vivaldi and Samsung Internet report as Chrome). Off until the person turns it on in Settings. The opt-in is stored **per device** and asked again if the detected browser changes.
- **Browser speech on the device** (only if Phase 0 confirms Chrome's `processLocally`): a separate choice with its own text: "Your browser turns your voice into text on this computer, using a speech model it downloads. Conch asks it not to send your voice anywhere." Never chosen silently in place of the opt-in above.

## 9. Phases and acceptance tests

### 9.0 Phase 0: spike (one issue, no production code)

Measure on Nick's PC (Linux, COSMIC, XWayland desktop) and one 4-core laptop, Linux and Windows: whisper.cpp wasm (SIMD; with and without threads under COOP/COEP) against native, `tiny`/`base`/`small` quantized, on 5, 15 and 45 s clips of our own speech in English and two other languages, quiet and with a game running. Record latency, peak memory, CPU and WER. Verify every *(from memory)* figure in this note (sizes, licences, prebuilt wasm, the Hugging Face redirect, Chromium's monitor listing, Electron's Web Speech failure, Chrome `processLocally`). Also check: the glue runs under `script-src 'self' 'wasm-unsafe-eval'; worker-src 'self'` with **no `eval`** (built with `-sDYNAMIC_EXECUTION=0`) and **no `blob:` workers** for pthreads; `crossOriginIsolated` is true on `conch-app://dictate` (the scheme registered as privileged and secure, plus COOP/COEP); the capture script's deletion of WebRTC holds before any other script runs (§4.1); and the Hugging Face redirect hosts (§8.2). If Q2 is (a), the Emscripten SDK is pinned by version and sha256, the way `scripts/voice-pins.sh` pins clang. Output: a short report and the A-or-B decision by the threshold in §3.1.

### 9.1 Phase 1: desktop, on-device

Shared composer UX (`useDictation` hook and `DictateButton` in `web/src/`, used by `Composer.tsx` and `DmComposer.tsx`), the `DictationEngine` seam, the desktop engine host and engine, the model download, Settings. Several issues; the engine host is shared with translation D2.

Acceptance tests:
1. **Draft insertion** (vitest): empty draft → text; text with caret mid-word → inserted with spacing, nothing removed; selection → inserted at its end, selection kept; typing during Processing kept.
2. **Space** (vitest with synthesized key events): tap types one space; hold past threshold takes it back and records; repeats suppressed; Shift/Ctrl/Alt+Space never arm; composition in progress never arms; full-width IME space kept on tap; non-empty draft never arms; suggestion list open never arms.
3. **Cancellation:** Escape, blur, window blur, hidden, target change, sign-out each cancel with nothing inserted and **`onSend` never called** (spy).
4. **Mic lifecycle** (desktop unit + packaged smoke): the track ends on every exit path; no capture before the threshold; the chat window's permission request for `media` is still refused; the dictation partition refuses `video` and display capture; a request from the dictation engine without an active session is refused. **Main-owned session:** a start request from the chat window is refused when main has seen no Space keydown, pointer-down or toggle act (synthetic `dispatchEvent`, `element.click()`, or a start right after ordinary typing and Enter); a session ends on the keyup or pointer-up main sees even if the renderer never asks; one toggle act starts exactly one session; main ends a session at 60 s and on window blur whatever the renderer says; main's indicator (title, overlay, tray) is shown for the whole session, and a `document.title` change from the page during a session does not remove the title prefix. **WebRTC:** the packaged smoke of §4.1 against a local STUN/TURN listener over UDP and TCP, from the engine document and from the Worker: unavailable, and no packet arrives.
5. **No voice leakage:** with a fake helper in a session (`desktop/tests/fixtures/fake-helper.ts`), a full dictation sends no control command to the helper and no transmit report occurs; a talk-key press during dictation cancels it; open microphone refuses dictation, "Mute and dictate" mutes, and nothing ever unmutes. **Mid-clip:** an unmute (strip, global mute key), a switch to open mode, joining voice or a call, and the gate opening each cancel a clip that is already recording, with nothing inserted; voice state that cannot be read during a session or call refuses dictation.
6. **Conflict:** Space as talk, mute or deafen key disables Space-to-dictate with the sentence; binding Space as talk key turns it off. **Fail closed:** no helper, a failed binding read, an unmapped code, or unreadable `sessionStorage` each leave Space-to-dictate off with its sentence, and a tap or hold of Space is only a space.
7. **Permissions and devices:** denied, no device, busy, removed mid-clip, monitor device: each state and sentence; nothing inserted.
8. **Unavailable engine:** no model → Space is a space and the button says "Set up dictation"; corrupt model (hash mismatch) → refused and deleted.
9. **No retention:** after a dictation, there is **no audio** anywhere under `userData` and **no transcript outside the draft store** (Session Storage) and the preferences file; logs contain no transcript (grep test on a known phrase).
10. **Accessibility:** button label, `aria-pressed`, toggle by click and by keyboard, live-region announcements (Playwright, axe clean).
11. **Real path, by hand on Nick's machine:** hold Space, say a sentence, release, the sentence is in the box, not sent; same in a DM; same while in a push-to-talk voice channel with someone else listening, who hears nothing. While in voice, start and stop dictation several times on **Linux and Windows** and confirm the helper's capture and playback are unaffected: no Windows communications ducking of other audio, no change of input or output device, no gap in what the listener hears.

### 9.2 Phase 2: conchd optional provider (browser, PWA, mobile browser)

Schema (additive, `schema-change` skill), the provider adapter (OpenAI-compatible multipart, stdlib), flags (`--dictation-url`, `--dictation-locality`, `--dictation-key-file`, `--dictation-retention`, limits), admin console row, browser engine over the route, touch behaviour. Every rule of §7.1 is part of this phase. Tests: unauthenticated → 401 whether or not a provider is configured; guest → 403; an agent token with the member default → allowed, with an audit row marked as an agent's that holds no audio or text; no provider → 404 and no button; provider down → error sentence, chat unaffected; body over 60 s → 413; no file written and no log line containing audio or the transcript (Go test with a fake provider); `hosted` refused at start; per-principal and per-token limits; concurrency cap → 503 at once; a 3xx from the provider is a failure and is not followed; a proxy set in the environment is not used; an oversized provider response is cut off and fails; a provider error body never appears in the response or the log; a WAV with the wrong rate, width or channels → 415, and a header that lies about its length gets its duration from the bytes; no temporary file is created (the test points `TMPDIR` at an empty directory and checks it stays empty); no route changes `--dictation-url`; consent is asked again when the provider id changes; a Playwright test on a phone viewport for hold, slide-to-cancel and toggle; the `conch` CLI can transcribe a WAV through the API (parity).

### 9.3 Phase 3: Web Speech opt-in (only if Q4 says yes)

Off by default, Settings toggle with the disclosure, the vendor named as "your browser's maker (probably …)", the opt-in stored per device and asked again if the detected browser changes; Chrome's on-device mode, if Phase 0 confirms it, as a separate choice. Tests: never used without the toggle; disclosure shown before first use.

### 9.4 Phase 4: Android app

After the app has a composer: a Kotlin module over the on-device recognizer, the same button, F as fallback. Real-phone rows: on-device availability, a voice session running while dictating, background and interruption.

### 9.5 Later

Dictate-then-translate (dictation's text through the device translation engine before insertion), streaming partial text while held, a `Dictating` shut reason in the helper (Q7), global shortcuts.

### 9.6 The voice and streaming freeze (#2641)

The freeze pauses **new voice and streaming features** "until push-to-talk and share pass real-path tests". Dictation sends no audio to anyone and changes no voice behaviour, but it does capture the microphone on the same machine and must reason about the talk key.

**Recommendation:** treat dictation as **outside the freeze** on three conditions, and land it **off by default** until Nick lifts the freeze:

1. No Phase 1 PR changes a file under `voice/`, `web/src/voice/` or `desktop/main/voice/`. Dictation only *reads* the talk-key binding and the transmit/mute state through existing exports. **What is allowed if an observable is missing:** a read-only export (a selector or subscription returning state that is already computed, with no new behaviour) added to `web/src/voice/` or `desktop/main/voice/` in its own small PR, labelled as such and reviewed against the freeze. Nothing that changes when the gate opens, what is captured or what is sent.
2. Every dictation PR runs the push-to-talk and share real-path jobs (#2638, #2639), and a failure there blocks it.
3. Option B (native sidecar in the voice workspace) and the helper `Dictating` reason are **inside** the freeze and wait for it.

Phase 0 and this design are unaffected either way.

## 10. Questions for Nick

1. **Engine for the desktop: whisper.cpp with Whisper weights, on the computer, wasm in a sandboxed engine renderer, with a native Rust sidecar as the fallback Phase 0 may pick.** Recommendation: yes. *(Sign-off: a new pinned engine artifact, MIT.)*
2. **How the wasm is obtained.** (a) Build it in CI from a pinned whisper.cpp revision with a pinned Emscripten SDK (a new toolchain, reproducible, more CI work), or (b) vendor a third party's prebuilt build, pinned by hash. Recommendation: (a), for the same reason translation chose Firefox's build over a single-maintainer fork. *(Sign-off: Emscripten as a pinned build tool.)*
3. **Where the model comes from.** (a) Hugging Face after consent, with one redirect allowed to a pinned host list; (b) mirrored as release assets of this repository; (c) bundled `base` in the installer (~57 MB larger); (d) conchd serves it (an operator mirror). Recommendation: (a) now, under §8.2's rules (a pinned commit, one redirect to an exact-match pinned host, both hosts named), and (d) as translation's D10 follow-up for both. *(Sign-off: the model files, MIT, and the download hosts.)*
4. **Web Speech in browsers as an explicit, per-person opt-in that names the vendor.** Recommendation: yes but last (Phase 3), since it is the only path where audio goes to a third party the operator did not choose; drop it if you would rather browsers have dictation only through a server provider.
5. **An optional STT provider in conchd** (operator-run, self-hosted, OpenAI-compatible transcription API, stdlib only, nothing kept), and **does it need its own ADR** like ADR-021? Recommendation: yes to the provider, and yes to a short ADR (next free number, its own PR) recording the local-first rule, the locality rule for audio and no retention; `hosted` refused at start until a later slice.
6. **Default of "Hold Space to dictate".** Recommendation: on, but only once an engine is ready on that device (until then Space is just a space and a one-time hint points to Settings), and off until the freeze lifts (Q8).
7. **Voice while dictating.** Recommendation: you keep hearing the call; a talk-key press cancels dictation; open microphone refuses dictation with "Mute and dictate" and never auto-unmutes. Later options to approve or drop: lowering call volume while dictating, and a `Dictating` shut reason in the helper.
8. **The freeze.** Recommendation: dictation is outside #2641 under §9.6's three conditions, merged off by default until you lift the freeze. Say if you would rather it wait entirely.
9. **Daemon's speech crate.** It is in a private repository and is not assumed here. Recommendation: leave it out; if you want it considered as engine B's base, that is an extraction decision like `dmn-audio`'s, and yours.
10. **Default model and language.** Recommendation: `base` multilingual with automatic language, `small` offered for better accuracy at about three times the size, one fixed language selectable for speed. Revisit after Phase 0's numbers.
11. **Clip limit.** Recommendation: 60 s per clip on every engine, with a countdown in the last 10 s.
12. **Only if Phase 0 cannot close WebRTC in the engine (§4.1):** do you accept that a compromised dictation engine could send live microphone audio over TURN over TCP to a server it names, while a session runs? Recommendation: **no**. Fall back to engine B (a native sidecar that links no WebRTC) instead.
13. **The conchd provider's capability:** `dictation.transcribe` for members, agents and the operator by default (agents per your 2026-12-08 decision that they are first-class, never a narrowed class, with every agent use audited and marked), never for guests (§7.1). Recommendation: yes.
