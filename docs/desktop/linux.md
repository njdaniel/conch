# Conch for Linux desktop

The Conch desktop app is a window for Conch on your Linux computer. It is
shipped as a `.deb` package. This page tells you how to check it, install it,
update it, and remove it, and what works on which systems.

**Status: technical preview.** No real-device acceptance run is recorded yet
(issue #1603). Read the [support matrix](#what-works-where) before you rely on
anything.

Building the app yourself is a developer task. See
[desktop/README.md](../../desktop/README.md).

## Install

You need:

- An Ubuntu 24.04-class system with AppArmor 4. Pop!_OS 24.04 and Ubuntu
  24.04 are the targets. The package says so in its description.
- An x86_64 (amd64) computer. There is no ARM64 package.
- A Conch server that the app has been tested with (see
  [Troubleshooting](#troubleshooting)).

1. Open **Get the app** on your server’s sign-in page and download the Linux
   `.deb`. If the link is absent, find the server’s version on the
   [releases page](https://github.com/njdaniel/conch/releases).
2. [Verify the package](#verify-the-download), then open a terminal in the
   download folder and run:

   ```sh
   sudo apt install ./conch-desktop_<version>_amd64.deb
   ```

   Use the real file name. Keep the `./`, so that apt reads the local file.
3. Open **Conch** from your app menu and enter your server’s address.

## Verify the download

Download `checksums.txt` from the same release into the folder holding
`conch-desktop_<version>_amd64.deb`.

For a tag such as `v0.1.0-alpha.28`, GitHub serves
`conch-desktop_0.1.0.alpha.28_amd64.deb`. The Debian Version inside the
package is `0.1.0~alpha.28`.

The release page is <https://github.com/njdaniel/conch/releases>.

> **Availability.** The `.deb`, the checksums and the attestations are
> available from the first release that ships the `.deb`. Earlier releases do
> not have them, and these steps do not work on them.

Check the file is the one that was published:

```sh
sha256sum -c --ignore-missing checksums.txt
```

Proceed only if the command succeeds and prints an `OK` line for the `.deb`
you downloaded, such as `conch-desktop_0.1.0.alpha.28_amd64.deb: OK`.
`--ignore-missing` can skip files and still exit successfully. If the command
fails or the `.deb`'s `OK` line is missing, stop and download the files again.

Then check where it was built. This needs the GitHub CLI (`gh`), signed in (`gh auth login`). Replace `<tag>`
with the release tag, for example `v0.1.0-alpha.28`:

```sh
gh attestation verify conch-desktop_*_amd64.deb --repo njdaniel/conch --signer-workflow njdaniel/conch/.github/workflows/release.yml --source-ref refs/tags/<tag>
```

This proves the file was built by Conch's release workflow from that tag. If
the command fails, do not install the file.

There is no detached signature and no apt repository in the first release.

## What the package installs

- It puts the app in `/opt/conch-desktop`, owned by root.
- It adds the command `conch-desktop`, a link in `/usr/bin`. (`conch` is
  the command-line tool, so the app does not use that name.)
- It adds a menu entry and icons.
- It adds a rule for `conch://invite?...` links, so the app opens them.
- It adds an AppArmor profile, `/etc/apparmor.d/conch-desktop`, and loads it.
  The profile lets the installed app use the sandbox that Chromium needs on
  Ubuntu 24.04. The app's sandbox stays on.
- It adds a udev rule, `/usr/lib/udev/rules.d/70-conch-push-to-talk.rules`,
  that lets you, the person signed in at this computer, read your keyboards
  and mice. That is what lets the talk key work while another app is focused.
  It also means any program you run can read what you type, which a normal
  desktop does not allow. See [Push-to-talk](#push-to-talk).

What the package does not do:

- It does not install a setuid `chrome-sandbox` program.
- It does not add any other udev rule, change a group or a device's mode, or
  set any setuid or capability bit.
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
4. To talk with a key, choose **Set talk key** in the app's voice settings and
   press the key. That is all: the package already gave you access to your
   keyboard and mouse. The talk key belongs to this computer: set it once and
   it works on every server you add. See [Push-to-talk](#push-to-talk).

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
- **Uncheck the box** to keep the sign-in only until the app closes.
- **A sign-in an older Conch kept without a keyring** was sealed with a key
  that protects nothing. Conch removes it when it starts, and ends it at the
  server if the server can be reached. If not, the app names the server: sign
  out of it on your other devices, or ask an operator to end that sign-in.
- **Operator sign-ins are never kept.** They last for the window, and the
  server ends them after 12 hours or an hour idle. Use a member account for
  everyday use.

The line beside the box says when the sign-in can't be kept:

| The app says | What it means | What to do |
| --- | --- | --- |
| No system keyring is unlocked | Your desktop names a keyring, but none answered: there is none, it is locked, or it refused. | Unlock your login keyring (Passwords and Keys, or Seahorse), or set one up, then choose **Check again**. |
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

## Downgrade

Going back to an older version is **not tested and not supported**. Install a
newer version, or the same one, if you can.

What we know:

- Your saved servers are in `profiles.json`, version 1. An app that does not
  understand the file treats it as unreadable.
- If the app cannot read that file, it shows **The list of servers could not
  be read**. Nothing is changed or deleted. Choose **Start an empty list**. The
  old file is kept beside it, renamed. You add your servers and sign in again.
- We have not recorded whether an older app can read a newer app's saved
  sign-ins. Expect to sign in again.

To go back anyway, install the older `.deb` over the new one. Apt may need
`--allow-downgrades`:

```sh
sudo apt install --allow-downgrades ./conch-desktop_<older-version>_amd64.deb
```

Also match your server. The app accepts only the server release that was
shipped with it, and a few tested patch releases.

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
| Talk-key permission, only if you installed by hand the rule an older app or a non-package build showed you | `/etc/udev/rules.d/70-conch-voice.rules` (a system file; purge doesn't remove it) |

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

The package's own udev rule, `/usr/lib/udev/rules.d/70-conch-push-to-talk.rules`,
goes with `apt remove`, and udev is reloaded. Access already given to a device
can last until you unplug it or restart.

If you installed a talk-key rule by hand, it is still in place after you remove the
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
| Pop!_OS 24.04, COSMIC, Wayland, x86_64 | Supported after #1602 and #1603 pass. Until then, preview. |
| Ubuntu 24.04, GNOME | Experimental |
| Any desktop on X11 | Screen sharing unsupported. Push-to-talk not tried. |
| ARM64 | Not offered |
| AppImage, Flatpak, RPM | Not offered |

### Features

| Feature | Status | Notes |
| --- | --- | --- |
| Push-to-talk with a keyboard key | Not tried | Set up in the app. |
| Push-to-talk with Mouse 4 | Not tried | Set up in the app. |
| Screen sharing | Not tried | Wayland only, through the system's picker. Not on X11. |
| Sound when sharing | Unsupported | Silent on Linux for now (#1585, #1586). |
| Tray icon | Not tried | Needs a desktop with a tray. |
| Notifications | Not tried | |
| Lock and suspend | Not tried | Where the app can tell the screen locked, it mutes you, ends your screen share and hides notification text. Otherwise it says it can't tell. Suspend leaves voice and ends the share. |
| Saved sign-ins | Not tried | Needs an unlocked password keyring. Without one, sign-ins last until the app closes. See [Staying signed in](#staying-signed-in). |

The app's own **What works on this desktop** list is the truth for your
computer.

## Push-to-talk

The app reads your talk key straight from the keyboard or mouse, so it works
while a game or another app is focused. That needs read access to the input
device, which a normal user does not have. Some desktops (COSMIC among them)
offer no other way for an app to see a key while it is not focused.

- **One key for the computer.** The talk key, the mute key and the device they
  are on are kept once for this computer, in
  `~/.config/conch-desktop/voice.toml`, and used on every server you add. A
  server's own microphone, speakers and talk mode stay per server. An app
  upgraded from a release that kept the key per server keeps the first complete
  Talk binding, starting with the server you are on.
- **The permission comes with the package.** The `.deb` installs a udev rule
  that gives the person signed in at this computer access to keyboards and
  mice (the `uaccess` tag; no group, no mode change). Choose **Set talk key**,
  press the key, and **Save**; nothing else is asked. The catch: any program
  you run can then read your keyboard and mouse, what you type included.
  Removing the package removes the rule.
- **If the setup says it can't read your keyboard.** It says so at once, in
  one line. Right after installing, sign out and back in, or unplug and replug
  the keyboard, then choose **Check again**.
- **Without the package** (a development build, or files copied by hand), the
  setup instead points to **Device access instructions**. It shows a udev rule
  that gives your user, and only your user, read access to that one device,
  and the exact commands that add it to
  `/etc/udev/rules.d/70-conch-voice.rules` and apply it now. You run them
  yourself; the app runs nothing as root. Pasting them twice adds the rule
  once, and nothing is reloaded if the rule could not be written. Then choose
  **Check again** in the setup, and **Save**. A `setfacl` you run by hand on
  `/dev/input/event…` lasts only until the device is unplugged or the computer
  restarts; the rule file is applied by udev every time the device appears.
- If the current voice session already uses that device, it can recover access
  within a few seconds. Leave and rejoin to use a newly saved binding.
- **No in-window fallback.** Without the permission the key does nothing,
  even while the Conch window is focused: key presses never travel from the
  window to the voice helper (see
  [linux-desktop.md §7](../design/linux-desktop.md#7-global-push-to-talk-input)).
  Use open mic instead until the key can be read.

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
