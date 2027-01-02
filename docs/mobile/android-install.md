# Conch for Android

**Status: technical preview.** Releases that include Android provide
`conch-android-<tag>.apk` beside the desktop installers. It is the signed
preview for testing channel voice and camera. Install it from the file
(sideloading). Google Play does not list the app. For chat in channels, open
your server’s `/app/` [in the browser](../pwa.md).

**Messages**, above the channel list, has your direct messages while the app
is open. You can send and see pictures, edit or remove your own messages, and
search a conversation. Other files open in the browser. Conch asks for no
access to your photos: you choose each one in Android's own picker. Photos keep
their location data when sent.

**Settings** in Messages is where you choose who can message you and unblock
people. **⋮** beside a conversation hides it or blocks the person.

You need Android 12 or newer and a compatible Conch server over
`https://`. Start with the APK from the same published release your server
runs.

## Download and verify

Find the latest tag on the [Releases page](https://github.com/njdaniel/conch/releases).
Download `conch-android-<tag>.apk` and `checksums.txt` from the same release
into one folder. For the checks below, replace `<tag>` with the release tag
in the downloaded APK’s name and run the commands on a computer. Android
checks that an update uses the installed app’s signing key. To verify the
publisher on first install, check the APK on a computer before copying it to
your phone.

1. The checksum. `sha256sum` must print `OK` for the APK:

   ```sh
   sha256sum -c --ignore-missing checksums.txt
   ```

2. The build provenance, with the GitHub CLI signed in. It must succeed:

   ```sh
   tag='<tag>'
   gh attestation verify "conch-android-$tag.apk" --repo njdaniel/conch \
     --signer-workflow njdaniel/conch/.github/workflows/release.yml \
     --source-ref "refs/tags/$tag"
   ```

3. The signing certificate. Every Conch release APK is signed by one
   certificate, whose SHA-256 fingerprint is in
   [`mobile/android-release-cert.sha256`](../../mobile/android-release-cert.sha256).
   With the Android SDK's build tools (`apksigner`):

   ```sh
   apksigner verify --print-certs "conch-android-$tag.apk" | grep 'SHA-256 digest'
   ```

   The digest must equal the pinned fingerprint (ignoring colons and case).
   The release workflow refuses to publish an APK that fails this check.

## Install

The app is called **Conch**. Older versions are called **Conch Spike**: with
one of those installed, look for that name wherever this guide says Conch.

1. Open the APK on the phone: from the browser's downloads, or copy it over
   USB and open it in **Files**.
2. Android asks to allow installs from that app (the browser or Files): turn
   on **Allow from this source**, go back, and tap **Install**. You can turn
   the permission off again afterwards in **Settings → Apps → Special app
   access → Install unknown apps**.
3. Google Play Protect may say the app is from an unknown developer or offer
   to scan it. Scanning is fine; install only an APK you verified.
4. Open **Conch**, type your server's `https://` address, and sign in with
   your name and password, or paste a one-use sign-in link. An operator
   account that needs a code from an authenticator app can't sign in here yet:
   use the browser.

With USB debugging on, `adb install -r conch-android-<tag>.apk` does the
same from a computer.

## Notifications (ntfy)

Conch can alert you to mentions, whispers, direct messages and missed calls
while the app is closed. It does not use Google services: alerts arrive through
[UnifiedPush](https://unifiedpush.org/), and **ntfy** is the app that
delivers them. Without ntfy (or another UnifiedPush app) Conch still works,
but only while it is open.

Your server must have Web Push turned on. If it doesn't, the Notifications
screen says that the server can't reach your phone while the app is closed.

1. **Install ntfy** from [F-Droid](https://f-droid.org/packages/io.heckel.ntfy/)
   or [Google Play](https://play.google.com/store/apps/details?id=io.heckel.ntfy).
   Both builds work. The F-Droid one has no Google code at all.
2. **Open ntfy once** and allow its notification. ntfy keeps a connection to
   its server so it can deliver at once. That connection shows as a
   persistent ntfy notification. If Android asks to let ntfy ignore battery
   optimisation, allow it, or alerts may arrive late.
3. ntfy uses `ntfy.sh` by default. To use your own ntfy server instead, set
   it in ntfy's **Settings → Default server** before step 4. Conch accepts only
   an `https://` push address.
4. In Conch, sign in, open **Notifications** from the channel list, and tap
   **Turn on notifications**. Android asks whether Conch may send
   notifications. Allow it. If you have more than one UnifiedPush app,
   Android asks which one to use. The screen says **Notifications are on**
   when your server has the push address.

What an alert shows: the channel (or "Direct message") and who it was from,
for example **#ops: ann mentioned you**. Message text is shown only if you
turned on previews on the server. A missed call says **Missed call**, once for
each call; who called is shown only with previews on. What the lock screen shows depends on
Android's setting for sensitive notifications (Settings → Notifications →
on the lock screen): with sensitive content hidden it shows only "Conch" and
"New activity", "New message" or "Missed call"; otherwise it shows the same
line as above. The push itself carries
no message. On each push Conch asks your
server what is new, with your own sign-in. Tapping an alert opens that
channel or conversation after Conch checks with the server that you can still
see it. A missed call opens the conversation with the caller. You can't call
from this app yet.

You get no alert for direct messages and missed calls from people you blocked.
If you block or unblock someone in the browser, open Conch on the phone once:
its alerts follow your block list only since the last time the app was open.

While notifications are on, the phone keeps your sign-in, encrypted with a
key held by Android's keystore, so it can check for new messages when woken.
Conch keeps nothing in cloud backups or device-to-device transfers, and the
key cannot leave the phone. Only a member's sign-in is kept: an operator's
approvals go through ntfy, not this app. **Sign out**, or **Turn off
notifications**, deletes it and tells your server to stop sending pushes to
this phone.

If something is wrong:

- **"Notifications need ntfy…"**: no UnifiedPush app is installed. Do steps
  1 and 2.
- **"Notifications are off for this app in Settings"**: allow notifications
  for Conch in **Settings → Apps → Conch → Notifications**, then
  turn them on again in Conch.
- **"ntfy stopped delivering to Conch"**: ntfy was removed or its
  subscription deleted. Turn notifications on again.
- **"New activity on …" instead of a message**: Conch could not reach the
  server, or it was just updated and doesn't know yet whom you have blocked.
  Open Conch once.
- **Alerts arrive late or only when you open ntfy**: exempt ntfy from battery
  optimisation (step 2). After **Force stop** on Conch, nothing arrives until
  you open Conch again. This is how Android works.

## Talk with the open microphone

Tap **Use open microphone** and speak. The app sends while you speak and stops
after a short pause. In a pause it goes on listening on the phone for your next
words, so Android's microphone indicator stays on. Nothing you say below the
opening level leaves the phone. The indicator goes out when you mute or deafen
yourself, use push to talk, leave the voice screen or the app, lock the phone,
take a call or leave voice.

If you read "The open microphone isn't working: nothing comes from the
microphone.", nobody hears you. Use push to talk, or leave and join again.

With push to talk, Android's microphone indicator is lit only while you hold
the button. Android may show it for a moment when you join, too. Nothing is sent
then.

## If a moderator mutes you in voice

The app shows "Muted by a moderator. Others can't hear you." The talk button
is shut and Android's microphone indicator goes out. You still hear
everyone, and your camera stays on. When the mute is lifted you read "You can
talk again." Press the talk button anew, or pause and then speak if you use
the open microphone. You don't have to join again.

In the list, a shield with "muted by a moderator" marks someone a moderator
muted. A crossed microphone in a ring with "muted" is a person's own mute.
An older server doesn't send what the marks show. You can't mute others from
this app.

## Update

Install the newer signed APK over the installed app. The release APKs
share the application ID `com.gankbears.conch` and signing key. The newer
version code lets Android update the app in place. Sign in again after the
update unless notifications are on: otherwise the preview keeps sign-ins in
memory. **Settings → Apps → Conch** shows the installed release tag.
Android refuses downgrades.

## Uninstall

**Settings → Apps → Conch → Uninstall**, or `adb uninstall com.gankbears.conch`.

## Other Android builds

CI's `conch-android-spike-<commit>` artifact and local builds are signed with
the spike's public debug key, under their own IDs
(`com.gankbears.conch.spike`, `com.gankbears.conch.debug`) and their own names,
**Conch (test)** and **Conch (dev)**. They install beside the release app,
never over it. They are for development only: see
[the spike's README](../../spikes/mobile/android/README.md).

## Common errors

- **App not installed** or **package conflicts with an existing package**:
  the installed `com.gankbears.conch` was signed with another key. Only the
  APKs from Conch's release page are signed with the release key; uninstall
  the other one first (its data goes with it).
- **There was a problem parsing the package**: an incomplete download or an
  Android older than 12. Download again and check the checksum.
- **Install blocked**: the install permission for the browser or Files is off
  (step 2), or a device policy forbids sideloading.

## For maintainers: the release key

The release workflow checks each APK against the existing [certificate pin](../../mobile/android-release-cert.sha256).
The following steps describe initial provisioning of that signing setup.

The key is generated once and never replaced: an APK signed with another key
cannot update an installed one, so **losing it means every tester must
uninstall**. It lives on Nick's workstation, backed up offline (password
manager plus an offline copy), and in the GitHub `release` environment.
The `android-release-guard` job checks the environment, tag rule, reviewer
and pinned fingerprint. The `android-sign` job checks for missing signing
secrets. For initial provisioning:

1. Create the `release` environment first (**Settings → Environments → New
   environment**, name `release`): a job naming an environment that does not
   exist would create it without protection (the guard job stops that, but
   then the release fails). Its settings, exactly:
   - **Required reviewers**: on, with at least one reviewer (Nick).
     **Prevent self-review**: off, since the one who pushes the tag approves
     the deployment.
   - **Deployment branches and tags**: **Selected branches and tags**, with
     exactly one rule: **Ref type: Tag**, pattern `v*`. No branch rule.
   - **Environment secrets**: the three below, and nothing as a repository or
     organisation secret: those reach every workflow, including pull
     requests'.
2. Generate the keystore (PKCS12, RSA 4096, 30 years, one key) with a random
   password that `keytool` prompts for:

   ```sh
   install -d -m 700 ~/.config/conch/android-release
   keytool -genkeypair -storetype PKCS12 -keyalg RSA -keysize 4096 -validity 10958 \
     -alias conch-release -dname "CN=Conch" \
     -keystore ~/.config/conch/android-release/conch-release.p12
   chmod 600 ~/.config/conch/android-release/conch-release.p12
   ```

3. Set the environment's secrets. A PKCS12 key's password is the store
   password, so both password secrets take the same value. No alias: the
   keystore holds one key, and `apksigner` refuses one with more.

   ```sh
   ks=~/.config/conch/android-release/conch-release.p12
   base64 -w0 "$ks" | gh secret set CONCH_ANDROID_KEYSTORE_BASE64 --env release
   gh secret set CONCH_ANDROID_KEYSTORE_PASSWORD --env release   # prompts
   gh secret set CONCH_ANDROID_KEY_PASSWORD --env release        # prompts
   ```

4. For initial provisioning, populate `mobile/android-release-cert.sha256` with
   the certificate's SHA-256 (`keytool -list -v -keystore "$ks" | grep SHA256:`)
   and merge that.

How release.yml uses them: the `android` job builds the APK unsigned, with
no environment and no secrets. A separate job, `android-sign`, the only one
in the `release` environment, starts on a fresh runner from a fresh checkout
of the tag, fetches its own hash-checked `apksigner`, `zipalign` and JDK
(`scripts/android-sign-tools.sh`), and checks the unsigned APK's SHA-256
against the one the build reported. Then one step, the only one given the
secrets, decodes the keystore into a private temporary file, signs
(`scripts/android-release-sign.sh`) and shreds the keystore. The next step
passes the APK on only if its one signer is the pinned certificate. That pin
check is the real guard against a wrong key, the debug key included.
