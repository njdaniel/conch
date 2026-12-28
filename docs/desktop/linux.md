# Conch for Linux desktop

The Conch desktop app is a window for Conch on your Linux computer. It is
shipped as a `.deb` package. This page tells you how to check it, install it,
update it, and remove it, and what works on which systems.

**Status: technical preview.** Global push-to-talk was verified through
XWayland on one Pop!_OS COSMIC machine. Full packaged acceptance is tracked
in [#1603](https://github.com/njdaniel/conch/issues/1603). See the [support matrix](#what-works-where).

Building the app yourself is a developer task. See
[desktop/README.md](../../desktop/README.md).

## Install

You need:

- An Ubuntu 24.04-class system with AppArmor 4. Pop!_OS 24.04 and Ubuntu
  24.04 are the targets. The package says so in its description.
- An x86_64 (amd64) computer. There is no ARM64 package.
- A Conch server on the same published release as the desktop app. See
  [compatibility troubleshooting](#troubleshooting).

1. Open **Get the app** on your server’s sign-in page and download the Linux
   `.deb`. If the link is absent, find the server’s version on the
   [releases page](https://github.com/njdaniel/conch/releases).
2. [Verify the package](#verify-the-download), then open a terminal in the
   download folder. Replace `<tag>` with the downloaded release tag and run:

   ```bash
   tag='<tag>'
   version=${tag#v}
   package_file=conch-desktop_${version//-/.}_amd64.deb
   sudo apt install "./$package_file"
   ```
3. Open **Conch** from your app menu and enter your server’s address.

## Verify the download

Download `checksums.txt` from the same release into the folder holding
`conch-desktop_<version>_amd64.deb`.

For example, release `v0.1.0-alpha.30` names its GitHub asset
`conch-desktop_0.1.0.alpha.30_amd64.deb`. The Debian Version inside the
package is `0.1.0~alpha.30`.

Find the latest tag on the [Releases page](https://github.com/njdaniel/conch/releases).

Choose a published release that includes the `.deb` and its checksum.

Check the file is the one that was published:

```sh
sha256sum -c --ignore-missing checksums.txt
```

Proceed only if the command succeeds and prints an `OK` line for the `.deb`
you downloaded, such as `conch-desktop_0.1.0.alpha.30_amd64.deb: OK`.
`--ignore-missing` can skip files and still exit successfully. If the command
fails or the `.deb`'s `OK` line is missing, stop and download the files again.

Then verify the build provenance with the GitHub CLI signed in. Use the
filename and the published tag of the package you downloaded. Replace `<tag>`
with that tag. If the `.deb` filename differs from the one derived below, set
`package_file` to the downloaded filename here and in the install command.

```bash
tag='<tag>'
version=${tag#v}
package_file=conch-desktop_${version//-/.}_amd64.deb
gh attestation verify "./$package_file" --repo njdaniel/conch \
  --signer-workflow njdaniel/conch/.github/workflows/release.yml \
  --source-ref "refs/tags/$tag"
```

This proves the file was built by Conch's release workflow from that tag. If
the command fails, do not install the file.

The preview is distributed as a manual download with a checksum and build attestation.

## What the package installs

- It puts the app in `/opt/conch-desktop`, owned by root.
- It adds the command `conch-desktop`, a link in `/usr/bin`. (`conch` is
  the command-line tool, so the app does not use that name.)
- It adds a menu entry and icons.
- It adds a rule for `conch://invite?...` links, so the app opens them.
- It adds an AppArmor profile, `/etc/apparmor.d/conch-desktop`, and loads it.
  The profile lets the installed app use the sandbox that Chromium needs on
  Ubuntu 24.04. The app's sandbox stays on.

What the package does not do:

- It does not install a setuid `chrome-sandbox` program.
- It does not add a udev rule, change a group, or set any setuid or
  capability bit.
- The app does not run as root.

If AppArmor cannot load the profile (an older system), the install says so and
goes on. On a system that restricts user namespaces, the app will then not
start.

## First run

Start **Conch** from your menu, or run:

```sh
conch-desktop
```

1. Enter your server's address. A server on `https://` is needed, except for
   `localhost`.
2. Sign in. You can add more servers later and switch between them.
3. Where it is possible, the app keeps your sign-in on this computer, locked
   by your desktop's password keyring. The sign-in form has **Keep me signed
   in on this computer**, on by default, and says beside it whether your
   keyring can keep the sign-in. See [Staying signed in](#staying-signed-in).
4. To talk with a key, set the talk key in the app's voice settings. The app
   shows the permission it needs and asks first. The package never sets it up
   for you. The talk key belongs to this computer: set it once and it works
   on every server you add. See [Push-to-talk](#push-to-talk).

If someone sent you an invite link that starts with `conch://`, click it. The
app opens, shows the server the link names, and asks you before it does
anything.

To see what works on your computer, choose **Desktop app** in the bar at the
top and find **What works on this desktop**. Each row says Working, Not available here, or
Unknown, with one sentence why. **Copy this list** copies it for a problem
report.

### Staying signed in

With **Keep me signed in on this computer** checked, a member's sign-in is
kept in your desktop's password keyring (GNOME Keyring or KWallet, through the
Secret Service). The next time Conch starts, it opens signed in, without your
password. Conch never saves your password: it keeps the sign-in the server
gave it, sealed by the keyring, in `~/.config/conch-desktop/vault/`.

- **Signing out** deletes the kept sign-in and tells the server it is over.
- **If the server ends it** (you signed out everywhere, an operator revoked it,
  or it expired), the next start shows the sign-in form and says the saved
  sign-in has ended. Sign in again.
- **Uncheck the box** to keep the sign-in until you quit the app. Closing
  the window can leave the app running in the tray.
- **A sign-in an older Conch kept without a keyring** was sealed with a key
  that protects nothing. Conch removes it when it starts, and ends it at the
  server if the server can be reached. If not, the app names the server: sign
  out everywhere, end that sign-in under **Settings → Your sign-ins**, or
  ask an operator to end it.
- **Operators sign in like members** on a server that does not require an
  authenticator for operators: the same box, the same keyring, the same
  restore, and a code only at sign-in if you enrolled an authenticator.
  The app asks the server again at each sign-in and each start; if the
  server can't be reached or doesn't say so, the operator's sign-in lasts
  only in its window, and a credential you pasted is never kept.
- **On a server that requires an authenticator for operators**
  (`CONCHD_OPERATOR_TOTP=required`), operators can opt in on a trusted
  desktop on the code step. This requires protected storage and the server
  allowing it. See
  [kept operator sign-ins](../deploy.md#keeping-an-operator-signed-in-on-desktop).
  A kept operator sign-in made before your server stopped requiring an
  authenticator keeps working until it expires.

The line beside the box says when the sign-in can't be kept:

| The app says | What it means | What to do |
| --- | --- | --- |
| No system keyring is unlocked | Your desktop names a keyring, but none answered: there is none, it is locked, or it refused. | Quit Conch, unlock your login keyring (Passwords and Keys, or Seahorse), and reopen Conch. If you have no keyring, set one up before reopening Conch. |
| This desktop gives Conch no keyring that protects anything | Your desktop is one Chromium does not pair with a keyring (for example sway), so it would use a built-in password. | Sign in each time, or use a desktop with GNOME Keyring or KWallet. |
| The system keyring has not answered | The keyring is slow or waiting for you to unlock it. | Unlock it, then choose **Check again**. |
| Conch's data folder is not private to you | `~/.config/conch-desktop` can be changed by other users. | `chmod 700 ~/.config/conch-desktop`, then start Conch again. |

In every one of these cases Conch keeps nothing on disk, and you sign in
again each time it starts. To check what was kept, run
`ls ~/.config/conch-desktop/vault/profiles/*/credential.bin`: one file per
saved server you are signed in to.

### Open at login and the tray

- **Open Conch when I log in** is under **Desktop app** in the bar at the top. It
  works only if Conch is installed where only you or root can change it, which
  the package does. It writes `~/.config/autostart/chat.conch.desktop.desktop`.
- **Keep running in the tray** works only if your desktop shows a tray. If you
  cannot see the Conch icon, answer "No" when the app asks, and closing the
  window quits the app.

## Update

Updates are manual. The app does not download anything.

1. Download the new `.deb` and `checksums.txt`.
2. Verify them as above.
3. Quit Conch (from the tray icon if you keep Conch in the tray). If you are in a voice call, leave it first.
4. Install the new file:

   ```sh
   sudo apt install ./conch-desktop_<version>_amd64.deb
   ```

5. Start Conch again.

If you install while Conch is running, the app notices. It checks when a window
gains focus and every ten minutes. It shows "Conch was updated to X. Restart
when you're ready" with a **Restart** button. Nothing restarts by itself. A
call goes on, but Join and Retry say "Restart Conch to finish the update".

Your saved servers and sign-ins stay.

### Staying up to date

The app tells you when a newer release is out. It asks GitHub for the list of
Conch releases 30 seconds after it starts, then about every six hours. When one
is newer than this app, a notice says "Conch X is available" with a **Get
Conch X** button. The button opens that release's page on GitHub in your
browser; you download, verify and install it as above. The app downloads and
installs nothing itself.

- **After your server upgrades, update the desktop app to the same version.**
  An app signs in only to the server releases it was built for. When the
  release matching your server is on GitHub and newer than this app, the
  notice says so and adds **Get Conch S for this server**. The paused server's
  row leads with the same button. Without such a release, the button opens the
  list of releases.
- **It never offers an older release** than the one you run. To go back, see
  [Downgrade](#downgrade).
- **It waits during a call or a screen share.** The notice appears once
  neither is on. **Not now** hides it until a newer release comes out.
- **What is sent.** A plain request to `api.github.com`, with no account,
  server or profile in it. GitHub sees your IP address and the time. Turn it
  off in **Settings → Desktop app → Check for updates automatically**. Test
  builds never check.
- **If it cannot check** (no network, or GitHub's rate limit), it says nothing
  and tries again later. It never claims you are up to date when it could not
  check.
- **What you are trusting.** The notice trusts GitHub and the Conch account
  that publishes the releases, as visiting the page does, but it reaches every
  running app: a release published from a stolen account would be advertised
  within hours. Only the release page is opened, and you still verify and
  install the file by hand.

## Downgrade

Going back to an older version is **not tested and not supported**. Install a
newer version, or the same one, if you can.

What we know:

- Your saved servers are in `profiles.json`, version 1. Choosing an app
  for share sound in alpha.30 can add a `shareAudioApp` field. Alpha.27 and
  earlier treat a profile list containing that field as unreadable.
- If the app cannot read that file, it shows **The list of servers could not
  be read**. Nothing is changed or deleted. Choose **Start an empty list**. The
  old file is kept beside it, renamed. You add your servers and sign in again.
- We have not recorded whether an older app can read a newer app's saved
  sign-ins. Expect to sign in again.

To go back anyway, install the older `.deb` over the new one. Replace `<tag>`
with the older package’s verified release tag and use its downloaded filename
if it differs from the one derived below. Apt may need `--allow-downgrades`.

```bash
tag='<tag>'
version=${tag#v}
package_file=conch-desktop_${version//-/.}_amd64.deb
sudo apt install --allow-downgrades "./$package_file"
```

Match the desktop and server releases. The packaged alpha.30 desktop
accepts exactly an alpha.30 server.

## Remove

Remove the program and keep its settings files in `/etc`:

```sh
sudo apt remove conch-desktop
```

Remove the program and the package's files in `/etc` (the AppArmor profile):

```sh
sudo apt purge conch-desktop
```

Neither command touches files in your home folder. The package's own scripts do
not remove them. Your data stays until you delete it:

| What | Where |
| --- | --- |
| Saved servers and sign-ins | `~/.config/conch-desktop` |
| Open-at-login entry, if you turned it on | `~/.config/autostart/chat.conch.desktop.desktop` |
| Talk-key permission, if you installed the rule the app showed you | `/etc/udev/rules.d/70-conch-voice.rules` (a system file; purge doesn't remove it) |

If `$XDG_CONFIG_HOME` is set, your files are under it instead of `~/.config`.

To delete the files in your home folder, after you quit Conch:

This can't be undone. It deletes your saved servers and sign-ins on this
computer.

```sh
rm -rf ~/.config/conch-desktop
rm -f ~/.config/autostart/chat.conch.desktop.desktop
```

Deleting the folder does not sign you out on the server. To end a sign-in, sign
out in the app first, so the server ends it. To forget one server only, remove
it in the app. Turn off **Open Conch when I log in** in the app before you
remove the package, or delete the file above afterwards.

If you installed the talk-key rule, it is still in place after you remove the
package, and it still lets your programs read that device. If that file holds
only Conch's line, delete it:

```sh
sudo rm /etc/udev/rules.d/70-conch-voice.rules
```

Then run `sudo udevadm control --reload`, and unplug and replug the device.

## What works where

Each row is **supported**, **experimental**, **unsupported**, **not tried** or
**not offered**.
"Not tried" means nobody has run it and recorded the result yet. Issue #1603
fills in the rest.

### Systems

| System | Status |
| --- | --- |
| Pop!_OS 24.04, COSMIC, Wayland, x86_64 | Experimental. Full acceptance is tracked in #1602 and #1603. |
| Ubuntu 24.04, GNOME | Experimental |
| Any desktop on X11 | Screen sharing unsupported. Push-to-talk not tried. |
| ARM64 | Not offered |
| AppImage, Flatpak, RPM | Not offered |

### Features

| Feature | Status | Notes |
| --- | --- | --- |
| Push-to-talk with a keyboard key | Experimental | Global PTT was verified through XWayland on Pop!_OS COSMIC. The packaged input-device path still needs physical acceptance. |
| Push-to-talk with Mouse 4 | Not tried | Set up in the app. |
| Screen sharing | Experimental | Headless Wayland CI passed. Physical package testing is pending. X11 capture is unavailable. |
| Sound when sharing | Experimental | On by default. Requires the bundled v5 helper. Carries the sound of all your apps, notifications included, except Conch and call apps it recognises, such as Discord. While sharing, use **Change** to pick one app. A call in a browser tab can go out with the share. See the [share audio and echo notes](linux-microphone-diagnostics.md#linux-share-sound-and-the-known-echo). |
| Tray icon | Not tried | Needs a desktop with a tray. |
| Notifications | Not tried | |
| Lock and suspend | Not tried | Where the app can tell the screen locked, it mutes you, ends your screen share and hides notification text. Otherwise it says it can't tell. Suspend leaves voice and ends the share. |
| Saved sign-ins | Not tried | Needs an unlocked password keyring. Without one, sign-ins last until the app closes. See [Staying signed in](#staying-signed-in). |

The app's own **What works on this desktop** list is the truth for your
computer.

## Push-to-talk

The app reads your talk key straight from the keyboard or mouse, so it works
while a game or another app is focused. That needs read access to that one
input device, which a normal user does not have.

- **One key for the computer.** The talk key, the mute key and the device they
  are on are kept once for this computer, in
  `~/.config/conch-desktop/voice.toml`, and used on every server you add. A
  server's own microphone, speakers and talk mode stay per server. An app
  upgraded from a release that kept the key per server keeps the first complete
  Talk binding, starting with the server you are on.
- **The permission.** In the setup, choose your key, then open **Device access
  instructions**. It shows a udev rule that gives your user, and only your
  user, read access to that one device, and the exact commands that add it to
  `/etc/udev/rules.d/70-conch-voice.rules` and apply it now. You run them
  yourself; the app runs nothing as root. Pasting them twice adds the rule
  once, and nothing is reloaded if the rule could not be written. Then choose
  **Check again** in the setup, and **Save**. If the current voice session
  already uses that device, it can recover access within a few seconds.
  If you save a talk or mute key in the app during a voice channel call, the
  dock shows which key you saved. Select **Rejoin** to return to the same voice
  channel with the saved keys.
- **It lasts.** A `setfacl` you run by hand on `/dev/input/event…` lasts only
  until the device is unplugged or the computer restarts. The rule file is
  applied by udev every time the device appears, so it survives a reboot.
- **Without the permission, through XWayland.** When the device can't be
  read, the voice helper reads the bound key from XWayland's raw input events
  instead, if the session has a local XWayland (`DISPLAY` is `:N` or `unix:N`;
  a remote display is never used) with XInput 2.1. A
  readable device is always used first. On COSMIC this works while another app
  is focused only with COSMIC's **Allow X11 apps to read keys** setting on
  (its default covers modifiers such as Right Ctrl; "All keys" covers every
  key); with it off, XWayland sees keys only while an X11 window is focused,
  and the helper cannot tell the difference. GNOME has no such setting: use the
  rule above there. Where XWayland is there (the app sees a local `DISPLAY`
  whose socket exists), **Set talk key** saves the key you press with no
  permission step; the rule above sits behind one closed line, "If the key
  doesn't work in other apps…", for a desktop that does not forward keys. A
  readable device is still preferred.
- **No in-window fallback.** Without the permission or XWayland the key does nothing,
  even while the Conch window is focused: key presses never travel from the
  window to the voice helper (see
  [linux-desktop.md §7](../design/linux-desktop.md#7-global-push-to-talk-input)).
  Use open mic instead until the rule is in place.

## Troubleshooting

**The app does not start.** On Ubuntu 24.04 the AppArmor profile must be
loaded. Run:

```sh
sudo apparmor_parser -r /etc/apparmor.d/conch-desktop
```

If that fails, your AppArmor is probably older than version 4, and this package does not
support your system.

**No tray icon.** Your desktop may show no tray. Closing the window then quits
the app. This is expected. Open the app from the menu again.

**Push-to-talk does nothing.** While you are in voice with push-to-talk, the
voice dock says so when the talk key cannot work: "Push-to-talk isn't set up"
(with **Set talk key**) or "Push-to-talk can't read your keyboard or mouse"
(with **Fix**). Either button opens the setup. See
[Push-to-talk](#push-to-talk).

**Muting does not follow the screen lock.** The app may not be able to tell
when your screen locks on this desktop. The settings list says so. Mute by hand.

**No screen sharing.** You can watch shares but not start one when your system
has no screen-share service, or when you are on X11. Log in to a Wayland
session. The settings list says which.

**"This app (...) hasn't been tested with this server version (...)."**
The app signs in only to server versions it was tested with. Get an app
release that supports the server's version (the link on the server's row
opens the releases page), or ask the server's operator which app release to
use. A saved sign-in is kept, sealed, until the app and the server are a
supported pair.

**A private certificate authority.** If your server uses one, install it on this
computer. See "Private CA" in [desktop/README.md](../../desktop/README.md).

**The server list could not be read.** See [Downgrade](#downgrade).

**Report a problem.** Open an issue at
<https://github.com/njdaniel/conch/issues>. Include the version (`dpkg -s conch-desktop | grep
Version`) and the copied **What works on this desktop** list.
