# Design: on-device message translation in the desktop app

- **Status:** Decision record for issue [#2842](https://github.com/njdaniel/conch/issues/2842), step 1 (research). Nick decided on 2026-12-13 that on-device translation in the desktop app is a real feature, alongside the server plan (T2/T3 continue). On the same day Nick approved every sign-off item and decided two open questions, and the principal decided the third (§11). Several of these decisions change ADR-021, so the issue plan (§10) starts with an ADR-021 amendment in its own PR, which Nick merges.
- **Builds on:** [chat-translation.md](chat-translation.md) (the server design; §2.1 option (b), §3, §4.2, §4.5, §6, §8, §10 T9), [ADR-021](../adr/ADR-021-optional-translation-providers.md) (optional providers, the remote-processing rule), [ADR-007](../adr/ADR-007-client-interfaces.md) (web and Electron), and [linux-desktop.md](linux-desktop.md) §3, §4 and §10 (the `conch-app:` origin, CSP, sandboxed renderer, main as the only network client, IPC checks, threats).
- **Code read:** `desktop/main/csp.ts`, `scheme.ts`, `window.ts`, `guards.ts`, `app.ts`, `settings.ts`, `api/client.ts`, `api/trust.ts`, `desktop/preload/index.ts`, `desktop/build/manifest.ts`, `desktop/build/electron-builder.config.json`, `scripts/desktop-build.sh`, `scripts/desktop-pins.sh`, `.github/workflows/ci.yml` and `release.yml` (desktop jobs), `web/src/platform/`, `internal/server/static.go` (`webCSP`), `pkg/schema/translation.go` and `vocabularies.go`.
- **Facts checked on 2026-12-13.** §12 gives the source for each one. A figure that is an estimate rather than a measurement says so, and D2 measures it.

## 1. Decision in one page

| Question | Answer |
| --- | --- |
| Engine | **Bergamot** (Marian NMT compiled to WebAssembly), the **build Firefox ships**: `bergamot-translator` v0.6.0 from [mozilla/translations](https://github.com/mozilla/translations) `inference/`, licensed **MPL-2.0**. Two revisions matter, and both are pinned. The **wasm** is Remote Settings `translations-wasm` record "3.0" (published 2025-06-04, Firefox 141+), built at revision **`1de4a085d3a7afb625c51a60aabb5ad298e4059f`**: 4,960,506 bytes, sha256 `a3a89d9ad0a4ed8f27bf3e403701b23f5709816f6376438503f2fa5b0182c2dc`. The **glue** `bergamot-translator.js` is Firefox's vendored copy, stamped `v0.6.0+eea6e5a8` (revision **`eea6e5a80aa4ddd86d9cc35ce9a65b79aa3ab96d`**, 2026-01-26). Both are vendored by a pinned fetch script, not taken from npm (§2). |
| Not chosen | npm `@browsermt/bergamot-translator` 0.4.9 has not been published since 2022-10-03. `@mkljczk/bergamot-translator` 0.4.16 is a fork with one maintainer. Chromium's built-in `Translator` and `LanguageDetector` do not work in Electron: Electron declines Chrome's models "for legal reasons" ([electron#48567](https://github.com/electron/electron/issues/48567), open). Transformers.js with Opus-MT pulls in a native dependency tree and larger models. |
| Models | Mozilla's Firefox Translations models, **MPL-2.0**. Firefox desktop receives 114 directions, and every one has English on one side. A direction ("pack") is about 36–37 MB for most languages, and 46–70 MB for Chinese, Japanese, Korean and English→Russian. A pair without English pivots through English, which needs two packs. All eight languages asked about exist in both directions (§3). |
| Delivery | **Main downloads packs on demand from Mozilla's attachments CDN** (`firefox-settings-attachments.cdn.mozilla.net`) and checks each file against a sha256 and size compiled into the app. Nothing downloads until the person confirms, in a dialog main draws, the directions, their total size and the host. The request carries no cookies or credentials. A file whose bytes do not match is discarded. On the device path, no message text leaves the computer (§4). |
| Where it runs | **A hidden, sandboxed "engine" renderer** at `conch-app://engine/`, running a classic dedicated Worker. It has no bridge to the page and its own in-memory partition, and main reaches it only through a `MessagePort`. Main sends it the wasm and model bytes after checking their hashes, and checks every result before the chat window sees it (§5). |
| CSP | `'wasm-unsafe-eval'` and `worker-src 'self'` appear **only in the engine document's CSP**, which also has `connect-src 'none'`. The chat window's CSP (`desktop/main/csp.ts`) and conchd's `/app/` `webCSP` **do not change**, and tests pin that neither gains `wasm-unsafe-eval` (§5.3). |
| Network from the engine | HTTP, WebSocket and WebTransport are refused (CSP plus main's filter on the engine partition). WebRTC passes through neither. The engine session sets `disable_non_proxied_udp` and denies every permission, which narrows WebRTC but does not block it: TURN over TCP is expected to remain, and it is recorded as a residual (§5.4). |
| Language detection | **`eld` 2.1.1** (Efficient Language Detector, pure JavaScript, Apache-2.0, no dependencies, no wasm or eval), with the `small` n-gram database (1.6 MB of source), in the engine worker. fastText `lid.176.ftz` (CC-BY-SA-3.0) and CLD3 were considered and not chosen (§6). |
| Fit | Results are `MessageTranslationV1` objects with the same states and `parts` as the server path, so T3's UI renders either one. This needs an **additive** schema change: locality `device` with no endpoint, and four new failure reasons (§7). |
| Which path | **On the computer by default.** The server's provider is used only for a pair with no on-device pack, and only once the reader has accepted that provider's disclosure (§7.5). |
| Preferences | `/v1/translation/preferences` answers whether or not the server has a provider (§7.4). |
| Release builds | The feature sits behind a build flag. Release builds cannot reach it until D8's security pass removes the flag (§10). |
| Cost | Estimated 250–400 MB in the engine process while it runs, released after 5 idle minutes. Cold start is about 1–2 s. A 15–25-word message takes about 0.2–0.6 s warm and 1.5–2.5 s cold, and time grows with length. Firefox's fast matrix multiply is a Firefox-only intrinsic, so Electron runs the slower fallback (§8). |
| New dependencies | `eld` 2.1.1: a devDependency that Vite bundles into the engine worker, so its code ships in the app. The Bergamot wasm and glue are pinned vendored artifacts. MPL-2.0 ships in the app for the first time. No new licence enters any lockfile (§9). |

## 2. Engine

### 2.1 Candidates

| Candidate | State on 2026-12-13 | Licence | Verdict |
| --- | --- | --- | --- |
| **Mozilla's Bergamot build, as shipped in Firefox**: `bergamot-translator` v0.6.0 from [mozilla/translations](https://github.com/mozilla/translations) (`inference/`). Wasm built at `1de4a085…` (commit "Update BERGAMOT_VERSION (#1140)", 2025-06-04). Glue stamped `eea6e5a8…` (commit "Make it more clear that bergamot-translator.js is generated code (#1359)", 2026-01-26) | Maintained. Firefox vendors the glue in `toolkit/components/translations/bergamot-translator/`; its moz.yaml names origin `mozilla/translations`, release v0.6.0 and revision `eea6e5a8…`. The wasm ships through Remote Settings (`translations-wasm` record "3.0": `release` v0.6.0, `revision` `1de4a085…`, `fx_release` 141.0a1). Firefox ships these two files together today. The old `mozilla/bergamot-translator` repository was archived on 2026-11-27; the code now lives in `mozilla/translations`. | MPL-2.0 | **Chosen** |
| npm [`@browsermt/bergamot-translator`](https://www.npmjs.com/package/@browsermt/bergamot-translator) 0.4.9 | Last published 2022-10-03. It predates the v2 models (`srcvocab`/`trgvocab` for CJK, `intgemm.alphas`) and Firefox's later fixes. | MPL-2.0 | Stale |
| npm `@mkljczk/bergamot-translator` 0.4.16 | Published 2025-12-13. A personal fork on Codeberg with one maintainer, which adds `@oneidentity/zstd-js` and `@types/node`. | MPL-2.0 | Not chosen: a single-maintainer supply chain for a native-code engine |
| Chromium built-in `Translator` / `LanguageDetector` (Chrome 138+) | The pinned Electron 44.10.0 (Chromium 152.0.7977.169) exposes both objects, but they never work: detection rejects with "Model not available" and `Translator.create` hangs. An Electron maintainer: "for legal reasons we'll probably not be able to use Chrome's builtin models" ([electron#48567](https://github.com/electron/electron/issues/48567), open since 2025-10-15). The API is also not available in workers, and it downloads Google's models. | n/a | **Unavailable** in Electron |
| `@huggingface/transformers` 4.3.2 + `onnxruntime-web` 1.31.1 + Opus-MT models | Maintained. Its dependencies include `sharp` and `onnxruntime-node` (native code), and `onnxruntime-web` alone unpacks to 150 MB. The models are larger and slower on CPU than Bergamot's int8 models. | Apache-2.0 / MIT; Opus-MT models CC-BY-4.0 | Not chosen: dependency weight and a new model licence |

### 2.2 Why the Firefox build, vendored rather than from npm

- **It is what Firefox runs.** Every Firefox desktop user on 141+ runs this wasm against these models, so it has the broadest testing of any on-device engine. Mozilla's registry keeps the model format and the engine version in step.
- **No npm package carries it.** Mozilla publishes the wasm through Remote Settings and the glue in mozilla-central. Vendoring it takes:
  - **Pins.** `desktop/translation/pins.json` holds, for the wasm and for the glue, the URL, sha256, size and upstream revision: `1de4a085…` for the wasm and `eea6e5a8…` for the glue. The precedent is `scripts/desktop-pins.sh`, which pins Electron by version and hash and says in its header that a change "needs the same care as a dependency change (Nick's sign-off)". `pins.json` carries the same header rule.
  - **Fetch.** `scripts/desktop-translation-fetch.sh` downloads both files into `~/.cache/conch/translation/`, refuses a mismatched hash or size, and copies them into the build tree after `desktop-build.sh` has wiped `desktop/out` (§10, D1).
- **One delivery path for the wasm.** The wasm is never served over `conch-app:`. Main reads it from the app (`out/engine-vendor/bergamot-translator.wasm`), checks its sha256 against `pins.json` (compiled into main) **at run time, on every load**, and sends the bytes to the engine. The worker hands them to the glue as `Module.wasmBinary`, so the engine never fetches anything. The glue is plain JavaScript. The engine host serves it from its own asset manifest, and the build checks the manifest's hash for it against `pins.json`.
- **The glue works under a strict CSP.** The glue contains no `eval` and no `new Function`: embind is built without dynamic execution, so only wasm compilation needs `'wasm-unsafe-eval'`.
- **The fast gemm is Firefox-only.** The glue looks for `WebAssembly.mozIntGemm`, a privileged Firefox intrinsic. Without it, the glue uses `fallbackGemm` (wasm → JS → wasm). Mozilla's own benchmark (bug 1746631, en→es) measured 105 words/s with wasm gemm, against 440 with the intrinsic and 625 with native AVX2. Electron always takes the fallback path, which is the main cost in §8. A relaxed-SIMD build is upstream's possible future fix (bug 1713056). We do not patch the engine.
- **A reproducible-build check is a follow-up, not a gate.** D9 rebuilds the wasm from `mozilla/translations@1de4a085` with `inference/scripts/build-wasm.py` and a pinned Emscripten, and compares hashes. Until then we trust Mozilla's published artifact, pinned by hash, as Firefox users do.

## 3. Models

### 3.1 Source and licence

- **Source:** Mozilla's Firefox Translations models, trained by [mozilla/translations](https://github.com/mozilla/translations). Its README says: "The model files are distributed under the MPL 2.0 license". The older [firefox-translations-models](https://github.com/mozilla/firefox-translations-models) repository was archived on 2025-12-15 ("not maintained anymore"). Models are now published to Remote Settings (`main/translations-models`, 742 records on 2026-12-13) and to the registry at `storage.googleapis.com/moz-fx-translations-data--303e-prod-translations-data/db/models.json` (generated 2026-12-13).
- **Licence:** every set we would use is MPL-2.0. Under Mozilla's statement, the training data's licences do not attach to the published weights. NLLB (CC-BY-NC-4.0) and fastText `lid.176` (CC-BY-SA-3.0) are not used.
- **What a pack is.** A **pack is one direction**: `model.*.intgemm.alphas.bin` (int8), `lex.50.50.*.s2t.bin` (lexical shortlist), and either one `vocab.*.spm` or, for CJK, a `srcvocab` and a `trgvocab`. The engine needs the files in aligned memory: 256 bytes for the model, 64 for the others (Firefox's `MODEL_FILE_ALIGNMENTS`).

### 3.2 The pairs asked about

The rows are the highest released version Firefox desktop receives (Remote Settings). Quality is Mozilla's registry figure on `flores200-plus`. COMET-22 runs from 0 to 1, and 0.85–0.90 is good, fluent machine translation. Sizes are model, shortlist and vocabularies together, uncompressed.

| Direction | Architecture | Version | Size | COMET-22 | chrF |
| --- | --- | --- | --- | --- | --- |
| en→es / es→en | base-memory | 2.1 / 2.0 | 36.6 / 37.0 MB | 0.854 / 0.857 | 56.1 / 58.1 |
| en→fr / fr→en | base-memory | 2.0 / 2.0 | 36.7 / 37.2 MB | 0.865 / 0.886 | 70.8 / 68.1 |
| en→de / de→en | base-memory | 2.1 / 2.0 | 36.7 / 37.3 MB | 0.867 / 0.881 | 65.9 / 67.4 |
| en→pt / pt→en | base-memory | 2.1 / 2.0 | 36.3 / 37.0 MB | 0.889 / 0.887 | 72.0 / 71.2 |
| en→zh-Hans / zh-Hans→en | base-memory / base | 2.2 / 2.0 | 51.9 / 70.1 MB | 0.863 / 0.861 | 33.1 / 58.1 |
| en→zh-Hant / zh-Hant→en | base-memory | 2.0 / 2.0 | 49.5 / 51.8 MB | n/a in registry | n/a |
| en→ja / ja→en | base-memory / base | 2.3 / 2.0 | 49.6 / 70.3 MB | 0.900 / 0.862 | 39.6 / 56.4 |
| en→ru / ru→en | base / base-memory | 2.0 / 2.1 | 46.7 / 36.9 MB | 0.876 / 0.850 | 58.9 / 60.7 |
| en→ar / ar→en | base-memory | 2.2 / 2.2 | 35.6 / 37.0 MB | 0.860 / 0.860 | 61.3 / 64.8 |

The 16 directions in the table, without zh-Hant, total **693.0 MB**. chrF is low for Chinese and Japanese targets because of how chrF counts characters, so COMET is the figure to compare. Korean, for comparison, is 67.6 MB (en→ko, 2.0) and 69.5 MB (ko→en, 2.0). Ukrainian→English is still a 21.9 MB `tiny` model.

### 3.3 Coverage and pivoting

- **114 directions** reach Firefox desktop, all English-centric: 58 source languages and 58 targets, English included, on 2026-12-13. There is no direct non-English pair. The highest version of every one of them together comes to 3.74 GB.
- **Pivot.** es→fr runs es→en and then en→fr in one engine. Bergamot's `BlockingService.translateViaPivoting`, which Firefox also uses, does this. **A pivot needs two packs**: for es→fr, 37.0 MB + 36.7 MB = 73.8 MB on disk, both loaded in memory, and about twice the CPU time. Errors compound across the two steps. A pivoted result is still `translated`, and the indicator says "Translated from Spanish". The UI does not show the pivot, because the person's question is about the source language. Main logs it for diagnostics.
- **Which records are pinned.** For each direction, `scripts/desktop-translation-models.sh` takes the records whose `filter_expression` is empty or holds for Firefox desktop release (`env.appinfo.OS != 'Android' || env.channel != 'release'`). It takes the **highest version** among them, and **every file of that one version**: never a mix of versions. Nightly-only records are never used. Each file's sha256, size and Remote Settings `location` go into `desktop/translation/models.json`. A script test covers the version choice and the no-mixing rule. The manifest is regenerated by the script and reviewed as a diff, and the app never fetches it at run time.

## 4. Delivery

### 4.1 Options

| | Mozilla's CDN, on demand | Served by conchd | Bundled in the installer |
| --- | --- | --- | --- |
| Who learns what | Mozilla's CDN sees the device's IP address, the time, and which file. A record's location maps publicly to a direction. It does not see message text, the account or the server. | The operator, who already sees plaintext (ADR-016, ADR-017), learns which packs a person fetched. No third party is involved. | Nobody |
| Server work | None. It works against every conchd version. | A new optional route, about 37–70 MB of storage per direction, a fetch tool or an operator step, and API parity (ADR-001). Older servers get nothing. | None |
| Size | Only the packs a person chooses | Same, plus the server's copy | The 16 directions above ≈ 693 MB; all 114 ≈ 3.74 GB. Not acceptable |
| Integrity | Pinned sha256 and size in the app | Same pins, so a server cannot substitute a model | Covered by the app's manifest |
| Availability risk | Mozilla could remove an old record. The pinned hash then fails closed with `failed`, `model_unavailable`. | Depends on the operator | None |

### 4.2 Decision: Mozilla's CDN, on demand, pinned and consented (Nick, 2026-12-13)

Main downloads packs only after the person confirms a download dialog that main draws. It downloads from `https://firefox-settings-attachments.cdn.mozilla.net/<location>`, and keeps a file only if both its sha256 and its size match the manifest compiled into the app.

The privacy argument:

- **On the device path, message text never leaves the computer.** The download does not change that. It happens once per direction per computer, not once per message. It carries no message content, account, server address, cookie or Conch identifier.
- **What it does reveal** is that this IP address wanted, say, the Spanish→English pack. Firefox users already give the same host the same signal, and it is far less than what the server path reveals (the server sees every message it translates). The dialog is a per-language prompt. It lists the directions it covers underneath, says so plainly and names the host: "To translate Spanish on this computer, Conch downloads a 37 MB language pack from Mozilla (firefox-settings-attachments.cdn.mozilla.net). Mozilla sees your IP address and which pack, not your messages."
- **Serving packs from conchd** would remove the third party. But it would put model hosting on every operator, need a server slice and API parity, and leave on-device translation dead on any server that did not opt in. It stays a follow-up mirror (D10). The pinned hashes make any mirror safe, because a mirror can only serve bytes the app already trusts.
- **Bundling** is the most private, but even eight languages would add about 693 MB to every install.

Rules for the download (D4):

- **Only main downloads, with Node's `fetch`**, the client `api/client.ts` already uses. Proxies are refused (`api/trust.ts` already refuses to start when the environment names one). `redirect: 'manual'`, and any 3xx is a failure: **no redirect is followed, to any host**. Only `https`. Node's `fetch` keeps no cookies and sends no credentials. It sends its default headers, which include `User-Agent: node` and `Accept: */*`, and nothing that identifies Conch, the person or the server. The host is a constant in the code, not a setting. Before this, main talked only to the profile's conchd; the renderer and the voice helper reach LiveKit. This is the one host main adds, for this one purpose.
- **Consent is drawn by main, with bounds.** The renderer may only ask main for a **direction key taken from the compiled manifest**. Main refuses any other key. Main then shows a native dialog (`dialog.showMessageBox` on the chat window) naming the direction or directions, the total size and the host. Nothing downloads unless the person clicks Download in that dialog. Main runs **one download at a time**, and **caps all packs together at 2 GB** on disk; past the cap it refuses, and Settings says which packs to remove. **Residual:** a compromised renderer can open the dialog over and over (a nuisance), and it could try to talk the person into a click. It cannot pick a host or a file outside the manifest.
- **Consent covers exactly what is needed.** It is recorded per direction and shown as a per-language prompt. For es→en that is one pack. For es→fr it is two (es→en and en→fr), and the dialog shows both and their total. Consent is per computer, not per account: it is kept in **`userData/translation/packs.json`** (mode 0600, replaced atomically), because `settings.json` holds only booleans. That file also holds the installed files and the declined languages (§7.4). Removing a pack in Settings deletes its files and its consent.
- **Verification.** Main streams each file to a temporary file under `userData/translation/models/`, bounds it by the manifest's size, and computes its sha256 while streaming. If both match, the file is renamed to `<sha256>.bin` (mode 0600). On any mismatch it is deleted. Every load hashes the file again before main sends its bytes to the engine; for about 37 MB that costs 50–100 ms, cheap next to loading the model.
- **Updates.** A new Conch release may pin newer model versions. **A pack whose files are not the pinned ones cannot be used until the person updates it.** Settings and the per-message affordance show "Spanish pack out of date · Update (37 MB)", and the item is reported as a missing pack (§7.3), never as a failure. Nothing downloads in the background. Old files are deleted once the update is verified.

## 5. Where it runs

### 5.1 Options

| | Worker in the chat window's renderer | Electron `utilityProcess` | Hidden sandboxed engine renderer (**chosen**) |
| --- | --- | --- | --- |
| Sandbox | Chromium renderer sandbox | Electron documents none. It is a Node process with the user's privileges, so treat it as unsandboxed. | Chromium renderer sandbox (`sandbox: true`) |
| Network a compromised engine could reach | The chat window's: `connect-src wss: https:` plus main's filter (linux-desktop §3). WebTransport and WebRTC are accepted residuals there. | **Any host**, through Node's `net` and `http`. `session.webRequest` does not see Node sockets. | HTTP, WebSocket and WebTransport are refused by `connect-src 'none'` and main's filter on its own partition. WebRTC is restricted (§5.4). |
| CSP change | `'wasm-unsafe-eval'` and `worker-src 'self'` in the chat window's CSP, which every chat script then gets | None: CSP does not govern Node | Only in the engine document's CSP. The chat window is unchanged. |
| Memory and crashes | 250–400 MB inside the chat window's process. An out-of-memory error crashes the window. | Separate process. A crash is isolated. | Separate process. A crash is isolated, and main starts a new engine on the next request. |
| Model bytes | Pass through the chat renderer | Main → utility process | Main → engine renderer. The chat window never holds model bytes. |
| Precedent | — | Electron's suggested place for CPU work | Firefox runs translation in a separate inference process |

### 5.2 Decision: a hidden, sandboxed engine renderer

- **Window.** Main creates a `BrowserWindow` with `show: false`. It uses the pinned `webPreferences()` of `window.ts` (sandbox, context isolation, no Node, no webviews), plus one more pinned key, **`backgroundThrottling: false`**. A never-shown window is otherwise throttled, and the page's relay runs on its main thread. D2 measures latency with and without the key, and the key's value is pinned by the same test as the rest of the list. The window gets its **own in-memory partition**, `conch-engine-<generation>`, and a **separate preload of about 20 lines**. That preload's only job is to receive one `MessagePort` from main and hand it to the page. It has no `contextBridge` surface and no `ipcRenderer.invoke`. The window loads `conch-app://engine/index.html`.
- **Guarded, never owned.** `ipc.ts` keeps answering only the chat window's `webContents`. The engine's contents is **never an owned sender**: any IPC from it is refused. `guards.ts` applies to it in full. It may not navigate, open windows, download, or get any permission. Its partition's `onBeforeRequest` cancels everything except `conch-app://engine/` assets, and that partition serves host `engine` only, never `ui`. D2 tests the filter, the navigation refusal and the per-partition host on the engine session.
- **Owner and app lifecycle.** `app.ts` treats every `BrowserWindow` as a candidate for close-to-tray and quit (`browser-window-created`, `window-all-closed`). It also hooks every `webContents` for update notices (`did-finish-load`, `did-fail-load`, `render-process-gone` → `installed.pageStarted/pageFailed`). The engine is excluded from all of these. **The engine is destroyed when its owner window closes**, so `window-all-closed` still fires and closing still quits. An engine crash is handled by the engine's own supervisor, never reported as a failed page. D2 adds `app.ts` to its files and a test that closing the chat window with the engine alive quits the app.
- **Worker.** The engine page starts one **classic** dedicated Worker (`conch-app://engine/worker.js`, built by Vite as a single classic script). The worker loads the pinned glue with `importScripts('vendor/bergamot-translator.js')`, that is `conch-app://engine/vendor/bergamot-translator.js`, so those pinned bytes are served as they are and never pass through the bundler. D1's copy step places the glue at `desktop/out/engine/vendor/` after the engine bundle is built (D2's Vite config does not empty that directory) and before `manifest.ts` runs, in every build path. Only the wasm goes to `out/engine-vendor/`. It instantiates the wasm from the bytes main sent, runs `BlockingService`, and runs `eld` beside it. The page's main thread only relays messages, so it stays responsive for cancelling and shutting down.
- **Protocol (main ↔ engine).** Fixed message types with size limits, defined and validated on both sides in `desktop/shared/translation-engine.ts`:
  - requests: `init {wasm: ArrayBuffer}`, `load {direction, files: ArrayBuffer[]}`, `detect {id, text}`, `translate {id, segments[], source, target, pivot}`, `cancel {id}`, `unload {direction}`;
  - replies carry the request's id.

  A `MessagePortMain` cannot transfer an `ArrayBuffer`, so **buffers are copied**. Main briefly holds the file plus its copy, about 140 MB for a 70 MB pack, and drops both once the engine acknowledges. D2 measures main's peak. Limits: 8,000 characters per message, 50 messages per batch. Main checks every reply: an id it asked for, one output segment per input segment, and every placeholder intact (§7.3).
- **Chat window ↔ main.** New bridge functions: `translateOnDevice(request)` and its `TRANSLATION_EVENTS` subscription (D6), and `listLanguagePacks`, `downloadLanguagePack` and `removeLanguagePack` (D4). Each is checked like every other bridge call (`ipc.ts`: sender, frame, origin, generation, schema, size, rate). A compromised chat renderer can make the engine translate text. It cannot reach the engine, the models or the network directly.
- **Lifecycle.** The engine starts lazily on the first request. It is destroyed after **5 minutes** idle, and on sign-out, profile switch, owner close or quit; destroying it frees its memory in one step. If the engine crashes, pending items become `failed` with `engine_error`, and the next request starts a new engine. After three crashes in 10 minutes, on-device translation is off for the rest of the run, and Settings says why.

### 5.3 CSP

```
default-src 'none'; script-src 'self' 'wasm-unsafe-eval'; worker-src 'self';
connect-src 'none'; img-src 'none'; style-src 'none'; font-src 'none';
media-src 'none'; object-src 'none'; base-uri 'none'; frame-src 'none';
frame-ancestors 'none'; form-action 'none'
```

- `scheme.ts` serves this for host `engine` only. Today the scheme serves host `ui` only, from one manifest, with one CSP. **D2** makes the host a parameter: each host has its own manifest and its own CSP, and `ui`'s policy stays byte-for-byte unchanged. A worker's CSP comes from its own script's response headers, so `worker.js` carries the same policy.
- `'wasm-unsafe-eval'` allows WebAssembly compilation only. It does not allow `eval`, which `'unsafe-eval'` would. Chromium has supported it since version 97, and the pinned Electron 44 is Chromium 152.
- **Never in the browser.** conchd's `webCSP` (`internal/server/static.go`) is untouched. The browser `/app/` has no on-device translation and keeps only the server path. Two tests pin this:
  - a Go test (`internal/server/static_test.go`, D2) that `webCSP` and `webCSPFor(...)` contain no `wasm-unsafe-eval`;
  - a desktop unit test that the `ui` host's `CONTENT_SECURITY_POLICY` contains no `wasm-unsafe-eval` and keeps `worker-src 'none'`.

### 5.4 Network from the engine, honestly

linux-desktop §3 and §10 record that main's request filter never sees WebRTC (ICE, STUN, TURN) or WebTransport (`guards.ts`: they "never reach onBeforeRequest"). For the engine:

- **WebTransport** is subject to the page's CSP `connect-src`, and the engine's is `'none'`. D2's packaged smoke proves a `new WebTransport('https://…')` from the engine page fails. The CSP is enforced inside the renderer, so it binds the page as written. It does not bind a renderer whose process is already compromised.
- **WebRTC** is subject to neither the CSP nor the filter. The engine session gets `webContents.setWebRTCIPHandlingPolicy('disable_non_proxied_udp')` and a permission handler that denies every permission (media, display capture, everything else). That policy stops direct UDP. It does not block WebRTC: it forces traffic over TCP, so **TURN over TCP to a server the page names is expected to work**. (Main's refusal of proxies applies to its Node `fetch`, not to the engine session.) D2's smoke opens an `RTCPeerConnection` from the engine page against a local STUN and TURN listener, over UDP and over TCP. It asserts that no UDP packet arrives, and it records the TCP result. D2 adds an engine row to linux-desktop §10, beside the chat window's existing WebRTC and WebTransport row. The row states TURN over TCP as an **expected, accepted residual**. It also states that the engine's CSP is enforced inside the renderer and does not bind a compromised one. To use the residual, an attacker would first have to escape the wasm sandbox into the engine page's JavaScript, and that page holds only our script and the pinned glue.

## 6. Language detection on the device

The server path detects through the provider and refuses client-side detection (chat-translation §3), so that every client decides "same language" the same way. On-device translation has no server step, so detection has to run on the device. This exception holds **only for the device provider**, and the ADR-021 amendment records it (§10). The thresholds stay the shared constants `TranslationAutoMinConfidence` (80) and `TranslationAutoMinLetters` (12), already exported to TypeScript.

| Candidate | Licence | Size | Notes | Verdict |
| --- | --- | --- | --- | --- |
| **`eld` 2.1.1** (Nito-ELD, published 2026-11-05) | Apache-2.0 | n-gram databases as JS modules: extrasmall 0.95 MB, small 1.6 MB, medium 2.0 MB, large 4.5 MB of source | 60 languages, including en, es, fr, de, pt, zh, ja, ru and ar. Pure JavaScript with no dependencies, and no eval, wasm or `fetch`; the static entries (`eld/small` and the others) use no dynamic import. Returns scores and `isReliable()`. RAM per its README: about 37 MB (XS) to 138 MB (L) | **Chosen**: `small`, unless D5's corpus shows `medium` is needed |
| fastText wasm + `lid.176.ftz` (Firefox's detector) | MIT engine; **model CC-BY-SA-3.0** | 0.95 MB wasm + 0.94 MB model | 176 languages, and what Firefox uses. It would bring a share-alike licence into the shipped app | Not chosen: a new licence, and a second wasm |
| CLD3 via `cld3-asm` 4.0.0 | MIT wrapper, Apache-2.0 CLD3 | 6.6 MB unpacked | Last published 2023-12-31. Needs wasm | Not chosen: stale |
| `franc-min` 6.2.0 | MIT | 0.13 MB | Trigram-based and weak on short text. Last published 2024-01 | Not chosen |

**Mapping to the wire:**

- **Confidence.** `eld`'s scores are not percentages. D5 fits a monotone table that maps them to a whole-number `confidence`, so that "≥ 80" means at least 95 % precision on the shared corpus. `isReliable() === false` caps confidence at 79. The table and its test live with the code.
- **No language detected.** If `eld` returns no language (for example, only an unsupported script), there is no `source_lang`. In auto mode the item is `uncertain` without `source_lang`, which T1's `Validate` allows. In explicit mode it is `failed` with the new reason **`language_undetected`**. Retry is offered. It is never `unsupported_language`, because that state requires a `source_lang`.
- **Chinese.** `eld` answers `zh`, but Mozilla's models are `zh-Hans` and `zh-Hant`. The detector chooses by script, counting characters that exist only in Traditional or only in Simplified. Ties go to `zh-Hans`. A wrong choice is a known limitation, because there is no way to override the source language in the first slices.
- **Mixed-language messages** count as their dominant language, as on the server.

## 7. Fit with the design and T1's wire types

### 7.1 One type, one renderer

The on-device path produces **`MessageTranslationV1` objects that are field-for-field what the server would send**. T3's components (indicator, Show original, menu items, matching, scroll anchor) therefore render either kind without knowing which path produced it. In `web/src/translation/` (T3), a `TranslationSource` interface has two implementations:

- `ServerSource`: REST plus `conch.translation_ready.v1` frames, as T3 designs it.
- `DeviceSource`: `web/src/platform/desktop/translation.ts`, which calls `window.conchDesktop.translateOnDevice` and its event stream. It exists only in the desktop build, through the existing `#platform-selected` alias, so the browser bundle never contains it.

A desktop router in front of the two picks the source for each message, by the rule in §7.5.

### 7.2 Schema change (additive, through the `schema-change` skill)

| Change | Why |
| --- | --- |
| `TranslationLocality` gains **`device`**. For `device`, `endpoint` must be empty; today it must be an http(s) URL. `provider.id` is `device:bergamot-v0.6.0+1de4a085:<first 16 hex of the sha256 of models.json>`, under the 128-byte limit. | "About translation" and the first-use sheet say "Translated on this computer". The provider id changes whenever the engine or the pinned models change, so the client's reset rule drops what is shown (§7.5). |
| `TranslationReason` gains **`model_unavailable`** (download failed, or a hash or size mismatch), **`engine_error`** (engine crash or load failure), **`engine_timeout`**, and **`language_undetected`** (explicit mode, no language detected) | The type's own comment says "the list may grow without a version bump", and clients show an unknown reason as a generic failure. |

**Where `device` is refused.** `MessageTranslationV1.Validate` accepts `device`, because the device path builds those objects. It is refused in three places:

1. `TranslationSettingsV1.Validate`: a server's settings never name a `device` provider;
2. conchd's emit path: T2's translate handlers and frame builder never emit `device`, pinned by a server test;
3. the client's `ServerSource`: it drops any item or frame from the server whose `provider.locality` is `device`, as malformed (a D7 test).

No version bump is needed, because every value is additive.

### 7.3 States, parts and the bridge envelope

**Who does what.** The chat renderer sends main what it already holds for each message: `kind`, `channel_id` or `conversation_id`, `message_id`, `revision` (`COALESCE(edited_at, created_at)` in milliseconds, as the server computes it), the **body**, and whether the message is a file, a payload or removed. **Main runs segmentation**, with **one shared module** that both the web client and main import: `web/src/translation/segments.ts`. desktop main already imports types from `web/src/` (`installed.ts`). Main sends the engine only prose segments with numbered placeholders, and builds `parts` from the engine's output.

The device path follows the server's decision order (chat-translation §3):

| Server step | On the device |
| --- | --- |
| Segmentation and placeholders into `parts` (chat-translation §4.2) | **The same rules, in the shared TypeScript module.** Both it and T2's Go segmenter are tested against **one shared vector file**, `pkg/schema/testdata/translation-segments-v1.json` (input body → segments, placeholders, expected `parts`). Whichever lands first creates the file, and the other conforms. If a placeholder does not come back exactly once, the result is `failed` with `markup_lost`, as on the server. Bergamot's HTML mode is not used. |
| `no_text`, `not_translatable` | Decided by main with the same rules: no prose left; a file, a payload or a removed message. |
| `same_language` | The detected language equals the target, or, in auto mode, is in `never_translate`. |
| `uncertain` | Auto mode only: confidence below 80, fewer than 12 letters, or no language detected (§6). |
| `unsupported_language` | The manifest has no pack for the pair, neither direct nor through English. The envelope marks it **fallback-eligible** (below). |
| A pack exists but is not installed or out of date | **Not a `MessageTranslationV1` state.** Reported in the envelope as `needs_pack` (below). |
| `pending` | Queued, loading or translating. The indicator says "Translating…". |
| `translated` | `parts`, `source_lang` and `confidence` filled in. |
| `failed` | `markup_lost`, `model_unavailable`, `engine_error`, `engine_timeout`, `language_undetected` (explicit only), or `queue_full` (more than 200 queued). **Timeout:** the clock starts when the engine begins the item, not when it is queued. The limit is 10 s plus 50 ms per input word: twice the slowest throughput expected in §8. |
| `translation_off` | **Enforced by the client** (see below). Covers a channel whose policy is `off` (T7), and a server whose own switch is off. |
| `remote_not_allowed`, `rate_limited`, `limit_reached`, `not_found` | Never produced on the device. There is no remote party and no server bucket, and a client translates only messages it already shows. |

**The bridge envelope.** `TRANSLATION_EVENTS` carries a desktop-local shape, defined in `web/src/platform/desktop/bridge.ts` beside the other bridge types. It never goes over the wire:

```ts
type DeviceTranslationEvent =
  | { kind: 'result'; item: MessageTranslationV1; fallback?: true }
  | { kind: 'needs_pack'; request_id: string; message: DeviceMessageKey;   // kind, ids, revision, target
      source_lang: string; confidence: number;
      directions: { from: string; to: string; bytes: number; update: boolean }[];
      total_bytes: number };
```

- **`fallback: true`** appears only on `unsupported_language`, and means "no pack exists for this pair". The router (§7.5) may then ask the server.
- **`needs_pack`** means a pack exists in the manifest but is not installed, or is out of date (`update: true`). The UI acts on it as below. Nothing is sent to the server.

**The channel policy and the server switch.** ADR-021 Decision 3 says conchd enforces the remote-processing rule and that "clients never enforce it alone". That holds for every path where text leaves the device. The device path is different: no text leaves the computer, and conchd has nothing to enforce. So a channel policy of **`off` is enforced by the client alone**. Main reads the channel's `translation` setting (T7) and answers `translation_off`. A policy of `self_hosted_only` allows the device, since the device is more local than self-hosted. **The operator's server switch wins:** if the server has a provider and `TranslationSettingsV1.enabled` is `false`, device translation is off too, and a server-scope `conch.translation_reset.v1` with reason `off` drops device translations as well. A server with no provider (settings `404`) does not restrict the device. The ADR-021 amendment records all of this (§10).

### 7.4 Auto mode, Show original, `lang`/`dir`, never-translate

- **Auto mode:** the same preference fields (`TranslationPreferencesV1.auto`, `target`, `never_translate`). It asks only for messages in or near the viewport, newest visible first, in batches of up to 50. The engine runs one batch at a time, and a batch scrolled out of view is cancelled before it starts. It makes at most `TranslationAutoMaxAttempts` (3) attempts per message, then shows the single "Translation is unavailable right now" banner.
- **Auto mode with a missing pack:** **no dialog opens unprompted.** The message shows a quiet one-line affordance, "Download Spanish to translate", with a Not now action. Not now is **remembered per language** in `packs.json`. After that, auto mode shows nothing for that language, and Settings → Language packs lists it as declined, with Download.
- **Explicit:** Translate, Translate to… and Retry skip the threshold and the never-translate list, as on the server. If a pack is missing, the action opens main's download dialog (§4.2) right away. That is the person's own act.
- **Show original / Show translation:** pure UI, per message and per session, the same as on the server path.
- **`lang` / `dir`:** the translated body carries `lang` = target and `dir="auto"`. The original carries `lang` = the detected `source_lang` when known. Arabic and Hebrew lay out right to left.
- **Where the preference lives.** `TranslationPreferencesV1` is stored on the server, so every client follows it. `GET/PUT /v1/translation/preferences` **answers whether or not the server has a provider** (the principal's decision, §11). Without a provider is exactly when the device path matters. This changes chat-translation §6.1 ("hidden entirely when the server has no provider") for the preferences route only. The settings route and the server-provider controls stay hidden without a provider. The change ships as D0. Against a server older than D0, main keeps the same shape locally per profile (D7).
- **Cache:** results are kept in memory only, keyed like the server cache (kind, id, revision, target, provider id), as an LRU of 2,000 items cleared on sign-out and profile switch. Nothing translated is written to disk, so DM translations never land in a file.

### 7.5 Which path translates (Nick, 2026-12-13)

**On the computer by default.** The server's provider is a fallback, and only when both conditions hold:

1. **The pair has no on-device pack**: the item is `unsupported_language` with `fallback: true`. A `needs_pack` item never falls back. The person gets the affordance or the dialog (§7.4), and nothing goes to the server.
2. **The reader has consented to that provider**: they have accepted its disclosure (`disclosure_ack_provider_id` equals the current `provider_id`, chat-translation §5.2). Without that, the item stays `unsupported_language` and offers "Translate with the server's provider…", which opens the server's disclosure sheet.

Every server rule still applies to a fallback request: the locality rule, the hosted opt-in, the author veto, channel policy and limits (ADR-021). So a private conversation under a hosted provider can still answer `remote_not_allowed`.

| Server has | Pair has an on-device pack (installed or not) | Pair has no on-device pack |
| --- | --- | --- |
| No provider | This computer | `unsupported_language` |
| A provider, its switch off | `translation_off` (§7.3) | `translation_off` |
| A provider, disclosure not accepted | This computer | `unsupported_language`, offering "Translate with the server's provider…" |
| A provider, disclosure accepted | This computer | The server's provider, auto and explicit, under the server's rules |

**Two sources in one conversation.** A conversation can show results from both providers, so the client applies the reset rule (chat-translation §4.5) **per source**. It knows one device provider id and one server provider id. A server `provider_changed` reset, or a new epoch, drops only translations that came from the server. A change of the device provider id (a new engine or new model pins) drops only those that came from the device. A server reset with reason `off` drops both (§7.3). "About translation" names each message's source.

## 8. Performance

These figures are **estimates**, from Mozilla's measurements and the model sizes. D2 measures them on Nick's Linux PC and on a modest Windows PC. D2 fails if a measured figure exceeds its bound below by more than 50 %.

| | Estimate | Basis |
| --- | --- | --- |
| Engine memory, one direction loaded | 250–400 MB in the engine process | Firefox's perf tests: inference process 219–254 MiB peak with tiny models, 344–395 MiB stabilized with base (bug 1947840, macOS). A 128 MB workspace (Firefox's config), plus a 32–60 MB model in aligned wasm memory, plus vocabularies and shortlist. `eld` small adds about 40–50 MB |
| Two directions loaded (a pivot) | About +40–70 MB per extra model | Model size; the workspace is shared |
| Hidden renderer baseline | About 50–80 MB | A blank sandboxed Chromium renderer |
| Main, while loading a pack | About +140 MB for a 70 MB pack, briefly | The file and its copy (§5.2) |
| Cold start | About 1–2 s: 100–300 ms to compile the 5 MB of wasm, plus 0.5–1.5 s to hash and load a 37–70 MB pack | Typical V8 compile speed; the load is a copy into aligned memory |
| Throughput | Roughly **40–100 words/s** on one core with base-memory models on the fallback gemm | Mozilla: 105 words/s with wasm gemm (bug 1746631, older tiny models). Base-memory has about 31 M parameters against about 17 M for tiny |
| One message | About 0.2–0.6 s warm and 1.5–2.5 s cold for 15–25 words. Time grows linearly with length: a 500-word message takes about 5–12 s | From the two rows above |
| A 50-message auto batch (about 750 words) | About 8–20 s in all, with each message's result streamed as it finishes | One item per message |
| CPU | One core busy while translating, idle otherwise (`cpu-threads: 0`) | Firefox's config. Nothing runs when nothing is asked |
| Requirements | x86-64 with SSE4.1 (any CPU since about 2008) or arm64, and wasm SIMD | Mozilla requires SSE4.1 for Firefox Translations (bug 1811908). Electron 44's V8 has wasm SIMD |

**Policy:** one engine and one batch at a time, the 5-minute idle unload, and auto mode only for the viewport. **The slow-computer rule** (D8): main keeps a running words-per-second figure for this computer in `packs.json`. Once it has measured at least 500 words below 30 words/s, auto mode on this computer is off by default, and Settings says "This computer is slow at translating; translate messages one at a time". Explicit Translate still works.

## 9. Dependencies and licences

| Item | Version | Licence | How it enters | New? |
| --- | --- | --- | --- | --- |
| Bergamot wasm (`bergamot-translator`) | v0.6.0 at `mozilla/translations@1de4a085`, Remote Settings record "3.0", sha256 `a3a89d9a…c2dc`, 4,960,506 bytes | MPL-2.0 | Fetched by `scripts/desktop-translation-fetch.sh` per `desktop/translation/pins.json`, packed in the app as `out/engine-vendor/`, and hash-checked by main at run time | Yes: a new pinned native-code artifact |
| Bergamot glue `bergamot-translator.js` | Firefox's vendored copy, stamped `v0.6.0+eea6e5a8` (`mozilla/translations@eea6e5a8`); sha256 pinned in `pins.json` | MPL-2.0 | Same fetch, served by the `engine` host from its own manifest | Yes |
| Translation models | Per §3.2, each file pinned by sha256 and size in `desktop/translation/models.json` | MPL-2.0 | Downloaded at run time after consent. Not in the repository or the installer | Yes: a runtime download |
| `eld` | **2.1.1** exactly | Apache-2.0 | A **devDependency** in `desktop/package.json`, like every other entry, **bundled by Vite into the engine worker**, so its code ships in the app once, inside that bundle. It has no dependencies of its own | Yes: the first package whose code ships in the desktop app |

- **No new licence enters a lockfile.** `eld` is Apache-2.0, already in `desktop/licences-allowlist.txt`, and it pulls in nothing else. The vendored files are not npm packages, so they are not in the lockfile.
- **MPL-2.0 ships in the app for the first time.** Today `desktop/licences-allowlist.txt` allows MPL-2.0 for lightningcss, a build tool. MPL-2.0 is file-level copyleft and names AGPL-3.0 as a "Secondary License" (§1.12), so it combines with Conch's AGPL-3.0. The obligations are to keep the notices and to tell recipients where the source is.
- **Third-party notices (D1).** `third_party/bergamot/` holds the MPL-2.0 text and a `NOTICE.md` naming the wasm (`mozilla/translations@1de4a085`), the glue (`@eea6e5a8`) and the models (MPL-2.0, from Mozilla, downloaded at run time). It is added as an electron-builder `extraResources` entry for every platform, so it lands at:
  - Linux (`.deb`): `/opt/conch-desktop/resources/third_party/bergamot/`
  - Windows: `<install dir>\resources\third_party\bergamot\`
  - macOS: `Conch.app/Contents/Resources/third_party/bergamot/`

  `desktop/build/check-release-asar.ts`, or the release guard, checks that it is present.
- **The allowlists change their wording.** The header of `desktop/deps-allowlist.txt` says "Every entry is a devDependency: nothing from node_modules ships in the app". `desktop/licences-allowlist.txt:6-7` says "Every package here is a build, lint or test tool: none ships in the app". `eld` is still a devDependency, but its code ships, so both comments name it as the one exception (D5).

## 10. Implementation plan

Each issue follows the issue template (Context / Files / Acceptance criteria / Required tests / Blocked-by) and is executable cold. "Shared corpus" means chat-translation §8's multilingual corpus. It lives at `internal/server/translate/testdata/`, the path T2 uses. T2 has not merged, so the first issue that needs the corpus (D2, otherwise D5) creates it, and T2 conforms.

**Build flag.** Every D-issue's code sits behind `CONCH_DESKTOP_TRANSLATION` (introduced by D1), a build-time define for desktop main and for the web client's desktop mode. `scripts/desktop-release-guard.sh` and `release.yml` refuse a release build with the flag set. So the feature cannot be reached in release builds until **D8's security pass removes the flag**.

**DA — ADR-021 amendment (docs, its own PR; Nick merges).**
*Files:* `docs/adr/ADR-021-optional-translation-providers.md` (an amendment section).
*Acceptance:* the amendment states:
- with no provider, the preferences route answers (it amends Decision 1's "When no provider is configured, nothing changes");
- `device` is a locality class, whose text never leaves the device;
- on the desktop, the device is the default path, with the server only as a consented fallback for pairs with no pack (§7.5);
- client-side language detection is allowed for the device provider only;
- channel policy `off` is enforced by the client on the device path, beside Decision 3's "Clients never enforce it alone";
- the operator's server switch also turns device translation off.

It records Nick's decisions of 2026-12-13 and the principal's decision on preferences (§11).
*Tests:* none (docs). Nick merges.
*Blocked by:* none.

**D0 — The preferences route without a provider (server-engineer).**
*Files:* the preferences handlers T2 adds (`internal/server/translate/` and the routes) and their tests. The texts this reverses:
- `docs/design/chat-translation.md:128` ("No provider configured → `404 translation_unavailable`", the same body on every route): preferences is now the exception;
- `:300` (T2's "with no flag conchd behaves exactly as before");
- `:307` (T9 "spike only"), which this design supersedes;
- `pkg/schema/translation.go:30-31` ("With no provider configured every route answers 404 …");
- #2842's checklist line "No behaviour change while no provider is configured (ADR-002)", which needs a note on the issue.

*Acceptance:*
- `GET/PUT /v1/translation/preferences` answers members whether or not a provider is configured.
- With no provider, `PUT` stores `target`, `auto` and `never_translate`. It refuses a `disclosure_ack_provider_id` or `hosted_opt_in_provider_id` that is not the current provider's, and with no provider there is none.
- `/v1/translation/settings` and the translate routes still answer `404 translation_unavailable` without a provider.
- Guests still have no preferences.

*Tests:* table rows with and without a provider: GET defaults, a PUT round-trip, provider-bound fields refused without a provider, a guest refused. The existing no-provider tests of the settings and translate routes still pass.
*Blocked by:* DA, T2 (which adds the route). If T2 has not merged, D0 folds into T2's scope.

**D1 — Vendored engine pins, fetch and notices (desktop).**
*Files:*
- `desktop/translation/pins.json`, with both revisions and a header rule like `scripts/desktop-pins.sh`'s;
- `scripts/desktop-translation-fetch.sh` and its test;
- `scripts/desktop-build.sh`: the fetch runs after the `rm -rf desktop/out` at line 52. Its copy step puts the wasm in `desktop/out/engine-vendor/` and the glue in `desktop/out/engine/vendor/`, after the engine bundle and before `manifest.ts`;
- `desktop/build/electron-builder.config.json`: `files` gains `out/engine-vendor/**`, and an `extraResources` entry for `third_party/bergamot/` on every platform;
- `.github/workflows/ci.yml` (the Windows and macOS desktop steps at lines 870-871 and 1072-1073, which build without `desktop-build.sh`) and `.github/workflows/release.yml` (lines 433-434): the same fetch step;
- `third_party/bergamot/` (MPL-2.0 text, `NOTICE.md`);
- `desktop/build/check-release-asar.ts`;
- the `CONCH_DESKTOP_TRANSLATION` build flag: its defines in `desktop/vite.*.config.ts` and in the web client's desktop-mode `web/vite.config.ts`, read by every translation module and bridge registration;
- `scripts/desktop-release-guard.sh` and its test, and `.github/workflows/release.yml`: refuse a release build with the flag set.

*Acceptance:*
- The flag is introduced here. With it off (the default): no build path fetches or packs the engine (no `out/engine-vendor/`, no `out/engine/vendor/`); the bundles contain no engine code; and the bridge has no translation or pack functions.
- A release build with the flag set fails in the release guard and in `release.yml`.
- Every build path (Linux script, Windows and macOS CI, release) fetches the wasm and glue, checks sha256 and size, and fails on a mismatch without leaving a file behind.
- The cache avoids downloading again.
- The packaged app contains `out/engine-vendor/` and the notices at each platform's path.

*Tests:* a script test against a local file server (a good hash, a wrong hash, a short file, a redirect refused); a release-asar check that the vendored files and notices are present when the flag is on; a release-guard test that refuses the flag; a build test that, with the flag off, finds no engine file, no engine code in the main, preload or web bundles, and none of the translation bridge function names.
*Blocked by:* none.

**D2 — Engine host, network containment and measurement (desktop).**
*Files:*
- `desktop/main/translation/engine.ts` (hidden window, partition, permission handler, WebRTC policy, lifecycle);
- `desktop/engine/{index.html,page.ts,worker.ts}` (a classic worker);
- `desktop/preload/engine.ts`;
- `desktop/main/scheme.ts` (host as a parameter, a manifest and a CSP per host) and `csp.ts` (the engine CSP);
- `desktop/build/manifest.ts`, which today handles `out/ui` only, requires `/index.html` and has no `.wasm` type. It gains an `out/engine` manifest with its own `/index.html` and checks the glue's hash against `pins.json`. The wasm stays out of every manifest;
- `desktop/build/electron-builder.config.json` (`out/engine/**`, `out/engine-manifest.json`);
- `desktop/main/guards.ts`, `desktop/main/app.ts` (the engine excluded from the window and web-contents hooks, destroyed on owner close), `desktop/main/window.ts` (`backgroundThrottling` pinned);
- `desktop/shared/translation-engine.ts` (the protocol and its validators);
- `desktop/vite.*.config.ts`;
- `internal/server/static_test.go` (the `webCSP` test);
- `docs/design/linux-desktop.md` §10 (the engine row);
- `scripts/desktop-translation-fixture.sh`, which fetches the pinned en→es and es→en packs by hash into `~/.cache/conch/translation/` for tests (D8 needs both directions). Once D4 lands, the script takes its pins from `desktop/translation/models.json`, and a test fails if a fixture differs from the pin;
- `internal/server/translate/testdata/`, if T2 has not created it.

*Acceptance:*
- In the packaged app on Linux and Windows, a debug-only main entry point translates a fixed English sentence into Spanish with the fixture pack.
- Main checks the wasm hash at run time and refuses a tampered file.
- The engine window is never shown. HTTP, WebSocket and WebTransport from it fail, and the WebRTC result is recorded (§5.4).
- Idle unload and crash restart work, and closing the chat window with the engine alive quits the app.
- A report records cold start, words per second on the corpus's English sentences, and peak and stable private memory of the engine and of main, on both machines, against §8.

*Tests:*
- unit: the CSP per host (`ui` unchanged byte-for-byte, `engine` exactly §5.3); the engine session's filter (only `conch-app://engine/` passes, `ui` assets refused); navigation and window-open refused; IPC from the engine's contents refused; the protocol validators (oversize, unknown type, mismatched id); lifecycle with a fake engine (idle unload, three crashes turn it off, owner close destroys it); the close-to-quit test;
- Go: `webCSP` and `webCSPFor` contain no `wasm-unsafe-eval`;
- packaged smoke on Linux and Windows: `fetch`, `WebSocket`, `WebTransport` and an `RTCPeerConnection` to a local STUN/TURN listener from the engine page, and a translation that returns.

**CI uses the cached, hash-pinned fixture pack** (an `actions/cache` keyed by the fixture's sha256 list), and never downloads it live on each run.
*Blocked by:* D1.

**D3 — Schema: `device` locality and reasons (protocol-designer, `schema-change` skill).**
*Files:* `pkg/schema/translation.go`, `vocabularies.go`, fixtures in `pkg/schema/testdata/`, the generated `web/src/schema/`.
*Acceptance:*
- Additive only (`make schema-compat`).
- `device` requires an empty endpoint in `TranslationProviderV1`, and `TranslationSettingsV1.Validate` refuses `device`.
- The four new reasons are valid.
- The generated TypeScript is current.

*Tests:* `Validate` tables: `device` with an endpoint refused; `self_hosted` or `hosted` without one refused; settings with `device` refused; a `device` item accepted by `MessageTranslationV1.Validate`. Golden fixtures round-trip in Go and TS.
*Blocked by:* DA.

**D4 — Language packs: manifest, consent, download, storage (desktop main + web settings).**
*Files:*
- `desktop/translation/models.json` and `scripts/desktop-translation-models.sh` (highest version, every file of that version, desktop-release records only) and its test;
- `scripts/desktop-translation-fixture.sh`: switched to read its pins from `models.json`, with the match test;
- `desktop/main/translation/packs.ts` (Node `fetch`, the native dialog, one download at a time, the 2 GB cap, `userData/translation/packs.json`);
- bridge plumbing for `listLanguagePacks`, `downloadLanguagePack` (with a gesture) and `removeLanguagePack`: `web/src/platform/desktop/bridge.ts`, `desktop/preload/bridge.ts`, `desktop/shared/bridge-names.ts`, `desktop/main/ipc.ts`;
- `docs/design/linux-desktop.md` §3 (the amendment: main's network gains Mozilla's attachments host, for language packs only);
- `web/src/platform/desktop/LanguagePacks.tsx` (Settings → Language and translation → Language packs: size, host, update, remove, declined languages).

*Acceptance:*
- Nothing downloads until the person confirms main's dialog, which names the directions, total size and host. Only direction keys from the manifest are accepted.
- Downloads go only to the constant host, over https, with proxies refused, no redirect followed and no credentials. One download at a time, under the cap.
- Files are checked while streaming and again on load, stored as `<sha256>.bin` with mode 0600, and deleted on a mismatch.
- Removing a pack deletes its files and its consent. A pack whose files are not the pinned ones shows Update, and nothing uses it until it is updated.
- Progress and failure are shown.

*Tests:*
- unit with a fake `fetch`: wrong hash, wrong size, oversize stream, any 3xx, 404 (→ `model_unavailable`), a key not in the manifest refused, no dialog click means no request, a second download queued, over the cap refused, removal, an out-of-date pack reported for update;
- manifest script: the highest version wins, the files of a lower version are never mixed in, nightly-only records are ignored, the sort is stable.

*Blocked by:* D2, D3 (`model_unavailable`).

**D5 — On-device detection and segmentation parity (web + desktop).**
*Files:*
- `web/src/translation/segments.ts` (the shared module main imports);
- `pkg/schema/testdata/translation-segments-v1.json` (or conform to T2's, if it landed first);
- `desktop/engine/detect.ts` (`eld` small, the calibration table, the Chinese script rule, `language_undetected`);
- `desktop/package.json` and `desktop/package-lock.json` (`eld` 2.1.1 as a devDependency);
- `desktop/deps-allowlist.txt` (the `eld` line and its header) and `desktop/licences-allowlist.txt:6-7` (the comment);
- `internal/server/translate/testdata/`, if neither T2 nor D2 has created it.

*Acceptance:*
- The TS segmenter produces the vector file's segments and `parts`, as T2's Go segmenter does on the same file.
- Detection on the shared corpus reaches at least 95 % precision at confidence ≥ 80.
- Short messages ("ok", "jaja") are `uncertain`, and text in no detectable language gives `language_undetected` in explicit mode.

*Tests:* vector tests in TS (and in Go once T2 exists); a per-language corpus table for detection; the zh-Hans/zh-Hant rule; placeholder loss gives `markup_lost`; `web-depgate`/`web-licences` for `desktop/` pass with the new line.
*Blocked by:* D2, D3.

**D6 — Device translation service (desktop main).**
*Files:*
- `desktop/main/translation/service.ts`: the state order of §7.3; the queue, batches, cancellation and pivot; the timeout started at engine start; the memory-only LRU; the channel policy and server switch checks; building `MessageTranslationV1`;
- the `DeviceTranslationEvent` envelope in `web/src/platform/desktop/bridge.ts`;
- bridge plumbing for `translateOnDevice` and `TRANSLATION_EVENTS`: `desktop/preload/bridge.ts`, `desktop/preload/index.ts`, `desktop/shared/bridge-names.ts`, `desktop/main/ipc.ts`.

*Acceptance:*
- Every state in §7.3 is reachable and well-formed: `Validate` passes on every emitted item.
- Results match on `request_id`, revision and target.
- A channel with `off`, or a server whose switch is off, gets `translation_off`.
- A pair with no pack gives `unsupported_language` with `fallback: true`. A pair whose pack is missing or out of date gives `needs_pack`, never the fallback mark.
- Sign-out and profile switch clear the queue, the cache and the engine.

*Tests:* unit with a fake engine:
- the full state order in auto and explicit mode;
- a pivot es→fr asking for two packs;
- a pair with no pack marked fallback-eligible, and a pack not installed giving `needs_pack`;
- a revision change mid-flight dropped;
- queue full; a timeout counted from engine start (a long queue wait does not time out); a crash giving `engine_error`;
- never-translate in auto mode only; `language_undetected`;
- the server switch off; channel `off`;
- IPC refused from a wrong sender or a stale generation;
- no message text, segment or translation appears in main's log or in the diagnostics export (a test feeds a marker string through every path and searches both).

*Blocked by:* D2, D3, D4, D5, T7 (the channel `translation` setting). If T7 has not merged, the channel check reads "no policy" and a test pins that, until T7 lands.

**D7 — `DeviceSource`, the router and settings in the web client (web + desktop main).**
*Files:*
- `web/src/platform/desktop/translation.ts` (`DeviceSource`);
- T3's `web/src/translation/` (the `TranslationSource` seam, the desktop router of §7.5, per-source reset tracking, `ServerSource` refusing `device`);
- Settings → Language and translation (the first-use sheet "Translated on this computer…", and the server provider's disclosure when one exists);
- the per-message affordance "Download Spanish to translate", with Not now;
- `desktop/main/translation/preferences.ts` (the local per-profile copy of `TranslationPreferencesV1` for servers older than D0).

*Acceptance:*
- The desktop renders results from both sources with T3's components unchanged.
- By default every pair with a pack is translated on the computer, even when the server has a provider.
- A pair with no pack goes to the server's provider only if the reader has accepted its disclosure. Otherwise it is `unsupported_language`, offering "Translate with the server's provider…", which opens that disclosure.
- Auto mode never opens a dialog by itself, and Not now is remembered per language.
- Resets apply per source.
- "About translation" names each message's source.
- The browser bundle contains no device code (a bundle check).

*Tests:*
- unit: each chat-translation §6.2 state from a fake `DeviceSource`; `lang`/`dir`; Show original;
- unit, routing rows:
  - a pack present with a server provider: device, no server call;
  - no pack, disclosure accepted: server;
  - no pack, no disclosure: `unsupported_language`, no server call;
  - `needs_pack`: the affordance in auto mode and the dialog in explicit mode, no server call;
- unit, resets and refusals:
  - **a server answer or frame labelled `device` is refused**;
  - a server `provider_changed` reset drops only server-sourced translations, and a device provider id change drops only device-sourced ones;
  - the preference is read from a server with no provider (D0), with the local copy used against an older server;
- Playwright against the desktop build, with a fake bridge and a fake server: C1, C2, C3, C4, C6 (both reset kinds) and C7 (the disclosure before the first fallback), with the scroll anchor kept.

*Blocked by:* D6, D0, T3 (the UI and the seam). T3 is not on main as of 2026-12-13.

**D8 — Packaged acceptance, the slow-computer rule and the security review; removes the build flag.**
*Files:*
- `desktop/tests/smoke/translation.spec.ts`;
- the slow-computer rule in `desktop/main/translation/service.ts` and `packs.json`;
- `docs/desktop/translation.md` (what is downloaded, from where, and how to remove it);
- removal of the `CONCH_DESKTOP_TRANSLATION` flag and its release-guard check.

*Acceptance:*
- Packaged smoke on Linux and Windows with the fixture en↔es packs: C1, C3, C4 and C5 from chat-translation §8.
- The engine unloads after 5 idle minutes, with memory measured back near baseline.
- The slow-computer rule applies.
- A `security-reviewer` pass covers:
  - the engine window, its CSP, partition, permission handler and WebRTC policy, and the residual row in linux-desktop §10;
  - the close-to-quit change;
  - the download path (host, redirects, proxies, cap) and main's consent dialog with its residual;
  - the new bridge surface;
  - the pin, fixture and models scripts;
  - the run-time wasm hash check;
  - no message text, segments or translations in main's log or diagnostics export.
- The flag is removed only after that pass approves.

*Tests:* the smoke spec; a memory assertion (stable private memory under the D2 bound plus 50 %); the slow-computer rule with a fake clock and throughput.
*Blocked by:* D7.

**D9 — Reproducible engine build (follow-up, not a gate).** A CI job rebuilds the wasm from `mozilla/translations@1de4a085` (the wasm's revision) with `inference/scripts/build-wasm.py` and a pinned Emscripten, and compares the result with the pinned hash. A difference is reported, not fatal, until Nick decides otherwise.

**D10 — A conchd model mirror (follow-up, not built now).** An operator could serve the same pinned files, so that no third-party host is contacted. The pins make a mirror safe. It is not part of the first delivery, which downloads from Mozilla's CDN (§4.2, Nick's decision 2).

## 11. Decisions (2026-12-13)

**Nick's decisions:**

1. **Every sign-off item is approved:**
   - **The vendored engine:** Mozilla `bergamot-translator` v0.6.0, MPL-2.0. The wasm is Remote Settings record "3.0", built at `mozilla/translations@1de4a085d3a7afb625c51a60aabb5ad298e4059f`: sha256 `a3a89d9ad0a4ed8f27bf3e403701b23f5709816f6376438503f2fa5b0182c2dc`, 4,960,506 bytes. The glue is Firefox's copy stamped `v0.6.0+eea6e5a8` (`eea6e5a80aa4ddd86d9cc35ce9a65b79aa3ab96d`). Both are pinned in `desktop/translation/pins.json`, and later changes to that file need his sign-off, like `scripts/desktop-pins.sh` and `scripts/voice-pins.sh`.
   - **`eld` 2.1.1** (Apache-2.0, no dependencies) as the desktop app's first runtime use of an npm package. It is listed as a devDependency because Vite bundles it into the engine worker, but its code ships in the app, so `desktop/deps-allowlist.txt` gets a line and both allowlists' "nothing ships" comments name it. No new licence enters `desktop/package-lock.json`.
   - **MPL-2.0 shipped in the app** (the engine, and the models downloaded at run time), with notices at each platform's path and a source link.
   - **The engine-window-only CSP**, with `script-src 'self' 'wasm-unsafe-eval'`, `worker-src 'self'` and `connect-src 'none'` (§5.3). The chat window's CSP and conchd's `/app/` `webCSP` are unchanged, and tests pin that.
   - **The hidden, sandboxed engine window**, with the `security-reviewer` pass in D8 before release builds can reach it.
   - **For information (additive, no version bump):** `TranslationLocality` `device`, and the reasons `model_unavailable`, `engine_error`, `engine_timeout` and `language_undetected` (D3, through `schema-change`).
2. **Delivery:** language packs download from Mozilla's CDN (`firefox-settings-attachments.cdn.mozilla.net`) after consent: per direction underneath, shown to the person as a per-language prompt (§4.2). That host is the desktop's first third-party host, and main contacts it only after that consent. The conchd mirror stays a follow-up (D10).
3. **Default path:** on the computer. The server's provider is used only for a pair with no on-device pack, and only with the reader's consent for that provider: its disclosure accepted (§7.5).

**The principal's decision:**

4. **Preferences:** `/v1/translation/preferences` answers even when the server has no provider (§7.4; issue D0).

Decisions 1–4 change ADR-021: Decision 1's "nothing changes with no provider", the `device` locality, the device as the desktop default, and client-side detection for the device only. Issue DA amends the ADR in its own PR, which Nick merges, before D0 and D3.

## 12. Sources (fetched 2026-12-13)

- Remote Settings, `translations-wasm` and `translations-models` collections: `https://firefox.settings.services.mozilla.com/v1/buckets/main/collections/{translations-wasm,translations-models}/records`. These give record metadata: versions, filter expressions, sha256 and sizes; for record "3.0", `release` v0.6.0, `revision` `1de4a085…` and `fx_release` 141.0a1. Attachments base: `https://firefox-settings-attachments.cdn.mozilla.net/`.
- `translations-identification-models`: `lid.176.ftz` v1.0, 938,013 bytes.
- Mozilla model registry `models.json` (generated 2026-12-13T00:45Z): architecture, release status, COMET-22 and chrF on flores200-plus.
- [mozilla/translations](https://github.com/mozilla/translations) README: "The model files are distributed under the MPL 2.0 license". Commits `1de4a085` ("Update BERGAMOT_VERSION (#1140)", 2025-06-04) and `eea6e5a8` ("Make it more clear that bergamot-translator.js is generated code (#1359)", 2026-01-26).
- [mozilla/firefox-translations-models](https://github.com/mozilla/firefox-translations-models): archived 2025-12-15.
- [mozilla/bergamot-translator](https://github.com/mozilla/bergamot-translator/releases): archived 2026-11-27.
- Firefox source:
  - `toolkit/components/translations/bergamot-translator/moz.yaml`: origin `mozilla/translations`, v0.6.0, `eea6e5a8…`, MPL-2.0;
  - `bergamot-translator.js`: `BERGAMOT_VERSION_FULL = "v0.6.0+eea6e5a8"`; `mozIntGemm` with `fallbackGemm`; `Module.wasmBinary`; no `eval` or `new Function`;
  - `content/translations-engine.worker.js`: alignment; config `workspace: 128` and `cpu-threads: 0`; `translateViaPivoting`;
  - [Bergamot docs](https://source.firefox.dev/docs/toolkit/components/translations/resources/03_bergamot.html): the wasm is distributed via Remote Settings.
- Bugzilla:
  - [1746631](https://bugzilla.mozilla.org/show_bug.cgi?id=1746631): gemm benchmark of 105, 440 and 625 words/s;
  - [1947840](https://bugzilla.mozilla.org/show_bug.cgi?id=1947840): inference process memory;
  - [1811908](https://bugzilla.mozilla.org/show_bug.cgi?id=1811908): SSE4.1;
  - [1713056](https://bugzilla.mozilla.org/show_bug.cgi?id=1713056): wasm optimisations.
- npm registry:
  - `@browsermt/bergamot-translator` 0.4.9 (2022-10-03);
  - `@mkljczk/bergamot-translator` 0.4.16 (2025-12-13);
  - `eld` 2.1.1 (2026-11-05, Apache-2.0, tarball file sizes);
  - `cld3-asm` 4.0.0 (2023-12-31);
  - `franc-min` 6.2.0 (2024-01-11);
  - `@huggingface/transformers` 4.3.2 (2026-10-27);
  - `onnxruntime-web` 1.31.1 (2026-10-26).
- [nitotm/efficient-language-detector-js](https://github.com/nitotm/efficient-language-detector-js): 60 languages, RAM per database, `isReliable()`.
- [electron/electron#48567](https://github.com/electron/electron/issues/48567): the built-in Translator and LanguageDetector do not work, and Electron will not use Chrome's models "for legal reasons".
- [Chrome Translator API](https://developer.chrome.com/docs/ai/translator-api): Chrome 138+, not available in workers, models downloaded on demand.
- Electron [releases.json](https://releases.electronjs.org/releases.json): 44.10.0 is Chromium 152.0.7977.169 with Node 24.22.1. [utilityProcess](https://www.electronjs.org/docs/latest/api/utility-process): no sandbox documented.
