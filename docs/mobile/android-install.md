# Conch for Android

**Status: technical preview.** Releases that include Android provide
`conch-android-<tag>.apk` beside the desktop installers. It is the signed
preview for testing channel voice and camera. Install it from the file
(sideloading). Google Play does not list the app. For chat, open your
server’s `/app/` [in the browser](../pwa.md).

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

1. Open the APK on the phone: from the browser's downloads, or copy it over
   USB and open it in **Files**.
2. Android asks to allow installs from that app (the browser or Files): turn
   on **Allow from this source**, go back, and tap **Install**. You can turn
   the permission off again afterwards in **Settings → Apps → Special app
   access → Install unknown apps**.
3. Google Play Protect may say the app is from an unknown developer or offer
   to scan it. Scanning is fine; install only an APK you verified.
4. Open **Conch Spike** (the preview's name on the phone), type your server's `https://` address, and sign in with
   your name and password, or paste a one-use sign-in link. An operator then
   enters the authenticator code.

With USB debugging on, `adb install -r conch-android-<tag>.apk` does the
same from a computer.

## Update

Install the newer signed APK over the installed app. The release APKs
share the application ID `com.gankbears.conch` and signing key. The newer
version code lets Android update the app in place. Sign in again after the
update because the preview keeps sign-ins in memory; an operator's
[kept sign-in](#staying-signed-in-as-the-operator) survives the update.
**Settings → Apps →
Conch Spike** shows the installed release tag. Android refuses downgrades.

## Staying signed in as the operator

Every sign-in lasts only while the app is open, except an operator's kept
sign-in (ADR-012, the phone amendment). On the authenticator-code step, turn
on **Keep me signed in on this phone** (it starts off). Conch then asks for
your fingerprint, face or screen lock and seals the sign-in on the phone.
The password is never kept.

- **Where it is offered.** Only in the signed release app
  (`com.gankbears.conch`), for an `https://` server, on a phone with a
  screen lock (PIN, pattern or password) and a hardware-backed keystore. If
  any is missing, the code step says which, and the sign-in lasts only while
  the app is open. The `.spike` and `.debug` builds never keep a sign-in: they
  are signed with a public key.
- **When it asks.** When Conch starts, after the screen locks, and when you
  come back after 5 minutes or more away, Conch hides its screens until your
  fingerprint, face or screen lock confirms it's you. Voice keeps running
  in the background and is never interrupted to ask.
- **How long it lasts.** The server ends it after 7 days without use or 14
  days after you signed in, whichever comes first. Then you sign in again
  with your password and code. Sensitive actions, and deciding an approval,
  still ask for your password and code.
- **When Conch starts and the server can't be reached,** the sign-in stays
  sealed and unused; choose **Try again**. If the server says it has ended
  (signed out elsewhere, revoked or expired), Conch removes it from the phone.
- **Signing out** ends it on the server and removes it from the phone.
  Turning off the screen lock, or anything else that resets the phone's
  keystore key (adding a fingerprint, for example), removes it from the
  phone; the server is told if Conch is open at the time, and otherwise the
  sign-in stays listed as **Kept on Android** in **Your sign-ins** until it
  ends within 7 days or you end it there from another sign-in.
- **Not in backups.** The sealed sign-in is left out of cloud backups and of
  moving to a new phone, and its key never leaves the phone.

**A lost phone.** From another sign-in (the desktop, or a browser with your
authenticator), open **Settings → Your sign-ins** and end **Kept on
Android**, or choose **Sign out everywhere**. Another owner can end it for
you, and on the host `CONCHD_OPERATOR_KEEP_SIGNIN=off` (with a restart) or
`conchd operator recover` ends it too: see
[Keeping an operator signed in](../manual.md#keeping-an-operator-signed-in).
Then end any member links made since the loss and read the audit log.

## Uninstall

**Settings → Apps → Conch Spike → Uninstall**, or `adb uninstall com.gankbears.conch`.

## Other Android builds

CI's `conch-android-spike-<commit>` artifact and local builds are signed with
the spike's public debug key, under their own IDs
(`com.gankbears.conch.spike`, `com.gankbears.conch.debug`). They install beside
the release app, never over it. They are for development only: see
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
