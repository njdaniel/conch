# Design: push-to-dictate in the chat composer

- **Status:** Proposed for Nick's review, issue [#2625](https://github.com/njdaniel/conch/issues/2625). This is a design only: it authorizes no code, no dependency, no schema change and no ADR text. §10 lists what Nick decides, each with a recommendation.
- **Owner direction (Nick, 2026-12-14, on #2625):** Claude Code-style **hold Space to dictate** when the composer is empty. Release transcribes into the editable draft and never sends. Configurable; ordinary spaces, IME and accessibility preserved; no conflict with voice push-to-talk, and another binding offered when Space is taken. A hold-to-dictate microphone button on mobile and the PWA. Desktop first, mobile after, translation integration later. Normal pace and review gates; Dec 19 is not a deadline.
- **Builds on:** [ADR-002](../adr/ADR-002-single-binary-sqlite.md) (optional integrations degrade gracefully), [ADR-001](../adr/ADR-001-mcp-native-architecture.md) (API first), [ADR-006](../adr/ADR-006-rust-voice-client.md) (the Rust voice helper), [ADR-007](../adr/ADR-007-client-interfaces.md) (web and Electron), [ADR-016](../adr/ADR-016-mobile-app.md) (the phone app), [ADR-021](../adr/ADR-021-optional-translation-providers.md) and its open amendment PR #2860 (provider seam, locality, on-device translation), [chat-translation.md](chat-translation.md) §2.3 (the provider seam #784 is told to reuse), [desktop-on-device-translation.md](desktop-on-device-translation.md) §4–§5 (the sandboxed engine renderer and consented, pinned model downloads).
- **Related, context only:** #784 (optional speech providers, planning), #786 (translated captions), #672 (distributed AI RFC), #2641 (voice and streaming freeze). None has produced STT code.
- **Current-code baseline:** main `1914b6f9`, read 2026-12-14. Facts below cite file:line at that revision. Figures marked *(estimate)* or *(from memory)* were not measured or fetched for this note; Phase 0 (§9) measures or verifies each one before anything is pinned.

## 1. Decisions in one page

| Question | Recommendation |
| --- | --- |
| Desktop engine | **whisper.cpp (MIT) with Whisper weights (MIT), on the computer.** Built to WebAssembly and run in a **hidden, sandboxed dictation engine renderer**, the same kind of process the on-device translation design chose (desktop-on-device-translation §5.2): no network, its own partition, model bytes handed in by main after a sha256 check. Default model `base` (multilingual, quantized, about 57 MB *(from memory)*); `small` (about 180 MB *(from memory)*) offered. Phase 0 decides wasm against a native sidecar on measured latency (§2.1). |
| Desktop microphone | Captured **inside the dictation engine renderer**, not the chat window and not the voice helper. The engine has no network, so captured audio has nowhere to go but the transcriber. The chat window keeps its "microphone stays denied" rule (`desktop/main/guards.ts:100-109`). The voice helper is not touched. |
| Browser and PWA engine | **An optional STT provider in conchd**, the ADR-021 shape for speech: conchd forwards a clip to an operator-run, self-hosted transcription server over HTTP (stdlib only, no new Go module), keeps nothing, and answers `404 dictation_unavailable` with none configured. The browser's Web Speech API only as a **per-person, explicit opt-in** that names the vendor who receives the audio. |
| Android app | The platform's **on-device recognizer** (`SpeechRecognizer.createOnDeviceSpeechRecognizer`, API 31+, no new dependency), once the app has a chat composer. It has none today (§3.3). |
| Rollout | Phase 0 spike → Phase 1 desktop (on-device, Space + button, channel and DM composers) → Phase 2 conchd provider (browser, PWA, mobile browser) → Phase 3 Web Speech opt-in (if Nick wants it) → Phase 4 Android app. §9. |
| Space | In the composer only, empty draft only, no modifiers, not composing. The first press **types its space as normal**; if the key is still held at the threshold (400 ms default), that space is taken back and recording starts. A tap is an ordinary space, IME output included. §5. |
| Talk-key conflict | Space-to-dictate is off, and says why, whenever Space is the talk, mute or deafen key. The dictation binding refuses any voice key. §5.6. |
| Voice while dictating | Dictation never opens, holds or asks the transmit gate. You keep hearing the call. A talk-key press **cancels** dictation and talks. With an **open microphone** in voice, dictation is refused until you mute (one "Mute and dictate" action; never an automatic unmute). §6.3. |
| Audio retention | None, anywhere. Audio lives in memory for one clip and is dropped after transcription or cancel; never written to disk, IndexedDB, logs, crash reports or SQLite. §8. |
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
| Privacy | audio stays in a process with `connect-src 'none'` and main's request filter cancelling everything but its own assets | audio stays on the computer; the process is unsandboxed, links no network code | audio in the process that **links LiveKit and holds the transmit gate** | audio to Google | — |
| Fit | reuses the engine host, sandbox and download rules Nick approved for translation; same artifact on Linux, Windows and macOS; nothing under `voice/` | fastest; reuses `dmn-audio` and WASAPI capture, which already refuse monitors | **rejected**: it couples dictation to the voice process, its release cycle and the freeze, and loses the property that the dictation process cannot transmit | **rejected**: Electron ships no Google speech key, so `webkitSpeechRecognition` fails with a network error *(from memory)*; even if it worked, it is external | **not applicable**; its infrastructure is reused (§2.2) |

**Why A first.** It keeps the microphone in a process that can reach nothing (§4.1), it needs no change under `voice/` (so the freeze question is narrow, §9.6), and it is the architecture Nick approved for translation five days ago, so its review, tests and threat rows carry over. **Its risks are real:** whisper.cpp publishes no prebuilt wasm release asset *(from memory)*, so we either build it in CI with a pinned Emscripten (a new toolchain) or vendor a third party's build (a supply-chain question, as `@mkljczk/bergamot-translator` was for translation); and wasm threads need `SharedArrayBuffer`, so the engine document must be cross-origin isolated (COOP/COEP on `conch-app://engine`), which the translation engine does not need. **B is the named fallback**: if Phase 0 measures a 10 s clip at more than 3 s on Nick's PC or 6 s on a 4-core laptop with `base`, B replaces A and Phase 1 becomes a voice-workspace change with its ADR amendment.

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

### 4.1 Desktop: a capture of its own, in a process that cannot send

- **A separate engine.** Main creates the dictation engine as desktop-on-device-translation §5.2 creates the translation engine: a hidden `BrowserWindow`, `sandbox: true`, context isolation, no Node, its own in-memory partition `conch-dictate-<generation>`, a ~20-line preload that only receives a `MessagePort`, CSP `default-src 'none'; script-src 'self' 'wasm-unsafe-eval'; worker-src 'self'; connect-src 'none'; media-src 'none'` and the rest `'none'`, served for host `dictate` only, plus COOP/COEP if threads are used. Its partition's request filter cancels everything but its own assets; `setWebRTCIPHandlingPolicy('disable_non_proxied_udp')` as for translation, and WebRTC's residual is recorded the same way (that design's §5.4). It is a separate engine from translation's so that **only the dictation partition ever gets the microphone**.
- **The one permission.** The dictation partition's permission handler answers `media` **yes only when** the request is from the dictation engine's own `webContents`, main frame, `conch-app://dictate/`, `mediaTypes` is exactly `['audio']`, and main holds an active dictation session that the chat window started within a recent gesture (the pattern of the clipboard rule, `clipboardWriteAllowed` at `guards.ts:89-99`, `gestures.recent`). Everything else, video and display capture included, is no. The chat window's handler is unchanged: it still never gets a microphone.
- **The capture.** The engine calls `getUserMedia({ audio: { deviceId, echoCancellation: true, noiseSuppression: true, autoGainControl: true, channelCount: 1 } })`, reads it with an `AudioWorklet` into a Float32 ring at 16 kHz mono, and sends the chat window only a level (one number, 10 per second) and, at the end, text. The device is the person's dictation microphone (default: the system default), chosen from `enumerateDevices` in the engine; a device whose label marks it as a monitor or loopback (`Monitor of …` on PipeWire/Pulse, "Stereo Mix" on Windows) is refused with "That device records your speakers, not your voice." Phase 0 checks whether Chromium lists monitors at all.
- **Lifetime.** The track is started at the hold threshold (§5.2), never before, and stopped at release, cancel, error, a 60 s cap, focus loss, sign-out, profile switch or engine teardown. Stopping the track is what turns off the OS microphone indicator; a test asserts the track's `readyState` is `ended` after every exit path. The engine itself lives on (model loaded) for 5 minutes idle, then is destroyed, as translation's is.
- **Why the voice helper is not used.** It owns the transmit gate and links LiveKit; dictation must not be one bug away from either. The cost is that the helper's monitor refusal and WASAPI handling are not reused (option B would reuse them).

### 4.2 Browser

The composer's dictation hook calls `navigator.mediaDevices.getUserMedia` itself (not `livekit-client`), with the constraints above, reads PCM through an `AudioWorklet` (allowed by `script-src 'self'` as a module from the app's origin; Phase 0 confirms against `webCSP`), and on release encodes 16 kHz mono PCM WAV for the provider (F). Nothing is uploaded before release, so a cancelled clip never leaves the tab. G (Web Speech) captures by itself: Conch cannot choose its device or see its audio, and the disclosure says so.

### 4.3 Coexistence with an active voice session or call

| Situation | What happens | Why |
| --- | --- | --- |
| In voice, push-to-talk, gate shut | Dictation records. You keep hearing the call. Nothing is sent to the room. | The gate opens only on the talk key (`ptt.rs:10-15`); dictation never touches it. |
| Talk key pressed while dictating | **Dictation is cancelled** (nothing inserted, "Dictation stopped: you started talking"), and the talk key works as always. | Talking is real time and the person meant it. The renderer learns of it from the transmit state it already shows; no voice code changes. |
| In voice, **open microphone**, unmuted | **Dictation is refused**: "Your microphone is open in voice, so the room would hear you dictate." One action, **Mute and dictate**, mutes through the existing mute and starts. Dictation **never unmutes** afterwards; the strip keeps saying you are muted. | In open mode the voice capture transmits whatever it hears; dictating would broadcast the words. Auto-unmuting would be a timer opening the gate, which `ptt.rs` forbids by rule. |
| In voice, muted or deafened | Dictation records. | Nothing transmits. |
| Starting voice or a call while dictating | Dictation is cancelled first. | One microphone story at a time. |
| Talk key bound to Space | Space-to-dictate is off (§5.6). The button still works. | The helper reads Space globally (§2.4). |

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

Desktop implements it over new bridge calls checked like every other (`ipc.ts`: sender, frame, origin, generation, schema, size, rate); the browser implements `server` over a new REST route and, if Q4 says yes, `browser-vendor` over Web Speech. The REST route (Phase 2) is additive and goes through the `schema-change` skill: `GET /api/v1/dictation` (is a provider configured, its locality, endpoint, retention statement, limits) and `POST /api/v1/dictation/transcribe` (`audio/wav`, 16 kHz mono PCM16, at most 60 s, optional `language`) → `{ text, language, provider }`. Rate-limited per person. No audit row per clip (it would put private speech on the audit log, as ADR-021 Decision 4 reasoned for translation); provider settings changes are audited as settings.

## 8. Privacy

### 8.1 Where audio goes

| Engine | Audio goes to | Kept by Conch | Kept by others |
| --- | --- | --- | --- |
| Desktop on-device (A/B) | nowhere: the engine process, which cannot reach the network | nothing; the ring buffer is zeroed and dropped after stop or cancel | nobody |
| conchd provider (F) | conchd (in memory, never to disk, never logged), then the operator's transcription server at the endpoint shown to members | nothing: no row, no file, no log line with audio or text; the request body is read into a bounded buffer and dropped | what the operator's server keeps; the operator states it (`provider_retention`, as ADR-021 Decision 5), shown verbatim |
| Web Speech (G) | the browser vendor | nothing | under the vendor's terms; Conch cannot see or limit it |
| Android on-device | the OS recognition service on the phone | nothing | per the OS; on-device by API contract |

Transcripts enter only the draft. Diagnostics hold counts and timings (clips, durations, engine latency, errors by code), never audio or text. Crash reports exclude the engine's memory.

### 8.2 The model download (desktop)

Translation's D4 rules apply unchanged: main alone downloads, from a constant host, `https` only, after a dialog main draws; each file pinned by sha256 and size in a manifest compiled into the app; re-hashed on every load; one download at a time; removable in Settings. **One difference to settle (Q3):** the usual host for whisper.cpp's model files is Hugging Face, whose download URLs **redirect** to a CDN, and translation's rule follows no redirect. The options are pinning the final CDN host (it can change), allowing one redirect to a pinned host list, mirroring the files as release assets of this repository (GitHub also redirects), or bundling `base` in the installer (~57 MB, no third party, every install larger).

Dialog text (Hugging Face case): "To dictate on this computer, Conch downloads a 57 MB speech model from Hugging Face (huggingface.co). Hugging Face sees your IP address and which model, not your voice. After this, dictation works offline."

### 8.3 Disclosure text

- **On this computer:** "Dictation runs on this computer. Your voice is not sent anywhere and is not saved. The text goes into your message box for you to edit; nothing is sent until you send it."
- **This server's speech service (self-hosted):** "When you let go, your recording is sent to this server's speech service at ⟨endpoint⟩, run by your server's operator, to be turned into text. Conch keeps neither the recording nor the text. The operator says: ⟨retention⟩." Shown at first use with "Use it" / "Not now".
- **Browser speech (opt-in):** "Your browser's own speech service turns your voice into text. In Chrome that is Google, in Edge Microsoft, in Safari Apple. Your voice leaves this computer and goes to them under their terms. Conch can't see or control what they keep." Off until the person turns it on in Settings; shown again if the browser changes.

## 9. Phases and acceptance tests

### 9.0 Phase 0: spike (one issue, no production code)

Measure on Nick's PC (Linux, COSMIC, XWayland desktop) and one 4-core laptop, Linux and Windows: whisper.cpp wasm (SIMD; with and without threads under COOP/COEP) against native, `tiny`/`base`/`small` quantized, on 5, 15 and 45 s clips of our own speech in English and two other languages, quiet and with a game running. Record latency, peak memory, CPU and WER. Verify every *(from memory)* figure in this note (sizes, licences, prebuilt wasm, the Hugging Face redirect, Chromium's monitor listing, Electron's Web Speech failure, Chrome `processLocally`). Output: a short report and the A-or-B decision by the threshold in §3.1.

### 9.1 Phase 1: desktop, on-device

Shared composer UX (`useDictation` hook and `DictateButton` in `web/src/`, used by `Composer.tsx` and `DmComposer.tsx`), the `DictationEngine` seam, the desktop engine host and engine, the model download, Settings. Several issues; the engine host is shared with translation D2.

Acceptance tests:
1. **Draft insertion** (vitest): empty draft → text; text with caret mid-word → inserted with spacing, nothing removed; selection → inserted at its end, selection kept; typing during Processing kept.
2. **Space** (vitest with synthesized key events): tap types one space; hold past threshold takes it back and records; repeats suppressed; Shift/Ctrl/Alt+Space never arm; composition in progress never arms; full-width IME space kept on tap; non-empty draft never arms; suggestion list open never arms.
3. **Cancellation:** Escape, blur, window blur, hidden, target change, sign-out each cancel with nothing inserted and **`onSend` never called** (spy).
4. **Mic lifecycle** (desktop unit + packaged smoke): the track ends on every exit path; no capture before the threshold; the chat window's permission request for `media` is still refused; the dictation partition refuses `video` and display capture; a request from the dictation engine without an active session is refused.
5. **No voice leakage:** with a fake helper in a session (`desktop/tests/fixtures/fake-helper.ts`), a full dictation sends no control command to the helper and no transmit report occurs; a talk-key press during dictation cancels it; open microphone refuses dictation, "Mute and dictate" mutes, and nothing ever unmutes.
6. **Conflict:** Space as talk, mute or deafen key disables Space-to-dictate with the sentence; binding Space as talk key turns it off.
7. **Permissions and devices:** denied, no device, busy, removed mid-clip, monitor device: each state and sentence; nothing inserted.
8. **Unavailable engine:** no model → Space is a space and the button says "Set up dictation"; corrupt model (hash mismatch) → refused and deleted.
9. **No retention:** after a dictation, no file under `userData` changed except preferences; logs contain no transcript (grep test on a known phrase).
10. **Accessibility:** button label, `aria-pressed`, toggle by click and by keyboard, live-region announcements (Playwright, axe clean).
11. **Real path, by hand on Nick's machine:** hold Space, say a sentence, release, the sentence is in the box, not sent; same in a DM; same while in a push-to-talk voice channel with someone else listening, who hears nothing.

### 9.2 Phase 2: conchd optional provider (browser, PWA, mobile browser)

Schema (additive, `schema-change` skill), the provider adapter (OpenAI-compatible multipart, stdlib), flags (`--dictation-url`, `--dictation-locality`, `--dictation-key-file`, `--dictation-retention`, limits), admin console row, browser engine over the route, touch behaviour. Tests: no provider → 404 and no button; provider down → error sentence, chat unaffected; body over 60 s → 413; no file written and no log line containing audio or the transcript (Go test with a fake provider); `hosted` refused at start; per-person rate limit; a Playwright test on a phone viewport for hold, slide-to-cancel and toggle; the `conch` CLI can transcribe a WAV through the API (parity).

### 9.3 Phase 3: Web Speech opt-in (only if Q4 says yes)

Off by default, Settings toggle with the disclosure, vendor named by detected browser, re-asked if the browser changes. Tests: never used without the toggle; disclosure shown before first use.

### 9.4 Phase 4: Android app

After the app has a composer: a Kotlin module over the on-device recognizer, the same button, F as fallback. Real-phone rows: on-device availability, a voice session running while dictating, background and interruption.

### 9.5 Later

Dictate-then-translate (dictation's text through the device translation engine before insertion), streaming partial text while held, a `Dictating` shut reason in the helper (Q7), global shortcuts.

### 9.6 The voice and streaming freeze (#2641)

The freeze pauses **new voice and streaming features** "until push-to-talk and share pass real-path tests". Dictation sends no audio to anyone and changes no voice behaviour, but it does capture the microphone on the same machine and must reason about the talk key.

**Recommendation:** treat dictation as **outside the freeze** on three conditions, and land it **off by default** until Nick lifts the freeze:

1. No Phase 1 PR changes a file under `voice/`, `web/src/voice/` or `desktop/main/voice/`. Dictation only *reads* the talk-key binding and the transmit/mute state through existing exports.
2. Every dictation PR runs the push-to-talk and share real-path jobs (#2638, #2639), and a failure there blocks it.
3. Option B (native sidecar in the voice workspace) and the helper `Dictating` reason are **inside** the freeze and wait for it.

Phase 0 and this design are unaffected either way.

## 10. Questions for Nick

1. **Engine for the desktop: whisper.cpp with Whisper weights, on the computer, wasm in a sandboxed engine renderer, with a native Rust sidecar as the fallback Phase 0 may pick.** Recommendation: yes. *(Sign-off: a new pinned engine artifact, MIT.)*
2. **How the wasm is obtained.** (a) Build it in CI from a pinned whisper.cpp revision with a pinned Emscripten SDK (a new toolchain, reproducible, more CI work), or (b) vendor a third party's prebuilt build, pinned by hash. Recommendation: (a), for the same reason translation chose Firefox's build over a single-maintainer fork. *(Sign-off: Emscripten as a pinned build tool.)*
3. **Where the model comes from.** (a) Hugging Face after consent, with one redirect allowed to a pinned host list; (b) mirrored as release assets of this repository; (c) bundled `base` in the installer (~57 MB larger); (d) conchd serves it (an operator mirror). Recommendation: (a) now, (d) as translation's D10 follow-up for both. *(Sign-off: the model files, MIT, and the download host.)*
4. **Web Speech in browsers as an explicit, per-person opt-in that names the vendor.** Recommendation: yes but last (Phase 3), since it is the only path where audio goes to a third party the operator did not choose; drop it if you would rather browsers have dictation only through a server provider.
5. **An optional STT provider in conchd** (operator-run, self-hosted, OpenAI-compatible transcription API, stdlib only, nothing kept), and **does it need its own ADR** like ADR-021? Recommendation: yes to the provider, and yes to a short ADR (next free number, its own PR) recording the local-first rule, the locality rule for audio and no retention; `hosted` refused at start until a later slice.
6. **Default of "Hold Space to dictate".** Recommendation: on, but only once an engine is ready on that device (until then Space is just a space and a one-time hint points to Settings), and off until the freeze lifts (Q8).
7. **Voice while dictating.** Recommendation: you keep hearing the call; a talk-key press cancels dictation; open microphone refuses dictation with "Mute and dictate" and never auto-unmutes. Later options to approve or drop: lowering call volume while dictating, and a `Dictating` shut reason in the helper.
8. **The freeze.** Recommendation: dictation is outside #2641 under §9.6's three conditions, merged off by default until you lift the freeze. Say if you would rather it wait entirely.
9. **Daemon's speech crate.** It is in a private repository and is not assumed here. Recommendation: leave it out; if you want it considered as engine B's base, that is an extraction decision like `dmn-audio`'s, and yours.
10. **Default model and language.** Recommendation: `base` multilingual with automatic language, `small` offered for better accuracy at about three times the size, one fixed language selectable for speed. Revisit after Phase 0's numbers.
11. **Clip limit.** Recommendation: 60 s per clip on every engine, with a countdown in the last 10 s.
