# Conch Android spike (#1109, M4-A)

A bare React Native 0.88.1 app (no Expo) for the Android real-device experiment, under [ADR-016](../../../docs/adr/ADR-016-mobile-app.md) and [the design's section 7.2](../../../docs/design/mobile-app.md). M4-A is the scaffold, M4-B the logic (`src/logic`), M4-C the voice wiring (`src/app`, the Kotlin in `android/app/src/main/java/com/conchspike`): sign-in, channel list, Join/Leave, hold to talk, the foreground service, the lifecycle bridge and the diagnostics screen. The camera is M4-D. It lives outside `make check` and `web/`. This code also builds the [signed Android preview APK](../../../docs/mobile/android-install.md).

## Pins

React Native 0.88.1, React 19.3.0, Node 24.21.0 (`.nvmrc`, `engines`), JDK 17 (Temurin 17.0.21+9), Android SDK Platform 35, Build-Tools 36.0.0, NDK 27.1.12297006, Gradle 9.4.1 (wrapper, with its checksum). Every npm dependency is an exact version; `deps-allowlist.txt` and `licences-allowlist.txt` are signed line by line in the PR that adds them. No test dependencies: no jest, eslint or prettier.

Deviation from the RN template: it names compileSdk 37, Build-Tools 37.0.0 and targetSdk 36. Here they are 35, 36.0.0 and 35, per the pins. It builds as is. The iOS project, `react-native-safe-area-context` and `@react-native/new-app-screen` are dropped.

## Toolchain (Linux x86-64, no root)

    CONCH_ACCEPT_ANDROID_LICENCES=1 ./toolchain.sh
    source "${CONCH_CACHE:-$HOME/.cache/conch}/android-env.sh"
    nvm use                                          # 24.21.0
    npm ci
    (cd android && ./gradlew assembleDebug)

Roughly 13 GB for the SDK, system image, Gradle cache and AVD, plus about 3 GB of build output in `android/app/build`. `CONCH_ANDROID_NO_EMULATOR=1` skips the emulator and the system image, for a build-only toolchain (CI uses it).

The installer puts the JDK and SDK under `CONCH_CACHE` (default `~/.cache/conch`) and uses `$CONCH_CACHE/android-user-home` for the Android CLI download, bundle and state. It passes `--no-metrics` on every CLI invocation. The JDK and command-line tools archives have pinned digests. The launcher downloads the CLI from Google's rolling latest URL, and the CLI manages SDK archives without an option for Conch's own digest pins. The installed Platform-Tools revision must be 37.0.3. The optional emulator and system image use the current stable revisions.

The launcher and its Java process use a temporary scratch directory under `CONCH_CACHE`. CI bootstraps the rolling CLI in a fresh Android user home and uses its reported version in the SDK cache key.

Set `CONCH_ACCEPT_ANDROID_LICENCES=1` once you accept the [Android SDK License Agreement](https://developer.android.com/studio/terms) for this installation. The Android CLI displays the agreement link on first use and records package licences in `android-sdk/licenses` without prompting.

## Application ID, versions and signing (#2348)

The application ID is `com.gankbears.conch`, chosen permanently: the M14 client (#1119) installs over this app, so it keeps the ID and the release key. The Kotlin package stays `com.conchspike`, and the React component name `ConchSpike`. On the phone the release build is called "Conch"; the debug and spike builds are "Conch (dev)" and "Conch (test)" (`app_name` in `android/app/src/{main,debug,spike}/res/values/strings.xml`; `test/name.test.ts` keeps them apart). Three build types:

- `release`: the signed preview APK in releases that publish `conch-android-<tag>.apk` ([install guide](../../../docs/mobile/android-install.md)). It needs `CONCH_RELEASE_VERSION` set to the tag. release.yml builds it unsigned (`-PconchReleaseUnsigned=true`, refused if a `CONCH_ANDROID_*` signing variable is set) and signs it afterwards with apksigner, outside Gradle; only that step has the key. A local signed build reads the key from the environment only: `CONCH_ANDROID_KEYSTORE` (the keystore's path), `CONCH_ANDROID_KEYSTORE_PASSWORD`, `CONCH_ANDROID_KEY_ALIAS` and `CONCH_ANDROID_KEY_PASSWORD`. Without any of them the build fails (`checkReleaseInputs`), and a keystore holding the debug certificate is refused; it never falls back to the debug key.
- `spike`: the release build signed with the committed debug keystore (`android/app/debug.keystore`), as `com.gankbears.conch.spike`. For CI's artifact and local device runs; never published.
- `debug`: Metro, debug-signed, as `com.gankbears.conch.debug`.

`versionName` is the tag. `versionCode` is `MAJOR * 10000000 + MINOR * 100000 + PATCH * 1000 + STAGE`, where STAGE is N for `-alpha.N`, 300 + N for `-beta.N`, 600 + N for `-rc.N` and 999 for a stable tag (N from 1 to 299): for the calculation, `v0.1.0-alpha.25` gives 100025 and `v0.1.0` gives 100999. Each later tag has a larger code, so each release installs over the last. A build without `CONCH_RELEASE_VERSION` is version 1, `0.0.0-dev`. The formula is in `android/app/build.gradle`.

## Standalone APK for the device run (#1920)

The debug build loads its JavaScript from Metro, so it needs the computer. For the unplugged M4 rows (lock, background, interruptions) build the spike variant: it bundles the JS (`assets/index.android.bundle`), is signed with the debug keystore, and needs no Metro or USB. It refuses cleartext (`usesCleartextTraffic=false`), so the server must be `https://`.

    source ~/.cache/conch/android-env.sh
    nvm use && npm ci
    (cd android && ./gradlew assembleSpike)
    # -> android/app/build/outputs/apk/spike/app-spike.apk (about 107 MiB)
    adb install -r android/app/build/outputs/apk/spike/app-spike.apk   # or copy the file to the phone and open it

Open the app and, at sign-in, type `https://alpha.gankbears.com` as the server, then the name and password, or paste a one-use sign-in link (`conch admin principal sign-in-link <id>`). Check the bundle with `unzip -l app-spike.apk | grep index.android.bundle`. An emulator start with Metro stopped is not device evidence.

## Download from CI (#2007)

CI builds the same standalone spike APK as the recipe above, so no local toolchain is needed for a device run. It's for test devices only: it is signed with the spike's committed debug keystore, and anyone with the file can install it. Testers who just want the app install the signed release APK instead ([install guide](../../../docs/mobile/android-install.md)); the two install side by side.

1. On GitHub, open **Actions → CI**, and either pick the latest run on `main` that ran the **android-spike** job, or start one with **Run workflow** (a manual run always builds the APK). A manual run on `main` shares the concurrency group of `main`'s push runs, so start it when no push run is pending, or run it on a branch.
2. At the bottom of the run, under **Artifacts**, download `conch-android-spike-<commit>`. GitHub delivers it as a zip holding the `.apk` and its `.apk.sha256`.
3. Unzip it and check it: `sha256sum -c conch-android-spike-<commit>.apk.sha256` must say `OK`.
4. Copy the `.apk` to the phone (USB, or download the artifact in the phone's browser while signed in to GitHub), open it, and allow installs from that app when Android asks. Or, with USB debugging on: `adb install -r conch-android-spike-<commit>.apk`.
5. Sign in to an `https://` server only: the release build refuses cleartext.

## Notifications through UnifiedPush (#2866)

Alerts while the app is closed, with no Google services, under [mobile-notifications.md](../../../docs/design/mobile-notifications.md) (M3). conchd's Web Push sender (M11) posts the encrypted `conch.push_wake.v1` to a UnifiedPush endpoint. A distributor (ntfy; [install guide](../../../docs/mobile/android-install.md#notifications-ntfy)) delivers it. The connector `org.unifiedpush.android:connector` 3.3.6 decrypts it with its own key pair. The relay (#1716) is not involved.

- **Turning on** (Channels → Notifications, `src/app/ui/Notifications.tsx`, `src/app/notifications.ts` `turnOn`): `GET /v1/push/config` must list `webpush`. A distributor must be installed. Then `POST_NOTIFICATIONS` is asked at that tap, never at launch. A policy of `off` becomes `mentions` (`PUT /v1/notifications/preferences`; mutes, preview and quiet are kept). The native side keeps the sign-in, moves the feed cursor to now without showing anything, and asks the distributor for an endpoint.
- **Registration** (`android/.../push/PushController.kt`): a new endpoint is `POST /v1/push/registrations` (webpush, android, the endpoint and the connector's `p256dh`/`auth`). An endpoint that changes is `PUT /v1/push/registrations/{id}`, and a `404 push_registration_not_found` makes it a POST. On each open, `GET /v1/push/registrations/mine` checks that the server still holds it, and registers again if not. A notification permission turned off in Settings deletes it.
- **The wake** (`push/core/Wake.kt`, `Sweep.kt`): the push is never content. Only a decrypted body of exactly `{"schema","registration"}` is read, and the id must be a live registration's or a tombstone's (a retired id, kept 30 days). Anything else is dropped without a request. A recognised wake makes the app fetch `GET /v2/notifications/pending` with the profile's own credential, up to five pages, and save the cursor after each page it shows. A 401 signs the profile out and shows nothing. A failed fetch shows "New activity on <host>" unless `quiet_when_unreachable`. A field this build does not know is ignored (#3798).
- **The notification** (`push/core/Render.kt`, `push/Notifier.kt`): one per summary, keyed by (profile, channel, message) or, for a direct message, (profile, message). The key is the notification's tag, which Android writes to its event log, so it holds no conversation id. The minimal preview is "#channel" and "ann mentioned you", with text only when the server sent some (preview on). The notification is `VISIBILITY_PRIVATE` with a public version, so what the lock screen shows depends on Android's sensitive-notifications setting: with it hidden, "Conch: New activity", or "Conch: New message" for a direct message; otherwise the same summary ("#ops: ann mentioned you"; design §4.4). A kind this build does not know gets a generic line.
- **Missed calls** (#2240, #3338): one notification for each attempt, from the page's `missed_calls`. It says "Missed call", and who called only with the person's preview switch on; its public version is "Conch: Missed call". The attempts already shown (`call_id` and `revision`, the newest 256) are kept with the profile, so a page read again or a restart shows none twice. An older server's page has no such list.
- **What a wake knows of the person** (`push/core/Told.kt`, `Teller` in `src/app/notifications.ts`): a wake may ask for nothing but the pending feed, or it would renew the sign-in (`wakeReadRoutes`, #2876). So the preview switch and the ids of the people the person has blocked are kept with the profile, and deleted with it. They are refreshed while the app is open: the switch at launch, each time the app comes to the front and when notifications are turned on; the blocks at launch, on the server's signal and on a change made here. An unknown switch is off. Direct messages and missed calls from a blocked person are left out without a trace, and a block withdraws those still shown, except direct messages that a build from before #3338 posted: whose they are was not kept. Messages in channels are the server's to leave out. While the blocks are not known, which is after an update from an older build until the app is opened, one line, "New activity on <host>", stands for all direct messages and missed calls.
- **Changed elsewhere:** a block or an unblock made in the browser reaches the phone's notifications when the app is next open. The server refuses new messages and calls from a blocked person by itself, so until then only what they sent before the block can still show. Someone unblocked elsewhere stays silent on the phone until then.
- **A tap** (`MainActivity`, `logic/push.ts`, `app/notifications.ts` `openTap`): the intent carries only a random token. The target (server, account, channel or conversation id) is looked up in the app's store. It opens only when it is the account signed in now, after `whoami` and then `GET /v1/channels`, or `GET /v1/dms/{id}` for a direct message or a missed call, are asked again. The channel is found by id in that fresh list, by the name the server gives now. A channel no longer listed says so. A conversation opens by its id; one the person can no longer see, or has hidden since, says so. Another server's or account's tap opens nothing. Of two taps in quick succession the last one is opened, and nothing is opened in another sign-in than the one that asked (`Taps`). A tap that starts the app waits for the kept sign-in. A conversation that is already open stays as it is; leaving another one for it keeps that one's unsent text, pictures and open edit. If the message of an open or waiting edit was changed on another device, the editor says so and shows the newer text before Save replaces it. If it was removed, or is not in the loaded history, the typed text stays there to copy.
- **Kept sign-in**: while notifications are on, a *member's* bearer is kept, in every variant (release, spike and debug), and nothing else: an operator's or any other role's is refused, from a fresh `whoami`, in JavaScript and again natively before it is written (`mayKeep`). It is encrypted with an AES-GCM key in the Android Keystore, with the origin and principal as associated data (`push/PushStore.kt`). `allowBackup` is off and the data extraction rules exclude everything from cloud backup and device transfer. The app restores it at launch only from the states pending and on, after `whoami` confirms the same member; a kept failure, or a role that is no longer member, ends it. Every terminal failure (no distributor, a refusal, the distributor dropping the app) deletes it. Sign-out clears it locally first, then deletes the registration, then revokes the credential (`DELETE /v1/credentials/current`); a failing step stops none of the others. Signing in to another server or account ends the kept one. A 401 forgets it at once. With notifications off nothing is kept, as before.
- **Limits**: each request has a 15 s overall deadline (`ConchHttp`), and wakes cost at most one sweep per 5 s: a burst defers one more sweep and folds the rest (`SweepGate`). At open, notifications of channels no longer in the fresh list are withdrawn.

The core (`push/core`) is pure Kotlin. `check.sh` fails if it imports a platform class. Its JVM tests run with `./gradlew pushCoreTest` and in every `assembleSpike` (CI's build), with no test framework: JUnit would be a new dependency. The JavaScript side's tests are `test/push.test.ts`.

## Direct messages (#3332)

Text direct messages while the app is in front (ADR-017, and ADR-016's amendment "Direct messages and 1:1 calls in the Android app"): "Messages" above the channel list opens the inbox, a conversation, or "New message".

- **The parts.** `src/logic/dm.ts` has the rules (merging by id and revision, the inbox rows, who can be picked, the words), `src/logic/personStream.ts` the one socket to `GET /v1/events/person/ws`, `src/logic/blocks.ts` the person's own block list and the one filter. `src/app/dm/session.ts` puts them together, without React, so the unit tests run it against a stand-in server (`test/dmServer.ts`). `src/app/dm/*.tsx` only draw.
- **Live only in front.** Leaving the front closes the socket. Coming back opens it, reads the inbox again and asks the open conversation for its changes since the last revision it holds. While the socket is lost the screens say so, and everything is asked for every 15 seconds. A message is marked read only while its conversation is shown with the app in front.
- **In memory only.** Nothing about direct messages is stored. The client empties all of it whenever the bearer is forgotten: sign-out, a 401, a revoked credential, another server. React Native's own HTTP client has a cache on disk, so `MainApplication.kt` gives it one without, and deletes what earlier versions left there. Every request also says `Cache-Control: no-store`.
- **Nothing in the log.** The session has no way to log. The client notes a route's name and status, never an address. `redact.ts` and `diagnostics.ts` also hide the text, names and ids of direct messages, should something else log them.
- **The socket** (`src/app/socket.ts`). Android's side of a React Native socket ignores a close that comes before the connection is open. So a socket the app is done with is closed again when it opens.
- **Blocks.** The server's "your blocks changed" signal comes on the person stream (#3710), and the app then reads the list again, so a block made in the browser shows here at once. The signal says nothing more; who is blocked comes only from the person's own list. The app also reads the list whenever the socket opens, the app comes back or a message is refused, and once a minute while a direct message screen is up. That slow reading is for an older server, which sends the signal only to a channel's events socket, and this app does not open that one. The app does not try to tell the two apart.
- **Settings, blocking and hiding** (#3336). "Settings" in the inbox has who can message you (`GET` and `PUT /v1/dms/preferences`) and the people you blocked; "⋮" beside a conversation hides it or blocks the person, and "Blocked people" can block someone you have no conversation with. A block says first what it does (`docs/design/blocks.md`). What is shown is what the server said last: a change shows with its answer, a refusal leaves things as they were and is said, and without an answer the server is asked again. The rules are in `src/logic/blocks.ts` and `src/logic/dmSettings.ts`. A change goes on when its screen is left. The operator's switch for direct messages is not here.
- **A sign-in someone else made** cannot reach direct messages (`own_sign_in_required`). The app says so once and asks none of these routes again for that sign-in.
- **Pictures out** (#3334). "＋" opens the system's own picker (`ConchPickerModule.kt`, framework intents only), which hands over the one picture the person chose. The app has no permission to read photos or storage: `check.sh` reads its own manifests, and `CheckPicturePermissions` in `app/build.gradle` fails any build, bundle or install whose merged manifest asks for one, so a library cannot bring one in. The app that serves the picture may be slow, endless or wrong about it. So the module reads on a thread of its own, stops at 32 MB whatever size it was told, gives up after 60 seconds or when the person signs out, and takes only a plain `image/…` type, since the type goes into a header of the upload. The upload starts at once, with `Expect: 100-continue`: the server says yes before the bytes go out, so its refusal (its own limit is smaller by default) arrives and is shown in its words. A refusal leaves the text. The message goes out only after every upload has succeeded, and names the files.
- **Location data.** A photo is sent as the picker hands it over; the app removes nothing from it, also not the place where it was taken. "Photos keep their location data when sent." stands beside the first picture attached after signing in. Some versions of Android's photo picker blank the place themselves. The app does not count on that.
- **Pictures in.** Fetched when the message is on the screen, one at a time, with the bearer in the header. The bytes stay in React Native's memory for blobs until `ConchPickerModule.kt` has made a small copy (at most 1280 pixels). Asking for a small copy does not bound what the decoder needs, so the picture's own size is looked at first: up to 52 megapixels in any usual format, and up to 205 as an ordinary JPEG, which is read row by row and is what 108 and 200 megapixel cameras write. A larger one is only named. The copy is a `data:` address: `Image` has nothing to fetch, and its library keeps such a picture in memory and writes it to no cache. Any other file is only named too. The rules for both ways are in `picture/core/Picture.kt`, pure Kotlin like the push core; their tests run with `./gradlew pictureCoreTest` and in every `assembleSpike`.
- **Editing and removing** one's own messages: "⋮" beside the message, or TalkBack's actions on it. A removal asks first. Changes by the other person arrive over the socket, and after a time in the background with the changes since the last revision.
- **Search** (#3335), within the open conversation only: every word, the newest first, 50 at a time. A hit that the conversation has loaded opens it there; an older one is read in the list. The hits follow edits and removals, and they and the words are forgotten when the conversation is closed. The button is shown only on a server that has the route: the app asks it once per sign-in, without any words, and only a 404 without a reason or a 405 means that there is none. The words are in the request's address, as the route wants them, and in no log. The rules are in `src/logic/dmSearch.ts`.
- **Not here yet:** other files than pictures, a picture in full size, and calls. `client.ts` already has the routes for them.

## Look (#3005)

The app is dark whatever the phone's own setting, as the browser app is by default, and has no theme setting. `src/logic/theme.ts` holds the browser app's dark palette (`web/src/app.css`, `:root`), and `res/values/colors.xml` the few colours Android draws before React Native does (the launch screen, the window behind it, the bars). `test/theme.test.ts` fails when either differs from `app.css`. The window is drawn edge to edge, so `MainActivity` pads it by the bars, the cutout and the keyboard.

The icons are cut from the browser app's `web/public/pwa-512.png` by `./gen-icons.sh` (ImageMagick): the adaptive icon's shell, which is also its monochrome layer and the launch screen's picture, the older square and round sizes, and the tile on the sign-in screen. Run it only when the artwork changes, and commit what it writes.

The sign-in screen's words are in `src/logic/signin.ts`, taken from the browser app's page. An account that needs a code from an authenticator app (an operator's) cannot sign in here yet: the app says so and names the browser.

## Checks

`./check.sh` runs `scripts/web-depgate.sh` and `scripts/web-licences.sh` against this directory's manifest, lockfile and allowlists, then `npm ci` and `tsc --noEmit`, then checks the Gradle lockfiles for exact versions. It also checks that every Gradle `implementation(...)` in `android/app/build.gradle` is a line of `deps-allowlist.txt`, at the same exact version, that the push core and the picture rules stay pure Kotlin, and that no manifest asks to read photos or storage.

## Lockfiles

`package-lock.json`; `android/app/gradle.lockfile` (all configurations, release and debug) and `android/buildscript-gradle.lockfile` (AGP, Kotlin, the RN plugin). After changing a Gradle dependency: `./gradlew assembleDebug assembleSpike assembleRelease --write-locks` (the release build needs `CONCH_RELEASE_VERSION` and `-PconchReleaseUnsigned=true`, or a signing environment). The React Native Gradle plugin's own builds (included from `node_modules`) are locked by npm, not Gradle.

## Licences

`licences.md` is generated: `node gen-licences.mjs > licences.md` after a build. CI regenerates it after its build and fails if it differs from the committed file.

## Emulator

    avdmanager create avd -n conch35 -k "system-images;android-35;google_apis;x86_64" -d pixel_6
    emulator -avd conch35 -no-window -gpu swiftshader_indirect &
    npx react-native start & adb reverse tcp:8081 tcp:8081
    adb install -r android/app/build/outputs/apk/debug/app-debug.apk
    adb shell am start -n com.gankbears.conch.debug/com.conchspike.MainActivity

An emulator run is never device evidence.

## Dry run against the dev stack (M4-C)

    scripts/dev-stack.sh up                         # note the ports it prints
    conch admin principal create --kind human sam; conch admin member add general <id>
    conch admin principal sign-in-link <id>         # one use; paste into the app
    adb reverse tcp:8081 tcp:8081                   # Metro
    adb reverse tcp:<conchd> tcp:<conchd>; adb reverse tcp:<livekit> tcp:<livekit>; adb reverse tcp:<livekit+1> tcp:<livekit+1>

The debug build allows cleartext, so it sends the password (and a sign-in link's code) over a typed `http://` origin: for the development profile only. The release build refuses cleartext. The app takes the server address typed in at sign-in; the bearer is held in memory only. The SDK needs `LiveKitReactNative.setup` in `MainApplication.onCreate` (native). `index.js` replaces React Native's `WebSocket` with `src/app/keptClose.ts`: on Android a socket closed while it connects would otherwise open and stay (#3711). Audio focus is owned by `ConchVoiceModule.kt`, and the SDK is told not to manage it, so a focus loss reaches the lifecycle.
