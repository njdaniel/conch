# Design: on-device message translation in the desktop app

- **Status:** Decision record for issue [#2842](https://github.com/njdaniel/conch/issues/2842), step 1 (research). Nick decided on 2026-12-13 that on-device translation in the desktop app is a real feature, alongside the server plan (T2/T3 continue). On the same day he approved every sign-off item and decided the open questions (§11, Decisions (2026-12-13)). §10 is the issue plan for step 2.
- **Builds on:** [chat-translation.md](chat-translation.md) (the server design; §2.1 option (b), §3, §4.2, §4.5, §6, §8, §10 T9), [ADR-021](../adr/ADR-021-optional-translation-providers.md) (optional providers, the remote-processing rule), [ADR-007](../adr/ADR-007-client-interfaces.md) (web and Electron), [linux-desktop.md](linux-desktop.md) §3 and §4 (the `conch-app:` origin, CSP, sandboxed renderer, main as the only network client, IPC checks).
- **Code read:** `desktop/main/csp.ts`, `desktop/main/scheme.ts`, `desktop/main/window.ts`, `desktop/main/guards.ts`, `desktop/preload/index.ts`, `web/src/platform/`, `internal/server/static.go` (`webCSP`), `pkg/schema/translation.go` and `vocabularies.go`.
- **Facts checked on 2026-12-13.** Each one gives its source in §12. Where a figure is an estimate rather than a measurement, it is marked as one, and D2 measures it.

## 1. Decision in one page

| Question | Answer |
| --- | --- |
| Engine | **Bergamot** (Marian NMT compiled to WebAssembly), the **exact build Firefox ships**: `bergamot-translator` **v0.6.0+eea6e5a8**, built from [mozilla/translations](https://github.com/mozilla/translations) `inference/`, licensed **MPL-2.0**. The wasm is 4,960,506 bytes, sha256 `a3a89d9ad0a4ed8f27bf3e403701b23f5709816f6376438503f2fa5b0182c2dc` (Remote Settings `translations-wasm` record "3.0", Firefox 141+). Its glue `bergamot-translator.js` comes from the same revision. Both are **vendored by a pinned fetch script, not taken from npm** (§2). |
| Not chosen | npm `@browsermt/bergamot-translator` 0.4.9 has not been published since 2022-10-03. `@mkljczk/bergamot-translator` 0.4.16 is a fork with one maintainer. Chromium's built-in `Translator` and `LanguageDetector` are not available in Electron: Electron declines Chrome's models "for legal reasons" ([electron#48567](https://github.com/electron/electron/issues/48567), open). Transformers.js with Opus-MT pulls in a native dependency tree and larger models. |
| Models | Mozilla's Firefox Translations models, **MPL-2.0**. There are 109 released directions, every one with English on one side. Each direction is about 36–37 MB (`base-memory`), and CJK directions are 50–70 MB. Any pair without English pivots through English, which takes two models. All eight languages asked about exist in both directions (§3). |
| Delivery | **Downloaded on demand by main, from Mozilla's attachments CDN (`firefox-settings-attachments.cdn.mozilla.net`), against a manifest of sha256 and size compiled into the app.** Nothing downloads until the person accepts a per-language sheet that names the host. The download carries no cookies or credentials and uses a generic User-Agent. Files are stored by hash, and any byte that does not match is discarded. No message text ever leaves the device (§4). |
| Where it runs | **A hidden, sandboxed "engine" renderer** at `conch-app://engine/`, running a dedicated Worker. It has no preload bridge to the page, an in-memory partition where main's filter cancels every request, and is reached only through a `MessagePort` that main brokers. Main validates every result before the chat window sees it (§5). |
| CSP | `'wasm-unsafe-eval'` and `worker-src 'self'` are added **only to the engine document's own CSP**, together with `connect-src 'none'`. The chat window's CSP (`desktop/main/csp.ts`) and conchd's `/app/` `webCSP` **do not change**, and tests pin that neither of them gains `wasm-unsafe-eval` (§5.3). |
| Language detection | **`eld` 2.1.1** (Efficient Language Detector, pure JavaScript, Apache-2.0, no dependencies, no wasm or eval). It runs in the engine worker with the `small` n-gram database (1.6 MB of source). fastText `lid.176.ftz` (CC-BY-SA-3.0) and CLD3 were considered and not chosen (§6). |
| Fit | It yields the same `MessageTranslationV1` objects, states and `parts` as the server path, so T3's UI renders either. This needs one **additive** schema change: locality `device` with no endpoint, plus three new failure reasons (§7). |
| Which path | **On the computer by default.** The server's provider is used only for a pair with no on-device pack, and only once the reader has accepted that provider's disclosure (§7.5, decided 2026-12-13). |
| Preferences | `/v1/translation/preferences` answers whether or not the server has a provider (§7.4, decided 2026-12-13). |
| Cost | Estimated 250–400 MB while the engine runs, released after 5 idle minutes. Cold start is about 1–2 s. A chat message takes about 0.2–1 s on a modest x86-64 PC. Firefox's fast gemm is a Firefox-only intrinsic, so Electron runs the slower fallback path (§8). |
| New dependencies | `eld` 2.1.1 (the first **runtime** npm dependency of `desktop/`), and the Bergamot wasm and glue as pinned vendored artifacts. MPL-2.0 would ship in the app for the first time. No new licence enters any lockfile (§9). |

## 2. Engine

### 2.1 Candidates

| Candidate | State on 2026-12-13 | Licence | Verdict |
| --- | --- | --- | --- |
| **Mozilla's Bergamot build, as shipped in Firefox**: `bergamot-translator` v0.6.0 from [mozilla/translations](https://github.com/mozilla/translations) (`inference/`), revision `eea6e5a80aa4ddd86d9cc35ce9a65b79aa3ab96d` | Maintained. Firefox vendors it in `toolkit/components/translations/bergamot-translator/` (moz.yaml: origin `mozilla/translations`, release v0.6.0, revision `eea6e5a8…`). The wasm ships through Remote Settings (`translations-wasm`, record "3.0", `fx_release` 141.0a1, published 2025-06-04). The old `mozilla/bergamot-translator` repository was archived on 2026-11-27 because the code now lives in `mozilla/translations`. | MPL-2.0 | **Chosen** |
| npm [`@browsermt/bergamot-translator`](https://www.npmjs.com/package/@browsermt/bergamot-translator) 0.4.9 | Last published 2022-10-03. It predates the v2 models (`srcvocab`/`trgvocab` for CJK, `intgemm.alphas`) and Firefox's later fixes. | MPL-2.0 | Stale |
| npm `@mkljczk/bergamot-translator` 0.4.16 | Published 2025-12-13. A personal fork on Codeberg with one maintainer, which adds `@oneidentity/zstd-js` and `@types/node`. | MPL-2.0 | Not chosen: a single-maintainer supply chain for a native-code engine |
| Chromium built-in `Translator` / `LanguageDetector` (Chrome 138+) | Electron 44.10.0 (Chromium 152.0.7977.169), the pinned version, exposes the objects but they never work: detection rejects "Model not available" and `Translator.create` hangs. An Electron maintainer: "for legal reasons we'll probably not be able to use Chrome's builtin models" ([electron#48567](https://github.com/electron/electron/issues/48567), open since 2025-10-15). The API is also not available in workers, and it downloads Google's models. | n/a | **Unavailable** in Electron |
| `@huggingface/transformers` 4.3.2 + `onnxruntime-web` 1.31.1 + Opus-MT models | Maintained. Its dependencies include `sharp` and `onnxruntime-node` (native code), and `onnxruntime-web` alone unpacks to 150 MB. The models are larger and slower on CPU than Bergamot's int8 models. | Apache-2.0 / MIT; Opus-MT models CC-BY-4.0 | Not chosen: dependency weight and a new model licence |

### 2.2 Why the Firefox build, vendored rather than from npm

- **It is what Firefox runs.** Every Firefox desktop user on 141+ runs this artifact against these models, so it has the broadest testing any on-device engine has. The model format and the engine version move together in Mozilla's registry.
- **No npm package carries it.** Mozilla publishes the wasm through Remote Settings and the glue in mozilla-central. Vendoring means: a pinned list (`desktop/translation/pins.json`: URL, sha256 and size for the wasm and the glue, and the upstream revision), and a script (`scripts/desktop-translation-fetch.sh`) that downloads them at build time into `desktop/out/engine/`, refuses any hash mismatch, and lets `build/manifest.ts` add them to the `conch-app:` asset manifest. `scheme.ts` then serves them under the same SHA-256 checks as every other app file. This mirrors how `scripts/voice-pins.sh` pins libwebrtc, and like that file it is **gated on Nick's sign-off**.
- **The glue is clean under a strict CSP.** The v0.6.0 glue contains no `eval` and no `new Function`. Embind is built without dynamic execution, so only wasm compilation needs `'wasm-unsafe-eval'`. It accepts `Module.wasmBinary`, so the worker passes the bytes in and the engine never fetches anything.
- **The fast gemm is Firefox-only.** The glue looks for `WebAssembly.mozIntGemm`, a privileged Firefox intrinsic. Without it, the glue uses `fallbackGemm` (wasm → JS → wasm). Mozilla's own benchmark (bug 1746631, en→es) measured 105 words/s for wasm gemm, against 440 for the intrinsic and 625 for native AVX2. Electron always takes the fallback path, which is the main cost in §8. A relaxed-SIMD build is upstream's possible future fix (bug 1713056). We do not patch the engine.
- **A reproducible-build check is a follow-up, not a gate.** D9 rebuilds the wasm from `mozilla/translations@eea6e5a8` with `inference/scripts/build-wasm.py` and a pinned Emscripten, and compares hashes. Until D9 lands, we trust Mozilla's published artifact, pinned by hash. That is the same trust Firefox users give it.

## 3. Models

### 3.1 Source and licence

- **Source:** Mozilla's Firefox Translations models, trained by [mozilla/translations](https://github.com/mozilla/translations). Its README says: "The model files are distributed under the MPL 2.0 license". The older [firefox-translations-models](https://github.com/mozilla/firefox-translations-models) repository was archived on 2025-12-15 ("not maintained anymore"). Models are now published to Remote Settings (`main/translations-models`, 742 records on 2026-12-13) and to the registry at `storage.googleapis.com/moz-fx-translations-data--303e-prod-translations-data/db/models.json` (generated 2026-12-13).
- **Licence per model set:** MPL-2.0 for every set we would use. Training-data licences do not attach to the published weights under Mozilla's statement. NLLB (CC-BY-NC-4.0) and fastText `lid.176` (CC-BY-SA-3.0) are not used.
- **Files per direction:** `model.*.intgemm.alphas.bin` (int8), `lex.50.50.*.s2t.bin` (lexical shortlist), and one `vocab.*.spm`, or a `srcvocab` and a `trgvocab` for CJK. The engine needs the files in aligned memory: 256 bytes for the model, 64 for the others (Firefox's `MODEL_FILE_ALIGNMENTS`).

### 3.2 The pairs asked about

These are the release records Firefox desktop receives (Remote Settings). Quality is Mozilla's registry figure on `flores200-plus`. COMET-22 runs 0–1, and about 0.85–0.90 is good, fluent machine translation. Sizes are model + shortlist + vocabularies, uncompressed.

| Direction | Architecture | Version | Size | COMET-22 | chrF |
| --- | --- | --- | --- | --- | --- |
| en→es / es→en | base-memory | 2.1 / 2.0 | 36.6 / 37.0 MB | 0.854 / 0.857 | 56.1 / 58.1 |
| en→fr / fr→en | base-memory | 2.0 / 2.0 | 36.7 / 37.2 MB | 0.865 / 0.886 | 70.8 / 68.1 |
| en→de / de→en | base-memory | 2.1 / 2.0 | 36.7 / 37.3 MB | 0.867 / 0.881 | 65.9 / 67.4 |
| en→pt / pt→en | base-memory | 2.1 / 2.0 | 36.3 / 37.0 MB | 0.889 / 0.887 | 72.0 / 71.2 |
| en→zh-Hans / zh-Hans→en | base-memory / base (desktop) | 2.2 / 2.0 | 51.9 / 70.1 MB | 0.863 / 0.861 | 33.1 / 58.1 |
| en→zh-Hant / zh-Hant→en | base-memory | 2.0 / 2.0 | 49.5 / 51.8 MB | n/a in registry | n/a |
| en→ja / ja→en | base-memory / base (desktop) | 2.3 / 2.0 | 49.6 / 70.3 MB | 0.900 / 0.862 | 39.6 / 56.4 |
| en→ru / ru→en | base (desktop) / base-memory | 2.0 / 2.1 | 46.7 / 36.9 MB | 0.876 / 0.850 | 58.9 / 60.7 |
| en→ar / ar→en | base-memory | 2.2 / 2.2 | 35.6 / 37.0 MB | 0.860 / 0.860 | 61.3 / 64.8 |

chrF for Chinese and Japanese targets is low because of how chrF counts characters. COMET is the comparable figure. For comparison, Mozilla's records put Korean at 59.5 MB (base) in both directions. Ukrainian→English is still a 21.9 MB `tiny` model.

### 3.3 Coverage and pivoting

- **109 released directions**, all English-centric: 55 source languages and 57 targets on 2026-12-13. There is no direct non-English pair.
- **Pivot:** es→fr runs es→en and then en→fr inside one engine. Bergamot's `BlockingService.translateViaPivoting`, which Firefox uses, does this. It costs two models on disk and in memory (about 74 MB of files for es→fr) and about twice the CPU time, and errors compound. A pivoted result is still `translated`, and the indicator says "Translated from Spanish". The pivot is not shown in the UI, because the person's question is about the source language, but it is recorded in the provider id's model set for diagnostics.
- **Which records we pin:** for each direction, the record whose `filter_expression` is empty or is true for Firefox desktop release (`env.appinfo.OS != 'Android' || env.channel != 'release'`). Nightly-only records are never used. Each pinned file's sha256 and size go into `desktop/translation/models.json`, together with the Remote Settings `location`. The manifest is regenerated by a script and reviewed as a diff, never fetched at run time.

## 4. Delivery

### 4.1 Options

| | Mozilla's CDN, on demand | Served by conchd | Bundled in the installer |
| --- | --- | --- | --- |
| Who learns what | Mozilla's CDN sees the device's IP address, the time, and which file (the record's location maps publicly to a language pair). It does not see message text, the account or the server. | The operator, who already sees plaintext (ADR-016, ADR-017), learns which packs a person fetched. No third party is involved. | Nobody |
| Server work | None. Works against every conchd version. | A new optional route, storage of about 37–70 MB per direction, a fetch tool or operator step, API parity (ADR-001), and older servers get nothing. | None |
| Size | Only the packs a person chooses | Same, plus the server's copy | All 16 directions for 8 languages ≈ 680 MB, all 109 ≈ 4 GB. Not acceptable |
| Integrity | Pinned sha256 and size in the app | Same pins, so a server cannot substitute a model | Covered by the app's manifest |
| Availability risk | Mozilla could remove an old record. The pinned hash then fails closed and the state is `failed`, `model_unavailable`. | Depends on the operator | None |

### 4.2 Decision: Mozilla's CDN, on demand, pinned and consented (2026-12-13)

**Main downloads a pack only after the person accepts a sheet for that language, from `https://firefox-settings-attachments.cdn.mozilla.net/<location>`, and keeps it only if both the sha256 and the size match the manifest compiled into the app.**

The privacy argument:

- **The purpose of on-device translation is that message text never leaves the computer.** The download does not change that. It happens once per language pair per computer, not per message, and it carries no message content, account, server address, cookie or Conch identifier.
- **What it does reveal** is that this IP address wanted, for example, Spanish↔English. That is the same signal Firefox users already give the same host, and it is weaker than what the server path reveals (the server sees every translated message). The sheet says so in plain words and names the host: "To translate Spanish on this computer, Conch downloads a 37 MB language pack from Mozilla (firefox-settings-attachments.cdn.mozilla.net). Mozilla sees your IP address and which language pack, not your messages."
- **conchd serving** would remove the third party, but it would put model hosting on every operator, need a server slice and API parity, and leave on-device translation dead on any server that did not opt in. It stays a possible later mirror (D10, not planned now). The pinned hashes make any mirror safe, because a mirror can only serve bytes the app already trusts.
- **Bundling** is the most private, but even eight languages would add about 680 MB to every install.

Rules for the download (D4):

- **Only main downloads.** It uses Electron `net` with a dedicated in-memory session: no cookies, no auth cache, no proxy credentials, and a generic `User-Agent` (`Conch`). It follows no redirect to another host and uses `https` only. Main's current rule that it talks only to the profile's conchd gains exactly this one host, for this one purpose, and the host is a constant in code, not a setting.
- **Verification:** the file is streamed to a temporary file under `userData/translation/models/`. Its size is bounded by the manifest's size and its sha256 is computed while streaming. If both match, it is renamed to `<sha256>.bin` (mode 0600). On any mismatch it is deleted. Every load re-hashes the file before its bytes are handed to the engine. Re-hashing about 37 MB costs about 50–100 ms, which is cheap next to the model load.
- **Consent is per language and per computer, not per account.** It is stored in main's computer-level settings, so profile switches do not ask again. Removing a pack in Settings deletes its files and its consent.
- **Updates:** a new Conch release may pin newer model versions. Old files stay until they are unused, and Settings → Language packs offers "Update (37 MB)". Nothing downloads in the background.

## 5. Where it runs

### 5.1 Options

| | Worker in the chat window's renderer | Electron `utilityProcess` | Hidden sandboxed engine renderer (**chosen**) |
| --- | --- | --- | --- |
| Sandbox | Chromium renderer sandbox | Electron does not document one. It is a Node process with the user's privileges (treat it as unsandboxed). | Chromium renderer sandbox (`sandbox: true`) |
| Network a compromised engine could reach | The chat window's: `connect-src wss: https:` plus main's filter (linux-desktop §3), and WebTransport and WebRTC are accepted residuals | **Any host**, through Node's `net` and `http`. `session.webRequest` does not see Node sockets | **None:** `connect-src 'none'` in its CSP, plus main's filter cancelling every request in its own partition |
| CSP change | `'wasm-unsafe-eval'` and `worker-src 'self'` in the chat window's CSP, which every chat script then gets | None: CSP does not govern Node | Only in the engine document's CSP. The chat window is unchanged |
| Memory and crashes | 250–400 MB inside the chat window's process. An out-of-memory error crashes the window | Separate process. A crash is isolated | Separate process. A crash is isolated, and main restarts the engine on the next request |
| Model bytes | Pass through the chat renderer | Main → utility process | Main → engine renderer. The chat window never holds model bytes |
| Precedent | — | Electron's suggested place for CPU work | Firefox runs translation in a separate inference process |

### 5.2 Recommendation: a hidden, sandboxed engine renderer

- **Window:** main creates a `BrowserWindow` with `show: false`. It uses the pinned `webPreferences()` of `window.ts` (sandbox, context isolation, no Node, no webviews), its **own in-memory partition** `conch-engine-<generation>`, and a **separate 20-line preload** whose only job is to receive one `MessagePort` from main and pass it to the page. That preload has no `contextBridge` surface and no `ipcRenderer.invoke`. The window loads `conch-app://engine/index.html`. `guards.ts` treats this `webContents` as a second owned contents: it may never navigate, open windows, get permissions or download. Its partition's `onBeforeRequest` cancels everything except `conch-app://engine/` assets.
- **Worker:** the engine page starts one dedicated module Worker (`conch-app://engine/worker.js`). The worker loads the vendored glue, instantiates the wasm from bytes main sent, and runs `BlockingService`, with `eld` beside it. The page's main thread only relays messages, so it stays responsive for cancellation and shutdown.
- **Protocol (main ↔ engine):** fixed message types with size limits, defined in `desktop/shared/translation-engine.ts` and validated on both sides: `load {pair, files: ArrayBuffer[] (transferred)}`, `detect {id, text}`, `translate {id, segments[], source, target, pivot}`, `cancel {id}`, `unload {pair}`, and replies with the same id. Texts are capped (8,000 characters a message, 50 messages a batch). Main checks every reply: ids it asked for, one output segment per input segment, and placeholders intact (§7.3).
- **Chat window ↔ main:** one new bridge function, `translateOnDevice(request)`, plus a `TRANSLATION_EVENTS` subscription, both checked like every other bridge call (`desktop/main/ipc.ts`: sender, frame, origin, generation, schema, size, rate). A compromised chat renderer can make the engine translate text, but it cannot reach the engine, the models or the network directly.
- **Lifecycle:** the engine is started lazily on the first request. It is destroyed after **5 minutes** idle, and on sign-out, profile switch or quit. When it is destroyed, its memory is freed in one step. If the engine crashes, pending items become `failed`, `engine_error`, and the next request starts a new engine. After three crashes in 10 minutes, on-device translation is turned off for the run and Settings says why.

### 5.3 CSP

```
default-src 'none'; script-src 'self' 'wasm-unsafe-eval'; worker-src 'self';
connect-src 'none'; img-src 'none'; style-src 'none'; font-src 'none';
media-src 'none'; object-src 'none'; base-uri 'none'; frame-src 'none';
frame-ancestors 'none'; form-action 'none'
```

- It is served by `scheme.ts` for host `engine` only. The scheme today sends one CSP for every response, so D3 makes the CSP a function of the host and keeps `ui`'s policy byte-for-byte unchanged. A worker's CSP comes from its own script's response headers, so `worker.js` carries the same policy.
- `'wasm-unsafe-eval'` allows WebAssembly compilation only. It does not allow `eval`, which `'unsafe-eval'` would. Chromium has supported it since version 97, and Electron 44 is Chromium 152.
- **Never in the browser:** conchd's `webCSP` (`internal/server/static.go`) is not touched. The browser `/app/` has no on-device translation and keeps the server path only. Two tests pin this: a Go test that `webCSP` and `webCSPFor(...)` contain no `wasm-unsafe-eval`, and a desktop unit test that `CONTENT_SECURITY_POLICY` (the `ui` host) contains neither `wasm-unsafe-eval` nor a `worker-src` other than `'none'`.

## 6. Language detection on the device

The server path detects through the provider and refuses client-side detection (chat-translation §3), so that every client draws "same language" the same way. On-device translation has no server step, so detection has to run on the device. That exception holds **only for the device provider**. The thresholds stay the shared constants `TranslationAutoMinConfidence` (80) and `TranslationAutoMinLetters` (12), which are already exported to TypeScript.

| Candidate | Licence | Size | Notes | Verdict |
| --- | --- | --- | --- | --- |
| **`eld` 2.1.1** (Nito-ELD, published 2026-11-05) | Apache-2.0 | n-gram databases as JS modules: extrasmall 0.95 MB, small 1.6 MB, medium 2.0 MB, large 4.5 MB of source | 60 languages, all of en, es, fr, de, pt, zh, ja, ru and ar included. Pure JavaScript, no dependencies, and no eval, wasm or `fetch` (the static entries `eld/small` and friends use no dynamic import). Returns scores and `isReliable()`. RAM per its README: about 37 MB (XS) to 138 MB (L) | **Chosen**, `small` unless D5's corpus shows a need for `medium` |
| fastText wasm + `lid.176.ftz` (Firefox's detector) | MIT engine; **model CC-BY-SA-3.0** | 0.95 MB wasm + 0.94 MB model | 176 languages, and what Firefox uses. It would bring a share-alike licence into the shipped app | Not chosen: a new licence, and a second wasm |
| CLD3 via `cld3-asm` 4.0.0 | MIT wrapper, Apache-2.0 CLD3 | 6.6 MB unpacked | Last published 2023-12-31. Needs wasm | Not chosen: stale |
| `franc-min` 6.2.0 | MIT | 0.13 MB | Trigram-based and weak on short text. Last published 2024-01 | Not chosen |

**Mapping to the wire:**

- **Confidence.** `eld`'s scores are not percentages, so D5 calibrates a mapping to a whole-number `confidence` on the shared multilingual corpus (chat-translation §8). The mapping is a monotone table fitted so that "≥ 80" means at least 95 % precision on the corpus, and `isReliable() === false` caps confidence at 79. The table and its test live with the code.
- **Chinese.** `eld` says `zh`, but Mozilla's models are `zh-Hans` and `zh-Hant`. The detector chooses by script, counting characters that occur only in Traditional or only in Simplified. Ties go to `zh-Hans`, and Translate from… lets the person correct it.
- **Mixed-language messages** take the dominant language, as on the server.

## 7. Fit with the design and T1's wire types

### 7.1 One type, one renderer

The on-device path produces **`MessageTranslationV1` objects that are field-for-field what the server would send**, so T3's components (indicator, Show original, menu items, matching, scroll anchor) render either one without knowing which path produced it. In `web/src/translation/` (T3), a `TranslationSource` interface has two implementations:

- `ServerSource`: REST plus `conch.translation_ready.v1` frames (T3 as designed);
- `DeviceSource`: in `web/src/platform/desktop/translation.ts`, calling `window.conchDesktop.translateOnDevice` and its event stream. It is only in the desktop build, through the existing `#platform-selected` alias, so the browser bundle never contains it.

### 7.2 Schema change (additive, through the `schema-change` skill)

| Change | Why |
| --- | --- |
| `TranslationLocality` gains **`device`**. For `device`, `endpoint` must be empty (today it must be an http(s) URL), and `provider.id` is `device:bergamot-v0.6.0+eea6e5a8:<model-manifest-sha256-prefix>` | The UI's "About translation" line and the disclosure say "Translated on this computer". The provider id changes when the engine or the pinned models change, so the client's reset rule (§4.5 of the server design: a different `provider.id` drops what is shown) works unchanged |
| `TranslationReason` gains **`model_unavailable`** (download failed, or a hash or size mismatch), **`engine_error`** (engine crash or load failure) and **`engine_timeout`** | The type's own comment says "the list may grow without a version bump", and clients show an unknown reason as a generic failure |

No version bump: the values are additive, and conchd never sends `device`. `Validate` still refuses `device` from a server, because conchd never produces it, and a server test pins that.

### 7.3 States and parts

The device path follows the server's decision order (chat-translation §3) step by step:

| Server step | On the device |
| --- | --- |
| Segmentation and placeholders into `parts` (§4.2) | **The same rules, in TypeScript**, in `web/src/translation/segments.ts`. Both it and T2's Go segmenter are tested against **one shared vector file** (`pkg/schema/testdata/translation-segments-v1.json`: input body → segments, placeholders, expected `parts`). Whichever lands first creates it, and the other conforms. Prose goes to the engine with numbered placeholders. If a placeholder does not come back exactly once, the result is `failed` with reason `markup_lost`, as on the server. Bergamot's HTML mode is not used. |
| `no_text`, `not_translatable` | Decided locally, with the same rules (no prose left; a file, a payload or a removed message) |
| `same_language` | The detected language equals the target, or in auto mode it is in `never_translate` |
| `uncertain` | Auto mode only: confidence below 80 or fewer than 12 letters |
| `unsupported_language` | Neither a direct pinned model nor a pivot through English exists |
| `pending` | Queued, downloading (after consent), loading or translating. The indicator stays "Translating…" |
| `translated` | `parts`, `source_lang` and `confidence` filled in |
| `failed` | `markup_lost`, `model_unavailable`, `engine_error`, `engine_timeout` (20 s per message), or `queue_full` (more than 200 queued) |
| `translation_off` | **Respected.** A channel whose policy is `off` (T7) gets no on-device translation either, because the manager's choice is "no translation here". `self_hosted_only` allows the device, since nothing leaves the computer. |
| `remote_not_allowed`, `rate_limited`, `limit_reached`, `not_found` | Never produced on the device. There is no remote party and no server bucket, and a client translates only messages it already shows. |

The fields come from the message the client holds: `kind`, `channel_id` or `conversation_id`, `message_id`, and `revision` (from `edited_at` or `created_at`, as the server computes it). The client chooses `request_id`, and the same matching rule drops stale answers (§4.5). An edit changes the revision, so the old result is dropped and re-requested.

### 7.4 Auto mode, Show original, `lang`/`dir`, never-translate

- **Auto mode:** the same preference (`TranslationPreferencesV1.auto`, `target`, `never_translate`). It asks only for messages in or near the viewport, newest visible first, in batches of up to 50. The engine runs one batch at a time, and a batch scrolled out of view is cancelled before it starts. It makes at most `TranslationAutoMaxAttempts` (3) attempts per message, and then shows the single "Translation is unavailable right now" banner.
- **Explicit:** Translate, Translate to… and Retry skip the threshold and the never-translate list, as on the server. Translate to… a language whose pack is missing shows the download sheet first.
- **Show original / Show translation:** pure UI, per message and per session, identical to the server path.
- **`lang` / `dir`:** the translated body carries `lang` = target and `dir="auto"`. The original carries `lang` = the detected `source_lang` when known. Arabic and Hebrew lay out right to left.
- **Where the preference lives:** `TranslationPreferencesV1` is stored on the server, so every client follows it. **Decided 2026-12-13:** `GET/PUT /v1/translation/preferences` answers whether or not the server has a provider. The server having no provider is exactly when the device path matters. This changes chat-translation §6.1 ("hidden entirely when the server has no provider") for the preference route only: the settings route and the server-provider controls stay hidden without a provider. It lands as D0 (§10). Against a server older than D0, desktop main keeps the same shape locally, per profile.
- **Cache:** results are kept in memory only, keyed like the server cache (kind, id, revision, target, provider id), as an LRU of 2,000 items, cleared on sign-out and profile switch. Nothing translated is written to disk, so DM translations never land in a file.

### 7.5 Which path translates

**Decided 2026-12-13: on the computer by default.** The server's provider is a fallback, and only under two conditions:

1. **The pair has no on-device pack.** That means the pinned manifest has no model for the pair, neither direct nor through English. A pair whose pack exists but is not downloaded yet is not a fallback case: the person gets the download sheet (§4.2), and nothing goes to the server.
2. **The reader has consented to that provider.** That means the reader accepted its disclosure (`disclosure_ack_provider_id` equals the current `provider_id`, chat-translation §5.2). Without that consent the item stays `unsupported_language`, with "Translate with the server's provider…" offered. That action opens the server's disclosure sheet. Every server rule still applies to a fallback request: the locality rule, hosted opt-in, the author veto, channel policy and limits (ADR-021). So a private conversation under a hosted provider can still answer `remote_not_allowed`.

| Server has | Pair has an on-device pack | Pair has no on-device pack |
| --- | --- | --- |
| No provider | This computer | `unsupported_language` |
| A provider, disclosure not accepted | This computer | `unsupported_language`, with "Translate with the server's provider…" offered |
| A provider, disclosure accepted | This computer | The server's provider (auto and explicit, under the server's rules) |

**Two sources in one conversation.** A conversation can now show results from both the device provider and the server provider. So the client tracks the reset rule (chat-translation §4.5) **per source**: it knows one device provider id and one server provider id. A server `provider_changed` reset, or an epoch change, drops only server-sourced translations. A change of the device provider id (a new engine or new model pins) drops only device-sourced ones. The indicator's "About translation" names the source of each message.

## 8. Performance

These figures are **estimates**, from Mozilla's measurements and model sizes. D2 measures them on Nick's Linux PC and on a modest Windows PC, and the issue fails if the measured figures exceed the bounds below by more than 50 %.

| | Estimate | Basis |
| --- | --- | --- |
| Engine memory, one direction loaded | 250–400 MB in the engine process | Firefox's perf tests: inference process 219–254 MiB peak with tiny models, 344–395 MiB stabilized with base (bug 1947840, macOS). Workspace 128 MB (Firefox's config) + model 32–60 MB in aligned wasm memory + vocabularies and shortlist. `eld` small adds about 40–50 MB |
| Two directions loaded (a pivot) | About +40–70 MB per extra model | Model size, sharing the workspace |
| Hidden renderer baseline | About 50–80 MB | A blank sandboxed Chromium renderer |
| Cold start | About 1–2 s: wasm compile of 5 MB (100–300 ms) + hash check and load of a 37–70 MB pack (0.5–1.5 s) | Typical V8 compile speed. The load is a copy into aligned memory |
| Throughput | Roughly **40–100 words/s** on one core with base-memory models on the fallback gemm | Mozilla: 105 words/s with wasm gemm (bug 1746631, older tiny models). Base-memory has about 31 M parameters against about 17 M for tiny |
| One chat message (15–25 words) | About 0.2–0.6 s warm, 1.5–2.5 s cold | From the two rows above |
| A 50-message auto batch (about 750 words) | About 8–20 s, with results streamed per message | Each message is a request, and results arrive as each finishes |
| CPU | One core busy while translating, idle otherwise (`cpu-threads: 0`) | Firefox's config. Nothing runs when nothing is asked |
| Requirements | x86-64 with SSE4.1 (any CPU since about 2008) or arm64, and wasm SIMD | Mozilla requires SSE4.1 for Firefox Translations (bug 1811908). Electron 44's V8 has wasm SIMD |

Policy: one engine and one batch at a time, the 5-minute idle unload, and auto mode limited to the viewport. If D2 measures under 30 words/s on the modest PC, auto mode on that computer is off by default and Settings says "This computer is slow at translating; translate messages one at a time". Explicit Translate still works.

## 9. Dependencies and licences

| Item | Version | Licence | How it enters | New? |
| --- | --- | --- | --- | --- |
| Bergamot wasm (`bergamot-translator`) | v0.6.0+eea6e5a8, sha256 `a3a89d9a…c2dc`, 4,960,506 bytes | MPL-2.0 | Vendored by `scripts/desktop-translation-fetch.sh` from `desktop/translation/pins.json`, shipped inside the app | Yes: a new pinned native-code artifact |
| Bergamot glue `bergamot-translator.js` | `mozilla/translations@eea6e5a8`, sha256 pinned in `pins.json` | MPL-2.0 | Same | Yes |
| Translation models | Per §3.2, each file pinned by sha256 and size in `desktop/translation/models.json` | MPL-2.0 | Downloaded at run time after consent. Not in the repository or the installer | Yes: a runtime download |
| `eld` | **2.1.1** exactly | Apache-2.0 | `desktop/package.json` **dependencies** (not devDependencies), bundled by Vite into the engine worker. No transitive packages | Yes: the **first runtime npm dependency of `desktop/`** |

- **No new licence enters a lockfile.** `eld` is Apache-2.0, which is already in `desktop/licences-allowlist.txt`, and it has no dependencies. The vendored files are not npm packages, so they are not in the lockfile.
- **MPL-2.0 ships in the app for the first time.** Today `desktop/licences-allowlist.txt` allows MPL-2.0 for lightningcss, a build tool. MPL-2.0 is file-level copyleft and names AGPL-3.0 as a "Secondary License" (§1.12), so it combines with Conch's AGPL-3.0. The obligations are to keep the notices and to tell recipients where the source is. D1 adds both files to the app's third-party notices, with the `mozilla/translations` revision link, and adds the MPL text.
- **`desktop/deps-allowlist.txt` changes its rule.** Its header says "Every entry is a devDependency: nothing from node_modules ships in the app". `eld` would be the exception, and the header needs to say so.

## 10. Implementation plan

Each issue follows the issue template (Context / Files / Acceptance criteria / Required tests / Blocked-by) and is executable cold. "Shared corpus" means chat-translation §8's multilingual corpus. Nick approved every sign-off item on 2026-12-13 (§11), so no issue waits on a sign-off.

**D0 — Preferences route without a provider (server-engineer).**
*Files:* the preferences handlers T2 adds (`internal/server/translate/` and the routes), their tests, and chat-translation.md §6.1 (one sentence).
*Acceptance:* `GET/PUT /v1/translation/preferences` answers for members whether or not a provider is configured. With no provider, `PUT` stores `target`, `auto` and `never_translate`. It still refuses a `disclosure_ack_provider_id` or `hosted_opt_in_provider_id` that is not the current provider's (there is none). `/v1/translation/settings` and the translate routes stay `404 translation_unavailable` without a provider. Guests still have no preferences.
*Tests:* table rows with and without a provider (GET defaults, a PUT round-trip, provider-bound fields refused without a provider, guest refused); the existing no-provider test of the settings and translate routes still passes.
*Blocked by:* T2 (it adds the route). If T2 has not merged, D0 is folded into T2's scope instead.

**D1 — Vendored engine pins and fetch (desktop).**
*Files:* `desktop/translation/pins.json`, `scripts/desktop-translation-fetch.sh`, `desktop/build/manifest.ts`, `desktop/deps-allowlist.txt` (header only), third-party notices, `Makefile` (`desktop-build` calls the fetch).
*Acceptance:* `make desktop-build` fetches the wasm and glue into `desktop/out/engine/`, verifies sha256 and size, and fails on a mismatch without leaving a file behind. The manifest lists both files. A cache under `~/.cache/conch` avoids re-downloading. The notices name MPL-2.0 and the source revision.
*Tests:* a script test with a local file server (a good hash, a wrong hash, a short file, a redirect refused); a manifest unit test that the engine files are present with their hashes.
*Blocked by:* none.

**D2 — Engine host and measurement (desktop).**
*Files:* `desktop/main/translation/engine.ts` (hidden window, partition, lifecycle), `desktop/engine/{index.html,page.ts,worker.ts}`, `desktop/preload/engine.ts`, `desktop/main/scheme.ts` and `csp.ts` (a CSP per host), `desktop/main/guards.ts`, `desktop/shared/translation-engine.ts` (the protocol and its validators), `desktop/vite.*.config.ts`.
*Acceptance:* in the packaged app on Linux and Windows, a debug-only main entry point translates a fixed English sentence to Spanish with the pinned en→es pack. The engine window is never shown and makes no network request. Idle unload and crash restart work. A report records cold start, words/s on the shared corpus's English sentences, and peak and stable private memory on both machines, against §8.
*Tests:* unit: CSP per host (`ui` unchanged byte-for-byte, `engine` exactly §5.3), protocol validators (oversize, unknown type, mismatched id), lifecycle with a fake engine (idle unload, three crashes disable it); Go: `webCSP` and `webCSPFor` contain no `wasm-unsafe-eval`; packaged smoke on Linux and Windows: `fetch` and `WebSocket` from the engine page are refused, and a translation returns.
*Blocked by:* D1.

**D3 — Schema: `device` locality and reasons (protocol-designer, `schema-change` skill).**
*Files:* `pkg/schema/translation.go`, `vocabularies.go`, fixtures in `pkg/schema/testdata/`, generated `web/src/schema/`.
*Acceptance:* additive only (`make schema-compat`). `device` requires an empty endpoint. The new reasons are valid. Generated TypeScript is up to date.
*Tests:* `Validate` tables (device with an endpoint refused, hosted or self_hosted without one refused), golden fixtures round-trip in Go and TS, and a server test that conchd never emits `device`.
*Blocked by:* none. It can run in parallel with D1.

**D4 — Language packs: manifest, consent, download, storage (desktop main + web settings).**
*Files:* `desktop/translation/models.json` and `scripts/desktop-translation-models.sh` (regenerates the manifest from Remote Settings, desktop-release records only), `desktop/main/translation/packs.ts`, bridge functions (`listLanguagePacks`, `downloadLanguagePack` with a gesture, `removeLanguagePack`), `web/src/platform/desktop/LanguagePacks.tsx` (Settings → Language and translation → Language packs: size, host, remove).
*Acceptance:* nothing downloads before the person accepts the sheet that names the host and size. Downloads go only to the constant host, over https, with no cookies and a generic User-Agent, following no redirect. Files are verified while streaming and again on load, stored as `<sha256>.bin` with mode 0600, and deleted on mismatch. Removing a pack deletes its files and consent. Progress and failure are shown.
*Tests:* unit with a fake `net`: wrong hash, wrong size, oversize stream, redirect to another host, 404 (→ `model_unavailable`), consent required (the call is refused without a gesture), removal; manifest script: only release-for-desktop records, a stable sort, and a diff-only change.
*Blocked by:* D2.

**D5 — On-device detection and segmentation parity (web + desktop).**
*Files:* `web/src/translation/segments.ts` and `pkg/schema/testdata/translation-segments-v1.json` (or conform to T2's if it landed first), `desktop/engine/detect.ts` (`eld` small, calibration table, Chinese script rule), `desktop/package.json` (`eld` 2.1.1).
*Acceptance:* the TS segmenter produces the same segments and `parts` as the vector file (and as T2's Go segmenter on the same file). Detection on the shared corpus reaches ≥ 95 % precision at confidence ≥ 80. Short messages ("ok", "jaja") are `uncertain`.
*Tests:* vector tests in TS (and in Go when T2 exists); a corpus table for detection per language; the zh-Hans/zh-Hant rule; placeholder loss gives `markup_lost`.
*Blocked by:* D3.

**D6 — Device translation service (desktop main).**
*Files:* `desktop/main/translation/service.ts`: the state order of §7.3, queue, batches, cancellation, pivot, the memory-only LRU, the channel policy check, and building `MessageTranslationV1`. Also the bridge function `translateOnDevice` and `TRANSLATION_EVENTS`, with `ipc.ts` checks.
*Acceptance:* every state in §7.3 is reachable and well-formed (`Validate` passes on every emitted item). Results match on `request_id`, revision and target. A `translation_off` channel gets nothing. Sign-out and profile switch clear the queue, the cache and the engine. A pair with no pinned pack, direct or through English, answers `unsupported_language`, marked as eligible for the server fallback of §7.5. A pair whose pack exists but is not downloaded answers the download prompt, never that mark.
*Tests:* unit with a fake engine: the full state order in auto and explicit mode, a pivot es→fr, an absent pair marked fallback-eligible and a not-downloaded pair not marked, a revision change mid-flight dropped, queue full, timeout, a crash → `engine_error`, never-translate in auto only, IPC rejection from a wrong sender or a stale generation.
*Blocked by:* D2, D3, D4, D5.

**D7 — `DeviceSource` in the web client and the path switch (web).**
*Files:* `web/src/platform/desktop/translation.ts`, T3's `web/src/translation/` (the `TranslationSource` seam and a desktop router that sends each message to the device first and to the server only under §7.5), Settings → Language and translation (language packs, first-use sheet "Translated on this computer…", and the server provider's disclosure when one exists). The preference is read from the server (D0), with a local per-profile copy for older servers.
*Acceptance:* the desktop renders results from both sources with T3's components unchanged. By default every pair that has a pack is translated on the computer, even when the server has a provider. A pair with no pack goes to the server's provider only if the reader has accepted that provider's disclosure. Otherwise it shows `unsupported_language` and offers "Translate with the server's provider…", which opens that disclosure. Resets apply per source (§7.5). "About translation" names each message's source. The browser bundle contains no device code (a bundle check).
*Tests:* unit: each §6.2 state from a fake `DeviceSource`, `lang`/`dir`, Show original; routing rows: pack present with a server provider gives device and no server call, no pack with disclosure accepted gives server, no pack without disclosure gives `unsupported_language` with no server call, pack present but not downloaded gives the download sheet with no server call; a server `provider_changed` reset drops only server-sourced translations, and a device provider id change drops only device-sourced ones; the preference read from the server with no provider (D0) and the local fallback against an older server; Playwright against the desktop build with a fake bridge and fake server: C1, C2, C3, C4, C6 (both reset kinds), C7 (the disclosure before the first fallback), with the scroll anchor kept.
*Blocked by:* D6, D0, and T3 (the UI and the seam), which is not merged on main as of 2026-12-13.

**D8 — Packaged acceptance, performance policy and the security review.**
*Files:* `desktop/tests/smoke/translation.spec.ts`, docs (`docs/desktop/translation.md`: what is downloaded, from where, and how to remove it).
*Acceptance:* packaged smoke on Linux and Windows with a real en↔es pack: C1, C3, C4 and C5 from chat-translation §8. The engine is unloaded after 5 idle minutes (memory measured back near baseline). The slow-computer rule of §8 applies. A `security-reviewer` pass covers the engine window, its CSP and partition, the download path and the new bridge surface.
*Tests:* the smoke spec; a memory assertion (stable private memory under the D2 bound plus 50 %).
*Blocked by:* D7.

**D9 — Reproducible engine build (follow-up, not a gate).**
Rebuild the wasm from `mozilla/translations@eea6e5a8` with `inference/scripts/build-wasm.py` and a pinned Emscripten in a CI job, and compare it with the pinned hash. A difference is reported, not fatal, until Nick decides otherwise.

**D10 — conchd model mirror (follow-up; decided 2026-12-13 not to build now).** Optional: an operator could serve the same pinned files so no third-party host is contacted. The pins make a mirror safe. It is not part of the first delivery, which downloads from Mozilla's CDN (§4.2).

## 11. Decisions (2026-12-13)

Nick decided all of these on 2026-12-13.

1. **Every sign-off item is approved:**
   - **The vendored engine:** Mozilla `bergamot-translator` **v0.6.0+eea6e5a8**, the wasm (sha256 `a3a89d9ad0a4ed8f27bf3e403701b23f5709816f6376438503f2fa5b0182c2dc`, 4,960,506 bytes) and its glue JS, MPL-2.0. They are pinned in `desktop/translation/pins.json` and fetched by `scripts/desktop-translation-fetch.sh`. Later changes to that pin file still need his sign-off, like `scripts/voice-pins.sh`.
   - **`eld` 2.1.1** (Apache-2.0, no dependencies) as the first **runtime** dependency of `desktop/`. It gets a line in `desktop/deps-allowlist.txt`, and that file's "every entry is a devDependency" rule is amended for it. No new licence enters `desktop/package-lock.json`.
   - **MPL-2.0 shipped in the app** (the engine and the downloaded models), with notices and a source link. The comment in `desktop/licences-allowlist.txt` says so.
   - **The engine-window-only CSP** with `script-src 'self' 'wasm-unsafe-eval'`, `worker-src 'self'` and `connect-src 'none'` (§5.3). The chat window's CSP and conchd's `/app/` `webCSP` are unchanged, and tests pin that.
   - **The hidden, sandboxed engine window**, with the `security-reviewer` pass in D8.
   - **For information (additive, no version bump):** `TranslationLocality` `device` and the reasons `model_unavailable`, `engine_error` and `engine_timeout` (D3, through `schema-change`).
2. **Delivery:** language packs download from Mozilla's CDN (`firefox-settings-attachments.cdn.mozilla.net`) after the per-language consent (§4.2). That host is the desktop's first third-party host, and main contacts it only after that consent. The conchd mirror stays follow-up D10.
3. **Default path:** on the computer. The server's provider is used only for a pair with no on-device pack, and only with the reader's consent for that provider, meaning its disclosure has been accepted (§7.5).
4. **Preferences:** `/v1/translation/preferences` answers even when the server has no provider (§7.4; issue D0). This amends chat-translation §6.1 for that route only.

## 12. Sources (fetched 2026-12-13)

- Remote Settings, `translations-wasm` and `translations-models` collections: `https://firefox.settings.services.mozilla.com/v1/buckets/main/collections/{translations-wasm,translations-models}/records` (record metadata: versions, filter expressions, sha256, sizes); attachments base `https://firefox-settings-attachments.cdn.mozilla.net/`.
- `translations-identification-models`: `lid.176.ftz` v1.0, 938,013 bytes.
- Mozilla model registry `models.json` (generated 2026-12-13T00:45Z): architecture, release status, COMET-22 and chrF on flores200-plus.
- [mozilla/translations](https://github.com/mozilla/translations) README: "The model files are distributed under the MPL 2.0 license".
- [mozilla/firefox-translations-models](https://github.com/mozilla/firefox-translations-models): archived 2025-12-15.
- [mozilla/bergamot-translator releases](https://github.com/mozilla/bergamot-translator/releases): archived 2026-11-27.
- Firefox source: `toolkit/components/translations/bergamot-translator/moz.yaml` (origin `mozilla/translations`, v0.6.0, `eea6e5a8…`, MPL-2.0); `bergamot-translator.js` (`BERGAMOT_VERSION_FULL = "v0.6.0+eea6e5a8"`, `mozIntGemm` with `fallbackGemm`, `Module.wasmBinary`, no `eval`/`new Function`); `content/translations-engine.worker.js` (alignment, config `workspace: 128`, `cpu-threads: 0`, `translateViaPivoting`); [Bergamot docs](https://source.firefox.dev/docs/toolkit/components/translations/resources/03_bergamot.html) (the wasm is distributed via Remote Settings).
- Bugzilla [1746631](https://bugzilla.mozilla.org/show_bug.cgi?id=1746631) (gemm benchmark: 105, 440 and 625 words/s), [1947840](https://bugzilla.mozilla.org/show_bug.cgi?id=1947840) (inference process memory), [1811908](https://bugzilla.mozilla.org/show_bug.cgi?id=1811908) (SSE4.1), [1713056](https://bugzilla.mozilla.org/show_bug.cgi?id=1713056) (wasm optimisations).
- npm registry: `@browsermt/bergamot-translator` 0.4.9 (2022-10-03), `@mkljczk/bergamot-translator` 0.4.16 (2025-12-13), `eld` 2.1.1 (2026-11-05, Apache-2.0, tarball file sizes), `cld3-asm` 4.0.0 (2023-12-31), `franc-min` 6.2.0 (2024-01-11), `@huggingface/transformers` 4.3.2 (2026-10-27), `onnxruntime-web` 1.31.1 (2026-10-26).
- [nitotm/efficient-language-detector-js](https://github.com/nitotm/efficient-language-detector-js): 60 languages, RAM per database, `isReliable()`.
- [electron/electron#48567](https://github.com/electron/electron/issues/48567): built-in Translator and LanguageDetector do not work, and Chrome's models will not be used "for legal reasons".
- [Chrome Translator API](https://developer.chrome.com/docs/ai/translator-api) (Chrome 138+, not in workers, models downloaded on demand).
- Electron [releases.json](https://releases.electronjs.org/releases.json) (44.10.0 = Chromium 152.0.7977.169, Node 24.22.1); [utilityProcess](https://www.electronjs.org/docs/latest/api/utility-process) (no sandbox documented).
