# Conch for Android

Each Conch release has an Android app for testers: `conch-android-<tag>.apk`,
on the release page beside the desktop installers. It is a preview: the
Android spike app (the M14 client, #1119, will replace it), signed with
Conch's release key. It installs from the file (sideloading); it is not in
Google Play.

You need Android 12 or newer and a Conch server reached over `https://`: the
app refuses plain `http://`.

## Download and verify

From <https://github.com/njdaniel/conch/releases>, download
`conch-android-<tag>.apk` and `checksums.txt` from the same release into one
folder (for example `conch-android-v0.1.0-alpha.26.apk`). The checks below run
on a computer. If you download on the phone, skip to [Install](#install): Android
itself refuses an update signed with another key, but only a computer can
check the first install.

1. The checksum. `sha256sum` must print `OK` for the APK:

   ```sh
   sha256sum -c --ignore-missing checksums.txt
   ```

2. The build provenance, with the GitHub CLI signed in. It must succeed:

   ```sh
   tag=v0.1.0-alpha.26   # the tag of the APK you downloaded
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
   your name and password, or paste a one-use sign-in link.

With USB debugging on, `adb install -r conch-android-<tag>.apk` does the
same from a computer.

## Update

Install the next release's APK the same way, over the installed app. Every
release has the same application ID, `com.gankbears.conch`, the same signing
key and a larger version code, so Android updates it in place with no
uninstall. The app keeps your sign-in in memory only, so sign in again after
an update. **Settings → Apps → Conch Spike** shows the installed version (the
release tag). Android refuses an older version over a newer one.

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

The key is generated once and never replaced: an APK signed with another key
cannot update an installed one, so **losing it means every tester must
uninstall**. It lives on Nick's workstation, backed up offline (password
manager plus an offline copy), and in the GitHub `release` environment.
Until all of the below is done, every release fails, on purpose: the
`android-release-guard` job lists each missing piece (the environment, its
tag rule, its reviewer, the pinned fingerprint), and the `android-sign`
job's signing step names any missing secret. Before the next tag:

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

4. Replace the placeholder line in `mobile/android-release-cert.sha256` with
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
