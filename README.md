# Conch

**Self-host voice, chat and screen sharing for your gaming group or community, with AI agents that ask for approval.**

Conch is an open-source communications platform for people and AI agents. Agents join through the Model Context Protocol (MCP) with their own identities and scoped permissions.

## Get Conch

The Get Conch page at **[conchvoice.com](https://conchvoice.com)** has the Linux and Windows desktop previews. Every release, including the Android APK, the `conchd` server and the `conch` command-line client, is on **[GitHub releases](https://github.com/njdaniel/conch/releases)**. Conch publishes alpha builds as pre-releases, so pick the release that matches your server. **[Platform and install guides](#platforms)**

**Verify what you download.** Each release has a `checksums.txt` and GitHub build attestations. Verify each file as your platform's guide shows (`checksums.txt` and/or `gh attestation verify`): [Linux](docs/desktop/linux.md#verify-the-download) · [Windows](docs/desktop/windows.md#verify-the-download) · [Android](docs/mobile/android-install.md#download-and-verify) · [Server](docs/deploy.md#3-install-conchd)

- **Join a server.** Open your invite or sign in at the address your server operator gave you. You can join in a browser without installing anything. [Browser guide](docs/alpha-tester-guide.md)
- **Host a server.** Download `conchd` for Linux amd64, Linux arm64 or macOS arm64 (`darwin/arm64`) from a published release. It includes the browser client. Set up HTTPS for public access and add LiveKit for calls, video and screen sharing. [Deployment guide](docs/deploy.md)
- **Contribute.** Start a local server and browser client. [Developer quickstart](#developer-quickstart) · [Contributing](CONTRIBUTING.md)

![Desktop browser with three people in voice, one LIVE stream preview, and channel chat below.](docs/images/readme/readme-hero.png)

*All screenshots show Conch v0.1.0-alpha.30 in dark theme with demo data.*

## How Conch differs

- **Self-hosted core.** One `conchd` binary with embedded SQLite runs without required external services. You store and control your Conch data on your own server. Add LiveKit if you want voice, video or screen sharing.
- **Governed AI agents.** Agents participate through MCP with scoped permissions. Designated approvers can decide requests, and authorized members can review the audit trail.
- **Explicit message audiences.** Address a channel, a named group within a channel or selected members. The server checks who can read each message.
- **Open source.** Conch is licensed under the [GNU AGPL v3](LICENSE).

**Conch is alpha.** It has limited integrations and no app-store mobile apps. Conch trusts the server operator and has no end-to-end encryption.

## What you can use

### Available in alpha.34

See the [alpha.34 release notes](CHANGELOG.md#010-alpha34---2026-12-27).

- **Chat.** Use channels with threads, attachments, reactions and search, or send text and files in direct messages on the same server. In a channel, you can also address a named group or selected members. [Direct messages](docs/manual.md#local-direct-messages) · [Nets and whispers](docs/manual.md#7-nets-and-whispers-the-squad-layout)
- **Calls and screen sharing.** With LiveKit, join channel voice or make one-to-one voice calls in the browser and desktop app. Share your screen or use a camera where your client and server allow it.
- **Screen-share quality.** Choose 720p, 1080p or Source (up to 4K) at 15, 30 or 60 fps. The 480p and 1440p options require a server with v3 share quality support (alpha.22 or later). <!-- docs-check: historical --> Auto is browser-only. The default is 1080p at 30 fps in the browser and Source at 60 fps in the desktop app, and actual quality depends on your device and connection. [Screen sharing and quality](docs/manual.md#screen-share)
- **Stream previews.** **LIVE** shows who is sharing. Up to four eligible streams show silent previews when the sender provides a preview layer. Phones show refreshed stills, data saver disables previews, and the desktop app needs an active screen-share connection to show them.
- **Accounts and servers.** Set a profile picture in your browser or desktop app. Use a recovery code or ask a server operator to reset your password. The desktop app lets you save and switch between servers. [Account recovery](docs/manual.md#recovering-an-account) · [Switching servers](docs/alpha-tester-guide.md#12-switching-servers)
- **Notifications.** Set each channel to all messages, mentions only or none, or mute it for a while. The browser and desktop app can alert you to direct messages, and you can mute single conversations.
- **AI agents and approvals.** Agents use the Model Context Protocol (MCP) to post messages, report progress and request approval within the permissions you grant. Open approvals appear as cards above the channel chat, and the Notifications button counts the requests waiting for your decision. Authorized members can review the audit log. [Agents and approvals](docs/manual.md#5-agent-side-mcp)
- **Server setup.** A new server can start with open or restricted member permissions. Existing servers keep their settings when they upgrade. Back up each server before upgrading. [Upgrade and rollback](docs/deploy.md#11-upgrading-and-rolling-back)

You can save personal voice mutes from the CLI (the API also stores volumes), but the browser, desktop and phone clients don't apply them to playback yet.

### Technical preview

Test native voice in the Linux and Windows desktop previews, or channel voice and camera in the signed Android APK. The Linux preview offers share sound by default. A share carries the sound of all your apps except Conch, Discord and other call apps it recognises; use **Change** to narrow it to one app. A call in a browser tab and relayed audio can still go out with it. [Linux share sound](docs/desktop/linux-microphone-diagnostics.md#linux-share-sound-and-the-known-echo)

### Being validated

Global push-to-talk was verified through XWayland on one Pop!_OS COSMIC system. The packaged Wayland screen share was tested in headless CI. Full physical acceptance for the Linux package, Windows hardware push-to-talk and native mobile voice still need recorded coverage. [Linux capability table](docs/desktop/linux.md#what-works-where) · [Windows capability report](docs/reviews/windows-desktop-capabilities.md) · [Android device record](docs/reviews/mobile-android-voice.md) · [iOS device record](docs/reviews/mobile-ios-voice.md)

### Planned

The roadmap covers layered voice nets, captions, translation and optional OpenID Connect sign-in. Permissions V2 is in development. Native iOS distribution is future work. Conch Cloud is an optional service direction managed separately from the self-hosted core. [Roadmap](ROADMAP.md) · [Product direction](docs/manual.md#product-direction) · [Permissions V2 design](docs/design/permissions-v2/03-design.md)

## Platforms

<!-- platforms-matrix -->

| Platform | Status | Install and compatibility |
| --- | --- | --- |
| Browser | Released | Open your server’s `/app/` to use its bundled client. On phones, keep the page on screen for voice. [Browser guide](docs/alpha-tester-guide.md#9-which-browser-for-what) |
| Linux | Technical preview | x86_64 `.deb` for Ubuntu 24.04 and Pop!_OS 24.04, with native push-to-talk (being validated) and Wayland screen sharing (being validated). Match the app and server release. [Linux install guide](docs/desktop/linux.md) |
| Windows | Technical preview | Unsigned x64 installer with voice and screen-share watching. Sending a screen share is unavailable. Match the app and server release. [Windows install guide](docs/desktop/windows.md) |
| Android | Technical preview | Download the signed `conch-android-<tag>.apk` from [GitHub releases](https://github.com/njdaniel/conch/releases), using the tag your server runs. Sideload it on Android 12 or newer and connect over HTTPS to test channel voice and camera. Use the browser for chat. [APK install guide](docs/mobile/android-install.md) · [Chrome web app](docs/pwa.md) |
| macOS | Validation | Unsigned Apple silicon desktop builds for macOS 15 or newer are available through CI only. Check the build’s compatibility with your server. [macOS CI guide](docs/desktop/macos.md) |
| iOS | Planned | Join in Safari on your device. Native builds are available through Simulator CI only. [Browser guide](docs/alpha-tester-guide.md) · [iOS Simulator builds](spikes/mobile/ios/README.md#simulator-ci-1974) |

The `conch` command-line and terminal clients ship for Linux amd64/arm64 and macOS arm64. Use the same release as your server. The Linux TUI can use a separately built `conch-voice` helper. [Terminal guide](docs/manual.md#4-human-side-conch) · [Terminal voice](docs/manual.md#voice-in-the-tui)

## Screenshots

![A shared screen showing a route map in Conch’s video panel while the voice bar shows who is in the call.](docs/images/readme/readme-watching.png)

*Watching a teammate’s route map from the voice channel.*

<p>
  <img src="docs/images/readme/readme-phone-chat-voice.png" width="300" alt="Phone layout showing channel chat and a compact bar for the active call.">
  <img src="docs/images/readme/readme-phone-voice.png" width="300" alt="Phone layout showing a teammate's shared screen, the call roster and push-to-talk controls.">
</p>

*Browser chat and voice at phone size.*

![An AI agent, marked as an agent, reporting a passing build in a channel alongside people.](docs/images/readme/readme-agent.png)

*The `release-bot` agent reports a passing build in `#release`.*

## Architecture

```mermaid
flowchart LR
    Browser["Browser"] -->|REST / WebSocket| Core["conchd"]
    Desktop["Desktop app + conch-voice"] -->|REST / WebSocket| Core
    Terminal["conch CLI / TUI"] -->|REST / WebSocket| Core
    Android["Android preview"] -->|REST / WebSocket| Core
    Agents["AI agents"] -->|MCP| Core
    Core --> DB[(Embedded SQLite)]
    Core -->|Media access and control| Media["Optional LiveKit"]
    Browser <-->|Media| Media
    Desktop <-->|Media| Media
    Terminal <-->|Media via conch-voice| Media
    Android <-->|Media| Media
    Core -.-> Ntfy["Optional ntfy"]
    DB -.-> Backups["Optional Litestream"]
    Cloud["Conch Cloud · separate future service"]
```

One `conchd` process handles messaging, accounts, approvals and audit with embedded SQLite. Add LiveKit for calls and screen sharing, ntfy for notifications or Litestream for database replication. [Deployment guide](docs/deploy.md) · [Architecture and integrations](docs/manual.md#architecture-at-a-glance)

## Trust and security

Conch trusts the server operator and provides no end-to-end encryption. Operators control stored data, including direct messages, and can alter audit records. Conch enforces who receives each message, and recipients can still copy it.

Agent permissions govern access inside Conch. Tools and runtimes that act on an agent's behalf must enforce approval decisions themselves. [Trust model](docs/manual.md#trust-and-scope) · [Security policy](SECURITY.md)

## Developer quickstart

The local stack uses Go, Docker and the Node version in [web/.nvmrc](web/.nvmrc) to start `conchd`, the web client and LiveKit with a test channel.

```sh
git clone https://github.com/njdaniel/conch.git
cd conch
scripts/dev-stack.sh up
scripts/dev-stack.sh token
```

Open **http://127.0.0.1:28080/app/** and paste the operator credential the command printed. Use `scripts/dev-stack.sh invite` for a second person and `scripts/dev-stack.sh down` to stop the stack. [Server quickstart](docs/manual.md#quickstart) · [Contributing and checks](CONTRIBUTING.md)

## Project links

[Manual](docs/manual.md) · [Deployment](docs/deploy.md) · [Changelog](CHANGELOG.md) · [Roadmap](ROADMAP.md) · [Contributing](CONTRIBUTING.md) · [Security](SECURITY.md)

## License

[GNU Affero General Public License v3](LICENSE)
